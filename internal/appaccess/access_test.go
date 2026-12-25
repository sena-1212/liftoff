package appaccess

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// accessFixture는 사용자 앱 하나와, state에 담은 상황대로 답하는 가짜 GitHub API를 쓰는 Worker다.
// 앱을 만들 때 커밋 first의 첫 배포가 대기로 생긴다. 브랜치 main의 최신 커밋은 latest이고, advanced 상황에서는 newer다.
type accessFixture struct {
	st     *store.Store
	user   store.User
	app    store.UserApp
	state  *atomic.Value
	worker Worker
}

func newAccessFixture(t *testing.T) *accessFixture {
	st, _ := storetest.New(t)
	ctx := t.Context()
	user, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "sample", Branch: "main", Port: 8080}, OwnerID: user.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	state := &atomic.Value{}
	state.Store("ok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := state.Load().(string)
		switch r.URL.Path {
		case "/repos/o/r/installation", "/repos/o/new/installation":
			switch mode {
			case "renamed", "readded":
				if r.URL.Path != "/repos/o/new/installation" {
					t.Errorf("%s: 옛 이름을 다시 쓴 저장소의 설치를 %s에서 조회함", mode, r.URL.Path)
				}
				fmt.Fprint(w, `{"id":3}`)
			case "delete", "excluded", "public-removed":
				http.NotFound(w, r)
			case "lookup-error":
				w.WriteHeader(http.StatusInternalServerError)
			case "reinstalled-suspended":
				fmt.Fprint(w, `{"id":4,"suspended_at":"today"}`)
			case "reused", "different-installation":
				if r.URL.Path == "/repos/o/new/installation" {
					if mode == "different-installation" {
						fmt.Fprint(w, `{"id":7}`)
					} else {
						http.NotFound(w, r)
					}
					return
				}
				fmt.Fprint(w, `{"id":9}`)
			case "ok", "remove", "advanced":
				fmt.Fprint(w, `{"id":4}`)
			default:
				fmt.Fprint(w, `{"id":3}`)
			}
		case "/app/installations/3":
			if mode == "suspend" {
				fmt.Fprint(w, `{"id":3,"suspended_at":"today"}`)
				return
			}
			fmt.Fprint(w, `{"id":3}`)
		case "/app/installations/3/access_tokens", "/app/installations/4/access_tokens", "/app/installations/9/access_tokens":
			if r.Method != "POST" {
				t.Errorf("%s: method = %s, want POST", r.URL.Path, r.Method)
			}
			// 저장소를 정한 요청은 그 저장소가 설치에서 빠졌으면 422다.
			scoped := r.ContentLength > 0
			switch mode {
			case "remove", "excluded", "same-installation", "public-removed", "scoped-rejected":
				if scoped {
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
			}
			switch mode {
			case "suspend":
				w.WriteHeader(http.StatusForbidden)
				return
			case "error":
				http.Error(w, "SECRET", http.StatusInternalServerError)
				return
			case "limit", "minute", "limit-zero":
				after := map[string]string{"limit": "61", "minute": "60", "limit-zero": "0"}[mode]
				w.Header().Set("Retry-After", after)
				w.WriteHeader(http.StatusTooManyRequests)
				return
			case "delete", "ok", "advanced", "reused", "different-installation", "reinstalled-suspended":
				if r.URL.Path == "/app/installations/3/access_tokens" {
					http.NotFound(w, r)
					return
				}
			}
			w.WriteHeader(http.StatusCreated)
			if scoped {
				fmt.Fprintf(w, `{"token":"source of %s"}`, strings.Split(r.URL.Path, "/")[3])
				return
			}
			fmt.Fprint(w, `{"token":"SECRET"}`)
		case "/user/1":
			if r.Header.Get("Authorization") != "Bearer SECRET" {
				t.Errorf("%s: Authorization is not the installation token", r.URL.Path)
			}
			switch mode {
			case "private-account-deleted":
				http.NotFound(w, r)
			case "private-user-error":
				w.WriteHeader(http.StatusInternalServerError)
			case "private-renamed":
				fmt.Fprint(w, `{"id":1,"login":"new-owner"}`)
			default:
				fmt.Fprint(w, `{"id":1,"login":"owner"}`)
			}
		case "/repos/o/new/collaborators/owner/permission", "/repos/o/new/collaborators/new-owner/permission":
			if r.Header.Get("Authorization") != "Bearer SECRET" {
				t.Errorf("%s: Authorization is not the installation token", r.URL.Path)
			}
			switch mode {
			case "private-none":
				fmt.Fprint(w, `{"permission":"none","role_name":"","user":{"id":1}}`)
			case "private-taken":
				// 두 요청 사이에 다른 계정이 이름을 가져갔다.
				fmt.Fprint(w, `{"permission":"admin","user":{"id":99}}`)
			case "private-permission-missing":
				http.NotFound(w, r)
			case "private-permission-error":
				w.WriteHeader(http.StatusInternalServerError)
			case "private-renamed":
				if r.URL.Path != "/repos/o/new/collaborators/new-owner/permission" {
					// 옛 이름은 다른 계정이 쓰고 있다.
					fmt.Fprint(w, `{"permission":"none","user":{"id":99}}`)
					return
				}
				fmt.Fprint(w, `{"permission":"read","user":{"id":1}}`)
			default:
				fmt.Fprint(w, `{"permission":"read","user":{"id":1}}`)
			}
		case "/repositories/2":
			if mode == "remove" || mode == "excluded" || mode == "same-installation" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"id":2,"full_name":"o/new","private":%t}`, strings.HasPrefix(mode, "private"))
		case "/repos/o/new/branches/main":
			if mode == "branch" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer SECRET" {
				t.Errorf("%s: Authorization is not the installation token", r.URL.Path)
			}
			if mode == "advanced" {
				fmt.Fprint(w, `{"commit":{"sha":"newer"}}`)
				return
			}
			fmt.Fprint(w, `{"commit":{"sha":"latest","commit":{"message":"latest title\nbody"}}}`)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	worker := Worker{Log: slog.Default(), Store: st, App: github.App{Login: github.Login{APIURL: srv.URL}, PrivateKey: key}}
	return &accessFixture{st: st, user: user, app: a, state: state, worker: worker}
}

// pending은 fixture 앱의 kind 배포를 빌드하기 직전에 확인할 대상이다. 저장소의 옛 이름 o/r과 설치 3을 담는다.
func (fx *accessFixture) pending(kind store.Kind) queue.Pending {
	return queue.Pending{Kind: kind, OwnerID: fx.user.ID, Branch: "main",
		AccessCheck: store.AccessCheck{AppID: fx.app.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}}
}

// beforeBuild는 GitHub가 mode 상황일 때 지금 하는 빌드 직전 확인의 결정이다.
func (fx *accessFixture) beforeBuild(t *testing.T, mode string, p queue.Pending) queue.Decision {
	t.Helper()
	fx.state.Store(mode)
	if err := fx.st.Pool().QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&p.Started); err != nil {
		t.Fatal(err)
	}
	d, err := fx.worker.BeforeBuild(t.Context(), p)
	if err != nil {
		t.Fatalf("%s: BeforeBuild() = %v", mode, err)
	}
	return d
}

// stored는 저장된 앱이다.
func (fx *accessFixture) stored(t *testing.T) store.UserApp {
	t.Helper()
	got, err := fx.st.UserAppByName(t.Context(), fx.user.ID, fx.app.Name)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// recheck는 GitHub가 mode 상황일 때 접근 확인을 접수하고, Run이 저장된 앱을 done이 참인 상태로 바꾸기를 기다린다.
func (fx *accessFixture) recheck(t *testing.T, mode string, done func(store.UserApp) bool) {
	t.Helper()
	fx.state.Store(mode)
	if err := fx.st.RequestAccessCheck(t.Context(), 0, []int64{2}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); fx.worker.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	limit := time.After(30 * time.Second) // 시험이 멈췄을 때만 끊는다.
	for {
		got := fx.stored(t)
		if done(got) {
			return
		}
		select {
		case <-limit:
			t.Fatalf("%s: the requested access check was not applied: %+v", mode, got)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// newAdminFixture는 앱 주인이 관리자라 승인 없이 배포할 수 있는 fixture다.
func newAdminFixture(t *testing.T) *accessFixture {
	t.Helper()
	fx := newAccessFixture(t)
	fx.worker.AdminIDs = []int64{fx.user.GitHubID}
	return fx
}

func TestBeforeBuildRequiresApprovedOwner(t *testing.T) {
	fx := newAccessFixture(t)
	ctx := t.Context()
	p := fx.pending(store.KindAuto)
	if d := fx.beforeBuild(t, "ok", p); d.Failure == "" {
		t.Fatalf("pending owner: %+v, want a failure", d)
	}
	fx.worker.AdminIDs = []int64{fx.user.GitHubID}
	if d := fx.beforeBuild(t, "ok", p); d.SHA != "latest" {
		t.Fatalf("admin owner: %+v, want the branch head", d)
	}
	fx.worker.AdminIDs = nil
	if _, err := fx.st.ApproveUser(ctx, fx.user.ID, fx.user.ID); err != nil {
		t.Fatal(err)
	}
	if d := fx.beforeBuild(t, "ok", p); d.SHA != "latest" {
		t.Fatalf("approved owner: %+v, want the branch head", d)
	}
	if _, err := fx.st.RevokeUser(ctx, fx.user.ID, fx.user.ID); err != nil {
		t.Fatal(err)
	}
	if d := fx.beforeBuild(t, "ok", p); d.Failure == "" {
		t.Fatalf("revoked owner: %+v, want a failure", d)
	}
}

// 이름으로 설치를 찾아도 원래 저장소의 접근을 확인하기 전에는 연결을 바꾸지 않는다.
func TestBeforeBuildKeepsConnectionUntilRepositoryIsVerified(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"same-installation", removed},
		{"different-installation", removed},
		{"reinstalled-suspended", suspended},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			fx := newAdminFixture(t)
			if d := fx.beforeBuild(t, tc.mode, fx.pending(store.KindAuto)); d.Failure == "" || d.SHA != "" {
				t.Fatalf("decision = %+v, want a failure without a commit", d)
			}
			if got := fx.stored(t); got.AccessLostReason != tc.want || got.FullName != "o/r" || got.InstallationID != 3 {
				t.Fatalf("stored reason = %q, repository = %q, installation = %d; want %q, o/r, 3", got.AccessLostReason, got.FullName, got.InstallationID, tc.want)
			}
		})
	}
}

func TestBeforeBuildFollowsRename(t *testing.T) {
	fx := newAdminFixture(t)
	if d := fx.beforeBuild(t, "renamed", fx.pending(store.KindAuto)); d.SHA != "latest" {
		t.Fatalf("decision = %+v, want the branch head", d)
	}
	if got := fx.stored(t); got.FullName != "o/new" || got.RepoURL != "https://github.com/o/new" || got.InstallationID != 3 || got.AccessLostReason != "" {
		t.Fatalf("stored app = %+v, want the new name", got)
	}
}

// 접근을 잃은 까닭을 저장하고, 접근이 돌아온 것이 확인되면 새 이름과 설치로 연결한다.
func TestAccessLostAndRestored(t *testing.T) {
	for mode, want := range map[string]string{
		"delete": deleted, "reused": removed, "suspend": suspended, "remove": removed, "excluded": removed,
		// 공개 저장소는 설치에서 빼도 /repositories/2가 계속 200을 돌려준다.
		"public-removed": removed,
	} {
		t.Run(mode, func(t *testing.T) {
			fx := newAdminFixture(t)
			if d := fx.beforeBuild(t, mode, fx.pending(store.KindAuto)); d.Failure == "" || d.SHA != "" {
				t.Fatalf("decision = %+v, want a failure without a commit", d)
			}
			if got := fx.stored(t); got.AccessLostReason != want {
				t.Fatalf("stored reason = %q, want %q", got.AccessLostReason, want)
			}
			fx.recheck(t, "ok", func(a store.UserApp) bool {
				return a.FullName == "o/new" && a.InstallationID == 4 && a.AccessLostReason == ""
			})
		})
	}
}

// 설치 알림으로 접수한 확인은 Run이 처리한다.
func TestRunRechecksAccess(t *testing.T) {
	fx := newAdminFixture(t)
	fx.recheck(t, "public-removed", func(a store.UserApp) bool { return a.AccessLostReason == removed && a.InstallationID == 3 })
	fx.recheck(t, "readded", func(a store.UserApp) bool { return a.AccessLostReason == "" && a.InstallationID == 3 })
	if d := fx.beforeBuild(t, "readded", fx.pending(store.KindAuto)); d.SHA != "latest" {
		t.Fatalf("decision after the repository was added again = %+v", d)
	}
}

// GitHub에서 확인하지 못하면 기다렸다 다시 하고, 1분 넘게 기다려야 하거나 다섯 번째에도 못 하면 실패한다.
func TestBeforeBuildRetries(t *testing.T) {
	fx := newAdminFixture(t)
	p := fx.pending(store.KindAuto)
	if d := fx.beforeBuild(t, "lookup-error", p); d.RetryAfter <= 0 || d.Failure != "" {
		t.Errorf("installation lookup error: %+v, want a retry", d)
	}
	if d := fx.beforeBuild(t, "minute", p); d.RetryAfter != time.Minute || d.Failure != "" {
		t.Errorf("rate limit of one minute: %+v, want a retry after 1m", d)
	}
	// 기다릴 시간이 0인 한도 응답도 확인 통과로 읽히면 안 된다.
	if d := fx.beforeBuild(t, "limit-zero", p); d.RetryAfter != time.Second || d.Failure != "" || d.SHA != "" {
		t.Errorf("rate limit of zero seconds: %+v, want a retry after 1s", d)
	}
	for _, mode := range []string{"limit", "branch"} {
		if d := fx.beforeBuild(t, mode, p); d.Failure == "" {
			t.Errorf("%s: %+v, want a failure", mode, d)
		}
	}
	for i, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, 0} {
		p.Attempts = i
		if d := fx.beforeBuild(t, "error", p); d.RetryAfter != want || (d.Failure != "") != (i == 4) {
			t.Errorf("GitHub error after %d attempts: %+v, want a retry after %s", i, d, want)
		}
	}
	if d := fx.beforeBuild(t, "ok", p); d.SHA != "latest" {
		t.Errorf("after GitHub recovered: %+v, want the branch head", d)
	}
}

func TestBeforeBuildSkipsServingCommit(t *testing.T) {
	fx := newAdminFixture(t)
	for _, kind := range []store.Kind{store.KindAuto, store.KindDeployLatest} {
		p := fx.pending(kind)
		p.ServingSHA = "latest"
		if d := fx.beforeBuild(t, "ok", p); !d.Skip {
			t.Errorf("%v of the serving commit: %+v, want a skip", kind, d)
		}
		p.EnvUnapplied = true
		if d := fx.beforeBuild(t, "ok", p); d.Skip || d.SHA != "latest" {
			t.Errorf("%v of the serving commit with unapplied variables: %+v, want to deploy it", kind, d)
		}
	}
	// 환경 변수 변경은 따를 버전이 없을 때만 브랜치의 최신 커밋을 읽는다.
	if d := fx.beforeBuild(t, "ok", fx.pending(store.KindEnvChange)); d.SHA != "latest" || d.Skip {
		t.Errorf("environment change without a version to follow: %+v, want the branch head", d)
	}
	// 롤백과 다시 배포는 접수한 커밋을 쓰므로 브랜치를 읽지 않는다.
	for _, kind := range []store.Kind{store.KindRollback, store.KindRedeploy, store.KindEnvChange} {
		p := fx.pending(kind)
		p.ServingSHA, p.EnvBaseSHA = "latest", "latest"
		if d := fx.beforeBuild(t, "branch", p); d != (queue.Decision{}) {
			t.Errorf("%v without the branch: %+v, want to proceed", kind, d)
		}
		if d := fx.beforeBuild(t, "private", p); d != (queue.Decision{}) {
			t.Errorf("%v of a private repository: %+v, want to proceed", kind, d)
		}
	}
}

// 다시 배포 요구 2: 사용자 앱의 다시 배포는 빌드 직전 확인에서 브랜치 최신 커밋으로 바뀌지 않고, 서비스 중인 커밋과
// 같아도 건너뛰지 않는다. 소유자 승인이 취소됐거나 저장소 접근이 없으면 자동 배포와 같은 까닭으로 실패한다.
func TestBeforeBuildRedeploy(t *testing.T) {
	fx := newAccessFixture(t)
	ctx := t.Context()
	fx.worker.AdminIDs = []int64{fx.user.GitHubID}
	token, err := fx.st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := fx.st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(fx.st, "server")
	// check는 대기 중인 다음 기록의 빌드 직전 확인을 mode 상황에서 하고, 그 결정으로 시작해 본다.
	check := func(mode string) (queue.Pending, queue.Decision, *queue.Job) {
		t.Helper()
		fx.state.Store(mode)
		// 에이전트의 폴링처럼 차례를 잡기 직전에 연결을 갱신한다. 앞선 확인이 오래 걸려도 연결이 끊긴 것으로 보이지 않는다.
		if _, err := q.Poll(ctx, machine, "agent", nil, nil); err != nil {
			t.Fatal(err)
		}
		turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
		if err != nil || turn == nil {
			t.Fatalf("claim: %v, %v", turn, err)
		}
		p, err := q.Pending(ctx, *turn)
		if err != nil || p == nil {
			t.Fatalf("pending: %v, %v", p, err)
		}
		d, err := fx.worker.BeforeBuild(ctx, *p)
		if err != nil {
			t.Fatal(err)
		}
		if d.Failure != "" || d.Skip || d.RetryAfter != 0 {
			if err := q.DeferOrFinish(ctx, *turn, p.DeploymentID, d); err != nil {
				t.Fatal(err)
			}
			return *p, d, nil
		}
		job, err := q.StartChecked(ctx, *turn, p.DeploymentID, d.SHA, d.Message)
		if err != nil || job == nil {
			t.Fatalf("start: %v, %v", job, err)
		}
		return *p, d, job
	}
	succeed := func(job *queue.Job) {
		t.Helper()
		res := deploy.Result{Outcome: deploy.Succeeded, Image: fmt.Sprintf("sha256:%d", job.DeploymentID), Containers: []string{deploy.ContainerName(job.AppName, job.DeploymentID)}}
		if err := q.Finish(ctx, *job, res); err != nil {
			t.Fatal(err)
		}
		if err := q.Release(ctx, *job); err != nil {
			t.Fatal(err)
		}
	}
	redeploy := func(source int64) int64 {
		t.Helper()
		id, _, err := q.RequestRedeploy(ctx, fx.app.ID, source)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	// 첫 배포는 브랜치 최신(latest)으로 고정된다.
	_, _, first := check("ok")
	if first.CommitSHA != "latest" {
		t.Fatalf("first deployment = %+v, want the branch head", first)
	}
	succeed(first)
	// 접수한 커밋이 서비스 중인 커밋·브랜치 최신과 같아도 건너뛰지 않는다.
	same := redeploy(first.DeploymentID)
	p, d, job := check("ok")
	if p.Kind != store.KindRedeploy || d != (queue.Decision{}) || job == nil || job.DeploymentID != same || job.CommitSHA != "latest" {
		t.Fatalf("redeploy of the serving commit: pending %+v, decision %+v, job %+v", p, d, job)
	}
	succeed(job)
	// 브랜치가 앞서 있어도 접수한 커밋으로 빌드한다.
	pinned := redeploy(same)
	if _, d, job := check("advanced"); d != (queue.Decision{}) || job == nil || job.DeploymentID != pinned || job.CommitSHA != "latest" {
		t.Fatalf("redeploy behind the branch head: decision %+v, job %+v", d, job)
	} else {
		succeed(job)
	}

	// 실패 까닭은 같은 상황의 자동 배포와 같다.
	failure := func(kind store.Kind, mode string) string {
		t.Helper()
		p := queue.Pending{Kind: kind, OwnerID: fx.user.ID, Branch: "main", ServingSHA: "latest",
			AccessCheck: store.AccessCheck{AppID: fx.app.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}}
		fx.state.Store(mode)
		if err := fx.st.Pool().QueryRow(ctx, "SELECT clock_timestamp()").Scan(&p.Started); err != nil {
			t.Fatal(err)
		}
		d, err := fx.worker.BeforeBuild(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return d.Failure
	}
	records, err := fx.st.ListDeployments(ctx, first.AppID, 0, 3)
	if err != nil || len(records) != 3 {
		t.Fatalf("deployments = %+v, %v", records, err)
	}
	for _, record := range records {
		if record.CommitMessage != "latest title" {
			t.Fatalf("message = %q", record.CommitMessage)
		}
	}
	lost := redeploy(pinned)
	if _, d, job := check("remove"); job != nil || d.Failure == "" || d.Failure != failure(store.KindAuto, "remove") {
		t.Fatalf("redeploy without repository access: decision %+v, job %+v; auto fails with %q", d, job, failure(store.KindAuto, "remove"))
	}
	if got := deploymentStatus(t, fx.st, fx.app.ID, lost); got != store.StatusFailed {
		t.Fatalf("redeploy without repository access is %s, want failed", got)
	}
	fx.worker.AdminIDs = nil
	if _, err := fx.st.ApproveUser(ctx, fx.user.ID, fx.user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.RevokeUser(ctx, fx.user.ID, fx.user.ID); err != nil {
		t.Fatal(err)
	}
	revoked := redeploy(pinned)
	if _, d, job := check("ok"); job != nil || d.Failure == "" || d.Failure != failure(store.KindAuto, "ok") {
		t.Fatalf("redeploy of a revoked owner: decision %+v, job %+v; auto fails with %q", d, job, failure(store.KindAuto, "ok"))
	}
	if got := deploymentStatus(t, fx.st, fx.app.ID, revoked); got != store.StatusFailed {
		t.Fatalf("redeploy of a revoked owner is %s, want failed", got)
	}
}

// deploymentStatus는 공개 이력에서 기록 id의 상태를 읽는다.
func deploymentStatus(t *testing.T, st *store.Store, appID, id int64) store.Status {
	t.Helper()
	list, err := st.ListDeployments(t.Context(), appID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.ID == id {
			return d.Status
		}
	}
	t.Fatalf("deployment %d not found", id)
	return ""
}

// recordHandler는 남긴 문구를 messages로 보낸다. 받는 쪽이 밀려 있으면 버린다.
type recordHandler struct{ messages chan string }

func (h recordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordHandler) Handle(_ context.Context, r slog.Record) error {
	select {
	case h.messages <- r.Message:
	default:
	}
	return nil
}
func (h recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h recordHandler) WithGroup(string) slog.Handler      { return h }

func TestWorkerWithoutLogUsesDefaultLogger(t *testing.T) {
	st, _ := storetest.New(t)
	st.Close()
	messages := make(chan string, 1)
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(recordHandler{messages}))

	// 닫힌 DB로는 확인을 가져오지 못해 Run이 오류를 남긴다.
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); Worker{Store: st}.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	select {
	case message := <-messages:
		if message != "저장소 접근 확인 실패" {
			t.Fatalf("default logger message = %q", message)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run without Log did not write to the default logger")
	}
}

// 7단위 기준 2·3·11·12·15: 비공개 저장소도 배포하고, 주인이 저장소를 읽을 수 없을 때만 막는다. 이 fixture의 DB에는 사용자의
// 로그인 토큰이 없다. 막혀도 앱의 접근은 끊긴 것이 아니라, 권한을 되찾으면 다음 배포가 시작된다.
func TestBeforeBuildPrivateRepository(t *testing.T) {
	kinds := []store.Kind{store.KindAuto, store.KindDeployLatest, store.KindRedeploy, store.KindRollback}
	for mode, allowed := range map[string]bool{"private": true, "private-renamed": true, "private-none": false, "private-account-deleted": false} {
		t.Run(mode, func(t *testing.T) {
			fx := newAdminFixture(t)
			for _, kind := range kinds {
				d := fx.beforeBuild(t, mode, fx.pending(kind))
				if allowed {
					want := queue.Decision{}
					if kind == store.KindAuto || kind == store.KindDeployLatest {
						want = queue.Decision{SHA: "latest", Message: "latest title"}
					}
					if d != want {
						t.Errorf("%v: %+v, want %+v", kind, d, want)
					}
				} else if d.Code != deploy.OwnerAccessLost || d.Failure == "" || d.SHA != "" || d.RetryAfter != 0 {
					t.Errorf("%v: %+v, want %s", kind, d, deploy.OwnerAccessLost)
				}
				if got := fx.stored(t).AccessLostReason; got != "" {
					t.Errorf("%v: stored access lost reason = %q, want none", kind, got)
				}
			}
			if d := fx.beforeBuild(t, "private", fx.pending(store.KindAuto)); d.SHA != "latest" {
				t.Errorf("after the owner can read again: %+v, want the branch head", d)
			}
			if d := fx.beforeBuild(t, "readded", fx.pending(store.KindAuto)); d.SHA != "latest" {
				t.Errorf("after the repository became public: %+v, want the branch head", d)
			}
		})
	}
}

// 7단위 기준 12·13: 주인의 권한을 확인하지 못하면 권한이 없는 것으로 정하지 않고 다시 시도하며, 끝내 못 하면 GitHub를 확인하지 못했다고 한다.
func TestBeforeBuildRetriesOwnerPermission(t *testing.T) {
	fx := newAdminFixture(t)
	for _, mode := range []string{"private-user-error", "private-permission-error", "private-permission-missing", "private-taken"} {
		p := fx.pending(store.KindAuto)
		if d := fx.beforeBuild(t, mode, p); d.RetryAfter <= 0 || d.Failure != "" || d.SHA != "" {
			t.Errorf("%s: %+v, want a retry", mode, d)
		}
		p.Attempts = 4
		if d := fx.beforeBuild(t, mode, p); d.Code != deploy.GitHubUnavailable || d.RetryAfter != 0 {
			t.Errorf("%s at the last attempt: %+v, want %s", mode, d, deploy.GitHubUnavailable)
		}
	}
}

// 7단위 기준 7~9: 자격 증명은 지금 저장소가 있는 설치에서 만들고, 접근이 끊긴 것이 확인될 때만 ErrAccessLost다.
func TestSourceToken(t *testing.T) {
	for _, tc := range []struct {
		mode, token, reason string
		lost                bool
	}{
		{mode: "private", token: "source of 3"},
		{mode: "ok", token: "source of 4"}, // 설치를 다시 만들었다.
		{mode: "remove", lost: true, reason: removed},
		{mode: "excluded", lost: true, reason: removed},
		{mode: "delete", lost: true, reason: deleted},
		{mode: "suspend", lost: true, reason: suspended},
		{mode: "error"},
		{mode: "limit"},
		{mode: "scoped-rejected"}, // 저장소에는 접근할 수 있는데 토큰만 거절했다.
	} {
		t.Run(tc.mode, func(t *testing.T) {
			fx := newAdminFixture(t)
			fx.state.Store(tc.mode)
			c := fx.pending(store.KindAuto).AccessCheck
			if err := fx.st.Pool().QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&c.Started); err != nil {
				t.Fatal(err)
			}
			token, err := fx.worker.SourceToken(t.Context(), t.Context(), c)
			if token != tc.token || (err == nil) != (tc.token != "") || errors.Is(err, ErrAccessLost) != tc.lost {
				t.Errorf("SourceToken = %q, %v; want %q, access lost %v", token, err, tc.token, tc.lost)
			}
			if got := fx.stored(t).AccessLostReason; got != tc.reason {
				t.Errorf("stored access lost reason = %q, want %q", got, tc.reason)
			}
		})
	}
}

// reduce-db-polling-1-notify 기준 2·6·7: 접근 확인은 알림을 받거나 다시 할 때가 되면 바로, 알림이 없어도 예비 조회로 시작한다.
func TestRunStartsChecksPromptly(t *testing.T) {
	fx := newAccessFixture(t)
	ctx := t.Context()
	run := func(t *testing.T, listen bool, interval time.Duration) {
		ctx, cancel := context.WithCancel(ctx)
		var workers sync.WaitGroup
		t.Cleanup(func() { cancel(); workers.Wait() })
		if listen {
			connected, unsubscribe := fx.st.Subscribe("test")
			defer unsubscribe()
			workers.Go(func() { fx.st.Listen(ctx, slog.New(slog.DiscardHandler)) })
			<-connected
		}
		worker := fx.worker
		worker.Interval = interval
		workers.Go(func() { worker.Run(ctx) })
		time.Sleep(300 * time.Millisecond) // 요청이 없어 쉬기 시작한다
	}
	done := func(t *testing.T, since time.Time, within time.Duration) {
		t.Helper()
		for {
			var pending bool
			if err := fx.st.Pool().QueryRow(ctx, `SELECT access_check_requested_at IS NOT NULL FROM apps WHERE id = $1`, fx.app.ID).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			if !pending {
				return
			}
			if time.Since(since) > within {
				t.Fatalf("the check did not finish within %s", within)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	request := func(t *testing.T) time.Time {
		t.Helper()
		// 확인하면 설치 ID가 바뀌므로 저장소 ID로 요청한다.
		if err := fx.st.RequestAccessCheck(ctx, 0, []int64{2}); err != nil {
			t.Fatal(err)
		}
		return time.Now()
	}
	t.Run("signal", func(t *testing.T) {
		run(t, true, time.Minute)
		done(t, request(t), 5*time.Second)
	})
	for name, set := range map[string]string{
		"retry": `UPDATE apps SET access_check_requested_at = now(), access_check_after = clock_timestamp() + interval '1 second' RETURNING access_check_after`,
		"lease": `UPDATE apps SET access_check_requested_at = now(), access_check_lease_until = clock_timestamp() + interval '1 second' RETURNING access_check_lease_until`,
	} {
		t.Run(name, func(t *testing.T) {
			var due time.Time
			if err := fx.st.Pool().QueryRow(ctx, set).Scan(&due); err != nil {
				t.Fatal(err)
			}
			run(t, true, time.Minute)
			done(t, due, 5*time.Second)
		})
	}
	t.Run("without signals", func(t *testing.T) {
		run(t, false, time.Second)
		done(t, request(t), 6*time.Second)
	})
}
