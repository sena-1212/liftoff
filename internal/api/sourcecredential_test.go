package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

const (
	testSourceToken = "source-credential-for-"
	testProof       = "proof-of-"
)

// fakeVerifier는 testProof 뒤에 적힌 ID의 빌드로 본다.
type fakeVerifier struct{}

func (fakeVerifier) VerifyBuild(_ context.Context, proof string) (string, error) {
	id, ok := strings.CutPrefix(proof, testProof)
	switch {
	case !ok:
		return "", deploy.ErrBuildIdentity
	case id == "unavailable":
		return "", errors.New("SECRET")
	}
	return id, nil
}

// sourceGitHub는 저장소 하나로 제한한 토큰을 만들어 주는 가짜 GitHub다. 토큰에 저장소 ID를 넣어 어느 앱의 것인지 본다.
type sourceGitHub struct {
	mu     sync.Mutex
	status int    // 0이면 토큰을 만든다
	hook   func() // 토큰을 만드는 동안 할 일
}

func (g *sourceGitHub) set(status int, hook func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status, g.hook = status, hook
}

func (g *sourceGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	status, hook := g.status, g.hook
	g.mu.Unlock()
	if !strings.HasSuffix(r.URL.Path, "/access_tokens") {
		http.NotFound(w, r)
		return
	}
	var body struct {
		RepositoryIDs []int64 `json:"repository_ids"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if hook != nil {
		hook()
	}
	if status != 0 {
		w.Header().Set("Retry-After", "7")
		http.Error(w, "SECRET", status)
		return
	}
	w.WriteHeader(http.StatusCreated)
	if len(body.RepositoryIDs) == 1 {
		fmt.Fprintf(w, `{"token":"%s%d"}`, testSourceToken, body.RepositoryIDs[0])
		return
	}
	fmt.Fprint(w, `{"token":"unlimited"}`)
}

type sourceFixture struct {
	*logFixture
	github  *sourceGitHub
	machine int64
}

func newSourceFixture(t *testing.T) *sourceFixture {
	t.Helper()
	f := &sourceFixture{logFixture: newLogFixture(t), github: &sourceGitHub{}}
	srv := httptest.NewServer(f.github)
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*webServer{f.a, f.b} {
		s.api.GitHubApp = github.App{Login: github.Login{APIURL: srv.URL}, PrivateKey: key}
		s.api.Builds = fakeVerifier{}
	}
	if f.machine, err = f.a.store.MachineByToken(t.Context(), f.machineToken); err != nil {
		t.Fatal(err)
	}
	return f
}

// agentSource는 에이전트의 빌드 명령을 시작시키고, 그 명령으로 자격 증명을 요청하는 함수를 돌려준다.
func (f *sourceFixture) agentSource(job queue.Job) (command string, request func(s *webServer) (int, map[string]any)) {
	f.t.Helper()
	command = f.agentBuild(job)
	if _, err := f.q.Poll(f.t.Context(), f.machine, "agent", nil, nil); err != nil {
		f.t.Fatal(err)
	}
	if ok, err := f.q.Grant(f.t.Context(), f.machine, command, "agent", "", nil); err != nil || !ok {
		f.t.Fatalf("grant = %v, %v", ok, err)
	}
	return command, func(s *webServer) (int, map[string]any) {
		return f.post(s, "/agent/v1/commands/"+command+"/source-credential", f.machineToken, "", `{"instance_id":"agent"}`)
	}
}

func (f *sourceFixture) externalSource(job queue.Job) func(s *webServer) (int, map[string]any) {
	f.t.Helper()
	id := externalID(job)
	if err := f.q.RecordBuild(f.t.Context(), job, id); err != nil {
		f.t.Fatal(err)
	}
	return func(s *webServer) (int, map[string]any) {
		return f.post(s, "/build/v1/source-credential", testProof+id, "", "")
	}
}

// eachBuilder는 같은 시험을 에이전트와 외부 빌더의 요청으로 돌린다.
func eachBuilder(t *testing.T, run func(t *testing.T, f *sourceFixture, start func(queue.Job) func(*webServer) (int, map[string]any))) {
	t.Run("agent", func(t *testing.T) {
		f := newSourceFixture(t)
		run(t, f, func(job queue.Job) func(*webServer) (int, map[string]any) {
			_, request := f.agentSource(job)
			return request
		})
	})
	t.Run("external", func(t *testing.T) {
		f := newSourceFixture(t)
		run(t, f, f.externalSource)
	})
}

func wantCredential(t *testing.T, what string, status int, resp map[string]any, wantStatus int, want string) {
	t.Helper()
	got := field(resp, "token")
	if wantStatus != 200 {
		got = field(resp, "error", "code")
	}
	if status != wantStatus || got != want {
		t.Errorf("%s = %d %v, want %d %s", what, status, resp, wantStatus, want)
	}
}

// 기준 10·16: 실행 중인 빌드는 어느 서버에서나 자기 앱의 저장소 자격 증명을 받고, 오래 기다린 뒤에도 받는다. 끝나면 받지 못한다.
func TestSourceCredentialWhileRunning(t *testing.T) {
	eachBuilder(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) func(*webServer) (int, map[string]any)) {
		f.createApp("first", 41)
		f.createApp("second", 42)
		firstJob := f.start()
		first := start(firstJob)
		for _, s := range []*webServer{f.a, f.b} {
			status, resp := first(s)
			wantCredential(t, "first app", status, resp, 200, testSourceToken+"41")
		}
		// 외부 빌드 서비스의 대기열에서 1시간 넘게 기다렸다.
		f.clock.Advance(80 * time.Minute)
		status, resp := first(f.b)
		wantCredential(t, "after 80 minutes", status, resp, 200, testSourceToken+"41")

		if err := f.q.CompleteBuild(t.Context(), firstJob.DeploymentID, 0, nil); err != nil {
			t.Fatal(err)
		}
		status, resp = first(f.a)
		// 끝난 외부 빌드의 ID는 비운다. 그 빌드의 증명은 VerifyBuild가 먼저 거절한다.
		if _, given := resp["token"]; given || status == 200 {
			t.Errorf("after the build finished = %d %v, want no credential", status, resp)
		}
	})
}

// losingBuild는 실행 중인 빌드가 더는 그 배포를 맡지 않게 되는 일이다.
var losingBuild = map[string]func(f *sourceFixture, app store.UserApp){
	"canceled": func(f *sourceFixture, app store.UserApp) {
		if err := f.q.TakeDown(context.Background(), app.ID, "abuse", f.ownerID, 0); err != nil {
			f.t.Error(err)
		}
	},
	"built again": func(f *sourceFixture, _ store.UserApp) {
		q, resumed := f.takeOver()
		if retrying, err := q.RetryBuild(context.Background(), resumed.Job, resumed.BuildID); err != nil || !retrying {
			f.t.Errorf("retry = %v, %v", retrying, err)
		}
	},
}

// takeOver는 임대가 만료된 빌드를 다른 서버가 이어받게 한다.
func (f *sourceFixture) takeOver() (*queue.Queue, *queue.Resume) {
	f.clock.Advance(f.q.Lease + time.Second)
	if _, err := f.q.Poll(context.Background(), f.machine, "agent", nil, nil); err != nil {
		f.t.Error(err)
	}
	q := queue.New(f.a.store, "server-2")
	turn, err := q.ClaimTurn(context.Background(), queue.ClaimFilter{Work: true})
	if err != nil || turn == nil || turn.Resume == nil {
		f.t.Errorf("claim = %+v, %v; want the interrupted build", turn, err)
		return q, &queue.Resume{}
	}
	return q, turn.Resume
}

// 이어받기를 기다리는 동안에도, 이어받은 뒤에도, GitHub를 기다리는 사이에 이어받아도 그 빌드는 자격 증명과 로그 토큰을 받는다.
func TestCredentialsAcrossTakeover(t *testing.T) {
	eachBuilder(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) func(*webServer) (int, map[string]any)) {
		f.createApp("blog", 41)
		job := f.start()
		request := start(job)
		want := func(what string) {
			t.Helper()
			status, resp := request(f.b)
			wantCredential(t, what, status, resp, 200, testSourceToken+"41")
			if resp["token"] == nil || !f.external(job) {
				return
			}
			if status, resp := f.post(f.b, "/build/v1/log-token", testProof+externalID(job), "", ""); status != 200 {
				t.Errorf("log token %s = %d %v, want a token", what, status, resp)
			}
		}
		f.clock.Advance(f.q.Lease + time.Second)
		want("before the takeover")
		f.github.set(0, func() { f.takeOver() })
		want("during the takeover")
		f.github.set(0, nil)
		want("after the takeover")
	})
}

// external은 job이 ID를 기록한 외부 빌드인지다.
func (f *sourceFixture) external(job queue.Job) (recorded bool) {
	f.t.Helper()
	if err := f.a.store.Pool().QueryRow(f.t.Context(), `SELECT external_build_id IS NOT NULL FROM deployments WHERE id = $1`, job.DeploymentID).Scan(&recorded); err != nil {
		f.t.Fatal(err)
	}
	return recorded
}

// wantRefused는 토큰을 주지 않았는지 본다. 버린 외부 빌드는 ID가 지워져 모르는 빌드로 답한다.
func wantRefused(t *testing.T, what string, status int, resp map[string]any) {
	t.Helper()
	code := field(resp, "error", "code")
	if resp["token"] != nil || (status != 409 || code != "build_not_running") && (what != "built again" || status != 503 || code != "build_not_recorded") {
		t.Errorf("%s = %d %v, want no token", what, status, resp)
	}
}

// 취소됐거나 새 빌드로 바뀐 빌드는 받을 수 없다. GitHub를 기다리는 동안 그렇게 돼도 같다.
func TestSourceCredentialAfterLosingBuild(t *testing.T) {
	for name, lose := range losingBuild {
		for _, during := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/during=%v", name, during), func(t *testing.T) {
				eachBuilder(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) func(*webServer) (int, map[string]any)) {
					app := f.createApp("blog", 41)
					request := start(f.start())
					if during {
						f.github.set(0, func() { lose(f, app) })
					} else {
						lose(f, app)
					}
					status, resp := request(f.b)
					wantRefused(t, name, status, resp)
				})
			})
		}
	}
}

// 기준 8·9: 접근이 끊긴 것과 GitHub를 확인하지 못한 것을 구분해 답하고, GitHub의 오류 본문은 내지 않는다.
func TestSourceCredentialFailures(t *testing.T) {
	eachBuilder(t, func(t *testing.T, f *sourceFixture, start func(queue.Job) func(*webServer) (int, map[string]any)) {
		app := f.createApp("blog", 41)
		request := start(f.start())
		for _, githubStatus := range []int{500, 429} {
			f.github.set(githubStatus, nil)
			status, resp := request(f.a)
			wantCredential(t, fmt.Sprintf("GitHub %d", githubStatus), status, resp, 503, "github_unavailable")
			if strings.Contains(fmt.Sprint(resp), "SECRET") {
				t.Errorf("the response has the GitHub error body: %v", resp)
			}
		}
		if got, err := f.a.store.UserAppByName(t.Context(), f.ownerID, app.Name); err != nil || got.AccessLostReason != "" {
			t.Errorf("after GitHub errors the app = %+v, %v; want its access kept", got, err)
		}
		f.github.set(404, nil) // 설치가 삭제됐다.
		status, resp := request(f.b)
		wantCredential(t, "deleted installation", status, resp, 409, "access_lost")
		if got, err := f.a.store.UserAppByName(t.Context(), f.ownerID, app.Name); err != nil || got.AccessLostReason != "installation_deleted" {
			t.Errorf("after the installation was deleted the app = %+v, %v", got, err)
		}
	})
}

// 기준 16·22: 인증이 틀리거나 다른 머신·인스턴스의 명령, 아직 시작하지 않은 명령, 토큰 API로 등록한 앱의 빌드에는 주지 않는다.
// 외부 빌드는 신원을 증명해야 하고, 로그 토큰이나 머신 토큰으로는 받을 수 없다. 서버가 아직 기록하지 않은 빌드는 다시 묻게 한다.
func TestSourceCredentialAuthorization(t *testing.T) {
	f := newSourceFixture(t)
	f.createApp("blog", 41)
	job := f.start()
	command, _ := f.agentSource(job)
	other, err := f.a.store.IssueMachineToken(t.Context(), "edge")
	if err != nil {
		t.Fatal(err)
	}
	path := "/agent/v1/commands/" + command + "/source-credential"
	const external = "/build/v1/source-credential"
	for _, tc := range []struct {
		name, path, token, body string
		status                  int
		code                    string
	}{
		{"no machine token", path, "", `{"instance_id":"agent"}`, 401, "invalid_agent_token"},
		{"another machine", path, other, `{"instance_id":"agent"}`, 404, "command_not_found"},
		{"another instance", path, f.machineToken, `{"instance_id":"restarted"}`, 409, "build_not_running"},
		{"unknown command", "/agent/v1/commands/00000000-0000-0000-0000-000000000001/source-credential", f.machineToken, `{}`, 404, "command_not_found"},
		{"no identity", external, "", "", 401, "invalid_build_identity"},
		{"log token", external, f.externalBuild(job), "", 401, "invalid_build_identity"},
		{"machine token", external, f.machineToken, "", 401, "invalid_build_identity"},
		{"identity not checked", external, testProof + "unavailable", "", 503, "identity_unavailable"},
		{"build not recorded yet", external, testProof + "liftoff:new", "", 503, "build_not_recorded"},
	} {
		status, resp := f.post(f.a, tc.path, tc.token, "", tc.body)
		wantCredential(t, tc.name, status, resp, tc.status, tc.code)
	}
	var logs bytes.Buffer
	f.a.api.log = slog.New(slog.NewTextHandler(&logs, nil))
	f.post(f.a, external, "nope", "", "")
	if !strings.Contains(logs.String(), "refused the build identity") || strings.Contains(logs.String(), "nope") {
		t.Errorf("log of a refused identity = %q", logs.String())
	}
	f.b.api.Builds = nil // 에이전트가 빌드하는 서버
	status, resp := f.post(f.b, external, testProof+"liftoff:1", "", "")
	wantCredential(t, "server without an external builder", status, resp, 401, "invalid_build_identity")
	// 토큰 API로 등록한 앱
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE apps SET owner_id = NULL, github_repo_id = NULL, github_installation_id = NULL, repo_full_name = NULL WHERE id = $1`, job.AppID); err != nil {
		t.Fatal(err)
	}
	status, resp = f.post(f.a, path, f.machineToken, "", `{"instance_id":"agent"}`)
	wantCredential(t, "app without an owner", status, resp, 404, "command_not_found")
}

// 외부 빌드는 신원을 증명하면 어느 서버에서나 자기 시도의 로그 토큰을 받는다. 앱에 주인이 없어도(토큰 API) 받고, 다시 받으면 앞
// 토큰은 쓸 수 없다. 받은 토큰은 다른 토큰을 받는 데 쓸 수 없다.
func TestLogTokenForRunningBuild(t *testing.T) {
	f := newSourceFixture(t)
	f.createApp("blog", 41)
	job := f.start()
	const path = "/build/v1/log-token"
	proof := testProof + externalID(job)
	for _, tc := range []struct {
		name, token string
		status      int
		code        string
	}{
		{"no identity", "", 401, "invalid_build_identity"},
		{"machine token", f.machineToken, 401, "invalid_build_identity"},
		{"identity not checked", testProof + "unavailable", 503, "identity_unavailable"},
		{"build not recorded yet", proof, 503, "build_not_recorded"},
	} {
		status, resp := f.post(f.a, path, tc.token, "", "")
		wantCredential(t, tc.name, status, resp, tc.status, tc.code)
	}
	if err := f.q.RecordBuild(t.Context(), job, externalID(job)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE apps SET owner_id = NULL, github_repo_id = NULL, github_installation_id = NULL, repo_full_name = NULL WHERE id = $1`, job.AppID); err != nil {
		t.Fatal(err)
	}
	var tokens []string
	for i, s := range []*webServer{f.a, f.b} {
		status, resp := f.post(s, path, proof, "", "")
		token, _ := resp["token"].(string)
		if status != 200 || token == "" || strings.Contains(strings.Join(tokens, " "), token) {
			t.Fatalf("log token = %d %v, want a new token", status, resp)
		}
		if !f.tokenSender(token)(s, fmt.Sprintf("stage=source&seq=%d", i+1), "line\n") {
			t.Fatalf("token %d does not append to the log", i)
		}
		tokens = append(tokens, token)
	}
	if f.tokenSender(tokens[0])(f.a, "stage=source&seq=3", "old\n") {
		t.Error("the replaced token still appends")
	}
	status, resp := f.post(f.a, path, tokens[1], "", "")
	wantCredential(t, "log token", status, resp, 401, "invalid_build_identity")
}

// 취소됐거나 새 빌드로 바뀐 빌드는 로그 토큰을 받지 못한다.
func TestLogTokenAfterLosingBuild(t *testing.T) {
	for name, lose := range losingBuild {
		t.Run(name, func(t *testing.T) {
			f := newSourceFixture(t)
			app := f.createApp("blog", 41)
			job := f.start()
			f.externalSource(job)
			lose(f, app)
			status, resp := f.post(f.b, "/build/v1/log-token", testProof+externalID(job), "", "")
			wantRefused(t, name, status, resp)
		})
	}
}

// 기준 17: 명령에는 자격 증명이 없고 표시만 있다. 표시는 사용자 앱에만 있다.
func TestBuildRequestCarriesNoCredential(t *testing.T) {
	data, err := json.Marshal(deploy.BuildRequest{NeedsSourceCredential: true, SourceCredential: func(context.Context) (string, error) { return "SECRET", nil }})
	if err != nil || strings.Contains(string(data), "SECRET") || !strings.Contains(string(data), `"NeedsSourceCredential":true`) {
		t.Errorf("build payload = %s, %v", data, err)
	}
	if data, _ = json.Marshal(deploy.BuildRequest{}); strings.Contains(string(data), "SourceCredential") {
		t.Errorf("payload of an app without an owner = %s", data)
	}
}
