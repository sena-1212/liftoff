package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/logging"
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
)

// fakeGitHub는 로그인 코드를 한 번만 받고 PKCE와 돌아올 주소를 검사하는 가짜 GitHub다.
type fakeGitHub struct {
	*httptest.Server
	mu     sync.Mutex
	codes  map[string]grantedLogin
	tokens map[string]github.User
	calls  int
	// breakage가 있으면 그 경로의 요청을 대신 처리한다.
	breakage map[string]http.HandlerFunc
}

type grantedLogin struct {
	account                github.User
	challenge, redirectURI string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{codes: map[string]grantedLogin{}, tokens: map[string]github.User{}, breakage: map[string]http.HandlerFunc{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.Close)
	return g
}

func (g *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.calls++
	broken := g.breakage[r.URL.Path]
	g.mu.Unlock()
	if broken != nil {
		broken(w, r)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch r.URL.Path {
	case "/login/oauth/access_token":
		w.Header().Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
		code := r.PostFormValue("code")
		login, ok := g.codes[code]
		delete(g.codes, code)
		if !ok || r.PostFormValue("client_id") != testClientID || r.PostFormValue("client_secret") != testClientSecret ||
			r.PostFormValue("redirect_uri") != login.redirectURI || oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != login.challenge {
			io.WriteString(w, url.Values{"error": {"bad_verification_code"}, "error_description": {"rejected " + r.PostForm.Encode()}}.Encode())
			return
		}
		token := "user-token-for-" + code
		g.tokens[token] = login.account
		io.WriteString(w, url.Values{"access_token": {token}, "scope": {""}, "token_type": {"bearer"}}.Encode())
	case "/user":
		account, ok := g.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(account)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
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
	store *store.Store
	logs  *lockedBuffer
}

// startWebServer는 dsn의 DB를 쓰는 서버를 띄운다. 서버마다 연결 풀이 따로다.
func startWebServer(t *testing.T, dsn string, gh *fakeGitHub, configure func(*Server)) *webServer {
	t.Helper()
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	logs := &lockedBuffer{}
	logger, err := logging.New(logs, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, []byte("webhook-secret"), testOperator, logger)
	s.WebURL = testWebURL
	s.GitHubLogin = github.Login{ClientID: testClientID, ClientSecret: testClientSecret, WebURL: gh.URL, APIURL: gh.URL}
	if configure != nil {
		configure(s)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return &webServer{Server: srv, store: st, logs: logs}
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

// countRows는 sql이 센 수를 돌려준다.
func countRows(t *testing.T, srv *webServer, sql string) int {
	t.Helper()
	var n int
	if err := srv.store.Pool().QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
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
	if n := countRows(t, srv, `SELECT count(*) FROM users`); n != 2 {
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

// 로그인을 시작한 브라우저의 쿠키와 state가 맞지 않으면 GitHub에 묻지 않고 거절한다. 세션도 사용자도 생기지 않는다.
func TestLoginRejectsCallbackFromAnotherBrowser(t *testing.T) {
	srv, gh, _ := newWebServer(t, nil)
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

	before := gh.callCount()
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
	if sessions, users := countRows(t, srv, `SELECT count(*) FROM sessions`), countRows(t, srv, `SELECT count(*) FROM users`); sessions != 0 || users != 0 {
		t.Errorf("%d sessions and %d users after rejected logins", sessions, users)
	}

	// 같은 완료 주소가 시작한 브라우저에서는 된다. 위의 거절이 다른 까닭이 아님을 보인다.
	if resp := victim.send(srv, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/" {
		t.Fatalf("the browser that started the login: Location %q", resp.header.Get("Location"))
	}
}

// 같은 완료 주소를 다시 열어도 세션이 생기지 않는다. 지운 로그인 쿠키를 되살려 보내도 GitHub가 쓴 코드를 거절한다.
func TestLoginCallbackWorksOnce(t *testing.T) {
	srv, gh, _ := newWebServer(t, nil)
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

	if resp := b.send(srv, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/?login_error=expired" || resp.set[prodSessionCookie] != nil {
		t.Errorf("second callback: Location %q, cookies %v", resp.header.Get("Location"), resp.set)
	}
	b.cookies[prodLoginCookie] = savedLogin
	if resp := b.send(srv, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/?login_error=github" || resp.set[prodSessionCookie] != nil {
		t.Errorf("replay with the login cookie: Location %q, cookies %v", resp.header.Get("Location"), resp.set)
	}
	if n := countRows(t, srv, `SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("%d sessions, want 1", n)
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
	const tokenPath, userPath = "/login/oauth/access_token", "/user"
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
			srv, gh, _ := newWebServer(t, func(s *Server) {
				if c.broken != nil && strings.Contains(c.name, "timeout") {
					s.GitHubLogin.Timeout = 300 * time.Millisecond
				}
			})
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
				resp := b.send(srv, "GET", callback, nil)
				gh.breakPath(c.path, nil)
				if resp.status != http.StatusSeeOther || resp.header.Get("Location") != testWebURL+"/?login_error="+c.want {
					t.Errorf("callback = %d, Location %q, want login_error=%s", resp.status, resp.header.Get("Location"), c.want)
				}
				if len(b.cookies) != 0 {
					t.Errorf("cookies after the failure = %v, want none", b.cookies)
				}
				_, verifier, _ := strings.Cut(loginCookie, ".")
				for _, secret := range []string{leak, code, "user-token-for-", testClientSecret, verifier} {
					if strings.Contains(srv.logs.String(), secret) {
						t.Errorf("the log contains %q:\n%s", secret, srv.logs.String())
					}
				}
			}
			known.wantMe(srv, "octo", "pending", false)
			if n := countRows(t, srv, `SELECT count(*) FROM users`); n != 1 {
				t.Errorf("%d users, want only the one that existed", n)
			}
		})
	}
}

// DB가 응답하지 않아도 화면의 요청은 제한 시간 안에 끝난다. 로그인 완료는 이유와 함께 화면으로, 다른 API는 500으로 답한다.
func TestWebRequestsTimeOut(t *testing.T) {
	srv, gh, _ := newWebServer(t, func(s *Server) { s.webTimeout = time.Second })
	known, b := newBrowser(t), newBrowser(t)
	known.login(srv, gh, account(101, "octo"))
	callback := b.startLogin(srv, gh, account(202, "newcomer"))

	ctx := context.Background()
	tx, err := srv.store.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// 제한 시간이 없으면 시험이 멈추지 않고 실패하게, 잠금은 10초 뒤에 풀린다.
	if _, err := tx.Exec(ctx, `SET LOCAL idle_in_transaction_session_timeout = '10s'; LOCK TABLE users, sessions`); err != nil {
		t.Fatal(err)
	}

	resp := b.send(srv, "GET", callback, nil)
	if resp.status != http.StatusSeeOther || resp.header.Get("Location") != testWebURL+"/?login_error=server" || len(b.cookies) != 0 {
		t.Errorf("callback = %d, Location %q, cookies %v, want login_error=server", resp.status, resp.header.Get("Location"), b.cookies)
	}
	for _, req := range [][2]string{{"GET", "/api/me"}, {"GET", "/api/admin/users"}, {"POST", "/api/auth/logout"}} {
		if resp := known.send(srv, req[0], req[1], nil); resp.status != http.StatusInternalServerError || resp.errorCode() != "internal" {
			t.Errorf("%s %s = %d %s, want 500", req[0], req[1], resp.status, resp.raw)
		}
	}

	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	known.wantMe(srv, "octo", "pending", false) // DB가 돌아오면 세션은 그대로다
	if n := countRows(t, srv, `SELECT count(*) FROM users`); n != 1 {
		t.Errorf("%d users, want only the one that existed", n)
	}
}

// 사용자나 세션을 저장하지 못하면 JSON 대신 이유와 함께 화면으로 보내고, 세션 쿠키를 주지 않고, 원인을 오류 로그로 남긴다.
func TestLoginServerErrorReturnsToWeb(t *testing.T) {
	for _, table := range []string{"users", "sessions"} { // 이 테이블에 저장하지 못한다
		t.Run(table, func(t *testing.T) {
			srv, gh, _ := newWebServer(t, nil)
			b := newBrowser(t)
			callback := b.startLogin(srv, gh, account(101, "octo"))
			code, _ := callbackValues(t, callback)
			if _, err := srv.store.Pool().Exec(context.Background(), `ALTER TABLE `+table+` RENAME TO unavailable`); err != nil {
				t.Fatal(err)
			}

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
				if line["level"] == "ERROR" && line["path"] == loginCallbackPath && strings.Contains(cause, `"`+table+`"`) {
					logged = true
				}
			}
			if !logged {
				t.Errorf("no error log with the cause:\n%s", srv.logs.String())
			}
			for _, secret := range []string{code, testClientSecret} {
				if strings.Contains(srv.logs.String(), secret) {
					t.Errorf("the log contains %q", secret)
				}
			}
		})
	}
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
	} {
		s := &Server{log: slog.New(slog.DiscardHandler), WebURL: testWebURL, GitHubLogin: github.Login{ClientID: testClientID}}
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

// 로그인부터 로그아웃까지 GitHub 토큰, 로그인 코드, 클라이언트 비밀값, 세션 값은 로그에 없고, DB에는 세션 값의 해시만 있다.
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
		"GitHub token": "user-token-for-" + code, "login code": code, "client secret": testClientSecret, "session": session,
	} {
		if secret == "" {
			t.Fatalf("the test has no %s", name)
		}
		if strings.Contains(stored, secret) {
			t.Errorf("the database contains the %s", name)
		}
		if strings.Contains(logs, secret) {
			t.Errorf("the log contains the %s:\n%s", name, logs)
		}
	}
}

// dumpDatabase는 시험 스키마의 모든 테이블을 글자로 읽는다.
func dumpDatabase(t *testing.T, dsn string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT table_name::text FROM information_schema.tables WHERE table_schema = current_schema()`)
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
		if err := conn.QueryRow(ctx, `SELECT COALESCE(string_agg(t::text, E'\n'), '') FROM `+name+` t`).Scan(&content); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%s:\n%s\n", table, content)
	}
	return out.String()
}
