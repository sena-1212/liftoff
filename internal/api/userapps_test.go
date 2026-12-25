package api

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
)

func (b *browser) postApp(s *webServer, body string) *httptest.ResponseRecorder {
	return b.appRequest(s, "POST", "/api/apps", body)
}

// appResult는 앱 만들기 응답의 상태와 JSON 본문이다.
type appResult struct {
	status int
	body   map[string]any
	raw    string
}

func postAppResult(t *testing.T, who *browser, s *webServer, body string) appResult {
	t.Helper()
	w := who.postApp(s, body)
	out := appResult{status: w.Code, raw: w.Body.String()}
	if err := json.Unmarshal(w.Body.Bytes(), &out.body); err != nil {
		t.Fatalf("POST /api/apps %s: the response is not JSON: %s", body, w.Body)
	}
	return out
}

const userAppBody = `{"name":"blog","owner":"o","repo":"r","branch":"main"}`

// userAppsFixture는 앱 만들기에 쓰는 가짜 GitHub와 서버 두 대(a, b), 승인된 관리자·사용자·다른 사용자를 준비한다.
// 사용자와 관리자는 설치 3(o/r)을, 다른 사용자는 설치 4만 볼 수 있다. 사용자마다 앱은 limit개까지다.
type userAppsFixture struct {
	gh                 *fakeGitHub
	a, b               *webServer
	admin, user, other *browser
}

func newUserAppsFixture(t *testing.T, limit int) *userAppsFixture {
	t.Helper()
	login, gh, dsn := newWebServer(t, withAdmins(1))
	f := &userAppsFixture{gh: gh, admin: newBrowser(t), user: newBrowser(t), other: newBrowser(t)}
	f.admin.login(login, gh, account(1, "admin"))
	f.user.login(login, gh, account(2, "user"))
	f.other.login(login, gh, account(3, "other"))
	for _, id := range []int64{2, 3} {
		f.admin.send(login, "POST", approvePath(userID(t, login, id)), nil)
	}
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
			fmt.Fprint(w, `{"id":8,"full_name":"o/private","private":true}`)
		case "/repos/o/r/branches/main", "/repos/o/r/branches/empty", "/repos/o/private/branches/main":
			fmt.Fprintf(w, `{"commit":{"sha":%q}}`, path.Base(r.URL.Path))
		case "/repos/o/r/contents/Dockerfile", "/repos/o/private/contents/Dockerfile":
			if r.URL.Query().Get("ref") == "empty" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"type":"file"}`)
		case "/repos/o/r/installation", "/repos/o/private/installation":
			fmt.Fprint(w, `{"id":3}`)
		case "/repos/o/error":
			http.Error(w, "SECRET", 500)
		case "/repos/o/limited":
			http.Error(w, "SECRET", http.StatusTooManyRequests)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(source.Close)
	configure := func(s *Server) {
		s.GitHubLogin.APIURL = source.URL
		s.GitHubApp.Login = s.GitHubLogin
		s.GitHubApp.PrivateKey = key
		s.AdminGitHubIDs = []int64{1}
		s.Limits.AppLimit = limit
	}
	f.a, f.b = startWebServer(t, dsn, gh, configure), startWebServer(t, dsn, gh, configure)
	return f
}

// 앱 목록은 로그인과 승인이 필요하다.
func TestUserAppsRequireApproval(t *testing.T) {
	srv, gh, _ := newWebServer(t, withAdmins(1))
	pending := newBrowser(t)
	pending.login(srv, gh, account(2, "user"))
	newBrowser(t).wantError(srv, "/api/apps", 401, "not_logged_in")
	pending.wantError(srv, "/api/apps", 403, "approval_required")
}

// 기준 2·20: 저장소·브랜치·Dockerfile·이름·포트·경로가 조건에 맞지 않으면 이유와 함께 거절하고 앱을 만들지 않는다.
// GitHub의 오류 본문은 응답에 나오지 않는다.
func TestCreateUserAppRejections(t *testing.T) {
	f := newUserAppsFixture(t, 1)
	// 공개 저장소와 App 설치가 모두 조회돼도 요청자의 설치 목록에 없으면 만들 수 없다.
	if got := postAppResult(t, f.other, f.a, userAppBody); got.status != http.StatusNotFound || field(got.body, "error", "code") != "repository_not_found" {
		t.Errorf("another user's installation = %d %s, want 404 repository_not_found", got.status, got.raw)
	}
	for _, tc := range []struct {
		from, to, code string
		status         int
	}{
		{"blog", "-a", "invalid_name", 400}, {"blog", "A", "invalid_name", 400}, {"}", `,"port":0}`, "invalid_port", 400}, {"}", `,"port":65536}`, "invalid_port", 400}, {"}", `,"health_path":"//other"}`, "invalid_health_path", 400},
		{"main", "empty", "dockerfile_missing", 400}, {"main", "other", "branch_not_found", 404}, {`"r"`, `"unknown"`, "repository_not_found", 404}, {`"r"`, `"error"`, "github_unavailable", 503}, {`"r"`, `"limited"`, "github_rate_limited", 429},
	} {
		body := strings.Replace(userAppBody, tc.from, tc.to, 1)
		got := postAppResult(t, f.user, f.a, body)
		if got.status != tc.status || field(got.body, "error", "code") != tc.code || strings.Contains(got.raw, "SECRET") {
			t.Errorf("POST /api/apps %s = %d %s, want %d %s", body, got.status, got.raw, tc.status, tc.code)
		}
	}
	for _, who := range []*browser{f.user, f.other} {
		if got := who.send(f.a, "GET", "/api/apps", nil); got.status != 200 || got.body["count"] != float64(0) {
			t.Errorf("apps after the rejections = %d %s, want none", got.status, got.raw)
		}
	}
}

// 7단위 기준 1·4·6: 비공개 저장소도 공개 저장소처럼 앱을 만든다. 이 단위 전에 비공개라서 막힌 앱도 접근이 끊긴 것으로 보이지
// 않고, 읽을 수 없는 비공개 저장소는 없는 저장소와 같은 응답이다.
func TestCreateUserAppFromPrivateRepository(t *testing.T) {
	f := newUserAppsFixture(t, 1)
	body := strings.Replace(userAppBody, `"r"`, `"private"`, 1)
	hidden := postAppResult(t, f.other, f.a, body)
	missing := postAppResult(t, f.other, f.a, strings.Replace(userAppBody, `"r"`, `"unknown"`, 1))
	if hidden.status != 404 || hidden.raw != missing.raw {
		t.Errorf("a private repository of others = %d %s, a missing one = %d %s; want the same 404", hidden.status, hidden.raw, missing.status, missing.raw)
	}
	got := postAppResult(t, f.user, f.a, body)
	if got.status != 201 || field(got.body, "repository", "full_name") != "o/private" || field(got.body, "last_deployment", "status") != "queued" {
		t.Fatalf("app of a private repository = %d %s", got.status, got.raw)
	}
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE apps SET access_lost_reason = 'private_repository'`); err != nil {
		t.Fatal(err)
	}
	if list := f.user.send(f.b, "GET", "/api/apps", nil); field(list.body, "apps", "0", "access", "lost") != false || strings.Contains(list.raw, "private_repository") {
		t.Errorf("app blocked before private repositories were supported = %s", list.raw)
	}
}

// 1,001번째 계정의 저장소로도 앱을 만든다.
func TestCreateUserAppFromManyInstallations(t *testing.T) {
	f := newUserAppsFixture(t, 1)
	var installations []fakeInstallation
	for id := 1001; id <= 2000; id++ {
		installations = append(installations, fakeInstallation{id: id, login: "org"})
	}
	f.gh.mu.Lock()
	f.gh.installations[2] = append(installations, f.gh.installations[2]...)
	f.gh.mu.Unlock()
	if got := postAppResult(t, f.user, f.a, userAppBody); got.status != 201 {
		t.Fatalf("app of the 1,001st installation = %d %s, want 201", got.status, got.raw)
	}
}

// 기준 5·8·20: 서버 두 대에 동시에 요청해도 같은 이름은 한 번만, 사용자별 상한 안에서만 만든다. 만든 앱은 기본 포트와
// 준비 확인 경로로 첫 배포가 대기한다.
func TestCreateUserAppConcurrently(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limit         int
		first, second string
		code          string
	}{
		{"same name", 2, userAppBody, userAppBody, "name_taken"},
		{"over the limit", 1, strings.Replace(userAppBody, "blog", "one", 1), strings.Replace(userAppBody, "blog", "two", 1), "app_limit_reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUserAppsFixture(t, tc.limit)
			results := make(chan *httptest.ResponseRecorder, 2)
			go func() { results <- f.user.postApp(f.a, tc.first) }()
			go func() { results <- f.user.postApp(f.b, tc.second) }()
			var created, rejected map[string]any
			var statuses []int
			for range 2 {
				w := <-results
				var body map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatalf("the response is not JSON: %d %s", w.Code, w.Body)
				}
				statuses = append(statuses, w.Code)
				switch w.Code {
				case 201:
					created = body
				case 409:
					rejected = body
				}
			}
			if created == nil || rejected == nil {
				t.Fatalf("statuses = %v, want one 201 and one 409", statuses)
			}
			if got := field(rejected, "error", "code"); got != tc.code {
				t.Errorf("rejected request: error.code = %v, want %s", got, tc.code)
			}
			if field(created, "port") != float64(8080) || field(created, "health_path") != "/" || field(created, "serving") != false ||
				field(created, "last_deployment", "status") != "queued" {
				t.Errorf("created app = %v, want port 8080, health path /, not serving, a queued deployment", created)
			}
		})
	}
}

// 사용자는 자기 앱만 본다. 관리자도 다른 사용자의 앱은 이 목록으로 보지 않는다.
func TestUserAppsOwnership(t *testing.T) {
	f := newUserAppsFixture(t, 1)
	if got := postAppResult(t, f.admin, f.a, userAppBody); got.status != 201 {
		t.Fatalf("admin creates blog = %d %s", got.status, got.raw)
	}
	if got := postAppResult(t, f.user, f.b, strings.Replace(userAppBody, "blog", "one", 1)); got.status != 201 {
		t.Fatalf("user creates one = %d %s", got.status, got.raw)
	}
	f.user.wantError(f.a, "/api/apps/blog", 404, "app_not_found")
	f.admin.wantError(f.b, "/api/apps/one", 404, "app_not_found")
	if got := f.admin.send(f.a, "GET", "/api/apps/blog", nil); got.status != 200 || got.body["name"] != "blog" {
		t.Errorf("admin: GET /api/apps/blog = %d %s", got.status, got.raw)
	}
	got := f.user.send(f.a, "GET", "/api/apps", nil)
	if got.body["count"] != float64(1) || field(got.body, "apps", "0", "name") != "one" || field(got.body, "apps", "1") != nil {
		t.Errorf("user: GET /api/apps = %d %s, want only one", got.status, got.raw)
	}
}

// 앱 만들기의 본문이 한도(1MB)를 넘으면 413이고, 한도 안에서 읽을 수 없으면 400이다. 어느 쪽도 앱을 만들지 않는다.
func TestCreateUserAppRejectsBadBodies(t *testing.T) {
	f := newUserAppsFixture(t, 1)
	large := strings.Repeat(" ", 1<<20)
	for name, tt := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"too large":               {`{"name":"` + strings.Repeat("a", 1<<20) + `"}`, 413, "payload_too_large"},
		"too large after a value": {userAppBody + large, 413, "payload_too_large"},
		"no body":                 {"", 400, "invalid_request"},
		"broken":                  {`{"name":`, 400, "invalid_request"},
		"unknown field":           {`{"nmae":"blog"}`, 400, "invalid_request"},
		"second value":            {userAppBody + "{}", 400, "invalid_request"},
	} {
		t.Run(name, func(t *testing.T) {
			got := postAppResult(t, f.user, f.a, tt.body)
			if got.status != tt.status || field(got.body, "error", "code") != tt.code {
				t.Errorf("status = %d, body = %s, want %d %s", got.status, got.raw, tt.status, tt.code)
			}
		})
	}
	if got := f.user.send(f.a, "GET", "/api/apps", nil); got.body["count"] != float64(0) {
		t.Errorf("apps after the rejected requests = %s", got.raw)
	}
}
