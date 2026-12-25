package remote

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/appaccess"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

// 시험용 자격 증명과 내부 이름이다. 사용자 API 응답 어디에도 나오면 안 된다(기준 16).
const (
	testInstallToken  = "ghs_installTOKENsecret0123456789"
	testUserToken     = "gho_userTOKENsecret0123456789"
	testOperatorToken = "operator-token-secret-0123"
	testWebhookSecret = "webhook-secret-0123"
	testAccessKeyID   = "AKIAIOSFODNN7EXAMPLE"
	testAccount       = "123456789012"
	testInternalIP    = "10.0.3.7"
	testCommitTitle   = "Fix the handler"
)

// leakedValues는 응답에서 찾는 값이다. 컨테이너 이름(liftoff-<앱>-<ID>)도 내부 이름이다.
var leakedValues = []string{testInstallToken, testUserToken, testOperatorToken, testWebhookSecret, testAccessKeyID, testAccount,
	testInternalIP, "PRIVATE KEY", "SECRET", "liftoff-site-", "liftoff-blog-", "postgres://"}

// githubMode는 가짜 GitHub가 저장소 하나에 답하는 방식이다.
type githubMode string

const (
	githubOK          githubMode = ""
	githubPrivate     githubMode = "private"      // 저장소가 비공개로 바뀜
	githubOwnerLost   githubMode = "owner-lost"   // 비공개 저장소를 앱 주인이 읽을 수 없게 됨
	githubRemoved     githubMode = "removed"      // 설치에서 저장소를 뺌
	githubNoBranch    githubMode = "no-branch"    // 브랜치가 지워짐
	githubUnavailable githubMode = "unavailable"  // GitHub가 계속 500
	githubAdvanced    githubMode = "advanced-sha" // 브랜치가 다음 커밋으로 나아감
)

const advancedHead = "e35f353fd1e724bb4391cb191f71f8a52eca0255"

// fakeGitHub는 빌드 전 확인(App 설치 토큰)과 앱 만들기(사용자 토큰)에 쓰는 GitHub API다. 저장소는 o/<이름>이고 ID는 repoIDs에 둔다.
// 오류 본문에는 SECRET을 넣어 응답으로 새는지 본다.
type fakeGitHub struct {
	*httptest.Server
	key *rsa.PrivateKey

	mu      sync.Mutex
	modes   map[string]githubMode // 저장소 이름 → 답하는 방식
	repoIDs map[int64]string
	nextID  int64
}

func newGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGitHub{key: key, modes: map[string]githubMode{}, repoIDs: map[int64]string{}, nextID: 100}
	g.Server = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.Close)
	return g
}

// repo는 이름의 저장소 ID를 정해 돌려준다.
func (g *fakeGitHub) repo(name string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, n := range g.repoIDs {
		if n == name {
			return id
		}
	}
	g.nextID++
	g.repoIDs[g.nextID] = name
	return g.nextID
}

func (g *fakeGitHub) set(name string, mode githubMode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.modes[name] = mode
}

func (g *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := r.URL.Path
	if path == "/user/installations" {
		fmt.Fprint(w, `{"total_count":1,"installations":[{"id":3,"account":{"login":"o"}}]}`)
		return
	}
	if strings.HasPrefix(path, "/app/installations/3") {
		if strings.HasSuffix(path, "/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":%q}`, testInstallToken)
			return
		}
		fmt.Fprint(w, `{"id":3}`)
		return
	}
	var name string
	var id int64
	if _, err := fmt.Sscanf(path, "/user/%d", &id); err == nil {
		fmt.Fprintf(w, `{"id":%d,"login":"user-%d"}`, id, id)
		return
	}
	if _, err := fmt.Sscanf(path, "/repositories/%d", &id); err == nil {
		name = g.repoIDs[id]
	} else if rest, ok := strings.CutPrefix(path, "/repos/o/"); ok {
		name, _, _ = strings.Cut(rest, "/")
		for rid, n := range g.repoIDs {
			if n == name {
				id = rid
			}
		}
	}
	mode := g.modes[name]
	switch {
	case name == "" || id == 0:
		http.NotFound(w, r)
	case mode == githubUnavailable:
		http.Error(w, "SECRET upstream "+testInternalIP, http.StatusInternalServerError)
	case strings.HasSuffix(path, "/permission"):
		var user int64
		if _, err := fmt.Sscanf(path, "/repos/o/"+name+"/collaborators/user-%d/permission", &user); err != nil {
			http.NotFound(w, r)
			return
		}
		permission := "read"
		if mode == githubOwnerLost {
			permission = "none"
		}
		fmt.Fprintf(w, `{"permission":%q,"user":{"id":%d}}`, permission, user)
	case strings.HasSuffix(path, "/installation"):
		fmt.Fprint(w, `{"id":3}`)
	case strings.Contains(path, "/branches/"):
		head := fakeBranchHead
		switch mode {
		case githubNoBranch:
			http.NotFound(w, r)
			return
		case githubAdvanced:
			head = advancedHead
		}
		fmt.Fprintf(w, `{"commit":{"sha":%q,"commit":{"message":%q}}}`, head, testCommitTitle+"\n\nbody "+testInstallToken)
	case strings.Contains(path, "/contents/Dockerfile"):
		fmt.Fprint(w, `{"type":"file"}`)
	case mode == githubRemoved && strings.HasPrefix(path, "/repositories/"):
		http.NotFound(w, r)
	default:
		fmt.Fprintf(w, `{"id":%d,"full_name":"o/%s","private":%t}`, id, name, mode == githubPrivate || mode == githubOwnerLost)
	}
}

// app은 이 GitHub의 App으로 설치 토큰을 받는다.
func (g *fakeGitHub) app() github.App {
	return github.App{Login: github.Login{APIURL: g.URL}, PrivateKey: g.key}
}

// gateRef는 Runner를 띄운 뒤에 만든 Store로 빌드 전 확인을 연결한다. 앱을 만들기 전에 채운다.
type gateRef struct {
	w atomic.Pointer[appaccess.Worker]
}

func (g *gateRef) BeforeBuild(ctx context.Context, p queue.Pending) (queue.Decision, error) {
	return g.w.Load().BeforeBuild(ctx, p)
}

// userFixture는 runnerFixture의 DB를 쓰는 사용자 API 서버와 가짜 GitHub, 빌드 전 확인이다.
type userFixture struct {
	*runnerFixture
	gh    *fakeGitHub
	gate  *gateRef
	box   *secretbox.Box
	admin int64
}

// startUserRunner는 빌드 전 확인(appaccess)을 가짜 GitHub에 연결한 Runner와 시험용 에이전트를 띄운다.
func startUserRunner(t *testing.T, timed bool, configure func(*Runner)) *userFixture {
	t.Helper()
	gh := newGitHub(t)
	gate := &gateRef{}
	f := setupRunner(t, timed, func(r *Runner) {
		r.Gate = gate
		configure(r)
	})
	gate.w.Store(&appaccess.Worker{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Store: f.st, App: gh.app()})
	box, err := secretbox.New([]byte(strings.Repeat("k", secretbox.KeySize)))
	if err != nil {
		t.Fatal(err)
	}
	u := &userFixture{runnerFixture: f, gh: gh, gate: gate, box: box}
	admin, err := f.st.SignInUser(t.Context(), 9000, "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	u.admin = admin.ID
	return u
}

// apiServer는 같은 DB를 쓰는 사용자 API 서버다. Runner와 다른 서버 이름의 큐를 쓴다.
func (f *userFixture) apiServer(name string, st *store.Store, configure func(*api.Server)) http.Handler {
	s := api.New(st, queue.New(st, name), []byte(testWebhookSecret), testOperatorToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.WebURL = "http://localhost:5173"
	s.DeployLatestEnabled = true
	s.GitHubLogin = github.Login{ClientID: "client", ClientSecret: "client-secret", AppSlug: "liftoff-test", WebURL: f.gh.URL, APIURL: f.gh.URL}
	s.GitHubApp = f.gh.app()
	s.Secrets = f.box
	if configure != nil {
		configure(s)
	}
	return s.Handler()
}

// user는 승인된 사용자를 만들고 세션을 연다. 앱 만들기에 쓰는 GitHub 토큰도 저장한다.
func (f *userFixture) user(githubID int64, login string) (int64, *client) {
	f.t.Helper()
	ctx := f.t.Context()
	u, err := f.st.SignInUser(ctx, githubID, login, "")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.st.ApproveUser(ctx, u.ID, f.admin); err != nil {
		f.t.Fatal(err)
	}
	session, err := f.st.CreateSession(ctx, u.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	// 저장 형식(github_tokens.access_token/<사용자 ID>로 봉인)은 로그인이 저장하는 것과 같다.
	sealed := store.SealedGitHubToken{AccessToken: f.box.Seal(testUserToken, fmt.Sprintf("github_tokens.access_token/%d", u.ID))}
	if err := f.st.SaveGitHubToken(ctx, u.ID, sealed); err != nil {
		f.t.Fatal(err)
	}
	return u.ID, &client{t: f.t, session: session}
}

// userApp은 owner의 앱을 저장소 o/<name>으로 만든다. 첫 배포가 대기한다.
func (f *userFixture) userApp(owner int64, name string) store.UserApp {
	f.t.Helper()
	a, err := f.st.CreateUserApp(f.t.Context(), store.UserApp{
		NewApp: store.NewApp{Name: name, Branch: "main", Port: 8080, HealthPath: "/up", RepoURL: "https://github.com/o/" + name,
			RepoKey: webhook.RepoKey("https://github.com/o/" + name)},
		OwnerID: owner, RepoID: f.gh.repo(name), InstallationID: 3, FullName: "o/" + name,
	}, fakeBranchHead, 10, testCommitTitle)
	if err != nil {
		f.t.Fatal(err)
	}
	app, err := f.st.AppByName(f.t.Context(), name)
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.apps = append(f.apps, app)
	f.mu.Unlock()
	return a
}

// client는 세션 쿠키로 사용자 API를 부른다. 응답 본문에 leakedValues가 있으면 실패로 적는다.
type client struct {
	t       *testing.T
	session string
}

type apiResponse struct {
	status int
	header http.Header
	body   map[string]any
	raw    string
}

func (c *client) do(h http.Handler, method, path, body string) apiResponse {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if c.session != "" {
		req.AddCookie(&http.Cookie{Name: "liftoff_session", Value: c.session})
	}
	if strings.HasPrefix(path, "/apps/") {
		req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	out := apiResponse{status: w.Code, header: w.Header(), raw: w.Body.String()}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out.body); err != nil {
			c.t.Fatalf("%s %s: the response is not JSON: %s", method, path, w.Body)
		}
	}
	for _, secret := range leakedValues {
		if strings.Contains(out.raw, secret) {
			c.t.Errorf("%s %s: the response contains %q: %s", method, path, secret, out.raw)
		}
	}
	return out
}

// app은 앱 화면 응답이다. 200이 아니면 뒤의 확인이 뜻이 없어 멈춘다.
func (c *client) app(h http.Handler, name string) apiResponse {
	c.t.Helper()
	got := c.do(h, "GET", "/api/apps/"+name, "")
	if got.status != http.StatusOK {
		c.t.Fatalf("GET /api/apps/%s = %d %s", name, got.status, got.raw)
	}
	return got
}

// field는 JSON 본문에서 keys를 차례로 따라간 값이다. 없으면 nil이다. 숫자 열쇠는 배열의 순번이다.
func field(body any, keys ...string) any {
	for _, key := range keys {
		switch v := body.(type) {
		case map[string]any:
			body = v[key]
		case []any:
			var i int
			if _, err := fmt.Sscan(key, &i); err != nil || i < 0 || i >= len(v) {
				return nil
			}
			body = v[i]
		default:
			return nil
		}
	}
	return body
}

// 기준 16: 앱 생성 응답과 거절·오류 응답에 Liftoff의 자격 증명(설치 토큰·사용자 토큰·운영 토큰·웹훅 비밀값), GitHub 오류 본문,
// 내부 주소가 나오지 않는다. 응답마다 client.do가 leakedValues를 찾는다.
func TestUserAPIResponsesHideInternals(t *testing.T) {
	f := startUserRunner(t, false, func(*Runner) {})
	ctx := t.Context()
	owner, browser := f.user(1, "owner")
	_, other := f.user(2, "other")
	h := f.apiServer("api-1", f.st, nil)
	disabled := f.apiServer("api-2", f.st, func(s *api.Server) { s.DeployLatestEnabled = false })
	f.gh.repo("site")
	f.gh.repo("down")
	f.gh.set("down", githubUnavailable)
	// 빌드마다 61초가 걸려 2분으로 센다.
	f.agent.set(func(a *fakeAgent) { a.buildTiming = minuteBuild })
	created := browser.do(h, "POST", "/api/apps", `{"name":"site","owner":"o","repo":"site","branch":"main"}`)
	if created.status != 201 || field(created.body, "last_deployment", "commit_message") != testCommitTitle {
		t.Fatalf("create = %d %s", created.status, created.raw)
	}
	id := int64(field(created.body, "id").(float64))
	lastID := int64(field(created.body, "last_deployment", "id").(float64))
	if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET app_limit = 1 WHERE id = $1`, owner); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		who    *client
		h      http.Handler
		method string
		path   string
		body   string
		status int
		code   string
	}{
		{browser, h, "POST", "/api/apps", `{"name":"BAD name","owner":"o","repo":"site","branch":"main"}`, 400, "invalid_name"},
		{browser, h, "POST", "/api/apps", `{"name":"x","owner":"o","repo":"missing","branch":"main"}`, 404, "repository_not_found"},
		{other, h, "POST", "/api/apps", `{"name":"x","owner":"o","repo":"down","branch":"main"}`, 0, ""},
		{other, h, "POST", "/api/apps", `{"name":"site","owner":"o","repo":"site","branch":"main"}`, 409, "name_taken"},
		{browser, h, "POST", "/api/apps", `{"name":"second","owner":"o","repo":"site","branch":"main"}`, 409, "app_limit_reached"},
		{other, h, "GET", "/api/apps/site", "", 404, "app_not_found"},
		{other, h, "POST", fmt.Sprintf("/api/apps/site/deployments?id=%d", id), "", 404, "app_not_found"},
		{browser, h, "POST", fmt.Sprintf("/api/apps/site/deployments/%d/redeploy?id=%d", lastID+100, id), "", 404, ""},
		{browser, disabled, "POST", fmt.Sprintf("/api/apps/site/deployments?id=%d", id), "", 503, "deploy_latest_disabled"},
		{&client{t: t}, h, "GET", "/api/apps", "", 401, "not_logged_in"},
	} {
		got := tc.who.do(tc.h, tc.method, tc.path, tc.body)
		if tc.status == 0 {
			if got.status < 500 {
				t.Errorf("%s %s with GitHub failing = %d %s, want a 5xx", tc.method, tc.path, got.status, got.raw)
			}
			continue
		}
		if got.status != tc.status || (tc.code != "" && field(got.body, "error", "code") != tc.code) {
			t.Errorf("%s %s = %d %s, want %d %s", tc.method, tc.path, got.status, got.raw, tc.status, tc.code)
		}
	}
	f.eventually("the first build is counted", func() bool {
		return field(browser.do(h, "GET", "/api/apps", "").body, "usage", "used_minutes") == float64(2)
	})
	if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET app_limit = NULL, monthly_build_minutes = 1 WHERE id = $1`, owner); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/apps", fmt.Sprintf("/api/apps/site/deployments?id=%d", id)} {
		body := ""
		if path == "/api/apps" {
			body = `{"name":"second","owner":"o","repo":"site","branch":"main"}`
		}
		if got := browser.do(h, "POST", path, body); got.status != 429 || got.header.Get("Retry-After") == "" {
			t.Errorf("POST %s when exhausted = %d %s", path, got.status, got.raw)
		}
	}
}

// minuteBuild는 지금부터 61초 동안 실행된 빌드다. 분 단위로 올려 2분으로 센다.
func minuteBuild() *deploy.BuildTiming {
	now := time.Now()
	return &deploy.BuildTiming{StartedAt: now.Add(-61 * time.Second), FinishedAt: now}
}

// pushTo는 앱 저장소의 main에 sha를 push한 웹훅을 받은 것처럼 자동 배포를 만든다.
func (f *userFixture) pushTo(name, sha string) int64 {
	f.t.Helper()
	n := f.n.Add(1)
	created, err := f.st.CreateAutoDeployments(context.Background(), store.Push{
		RepoID: f.gh.repo(name), DeliveryID: fmt.Sprintf("push-%d", n), RepoKey: webhook.RepoKey("https://github.com/o/" + name), Branch: "main", CommitSHA: sha,
	})
	if err != nil || len(created) != 1 {
		f.t.Fatalf("push: %v, %v", created, err)
	}
	return created[0].ID
}
