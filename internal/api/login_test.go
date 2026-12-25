package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/logging"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

const (
	testWebURL        = "https://liftoff.test"
	testClientID      = "login-client-id"
	testClientSecret  = "login-client-secret"
	testOperator      = "login-operator-token"
	prodSessionCookie = "__Host-liftoff_session"
	prodLoginCookie   = "__Host-liftoff_login"

	githubTokenPath = "/login/oauth/access_token"
)

// fakeGitHub는 로그인 코드를 한 번만 받고 PKCE와 돌아올 주소를 검사하는 가짜 GitHub다.
type fakeGitHub struct {
	*httptest.Server
	mu     sync.Mutex
	codes  map[string]grantedLogin
	tokens map[string]github.User
	calls  int
	// expiresIn은 주는 토큰의 expires_in(초)이다. 0이면 App의 토큰 만료 설정이 꺼진 것처럼 만료되지 않는 토큰을 준다.
	expiresIn int
	// refreshTokens는 아직 쓰지 않은 refresh token과 그것으로 갱신할 access token이고, refreshes는 갱신 요청의 수다.
	refreshTokens map[string]string
	refreshes     int
	// installations는 GitHub 사용자 ID마다 그 사용자가 볼 수 있는 설치와 저장소다.
	installations map[int64][]fakeInstallation
	// breakage가 있으면 그 경로의 요청을 대신 처리한다.
	breakage map[string]http.HandlerFunc
}

type grantedLogin struct {
	account                github.User
	challenge, redirectURI string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{codes: map[string]grantedLogin{}, tokens: map[string]github.User{}, breakage: map[string]http.HandlerFunc{},
		expiresIn: 8 * 60 * 60, refreshTokens: map[string]string{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.Close)
	return g
}

func (g *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.calls++
	if r.URL.Path == githubTokenPath && r.PostFormValue("grant_type") == "refresh_token" {
		g.refreshes++
	}
	broken := g.breakage[r.URL.Path]
	g.mu.Unlock()
	if broken != nil {
		broken(w, r)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch r.URL.Path {
	case githubTokenPath:
		w.Header().Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
		if r.PostFormValue("grant_type") == "refresh_token" {
			used := r.PostFormValue("refresh_token")
			old, ok := g.refreshTokens[used]
			delete(g.refreshTokens, used)
			if !ok || r.PostFormValue("client_id") != testClientID || r.PostFormValue("client_secret") != testClientSecret {
				io.WriteString(w, url.Values{"error": {"bad_refresh_token"}, "error_description": {"rejected " + r.PostForm.Encode()}}.Encode())
				return
			}
			account := g.tokens[old]
			delete(g.tokens, old) // 갱신하면 옛 토큰은 바로 거절된다
			io.WriteString(w, g.issue(fmt.Sprintf("refresh-%d", g.refreshes), account))
			return
		}
		code := r.PostFormValue("code")
		login, ok := g.codes[code]
		delete(g.codes, code)
		if !ok || r.PostFormValue("client_id") != testClientID || r.PostFormValue("client_secret") != testClientSecret ||
			r.PostFormValue("redirect_uri") != login.redirectURI || oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != login.challenge {
			io.WriteString(w, url.Values{"error": {"bad_verification_code"}, "error_description": {"rejected " + r.PostForm.Encode()}}.Encode())
			return
		}
		io.WriteString(w, g.issue(code, login.account))
	case "/user":
		account, ok := g.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(account)
	default:
		g.handleLists(w, r, g.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")])
	}
}

// issue는 name의 토큰을 만들어 GitHub의 응답으로 돌려준다. g.mu를 잡고 부른다.
func (g *fakeGitHub) issue(name string, account github.User) string {
	token := "user-token-for-" + name
	g.tokens[token] = account
	values := url.Values{"access_token": {token}, "scope": {""}, "token_type": {"bearer"}}
	if g.expiresIn != 0 {
		refresh := "refresh-token-for-" + name
		g.refreshTokens[refresh] = token
		values.Set("expires_in", strconv.Itoa(g.expiresIn))
		values.Set("refresh_token", refresh)
		values.Set("refresh_token_expires_in", "15897600")
	}
	return values.Encode()
}

// authorize는 사용자가 GitHub 화면에서 로그인을 허락한 것처럼, 서버가 보낸 로그인 주소로 코드를 만든다.
func (g *fakeGitHub) authorize(t *testing.T, loginURL string, account github.User) (code, state string) {
	t.Helper()
	u, err := url.Parse(loginURL)
	if err != nil || !strings.HasPrefix(loginURL, g.URL+"/login/oauth/authorize?") {
		t.Fatalf("login was sent to %q, want GitHub", loginURL)
	}
	query := u.Query()
	if query.Get("client_id") != testClientID || query.Get("code_challenge_method") != "S256" || query.Has("scope") {
		t.Fatalf("login request = %v", query)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	code = fmt.Sprintf("login-code-%d-%d", account.ID, len(g.codes)+g.calls)
	g.codes[code] = grantedLogin{account: account, challenge: query.Get("code_challenge"), redirectURI: query.Get("redirect_uri")}
	return code, query.Get("state")
}

func (g *fakeGitHub) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *fakeGitHub) refreshCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refreshes
}

// breakPath는 path의 응답을 바꾼다. nil이면 되돌린다.
func (g *fakeGitHub) breakPath(path string, h http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.breakage[path] = h
}

func account(id int64, login string) github.User {
	return github.User{ID: id, Login: login, AvatarURL: "https://avatars.test/" + login}
}

// webServer는 화면의 API를 받는 시험 서버다. 같은 dsn으로 여러 개를 띄울 수 있다.
type webServer struct {
	*httptest.Server
	api   *Server
	store *store.Store
	logs  *lockedBuffer
	// dsn은 startWebServer로 띄웠을 때 같은 DB에 서버를 더 띄울 주소다.
	dsn string
}

// testSecrets는 fill로 채운 키의 암호화 상자다. 같은 fill이면 같은 키다.
func testSecrets(t *testing.T, fill byte) *secretbox.Box {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{fill}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

// startWebServer는 dsn의 DB를 쓰는 서버를 띄운다. 서버마다 연결 풀이 따로다.
func startWebServer(t *testing.T, dsn string, gh *fakeGitHub, configure func(*Server)) *webServer {
	t.Helper()
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	srv := startWebServerOn(t, st, gh, configure)
	srv.dsn = dsn
	return srv
}

func startWebServerOn(t *testing.T, st *store.Store, gh *fakeGitHub, configure func(*Server)) *webServer {
	t.Helper()
	logs := &lockedBuffer{}
	logger, err := logging.New(logs, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, queue.New(st, "api"), []byte("webhook-secret"), testOperator, logger)
	s.WebURL = testWebURL
	s.GitHubLogin = github.Login{ClientID: testClientID, ClientSecret: testClientSecret, AppSlug: "liftoff-test", WebURL: gh.URL, APIURL: gh.URL}
	s.Secrets = testSecrets(t, 1)
	if configure != nil {
		configure(s)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return &webServer{Server: srv, api: s, store: st, logs: logs}
}

// withClock은 서버를 띄우기 전에 Store에 시험용 시계를 넣는다. 서버 여러 대는 같은 시계를 넣는다.
func withClock(clock store.Clock, configure func(*Server)) func(*Server) {
	return func(s *Server) {
		s.store.Clock = clock
		if configure != nil {
			configure(s)
		}
	}
}

// newWebServer는 빈 DB와 가짜 GitHub를 쓰는 서버 하나를 띄운다.
func newWebServer(t *testing.T, configure func(*Server)) (*webServer, *fakeGitHub, string) {
	t.Helper()
	_, dsn := storetest.New(t)
	gh := newFakeGitHub(t)
	return startWebServer(t, dsn, gh, configure), gh, dsn
}

func withAdmins(ids ...int64) func(*Server) {
	return func(s *Server) { s.AdminGitHubIDs = ids }
}

// browser는 받은 쿠키를 다음 요청에 보낸다. 쿠키는 화면의 주소에 속하므로 어느 서버로 보내도 같은 쿠키를 쓴다.
type browser struct {
	t       *testing.T
	cookies map[string]string
}

func newBrowser(t *testing.T) *browser { return &browser{t: t, cookies: map[string]string{}} }

type webResponse struct {
	status int
	header http.Header
	raw    string
	body   map[string]any
	set    map[string]*http.Cookie
}

func (b *browser) send(srv *webServer, method, path string, header map[string]string) webResponse {
	b.t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	for key, value := range header {
		if key == "Host" {
			req.Host = value
			continue
		}
		req.Header.Set(key, value)
	}
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	out := webResponse{status: resp.StatusCode, header: resp.Header, raw: string(raw), set: map[string]*http.Cookie{}}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, &out.body); err != nil {
			b.t.Fatalf("response is not JSON: %s", raw)
		}
	}
	for _, c := range resp.Cookies() {
		out.set[c.Name] = c
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	if strings.HasPrefix(path, "/api/") && resp.Header.Get("Cache-Control") != "no-store" {
		b.t.Errorf("%s %s: Cache-Control = %q, want no-store", method, path, resp.Header.Get("Cache-Control"))
	}
	return out
}

func (r webResponse) errorCode() string {
	detail, _ := r.body["error"].(map[string]any)
	code, _ := detail["code"].(string)
	return code
}

// startLogin은 로그인을 시작하고 GitHub가 돌려보낼 완료 주소의 경로를 돌려준다.
func (b *browser) startLogin(srv *webServer, gh *fakeGitHub, acc github.User) (callback string) {
	b.t.Helper()
	resp := b.send(srv, "GET", "/api/auth/github/login", nil)
	if resp.status != http.StatusSeeOther {
		b.t.Fatalf("login = %d %s", resp.status, resp.raw)
	}
	code, state := gh.authorize(b.t, resp.header.Get("Location"), acc)
	return "/api/auth/github/callback?" + url.Values{"code": {code}, "state": {state}}.Encode()
}

// login은 로그인을 끝까지 하고 세션 값을 돌려준다.
func (b *browser) login(srv *webServer, gh *fakeGitHub, acc github.User) string {
	b.t.Helper()
	resp := b.send(srv, "GET", b.startLogin(srv, gh, acc), nil)
	if resp.status != http.StatusSeeOther || resp.header.Get("Location") != testWebURL+"/" || b.cookies[prodSessionCookie] == "" {
		b.t.Fatalf("callback = %d, Location %q, cookies %v", resp.status, resp.header.Get("Location"), b.cookies)
	}
	return b.cookies[prodSessionCookie]
}

// wantMe는 /api/me가 이 상태의 사용자인지 본다. status가 비어 있으면 401이어야 한다.
func (b *browser) wantMe(srv *webServer, login, status string, admin bool) {
	b.t.Helper()
	resp := b.send(srv, "GET", "/api/me", nil)
	if status == "" {
		if resp.status != http.StatusUnauthorized || resp.errorCode() != "not_logged_in" {
			b.t.Fatalf("me = %d %s, want 401", resp.status, resp.raw)
		}
		return
	}
	if resp.status != http.StatusOK || len(resp.body) != 4 || resp.body["login"] != login || resp.body["status"] != status ||
		resp.body["admin"] != admin || resp.body["avatar_url"] != "https://avatars.test/"+login {
		b.t.Fatalf("me = %d %s, want %s, %s, admin = %t", resp.status, resp.raw, login, status, admin)
	}
}

// 처음 로그인하면 대기 사용자가 생기고, 다시 로그인하면 같은 사용자의 이름이 갱신된다. 옛 이름을 가져간 계정은 다른 사용자다.
func TestLoginSignsUpOnce(t *testing.T) {
	srv, gh, _ := newWebServer(t, nil)
	first, second, other := newBrowser(t), newBrowser(t), newBrowser(t)
	first.wantMe(srv, "", "", false)
	first.login(srv, gh, account(101, "octo"))
	first.wantMe(srv, "octo", "pending", false)

	second.login(srv, gh, account(101, "octo-new"))
	second.wantMe(srv, "octo-new", "pending", false)
	first.wantMe(srv, "octo-new", "pending", false) // 먼저 만든 세션도 같은 사용자다

	other.login(srv, gh, account(202, "octo"))
	other.wantMe(srv, "octo", "pending", false)
	if n := userCount(t, srv); n != 2 {
		t.Fatalf("%d users, want 2", n)
	}
}

// GitHub에 주는 완료 주소와 로그인 뒤 돌아갈 주소는 요청의 Host와 쿼리에 다른 주소가 있어도 설정한 화면의 주소다.
func TestLoginReturnsOnlyToWebURL(t *testing.T) {
	srv, gh, _ := newWebServer(t, nil)
	evil := map[string]string{"Host": "evil.test", "X-Forwarded-Host": "evil.test", "Referer": "https://evil.test/"}
	const params = "redirect_uri=https://evil.test/&return_to=https://evil.test/&next=//evil.test"
	b := newBrowser(t)
	start := b.send(srv, "GET", "/api/auth/github/login?"+params, evil)
	location, _ := url.Parse(start.header.Get("Location"))
	if got := location.Query().Get("redirect_uri"); got != testWebURL+"/api/auth/github/callback" {
		t.Errorf("redirect_uri = %q", got)
	}
	code, state := gh.authorize(t, start.header.Get("Location"), account(101, "octo"))
	callback := "/api/auth/github/callback?" + params + "&code=" + code + "&state=" + state
	if resp := b.send(srv, "GET", callback, evil); resp.header.Get("Location") != testWebURL+"/" || b.cookies[prodSessionCookie] == "" {
		t.Errorf("after login: Location %q, cookies %v", resp.header.Get("Location"), b.cookies)
	}
	if resp := b.send(srv, "GET", callback, evil); resp.header.Get("Location") != testWebURL+"/?login_error=expired" {
		t.Errorf("after a failed login: Location %q", resp.header.Get("Location"))
	}
}

// 로그인은 보던 화면의 주소로 검색 조건까지 돌아간다. 다른 사이트나 API의 주소, 형식이 틀린 주소면 첫 화면이다.
// 실패하면 같은 화면에 이유를 붙인다. 완료 주소에 적힌 to는 쓰지 않는다.
func TestLoginReturnsToChosenScreen(t *testing.T) {
	srv, gh, _ := newWebServer(t, nil)
	to := func(address string) string { return "?to=" + url.QueryEscape(address) }
	for _, c := range []struct{ query, want string }{
		{"", "/"},
		{"?to=", "/"},
		{"?to=new-app", "/apps/new"},
		{"?to=new-app.evil", "/"},
		// 화면의 주소
		{"?to=/", "/"},
		{"?to=/apps/new", "/apps/new"},
		{"?to=/app/api", "/app/api"},
		{"?to=/deployments/42", "/deployments/42"},
		{to("/deployments?app=7&status=failed"), "/deployments?app=7&status=failed"},
		{to("/deployments?app=a.b%26c%3Bd%20%22e%22"), "/deployments?app=a.b%26c%3Bd+%22e%22"},
		{to("/app/%ED%95%9C"), "/app/%ED%95%9C"},
		{to("/deployments?next=https://evil.test/"), "/deployments?next=https%3A%2F%2Fevil.test%2F"},
		// 다른 사이트
		{"?to=https://evil.test/", "/"},
		{"?to=//evil.test", "/"},
		{to("///evil.test"), "/"},
		{to(`/\evil.test`), "/"},
		{to(`\\evil.test`), "/"},
		{to("/%5Cevil.test"), "/"},
		{to("/%2Fevil.test"), "/"},
		{to("/\t/evil.test"), "/"},
		{to("/..//evil.test"), "/"},
		{to("@evil.test/"), "/"},
		{to(".evil.test/"), "/"},
		{to(":443@evil.test/"), "/"},
		{to("javascript:alert(1)"), "/"},
		// API
		{to("/api"), "/"},
		{to("/api/auth/github/login?to=/apps/new"), "/"},
		{to("/%61pi/auth/github/login"), "/"},
		{to("/app/../api/auth/github/login"), "/"},
		{to("/app/%2E%2E/api/auth/github/login"), "/"},
		{to("//api/auth/github/login"), "/"},
		{to("/./api/auth/github/login"), "/"},
		// 틀린 형식
		{to("apps/new"), "/"},
		{to("?status=failed"), "/"},
		{to("/app/%zz"), "/"},
		{to("/deployments?app=%zz"), "/"},
		{to("/app/a;b"), "/"},
		{to("/app/a\r\nSet-Cookie: a=b"), "/"},
		{to("/app/" + strings.Repeat("a", 5000)), "/"},
	} {
		failed := func(reason string) string {
			if strings.Contains(c.want, "?") {
				return testWebURL + c.want + "&login_error=" + reason
			}
			return testWebURL + c.want + "?login_error=" + reason
		}
		start := func(b *browser) (code, state string) {
			resp := b.send(srv, "GET", "/api/auth/github/login"+c.query, nil)
			return gh.authorize(t, resp.header.Get("Location"), account(101, "octo"))
		}
		done, cancelled, mismatched := newBrowser(t), newBrowser(t), newBrowser(t)
		code, state := start(done)
		if resp := done.send(srv, "GET", loginCallbackPath+"?to=https://evil.test/&code="+code+"&state="+state, nil); resp.header.Get("Location") != testWebURL+c.want || done.cookies[prodSessionCookie] == "" {
			t.Errorf("login%s: Location %q, cookies %v, want %s", c.query, resp.header.Get("Location"), done.cookies, c.want)
		}
		_, state = start(cancelled)
		if resp := cancelled.send(srv, "GET", loginCallbackPath+"?error=access_denied&state="+state, nil); resp.header.Get("Location") != failed("cancelled") {
			t.Errorf("cancelled login%s: Location %q, want %s", c.query, resp.header.Get("Location"), c.want)
		}
		code, _ = start(mismatched)
		if resp := mismatched.send(srv, "GET", loginCallbackPath+"?state=other&code="+code, nil); resp.header.Get("Location") != failed("expired") {
			t.Errorf("mismatched login%s: Location %q, want %s", c.query, resp.header.Get("Location"), c.want)
		}
	}
	// 서버를 한 대씩 바꾸는 동안 이전 버전의 서버가 로그인을 끝낼 수 있다. 다시 연결은 이전 버전도 아는 값으로 남긴다.
	reconnect := newBrowser(t)
	reconnect.send(srv, "GET", "/api/auth/github/login?to=new-app", nil)
	if got := reconnect.cookies[prodLoginCookie]; !strings.HasSuffix(got, ".new-app") {
		t.Errorf("login cookie for a reconnect = %q, want it to end with .new-app", got)
	}
	// 쿠키를 고쳐도 화면으로만 간다. 이전 버전의 서버가 만든 쿠키(new-app)도 받는다.
	for cookie, want := range map[string]string{
		"https://evil.test/":     "/",
		"//evil.test":            "/",
		"/api/auth/github/login": "/",
		"new-app":                "/apps/new",
	} {
		b := newBrowser(t)
		b.cookies[prodLoginCookie] = "state.verifier." + cookie
		if resp := b.send(srv, "GET", loginCallbackPath+"?error=access_denied&state=state", nil); resp.header.Get("Location") != testWebURL+want+"?login_error=cancelled" {
			t.Errorf("cookie with %q: Location %q, want %s", cookie, resp.header.Get("Location"), want)
		}
	}
}

// 로그아웃해도 GitHub 토큰은 남고, 다시 로그인하면 새 토큰으로 바뀐다. 사용자마다 자기 토큰을 쓴다.
func TestLoginReplacesGitHubToken(t *testing.T) {
	srv, gh, _ := newWebServer(t, nil)
	b, other := newBrowser(t), newBrowser(t)
	b.login(srv, gh, account(101, "octo"))
	other.login(srv, gh, account(202, "other"))
	id := userID(t, srv, 101)
	first := usedToken(t, srv, gh, id, "octo")

	b.send(srv, "POST", "/api/auth/logout", nil)
	if got := usedToken(t, srv, gh, id, "octo"); got != first {
		t.Errorf("the token changed on logout: %s, want %s", got, first)
	}
	b.login(srv, gh, account(101, "octo"))
	if got := usedToken(t, srv, gh, id, "octo"); got == first {
		t.Error("the token is the same after a new login")
	}
	usedToken(t, srv, gh, userID(t, srv, 202), "other")
}

// 로그인을 시작한 브라우저의 쿠키와 state가 맞지 않으면 GitHub에 묻지 않고 거절한다. 세션도 사용자도 생기지 않는다.
func TestLoginRejectsCallbackFromAnotherBrowser(t *testing.T) {
	srv, gh, dsn := newWebServer(t, nil)
	victim := newBrowser(t)
	callback := victim.startLogin(srv, gh, account(101, "octo"))
	code := callback[strings.Index(callback, "code=")+len("code="):]
	code, _, _ = strings.Cut(code, "&")

	otherLogin := newBrowser(t)
	otherLogin.startLogin(srv, gh, account(202, "attacker"))
	emptyState := newBrowser(t)
	emptyState.cookies[prodLoginCookie] = ".verifier"
	noVerifier := newBrowser(t)
	noVerifier.cookies[prodLoginCookie] = "state"

	before, stored := gh.callCount(), dumpDatabase(t, dsn)
	for _, c := range []struct {
		name     string
		browser  *browser
		callback string
	}{
		{"no login cookie", newBrowser(t), callback},
		{"cookie of another login", otherLogin, callback},
		{"empty state", emptyState, "/api/auth/github/callback?code=" + code + "&state="},
		{"cookie without verifier", noVerifier, "/api/auth/github/callback?state=state&code=" + code},
		{"cancelled without cookie", newBrowser(t), "/api/auth/github/callback?error=access_denied&state=x"},
	} {
		resp := c.browser.send(srv, "GET", c.callback, nil)
		if resp.status != http.StatusSeeOther || resp.header.Get("Location") != testWebURL+"/?login_error=expired" || resp.set[prodSessionCookie] != nil {
			t.Errorf("%s = %d, Location %q, cookies %v", c.name, resp.status, resp.header.Get("Location"), resp.set)
		}
	}
	if calls := gh.callCount() - before; calls != 0 {
		t.Errorf("GitHub was called %d times for rejected logins", calls)
	}
	if after := dumpDatabase(t, dsn); after != stored || userCount(t, srv) != 0 {
		t.Errorf("rejected logins changed the database or created a user:\n%s", after)
	}

	// 같은 완료 주소가 시작한 브라우저에서는 된다. 위의 거절이 다른 까닭이 아님을 보인다.
	if resp := victim.send(srv, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/" {
		t.Fatalf("the browser that started the login: Location %q", resp.header.Get("Location"))
	}
}

// 같은 완료 주소를 다시 열어도 세션이 생기지 않는다. 지운 로그인 쿠키를 되살려 보내도 GitHub가 쓴 코드를 거절한다.
func TestLoginCallbackWorksOnce(t *testing.T) {
	srv, gh, dsn := newWebServer(t, nil)
	b := newBrowser(t)
	callback := b.startLogin(srv, gh, account(101, "octo"))
	savedLogin := b.cookies[prodLoginCookie]
	if resp := b.send(srv, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/" {
		t.Fatalf("first callback: Location %q", resp.header.Get("Location"))
	}
	if _, ok := b.cookies[prodLoginCookie]; ok {
		t.Error("the login cookie was kept after the login")
	}
	delete(b.cookies, prodSessionCookie)
	stored := dumpDatabase(t, dsn)

	if resp := b.send(srv, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/?login_error=expired" || resp.set[prodSessionCookie] != nil {
		t.Errorf("second callback: Location %q, cookies %v", resp.header.Get("Location"), resp.set)
	}
	b.cookies[prodLoginCookie] = savedLogin
	if resp := b.send(srv, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/?login_error=github" || resp.set[prodSessionCookie] != nil {
		t.Errorf("replay with the login cookie: Location %q, cookies %v", resp.header.Get("Location"), resp.set)
	}
	if after := dumpDatabase(t, dsn); after != stored {
		t.Errorf("the repeated callbacks changed the database (want no new session):\n%s", after)
	}
}

// GitHub에서 취소, 오류, 응답 지연이 나면 이유와 함께 화면으로 돌아가고, 새 사용자를 만들거나 있던 사용자를 바꾸지 않는다.
// 응답 본문에 비밀값이 섞여 와도 로그에 남지 않는다.
func TestLoginFailuresChangeNothing(t *testing.T) {
	const leak = "leaked-body"
	hang := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}
	echo := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, "%s %s %s", leak, body, r.Header.Get("Authorization"))
	}
	const tokenPath, userPath = githubTokenPath, "/user"
	for _, c := range []struct {
		name   string
		path   string // 고장 낼 GitHub 경로
		broken http.HandlerFunc
		query  string // 코드 대신 GitHub가 돌려준 쿼리
		want   string
	}{
		{"cancelled", "", nil, "error=access_denied&error_description=" + leak, "cancelled"},
		{"error from the login page", "", nil, "error=application_suspended&error_description=" + leak, "github"},
		{"no code", "", nil, "x=1", "github"},
		{"token error", tokenPath, echo, "", "github"},
		{"token timeout", tokenPath, hang, "", "github"},
		{"user error", userPath, echo, "", "github"},
		{"user timeout", userPath, hang, "", "github"},
		{"user without ID", userPath, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"login":"`+leak+`"}`) }, "", "github"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, gh, dsn := newWebServer(t, nil)
			failed := srv
			if strings.Contains(c.name, "timeout") {
				failed = startWebServer(t, dsn, gh, func(s *Server) { s.GitHubLogin.Timeout = 300 * time.Millisecond })
			}
			known := newBrowser(t)
			known.login(srv, gh, account(101, "octo"))

			for _, acc := range []github.User{account(101, "octo-new"), account(202, "newcomer")} {
				b := newBrowser(t)
				callback := b.startLogin(srv, gh, acc)
				code, state := callbackValues(t, callback)
				loginCookie := b.cookies[prodLoginCookie]
				if c.query != "" {
					callback = "/api/auth/github/callback?state=" + state + "&" + c.query
				}
				if c.path != "" {
					gh.breakPath(c.path, c.broken)
				}
				resp := b.send(failed, "GET", callback, nil)
				gh.breakPath(c.path, nil)
				if resp.status != http.StatusSeeOther || resp.header.Get("Location") != testWebURL+"/?login_error="+c.want {
					t.Errorf("callback = %d, Location %q, want login_error=%s", resp.status, resp.header.Get("Location"), c.want)
				}
				if len(b.cookies) != 0 {
					t.Errorf("cookies after the failure = %v, want none", b.cookies)
				}
				_, verifier, _ := strings.Cut(loginCookie, ".")
				for _, secret := range []string{leak, code, "user-token-for-", "refresh-token-for-", testClientSecret, verifier} {
					if strings.Contains(failed.logs.String(), secret) {
						t.Errorf("the log contains %q:\n%s", secret, failed.logs.String())
					}
				}
			}
			known.wantMe(srv, "octo", "pending", false)
			if n := userCount(t, srv); n != 1 {
				t.Errorf("%d users, want only the one that existed", n)
			}
		})
	}
}

// DB가 응답하지 않아도 화면의 요청은 제한 시간 안에 끝난다. 로그인 완료는 이유와 함께 화면으로, 다른 API는 500으로 답한다.
func TestWebRequestsTimeOut(t *testing.T) {
	setup, gh, dsn := newWebServer(t, nil)
	known, b := newBrowser(t), newBrowser(t)
	known.login(setup, gh, account(101, "octo"))
	callback := b.startLogin(setup, gh, account(202, "newcomer"))

	// 요청마다 별도 풀을 써서 앞 요청에서 끊은 연결이 다음 요청에 영향을 주지 않게 한다.
	type target struct {
		server *webServer
		proxy  *storetest.Proxy
	}
	newTarget := func() target {
		t.Helper()
		st, proxy := storetest.OpenProxied(t, dsn)
		srv := startWebServerOn(t, st, gh, func(s *Server) { s.webTimeout = time.Second })
		return target{srv, proxy}
	}
	// 시험 기한(1초)이 지나고 기본 기한(15초) 전에 전송을 재개한다. 시험 기한을 무시하면 DB 작업이 성공해 응답이 달라진다.
	send := func(dst target, client *browser, method, path string) webResponse {
		t.Helper()
		pause, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		dst.proxy.PauseUntil(pause.Done())
		defer dst.proxy.Restore() // 먼저 연결을 끊어 기한이 지난 요청의 쓰기가 뒤늦게 실행되지 않게 한다.
		return client.send(dst.server, method, path, nil)
	}

	// 로그인 완료는 방금 연 연결에서 쿼리가, 나머지는 그동안 쉬던 연결에서 ping이 멈추는 경우다.
	requests := []struct {
		method, path string
		dst          target
	}{
		{"GET", "/api/me", newTarget()},
		{"GET", "/api/admin/users", newTarget()},
		{"POST", "/api/auth/logout", newTarget()},
	}
	resp := send(newTarget(), b, "GET", callback)
	if resp.status != http.StatusSeeOther || resp.header.Get("Location") != testWebURL+"/?login_error=server" || len(b.cookies) != 0 {
		t.Errorf("callback = %d, Location %q, cookies %v, want login_error=server", resp.status, resp.header.Get("Location"), b.cookies)
	}
	for _, req := range requests {
		if resp := send(req.dst, known, req.method, req.path); resp.status != http.StatusInternalServerError || resp.errorCode() != "internal" {
			t.Errorf("%s %s = %d %s, want 500 internal", req.method, req.path, resp.status, resp.raw)
		}
	}

	known.wantMe(setup, "octo", "pending", false) // DB가 돌아오면 세션은 그대로다
	if n := userCount(t, setup); n != 1 {
		t.Errorf("%d users, want only the one that existed", n)
	}
}

// 사용자·토큰·세션 중 어느 단계에서 저장하지 못해도 JSON 대신 이유와 함께 화면으로 보내고, 세션 쿠키를 주지 않고,
// 원인을 오류 로그로 남긴다.
func TestLoginServerErrorReturnsToWeb(t *testing.T) {
	for _, step := range []string{"user", "token", "session"} {
		t.Run(step, func(t *testing.T) {
			srv, gh, _ := newWebServer(t, func(s *Server) { s.logins = failingLogins{s.logins, step} })
			b := newBrowser(t)
			callback := b.startLogin(srv, gh, account(101, "octo"))
			code, _ := callbackValues(t, callback)

			resp := b.send(srv, "GET", callback, nil)
			if resp.status != http.StatusSeeOther || resp.header.Get("Location") != testWebURL+"/?login_error=server" || resp.body != nil {
				t.Errorf("callback = %d, Location %q, body %s, want login_error=server", resp.status, resp.header.Get("Location"), resp.raw)
			}
			if resp.set[prodSessionCookie] != nil || len(b.cookies) != 0 {
				t.Errorf("cookies after the failure = %v, want none", b.cookies)
			}
			srv.Close() // 핸들러가 끝나 로그를 남길 때까지 기다린다

			var logged bool
			for _, raw := range strings.Split(strings.TrimSpace(srv.logs.String()), "\n") {
				var line map[string]any
				if err := json.Unmarshal([]byte(raw), &line); err != nil {
					t.Fatalf("log line is not JSON: %v\n%s", err, raw)
				}
				cause, _ := line["error"].(string)
				if line["level"] == "ERROR" && line["path"] == loginCallbackPath && strings.Contains(cause, failedSaving(step).Error()) {
					logged = true
				}
			}
			if !logged {
				t.Errorf("no error log with the cause:\n%s", srv.logs.String())
			}
			for _, secret := range []string{code, "user-token-for-", "refresh-token-for-", testClientSecret} {
				if strings.Contains(srv.logs.String(), secret) {
					t.Errorf("the log contains %q", secret)
				}
			}
		})
	}
}

// failingLogins는 fail 단계의 저장만 실패시키고 나머지는 실제 저장소에 맡긴다.
type failingLogins struct {
	loginStore
	fail string
}

func failedSaving(step string) error { return fmt.Errorf("cannot save the %s", step) }

func (f failingLogins) SignInUser(ctx context.Context, githubID int64, login, avatarURL string) (store.User, error) {
	if f.fail == "user" {
		return store.User{}, failedSaving("user")
	}
	return f.loginStore.SignInUser(ctx, githubID, login, avatarURL)
}

func (f failingLogins) SaveGitHubToken(ctx context.Context, userID int64, t store.SealedGitHubToken) error {
	if f.fail == "token" {
		return failedSaving("token")
	}
	return f.loginStore.SaveGitHubToken(ctx, userID, t)
}

func (f failingLogins) CreateSession(ctx context.Context, userID int64) (string, error) {
	if f.fail == "session" {
		return "", failedSaving("session")
	}
	return f.loginStore.CreateSession(ctx, userID)
}

func callbackValues(t *testing.T, callback string) (code, state string) {
	t.Helper()
	u, err := url.Parse(callback)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("code"), u.Query().Get("state")
}

// 쿠키는 자바스크립트가 읽을 수 없고 HTTPS(localhost 포함)에서만 전송된다. 이름의 __Host-는 HTTPS 주소에서만 붙는다.
func TestLoginCookieAttributes(t *testing.T) {
	for _, c := range []struct{ webURL, prefix string }{
		{testWebURL, "__Host-"},
		{"http://localhost:5173", ""},
		{"http://localhost", ""},
	} {
		t.Run(c.webURL, func(t *testing.T) {
			srv, gh, _ := newWebServer(t, func(s *Server) { s.WebURL = c.webURL })
			b := newBrowser(t)
			start := b.send(srv, "GET", "/api/auth/github/login", nil)
			code, state := gh.authorize(t, start.header.Get("Location"), account(101, "octo"))
			done := b.send(srv, "GET", "/api/auth/github/callback?code="+code+"&state="+state, nil)
			if done.header.Get("Location") != c.webURL+"/" {
				t.Errorf("after login: Location %q", done.header.Get("Location"))
			}
			logout := b.send(srv, "POST", "/api/auth/logout", nil)
			for _, want := range []struct {
				when   string
				set    map[string]*http.Cookie
				name   string
				maxAge int // 음수면 지우는 쿠키다
			}{
				{"login started", start.set, "liftoff_login", 600},
				{"login done", done.set, "liftoff_login", -1},
				{"login done", done.set, "liftoff_session", 30 * 24 * 60 * 60},
				{"logged out", logout.set, "liftoff_session", -1},
			} {
				got := want.set[c.prefix+want.name]
				if got == nil {
					t.Errorf("%s: no %s cookie in %v", want.when, c.prefix+want.name, want.set)
					continue
				}
				if !got.HttpOnly || !got.Secure || got.SameSite != http.SameSiteLaxMode || got.Path != "/" || got.Domain != "" || got.MaxAge != want.maxAge {
					t.Errorf("%s: cookie = %s", want.when, got.Raw)
				}
			}
		})
	}
}

// 로그인 설정이 없으면 로그인을 시작하지도 끝내지도 않는다.
func TestLoginWithoutConfig(t *testing.T) {
	for name, configure := range map[string]func(*Server){
		"no web URL":    func(s *Server) { s.WebURL = "" },
		"no GitHub App": func(s *Server) { s.GitHubLogin = github.Login{} },
		"no key":        func(s *Server) { s.Secrets = nil },
	} {
		s := &Server{log: slog.New(slog.DiscardHandler), WebURL: testWebURL, GitHubLogin: github.Login{ClientID: testClientID}, Secrets: testSecrets(t, 1)}
		configure(s)
		for _, path := range []string{"/api/auth/github/login", "/api/auth/github/callback?state=a&code=b"} {
			req := httptest.NewRequest("GET", path, nil)
			req.AddCookie(&http.Cookie{Name: prodLoginCookie, Value: "a.verifier"})
			resp := httptest.NewRecorder()
			s.Handler().ServeHTTP(resp, req)
			if resp.Code != http.StatusServiceUnavailable || !strings.Contains(resp.Body.String(), "login_disabled") {
				t.Errorf("%s: %s = %d %s, want 503", name, path, resp.Code, resp.Body)
			}
		}
	}
}

// 로그인부터 로그아웃까지 GitHub 토큰, 로그인 코드, 클라이언트 비밀값, 세션 값은 로그에 없고, DB에는 토큰의 암호문과 세션 값의 해시만 있다.
func TestLoginSecretsAreNotStoredOrLogged(t *testing.T) {
	srv, gh, dsn := newWebServer(t, nil)
	b := newBrowser(t)
	callback := b.startLogin(srv, gh, account(101, "octo"))
	code, _ := callbackValues(t, callback)
	b.send(srv, "GET", callback, nil)
	session := b.cookies[prodSessionCookie]
	b.wantMe(srv, "octo", "pending", false)

	stored := dumpDatabase(t, dsn)
	if !strings.Contains(stored, store.HashToken(session)) {
		t.Fatalf("the database dump has no session hash:\n%s", stored)
	}
	token := storedToken(t, srv, userID(t, srv, 101))
	for column, want := range map[string]string{"access_token": "user-token-for-" + code, "refresh_token": "refresh-token-for-" + code} {
		sealed := token.AccessToken
		if column == "refresh_token" {
			sealed = token.RefreshToken
		}
		purpose := fmt.Sprintf("github_tokens.%s/%d", column, userID(t, srv, 101))
		if got, err := testSecrets(t, 1).Open(sealed, purpose); err != nil || got != want {
			t.Errorf("stored %s opens to %q, %v, want the token from GitHub", column, got, err)
		}
	}
	b.send(srv, "POST", "/api/auth/logout", nil)
	b.cookies[prodSessionCookie] = session
	b.wantMe(srv, "", "", false)
	b.send(srv, "GET", callback, nil)
	srv.Close() // 핸들러가 끝나 로그를 남길 때까지 기다린다

	logs := srv.logs.String()
	if !strings.Contains(logs, "/api/auth/github/callback") {
		t.Fatalf("the log has no line for the callback:\n%s", logs)
	}
	for name, secret := range map[string]string{
		"GitHub token": "user-token-for-" + code, "refresh token": "refresh-token-for-" + code, "login code": code, "client secret": testClientSecret, "session": session,
	} {
		if secret == "" {
			t.Fatalf("the test has no %s", name)
		}
		// bytea 열은 16진수로 읽힌다.
		if strings.Contains(stored, secret) || strings.Contains(stored, hex.EncodeToString([]byte(secret))) {
			t.Errorf("the database contains the %s", name)
		}
		if strings.Contains(logs, secret) {
			t.Errorf("the log contains the %s:\n%s", name, logs)
		}
	}
}

// dumpDatabase는 시험 스키마의 모든 테이블을 글자로 읽는다. 테이블과 행을 정렬해 내용이 같으면 같은 글자다.
func dumpDatabase(t *testing.T, dsn string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT table_name::text FROM information_schema.tables WHERE table_schema = current_schema() ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, table := range tables {
		name := pgx.Identifier{table}.Sanitize()
		var content string
		if err := conn.QueryRow(ctx, `SELECT COALESCE(string_agg(t::text, E'\n' ORDER BY t::text), '') FROM `+name+` t`).Scan(&content); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%s:\n%s\n", table, content)
	}
	return out.String()
}
