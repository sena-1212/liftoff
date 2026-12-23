package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

const installationsPath = "/api/github/installations"

func repositoriesPath(id int) string { return fmt.Sprintf("%s/%d/repositories", installationsPath, id) }
func branchesPath(fullName string) string {
	return "/api/github/repositories/" + fullName + "/branches"
}

// fakeInstallation은 한 사용자가 보는 설치다. 같은 설치라도 사용자마다 보이는 저장소가 다를 수 있다.
type fakeInstallation struct {
	id           int
	login        string
	suspended    bool
	repositories []fakeRepository
}

type fakeRepository struct {
	name     string
	private  bool
	branches []string
	pushedAt *string
}

// handleLists는 GitHub처럼 account가 볼 수 있는 설치, 저장소, 브랜치만 쪽으로 나눠 답한다. g.mu를 잡고 부른다.
func (g *fakeGitHub) handleLists(w http.ResponseWriter, r *http.Request, account github.User) {
	if account.ID == 0 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	visible := g.installations[account.ID]
	if r.URL.Path == "/user/installations" {
		list := []map[string]any{}
		for _, i := range fakePage(w, r, visible) {
			item := map[string]any{"id": i.id, "suspended_at": nil,
				"account": map[string]any{"login": i.login, "avatar_url": "https://avatars.test/" + i.login}}
			if i.suspended {
				item["suspended_at"] = "2026-12-01T00:00:00Z"
			}
			list = append(list, item)
		}
		json.NewEncoder(w).Encode(map[string]any{"installations": list})
		return
	}
	for _, i := range visible {
		if r.URL.Path == fmt.Sprintf("/user/installations/%d/repositories", i.id) {
			list := []map[string]any{}
			for n, repo := range fakePage(w, r, i.repositories) {
				list = append(list, map[string]any{"id": i.id*10000 + n, "name": repo.name, "full_name": i.login + "/" + repo.name,
					"private": repo.private, "default_branch": "main", "pushed_at": repo.pushedAt})
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": len(i.repositories), "repositories": list})
			return
		}
		for _, repo := range i.repositories {
			if r.URL.Path == "/repos/"+i.login+"/"+repo.name+"/branches" {
				list := []map[string]any{}
				for _, name := range fakePage(w, r, repo.branches) {
					list = append(list, map[string]any{"name": name})
				}
				json.NewEncoder(w).Encode(list)
				return
			}
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

func fakePage[T any](w http.ResponseWriter, r *http.Request, all []T) []T {
	size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	number, _ := strconv.Atoi(r.URL.Query().Get("page"))
	from, to := min((number-1)*size, len(all)), min(number*size, len(all))
	if to < len(all) {
		w.Header().Set("Link", fmt.Sprintf(`<https://api.github.test/x?per_page=%d&page=%d>; rel="next", <https://api.github.test/x?per_page=%d&page=%d>; rel="last"`,
			size, number+1, size, (len(all)+size-1)/size))
	}
	return all[from:to]
}

func numbered(prefix string, count int) []string {
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("%s-%04d", prefix, i+1)
	}
	return names
}

func repositoriesNamed(names ...string) (list []fakeRepository) {
	for _, name := range names {
		list = append(list, fakeRepository{name: name, branches: []string{"main"}})
	}
	return list
}

// connected는 관리자 하나와 승인된 사용자 octo가 로그인한 서버를 띄운다.
func connected(t *testing.T, configure func(*Server)) (srv *webServer, gh *fakeGitHub, octo, admin *browser) {
	t.Helper()
	srv, gh, _ = newWebServer(t, withClock(storetest.NewClock(), func(s *Server) {
		s.AdminGitHubIDs = []int64{1}
		if configure != nil {
			configure(s)
		}
	}))
	gh.installations = map[int64][]fakeInstallation{}
	octo, admin = newBrowser(t), newBrowser(t)
	octo.login(srv, gh, account(101, "octo"))
	admin.login(srv, gh, account(1, "admin"))
	if resp := admin.send(srv, "POST", approvePath(userID(t, srv, 101)), nil); resp.status != http.StatusOK {
		t.Fatalf("approve = %d %s", resp.status, resp.raw)
	}
	return srv, gh, octo, admin
}

func (b *browser) wantError(srv *webServer, path string, status int, code string) webResponse {
	b.t.Helper()
	resp := b.send(srv, "GET", path, nil)
	if resp.status != status || resp.errorCode() != code || len(resp.body) != 1 {
		b.t.Errorf("GET %s = %d %s, want %d %s", path, resp.status, resp.raw, status, code)
	}
	return resp
}

// wantJSON은 응답이 want와 같은 JSON인지 본다.
func (b *browser) wantJSON(srv *webServer, path, want string) {
	b.t.Helper()
	resp := b.send(srv, "GET", path, nil)
	if resp.status != http.StatusOK || strings.TrimSpace(resp.raw) != want {
		b.t.Errorf("GET %s = %d %s\nwant %s", path, resp.status, resp.raw, want)
	}
}

// 승인된 사용자는 개인과 조직의 설치, 저장소, 브랜치를 본다. 연결한 것이 없어도 설치 주소를 받는다.
func TestListGitHubRepositories(t *testing.T) {
	srv, gh, octo, _ := connected(t, nil)
	install := `"install_url":"` + gh.URL + `/apps/liftoff-test/installations/new"}`
	octo.wantJSON(srv, installationsPath, `{"installations":[],`+install)

	gh.installations[101] = []fakeInstallation{
		{id: 7, login: "octo", repositories: []fakeRepository{{name: "web", branches: []string{"dev", "feat/a", "main"}}, {name: "API", private: true}}},
		{id: 8, login: "team"},
	}
	octo.wantJSON(srv, installationsPath, `{"installations":[`+
		`{"id":7,"account":{"login":"octo","avatar_url":"https://avatars.test/octo"}},`+
		`{"id":8,"account":{"login":"team","avatar_url":"https://avatars.test/team"}}],`+install)
	octo.wantJSON(srv, repositoriesPath(7), `{"repositories":[`+
		`{"id":70001,"name":"API","full_name":"octo/API","private":true,"default_branch":"main"},`+
		`{"id":70000,"name":"web","full_name":"octo/web","private":false,"default_branch":"main"}],"truncated":false}`)
	octo.wantJSON(srv, repositoriesPath(8), `{"repositories":[],"truncated":false}`)
	octo.wantJSON(srv, branchesPath("octo/web"), `{"branches":["dev","feat/a","main"],"truncated":false}`)
	octo.wantJSON(srv, branchesPath("octo/API"), `{"branches":[],"truncated":false}`) // 커밋이 없는 저장소
}

// 로그인하지 않았으면 401, 승인 대기이거나 취소됐으면 403이고 GitHub를 부르지 않는다. 관리자는 DB 상태가 대기여도 쓴다.
func TestGitHubRepositoriesRequireApproval(t *testing.T) {
	srv, gh, octo, admin := connected(t, nil)
	pending := newBrowser(t)
	pending.login(srv, gh, account(102, "pending"))
	admin.send(srv, "POST", revokePath(userID(t, srv, 101)), nil)
	for id, login := range map[int64]string{101: "octo", 102: "pending", 1: "admin"} {
		gh.installations[id] = []fakeInstallation{{id: 7, login: login, repositories: repositoriesNamed("web")}}
	}

	before := gh.callCount()
	for _, path := range []string{installationsPath, repositoriesPath(7), repositoriesPath(0), branchesPath("octo/web")} {
		newBrowser(t).wantError(srv, path, http.StatusUnauthorized, "not_logged_in")
		pending.wantError(srv, path, http.StatusForbidden, "approval_required")
		octo.wantError(srv, path, http.StatusForbidden, "approval_required")
	}
	if n := gh.callCount() - before; n != 0 {
		t.Errorf("GitHub was called %d times for rejected requests", n)
	}
	for _, path := range []string{installationsPath, repositoriesPath(7), branchesPath("admin/web")} {
		if resp := admin.send(srv, "GET", path, nil); resp.status != http.StatusOK {
			t.Errorf("admin: GET %s = %d %s", path, resp.status, resp.raw)
		}
	}
}

// page가 있으면 그 쪽과 마지막 쪽 번호만 오고, 1,000번째 뒤의 저장소·브랜치·계정도 읽는다.
func TestGitHubListPages(t *testing.T) {
	srv, gh, octo, _ := connected(t, nil)
	repositories := repositoriesNamed(numbered("repo", 1001)...)
	repositories[0].branches = numbered("branch", 1001)
	pushed := "2026-12-01T00:00:00Z"
	repositories[1000].pushedAt = &pushed
	var installations []fakeInstallation
	for id := 1; id <= 1000; id++ {
		installations = append(installations, fakeInstallation{id: id, login: fmt.Sprintf("org-%d", id)})
	}
	gh.installations[101] = append(installations, fakeInstallation{id: 1001, login: "octo", repositories: repositories})

	octo.wantJSON(srv, installationsPath+"?page=11", `{"installations":[{"id":1001,"account":{"login":"octo","avatar_url":"https://avatars.test/octo"}}],`+
		`"install_url":"`+gh.URL+`/apps/liftoff-test/installations/new","last_page":11}`)
	octo.wantJSON(srv, repositoriesPath(1001)+"?page=11", `{"repositories":[{"id":10010000,"name":"repo-1001","full_name":"octo/repo-1001","private":false,`+
		`"default_branch":"main","pushed_at":"2026-12-01T00:00:00Z"}],"total_count":1001,"last_page":11}`)
	octo.wantJSON(srv, branchesPath("octo/repo-0001")+"?page=11", `{"branches":["branch-1001"],"last_page":11}`)

	resp := octo.send(srv, "GET", repositoriesPath(1001)+"?page=2", nil)
	list, _ := resp.body["repositories"].([]any)
	if len(list) != 100 || resp.body["last_page"] != 11.0 || list[0].(map[string]any)["name"] != "repo-0101" || list[0].(map[string]any)["pushed_at"] != nil {
		t.Errorf("page 2 = %d repositories, last_page %v", len(list), resp.body["last_page"])
	}
	for _, path := range []string{installationsPath, repositoriesPath(1001), branchesPath("octo/repo-0001")} {
		for _, page := range []string{"0", "-1", "x"} {
			octo.wantError(srv, path+"?page="+page, http.StatusBadRequest, "invalid_request")
		}
	}
}

// 옛 화면은 page 없이 부른다. 저장소와 브랜치가 1,000개를 넘으면 1,000개와 일부라는 표시가 온다.
func TestLongGitHubLists(t *testing.T) {
	srv, gh, octo, _ := connected(t, nil)
	for _, c := range []struct {
		total, want int
		truncated   bool
	}{{101, 101, false}, {1001, 1000, true}} {
		repositories := repositoriesNamed(numbered("repo", c.total)...)
		repositories[0].branches = numbered("branch", c.total)
		gh.installations[101] = []fakeInstallation{{id: 7, login: "octo", repositories: repositories}}

		resp := octo.send(srv, "GET", repositoriesPath(7), nil)
		list, _ := resp.body["repositories"].([]any)
		if len(list) != c.want || resp.body["truncated"] != c.truncated || list[c.want-1].(map[string]any)["name"] != fmt.Sprintf("repo-%04d", c.want) {
			t.Errorf("%d repositories: %d listed, truncated = %v", c.total, len(list), resp.body["truncated"])
		}
		resp = octo.send(srv, "GET", branchesPath("octo/repo-0001"), nil)
		list, _ = resp.body["branches"].([]any)
		if len(list) != c.want || resp.body["truncated"] != c.truncated || list[c.want-1] != fmt.Sprintf("branch-%04d", c.want) {
			t.Errorf("%d branches: %d listed, truncated = %v", c.total, len(list), resp.body["truncated"])
		}
	}
}

// 같은 조직의 두 사용자는 각자 볼 수 있는 저장소만 본다. ID나 이름을 바꿔 물어도 볼 수 없는 것은 404이고 이름이 나오지 않는다.
// 일시 중지된 설치도 없는 것과 같다.
func TestGitHubRepositoriesOfOthers(t *testing.T) {
	srv, gh, octo, admin := connected(t, nil)
	gh.installations[101] = []fakeInstallation{
		{id: 8, login: "team", repositories: repositoriesNamed("shared")},
		{id: 9, login: "paused", suspended: true, repositories: repositoriesNamed("hidden")},
	}
	gh.installations[1] = []fakeInstallation{
		{id: 8, login: "team", repositories: repositoriesNamed("secret", "shared")},
		{id: 10, login: "admin", repositories: repositoriesNamed("private")},
	}
	octo.wantJSON(srv, repositoriesPath(8), `{"repositories":[{"id":80000,"name":"shared","full_name":"team/shared","private":false,"default_branch":"main"}],"truncated":false}`)
	if resp := admin.send(srv, "GET", repositoriesPath(8), nil); !strings.Contains(resp.raw, "team/secret") {
		t.Errorf("the other user sees %s, want team/secret too", resp.raw)
	}
	if resp := octo.send(srv, "GET", installationsPath, nil); strings.Contains(resp.raw, "paused") || strings.Contains(resp.raw, "admin") {
		t.Errorf("installations = %s", resp.raw)
	}
	for _, id := range []int{9, 10, 999} {
		octo.wantError(srv, repositoriesPath(id), http.StatusNotFound, "installation_not_found")
	}
	for _, name := range []string{"team/secret", "admin/private", "nobody/nothing"} {
		octo.wantError(srv, branchesPath(name), http.StatusNotFound, "repository_not_found")
	}

	gh.installations[101] = gh.installations[101][1:] // GitHub에서 설치를 지우면 다음 요청부터 없다
	octo.wantError(srv, repositoriesPath(8), http.StatusNotFound, "installation_not_found")
}

// GitHub의 이름과 ID에 쓰지 않는 문자는 GitHub를 부르지 않고 404다. GitHub의 다른 경로로 새지 않는다.
func TestGitHubPathValues(t *testing.T) {
	srv, gh, octo, _ := connected(t, nil)
	gh.installations[101] = []fakeInstallation{{id: 7, login: "octo_corp", repositories: repositoriesNamed("my_blog-2.js", "...")}}
	before := gh.callCount()
	for _, id := range []string{"0", "-1", "%2B7", "7a", "7%2F..", "%2E%2E", "1.5", "99999999999999999999"} {
		octo.wantError(srv, installationsPath+"/"+id+"/repositories", http.StatusNotFound, "installation_not_found")
	}
	for _, name := range []string{
		"octo%2Fweb/x", "octo/web%2Fbranches", "octo/web%3Fper_page=1", "octo/web%23", "octo/%2E%2E", "octo/%2E", "%2E%2E/web",
		"octo/a%20b", "octo/a%0Ab", "octo/%EC%9B%B9", "octo/web%25", "octo.x/web", "octo/a%5Cb",
	} {
		octo.wantError(srv, branchesPath(name), http.StatusNotFound, "repository_not_found")
	}
	if n := gh.callCount() - before; n != 0 {
		t.Errorf("GitHub was called %d times for names it cannot have", n)
	}
	for _, name := range []string{"octo_corp/my_blog-2.js", "octo_corp/..."} {
		octo.wantJSON(srv, branchesPath(name), `{"branches":["main"],"truncated":false}`)
	}
}

// GitHub의 오류, 한도 초과, 응답 지연은 이유를 구분해 답하고 다시 부르지 않는다. 저장한 토큰은 남아, GitHub가 돌아오면 바로 된다.
// 응답과 로그에 토큰과 GitHub의 응답 본문이 없다.
func TestGitHubReadFailures(t *testing.T) {
	answer := func(status int, header map[string]string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for key, value := range header {
				w.Header().Set(key, value)
			}
			w.WriteHeader(status)
			io.WriteString(w, "leaked-body "+r.Header.Get("Authorization"))
		}
	}
	const unavailable, limited = "github_unavailable", "github_rate_limited"
	for _, c := range []struct {
		name       string
		broken     http.HandlerFunc
		status     int
		code       string
		retryAfter string
	}{
		{"server error", answer(500, nil), 503, unavailable, ""},
		{"forbidden", answer(403, nil), 503, unavailable, ""},
		{"hang", slowGitHub, 503, unavailable, ""}, // 서버가 자기 제한 시간에 GitHub 요청을 끊고 답한다
		{"retry-after", answer(403, map[string]string{"Retry-After": "90"}), 429, limited, "90"},
		{"429", answer(429, nil), 429, limited, "60"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, gh, octo, _ := connected(t, nil)
			failed := srv
			if c.name == "hang" {
				failed = startWebServerOn(t, srv.store, gh, func(s *Server) { s.githubTimeout = time.Second })
			}
			gh.installations[101] = []fakeInstallation{{id: 7, login: "octo", repositories: repositoriesNamed("web")}}
			for _, target := range []struct{ path, githubPath string }{
				{installationsPath, "/user/installations"},
				{repositoriesPath(7), "/user/installations/7/repositories"},
				{branchesPath("octo/web"), "/repos/octo/web/branches"},
			} {
				var failures atomic.Int32 // 고장 낸 경로에 온 요청 수
				gh.breakPath(target.githubPath, func(w http.ResponseWriter, r *http.Request) {
					failures.Add(1)
					c.broken(w, r)
				})
				resp := octo.wantError(failed, target.path, c.status, c.code)
				if got := resp.header.Get("Retry-After"); got != c.retryAfter {
					t.Errorf("%s: Retry-After = %q, want %q", target.path, got, c.retryAfter)
				}
				if n := failures.Load(); n != 1 {
					t.Errorf("%s: the failing GitHub path %s was called %d times, want once", target.path, target.githubPath, n)
				}
				gh.breakPath(target.githubPath, nil)
				if again := octo.send(srv, "GET", target.path, nil); again.status != http.StatusOK {
					t.Errorf("%s after GitHub came back = %d %s", target.path, again.status, again.raw)
				}
				for _, secret := range []string{"token-for-", "leaked-body"} {
					if strings.Contains(resp.raw, secret) {
						t.Errorf("%s: the response contains %q: %s", target.path, secret, resp.raw)
					}
				}
			}
			failed.Close() // 핸들러가 끝나 로그를 남길 때까지 기다린다
			for _, secret := range []string{"token-for-", "leaked-body"} {
				if strings.Contains(failed.logs.String(), secret) {
					t.Errorf("the log contains %q:\n%s", secret, failed.logs.String())
				}
			}
		})
	}
	if githubReadTimeout != 12*time.Second || githubReadTimeout >= webRequestTimeout {
		t.Errorf("GitHub read timeout = %s, want 12s", githubReadTimeout)
	}
}

// 토큰이 만료돼도 다시 로그인하지 않고 목록이 보인다. 로그인 허용을 철회하면 로그인은 유지한 채 다시 연결하게 하고,
// 다시 연결하면 저장소 고르기 화면으로 돌아와 목록이 보인다.
func TestGitHubReconnect(t *testing.T) {
	srv, gh, octo, _ := connected(t, nil)
	gh.installations[101] = []fakeInstallation{{id: 7, login: "octo", repositories: repositoriesNamed("web")}}
	expireTokens(t, srv)
	if resp := octo.send(srv, "GET", repositoriesPath(7), nil); resp.status != http.StatusOK || gh.refreshCount() != 1 {
		t.Fatalf("with an expired token = %d %s after %d refreshes", resp.status, resp.raw, gh.refreshCount())
	}

	gh.mu.Lock()
	clear(gh.tokens)
	clear(gh.refreshTokens)
	gh.mu.Unlock()
	for _, path := range []string{installationsPath, repositoriesPath(7), branchesPath("octo/web")} {
		octo.wantError(srv, path, http.StatusConflict, "github_reconnect_required")
	}
	octo.wantMe(srv, "octo", "approved", false)

	start := octo.send(srv, "GET", "/api/auth/github/login?to=new-app", nil)
	code, state := gh.authorize(t, start.header.Get("Location"), account(101, "octo"))
	if resp := octo.send(srv, "GET", loginCallbackPath+"?code="+code+"&state="+state, nil); resp.header.Get("Location") != testWebURL+"/apps/new" {
		t.Fatalf("after reconnecting: Location %q", resp.header.Get("Location"))
	}
	if resp := octo.send(srv, "GET", repositoriesPath(7), nil); resp.status != http.StatusOK {
		t.Errorf("after reconnecting = %d %s", resp.status, resp.raw)
	}
}

// 토큰을 갱신하는 중의 오류와 지연도 목록과 같은 시간 안에 다시 시도하게 하고, 토큰은 남는다.
func TestGitHubReadFailsWhileRefreshing(t *testing.T) {
	for name, broken := range map[string]http.HandlerFunc{
		"server error": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"hang":         slowGitHub, // 서버가 갱신의 제한 시간에 GitHub 요청을 끊고 답한다
	} {
		t.Run(name, func(t *testing.T) {
			srv, gh, octo, _ := connected(t, nil)
			failed := srv
			if name == "hang" {
				failed = startWebServerOn(t, srv.store, gh, func(s *Server) { s.githubTimeout, s.refreshTimeout = 2*time.Second, time.Second })
			}
			expireTokens(t, srv)
			gh.breakPath(githubTokenPath, broken)
			octo.wantError(failed, installationsPath, http.StatusServiceUnavailable, "github_unavailable")
			gh.breakPath(githubTokenPath, nil)
			if resp := octo.send(srv, "GET", installationsPath, nil); resp.status != http.StatusOK {
				t.Errorf("after GitHub came back = %d %s", resp.status, resp.raw)
			}
		})
	}
	if tokenRefreshTimeout >= githubReadTimeout {
		t.Errorf("refreshing a token takes up to %s, longer than the %s of a request", tokenRefreshTimeout, githubReadTimeout)
	}
}
