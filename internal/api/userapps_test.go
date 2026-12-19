package api

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func (b *browser) postApp(s *webServer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/apps", strings.NewReader(body))
	for k, v := range b.cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	s.Config.Handler.ServeHTTP(w, req)
	return w
}

func TestUserApps(t *testing.T) {
	login, gh, dsn := newWebServer(t, withAdmins(1))
	admin, user := newBrowser(t), newBrowser(t)
	admin.login(login, gh, account(1, "admin"))
	user.login(login, gh, account(2, "user"))
	newBrowser(t).wantError(login, "/api/apps", 401, "not_logged_in")
	user.wantError(login, "/api/apps", 403, "approval_required")
	admin.send(login, "POST", approvePath(userID(t, login, 2)), nil)
	other := newBrowser(t)
	other.login(login, gh, account(3, "other"))
	admin.send(login, "POST", approvePath(userID(t, login, 3)), nil)
	gh.mu.Lock()
	gh.installations = map[int64][]fakeInstallation{
		1: {{id: 3, login: "o"}},
		2: {{id: 3, login: "o"}},
		3: {{id: 4, login: "other"}},
	}
	gh.mu.Unlock()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/installations":
			gh.handle(w, r)
		case "/repos/o/r":
			fmt.Fprint(w, `{"id":7,"full_name":"o/r"}`)
		case "/repos/o/private":
			fmt.Fprint(w, `{"id":7,"full_name":"o/private","private":true}`)
		case "/repos/o/r/branches/main", "/repos/o/r/branches/empty":
			fmt.Fprintf(w, `{"commit":{"sha":%q}}`, strings.TrimPrefix(r.URL.Path, "/repos/o/r/branches/"))
		case "/repos/o/r/contents/Dockerfile":
			if r.URL.Query().Get("ref") == "empty" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"type":"file"}`)
		case "/repos/o/r/installation":
			fmt.Fprint(w, `{"id":3}`)
		case "/repos/o/error":
			http.Error(w, "SECRET", 500)
		case "/repos/o/limited":
			http.Error(w, "SECRET", http.StatusTooManyRequests)
		default:
			http.NotFound(w, r)
		}
	}))
	defer source.Close()
	configure := func(s *Server) {
		s.GitHubLogin.APIURL = source.URL
		s.GitHubApp.Login = s.GitHubLogin
		s.GitHubApp.PrivateKey = key
		s.AdminGitHubIDs = []int64{1}
		s.UserAppLimit = 1
	}
	a, b := startWebServer(t, dsn, gh, configure), startWebServer(t, dsn, gh, configure)
	const body = `{"name":"blog","owner":"o","repo":"r","branch":"main"}`
	// 공개 저장소와 App 설치가 모두 조회돼도 요청자의 설치 목록에 없으면 만들 수 없다.
	if w := other.postApp(a, body); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "repository_not_found") {
		t.Errorf("another user's installation: %d %s", w.Code, w.Body)
	}
	for _, tc := range []struct {
		from, to, code string
		status         int
	}{
		{"blog", "-a", "invalid_name", 400}, {"blog", "A", "invalid_name", 400}, {"}", `,"port":0}`, "invalid_port", 400}, {"}", `,"port":65536}`, "invalid_port", 400}, {"}", `,"health_path":"//other"}`, "invalid_health_path", 400},
		{`"r"`, `"private"`, "private_repository", 400}, {"main", "empty", "dockerfile_missing", 400}, {"main", "other", "branch_not_found", 404}, {`"r"`, `"unknown"`, "repository_not_found", 404}, {`"r"`, `"error"`, "github_unavailable", 503}, {`"r"`, `"limited"`, "github_rate_limited", 429},
	} {
		w := user.postApp(a, strings.Replace(body, tc.from, tc.to, 1))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "SECRET") {
			t.Fatalf("%+v: %d %s", tc, w.Code, w.Body)
		}
	}
	for _, who := range []*browser{user, other} {
		if got := who.send(a, "GET", "/api/apps", nil); got.status != 200 || got.body["count"] != float64(0) {
			t.Fatalf("created on failure: %s", got.raw)
		}
	}
	for _, tc := range []struct {
		who                 *browser
		first, second, code string
	}{{admin, body, body, "name_taken"}, {user, strings.Replace(body, "blog", "one", 1), strings.Replace(body, "blog", "two", 1), "app_limit_reached"}} {
		a.api.UserAppLimit = 1
		if tc.who == admin {
			a.api.UserAppLimit = 2
			b.api.UserAppLimit = 2
		} else {
			b.api.UserAppLimit = 1
		}
		results := make(chan *httptest.ResponseRecorder, 2)
		go func() { results <- tc.who.postApp(a, tc.first) }()
		go func() { results <- tc.who.postApp(b, tc.second) }()
		x, y := <-results, <-results
		if y.Code == 201 {
			x, y = y, x
		}
		if x.Code != 201 || y.Code != 409 || !strings.Contains(y.Body.String(), tc.code) || !strings.Contains(x.Body.String(), `"port":8080,"health_path":"/","serving":false,"last_deployment":{"status":"queued"`) {
			t.Fatalf("%s %s", x.Body, y.Body)
		}
	}
	user.wantError(a, "/api/apps/blog", 404, "app_not_found")
	admin.wantError(b, "/api/apps/one", 404, "app_not_found")
	admin.wantError(b, "/api/apps/two", 404, "app_not_found")
	if got := admin.send(a, "GET", "/api/apps/blog", nil); got.status != 200 {
		t.Fatal(got.raw)
	}
	if got := user.send(a, "GET", "/api/apps", nil); got.body["count"] != float64(1) || strings.Contains(got.raw, "blog") {
		t.Fatal(got.raw)
	}
}
