package appaccess

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
					t.Error("옛 이름을 다시 쓴 저장소의 설치를 조회함")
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
				t.Error("method")
			}
			switch mode {
			case "suspend":
				w.WriteHeader(http.StatusForbidden)
				return
			case "error":
				http.Error(w, "SECRET", http.StatusInternalServerError)
				return
			case "limit", "minute":
				after := "61"
				if mode == "minute" {
					after = "60"
				}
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
			fmt.Fprint(w, `{"token":"SECRET"}`)
		case "/repositories/2":
			if mode == "remove" || mode == "excluded" || mode == "same-installation" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"id":2,"full_name":"o/new","private":%t}`, mode == "private")
		case "/repos/o/new/branches/main":
			if mode == "branch" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer SECRET" {
				t.Error("installation token")
			}
			if mode == "advanced" {
				fmt.Fprint(w, `{"commit":{"sha":"newer"}}`)
				return
			}
			fmt.Fprint(w, `{"commit":{"sha":"latest"}}`)
		default:
			t.Error(r.URL.Path)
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

func TestAccess(t *testing.T) {
	fx := newAccessFixture(t)
	st, user, a, state, worker := fx.st, fx.user, fx.app, fx.state, fx.worker
	ctx := t.Context()
	var err error
	p := queue.Pending{Kind: store.KindAuto, OwnerID: user.ID, Branch: "main", AccessCheck: store.AccessCheck{AppID: a.ID, RepoID: 2, InstallationID: 3, FullName: "o/r"}}
	check := func(mode string) queue.Decision {
		state.Store(mode)
		if err := st.Pool().QueryRow(ctx, "SELECT clock_timestamp()").Scan(&p.Started); err != nil {
			t.Fatal(err)
		}
		d, err := worker.BeforeBuild(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if check("ok").Failure == "" {
		t.Fatal("pending")
	}
	worker.AdminIDs = []int64{1}
	// 이름으로 설치를 찾아도 원래 저장소의 접근을 확인하기 전에는 연결을 바꾸지 않는다.
	for _, tc := range []struct{ mode, want string }{
		{"same-installation", removed},
		{"different-installation", removed},
		{"reinstalled-suspended", suspended},
	} {
		if d := check(tc.mode); d.Failure == "" || d.SHA != "" {
			t.Fatal(tc.mode, d)
		}
		got, err := st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.AccessLostReason != tc.want || got.FullName != p.FullName || got.InstallationID != p.InstallationID {
			t.Fatal(tc.mode, got.AccessLostReason, got.FullName, got.InstallationID, err)
		}
	}
	if check("ok").SHA != "latest" {
		t.Fatal("admin")
	}
	worker.AdminIDs = nil
	if _, err = st.ApproveUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = st.RevokeUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	if check("ok").Failure == "" {
		t.Fatal("revoked")
	}
	if _, err = st.ApproveUser(ctx, user.ID, user.ID); err != nil {
		t.Fatal(err)
	}
	if d := check("renamed"); d.SHA != "latest" {
		t.Fatal("rename", d)
	}
	renamed, err := st.UserAppByName(ctx, user.ID, a.Name)
	if err != nil || renamed.FullName != "o/new" || renamed.RepoURL != "https://github.com/o/new" || renamed.InstallationID != 3 || renamed.AccessLostReason != "" {
		t.Fatal(renamed, err)
	}
	// 공개 저장소는 설치에서 빼도 /repositories/2가 계속 200을 돌려준다.
	for _, tc := range []struct{ mode, want string }{{"public-removed", removed}, {"readded", ""}} {
		state.Store(tc.mode)
		if err = st.RequestAccessCheck(ctx, 0, []int64{2}); err != nil {
			t.Fatal(err)
		}
		if err = worker.process(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.AccessLostReason != tc.want || got.InstallationID != 3 {
			t.Fatal(tc.mode, got.AccessLostReason, got.InstallationID, err)
		}
	}
	if d := check("public-removed"); d.Failure == "" || d.SHA != "" {
		t.Fatal("public-removed", d)
	}
	if d := check("lookup-error"); d.RetryAfter == 0 || d.Failure != "" {
		t.Fatal("lookup-error", d)
	}
	if d := check("readded"); d.SHA != "latest" {
		t.Fatal("readded", d)
	}
	for mode, want := range map[string]string{"delete": deleted, "reused": removed, "suspend": suspended, "remove": removed, "excluded": removed, "private": private} {
		if check(mode).Failure == "" {
			t.Fatal(mode)
		}
		got, err := st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.AccessLostReason != want {
			t.Fatal(got, err)
		}
		state.Store("ok")
		if err = st.RequestAccessCheck(ctx, 0, []int64{2}); err != nil {
			t.Fatal(err)
		}
		if err = worker.process(ctx); err != nil {
			t.Fatal(err)
		}
		got, err = st.UserAppByName(ctx, user.ID, a.Name)
		if err != nil || got.FullName != "o/new" || got.InstallationID != 4 || got.AccessLostReason != "" {
			t.Fatal(got, err)
		}
	}
	if check("branch").Failure == "" || check("limit").Failure == "" {
		t.Fatal("missing failure")
	}
	if d := check("minute"); d.RetryAfter != time.Minute || d.Failure != "" {
		t.Fatal("one minute", d)
	}
	for i, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, 0} {
		p.Attempts = i
		d := check("error")
		if d.RetryAfter != want || (d.Failure != "") != (i == 4) {
			t.Fatal(i, d)
		}
	}
	if check("ok").SHA != "latest" {
		t.Fatal("recovery")
	}
	p.ServingSHA = "latest"
	for _, kind := range []store.Kind{store.KindAuto, store.KindDeployLatest} {
		p.Kind = kind
		if !check("ok").Skip {
			t.Fatal(kind, "older push")
		}
	}
	for _, kind := range []store.Kind{store.KindRollback, store.KindRedeploy} {
		p.Kind = kind
		if d := check("branch"); d != (queue.Decision{}) {
			t.Fatal(kind, d)
		}
		if check("private").Failure == "" {
			t.Fatal(kind, "private")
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
		job, err := q.StartChecked(ctx, *turn, p.DeploymentID, d.SHA)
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

func TestRetryDelayIsNeverZero(t *testing.T) {
	for _, after := range []time.Duration{0, -time.Second} {
		err := fmt.Errorf("branch: %w", &github.RateLimitError{RetryAfter: after})
		if d := retryDelay(0, err, time.Minute); d != time.Second {
			t.Fatal(after, d)
		}
	}
}

// recordHandler는 남긴 문구를 모으고 첫 기록에서 cancel을 부른다.
type recordHandler struct {
	cancel   context.CancelFunc
	messages *[]string
}

func (h recordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordHandler) Handle(_ context.Context, r slog.Record) error {
	*h.messages = append(*h.messages, r.Message)
	h.cancel()
	return nil
}
func (h recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h recordHandler) WithGroup(string) slog.Handler      { return h }

func TestWorkerWithoutLogUsesDefaultLogger(t *testing.T) {
	st, _ := storetest.New(t)
	st.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var messages []string
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(recordHandler{cancel: cancel, messages: &messages}))

	// 닫힌 DB로 확인을 가져오지 못하면 오류를 남기고, 기록이 cancel을 불러 Run이 끝난다.
	Worker{Store: st}.Run(ctx)
	if len(messages) == 0 || messages[0] != "저장소 접근 확인 실패" {
		t.Fatalf("default logger messages = %q", messages)
	}
}
