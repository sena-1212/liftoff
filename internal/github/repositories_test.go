package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// listServer는 path의 목록 total개를 쪽으로 나눠 답하는 가짜 GitHub다. body는 from부터 to 앞까지의 항목으로 응답을 만든다.
func listServer(t *testing.T, path string, total int, body func(from, to int) string) (login Login, calls *atomic.Int32) {
	t.Helper()
	calls = new(atomic.Int32)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		query := r.URL.Query()
		size, _ := strconv.Atoi(query.Get("per_page"))
		number, _ := strconv.Atoi(query.Get("page"))
		if size != 100 || number < 1 || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("request %s with Authorization %q", r.URL, r.Header.Get("Authorization"))
		}
		from, to := min((number-1)*size, total), min(number*size, total)
		if to < total {
			w.Header().Set("Link", pageLink(number, (total+size-1)/size))
		} else {
			w.Header().Set("Link", fmt.Sprintf(`<https://api.github.test%s?page=1>; rel="first"`, path))
		}
		reply(200, jsonType, body(from, to))(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return Login{APIURL: srv.URL, WebURL: "https://github.test", AppSlug: "liftoff-test"}, calls
}

// pageLink는 GitHub가 number쪽에 붙이는 Link 헤더다. 마지막 쪽이 아닐 때 쓴다.
func pageLink(number, last int) string {
	return fmt.Sprintf(`<https://api.github.test/x?per_page=100&page=%d>; rel="next", <https://api.github.test/x?per_page=100&page=%d>; rel="last"`, number+1, last)
}

// items는 from부터 to 앞까지 번호를 넣은 항목들을 쉼표로 잇는다.
func items(format string, from, to int) string {
	var list []string
	for i := from; i < to; i++ {
		list = append(list, fmt.Sprintf(format, i))
	}
	return strings.Join(list, ",")
}

// numbered는 0부터 n개의 번호를 format에 넣은 목록이다.
func numbered(format string, n int) []string {
	list := []string{}
	for i := range n {
		list = append(list, fmt.Sprintf(format, i))
	}
	return list
}

// 목록은 100개씩 이어 읽고 1,000개에서 멈춘다. 정확히 1,000개면 일부가 아니다.
func TestListPages(t *testing.T) {
	for _, c := range []struct {
		total, want int
		calls       int32
		truncated   bool
	}{{0, 0, 1, false}, {100, 100, 1, false}, {101, 101, 2, false}, {1000, 1000, 10, false}, {1001, 1000, 10, true}} {
		login, calls := listServer(t, "/user/installations/7/repositories", c.total, func(from, to int) string {
			return `{"total_count":` + strconv.Itoa(c.total) + `,"repositories":[` + items(`{"id":%[1]d,"name":"repo-%04[1]d"}`, from, to) + `]}`
		})
		repositories, truncated, err := login.Repositories(t.Context(), testToken, 7)
		if err != nil || truncated != c.truncated || calls.Load() != c.calls {
			t.Errorf("%d repositories: truncated = %t in %d calls, %v", c.total, truncated, calls.Load(), err)
		}
		var ids []string
		for _, r := range repositories {
			ids = append(ids, strconv.FormatInt(r.ID, 10))
		}
		if !slices.Equal(ids, numbered("%d", c.want)) {
			t.Errorf("%d repositories: got %d with IDs %v, want the first %d once each", c.total, len(ids), ids, c.want)
		}

		login, calls = listServer(t, "/repos/octo/blog.js/branches", c.total, func(from, to int) string {
			return `[` + items(`{"name":"branch-%d","protected":false}`, from, to) + `]`
		})
		branches, truncated, err := login.Branches(t.Context(), testToken, "octo", "blog.js")
		if err != nil || truncated != c.truncated || calls.Load() != c.calls {
			t.Errorf("%d branches: truncated = %t in %d calls, %v", c.total, truncated, calls.Load(), err)
		}
		if !slices.Equal(branches, numbered("branch-%d", c.want)) {
			t.Errorf("%d branches: got %d %v, want the first %d once each", c.total, len(branches), branches, c.want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// useTransport는 GitHub로 가는 요청을 네트워크 없이 transport가 받게 한다. synctest 안에서는 실제 소켓을 기다리는
// 동안 가짜 시계가 가지 않고 synctest.Wait도 돌아오지 않는다.
func useTransport(t *testing.T, transport roundTripFunc) {
	t.Helper()
	previous := http.DefaultClient.Transport
	http.DefaultClient.Transport = transport
	t.Cleanup(func() { http.DefaultClient.Transport = previous })
}

// answer는 handler가 r에 보내는 응답이다.
func answer(r *http.Request, handler http.HandlerFunc) *http.Response {
	recorder := httptest.NewRecorder()
	handler(recorder, r)
	return recorder.Result()
}

// 첫 쪽 뒤의 나머지는 다섯 쪽씩 함께 읽고, 늦게 온 쪽이 있어도 순서는 그대로다.
func TestPagesAreReadTogether(t *testing.T) {
	const pages = 10
	var mu sync.Mutex
	waiting := map[int]chan struct{}{} // 답을 기다리는 쪽
	useTransport(t, func(r *http.Request) (*http.Response, error) {
		number, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if number > 1 {
			release := make(chan struct{})
			mu.Lock()
			waiting[number] = release
			mu.Unlock()
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return answer(r, func(w http.ResponseWriter, r *http.Request) {
			if number == 1 {
				w.Header().Set("Link", pageLink(1, pages))
			}
			reply(200, jsonType, `[`+items(`{"name":"branch-%04d"}`, (number-1)*100, number*100)+`]`)(w, r)
		}), nil
	})

	synctest.Test(t, func(t *testing.T) {
		var branches []string
		var truncated bool
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			branches, truncated, err = Login{APIURL: "https://api.github.test"}.Branches(t.Context(), testToken, "octo", "blog")
		}()
		most := 0
		for {
			synctest.Wait() // 지금 보낼 수 있는 요청은 모두 왔다.
			mu.Lock()
			most = max(most, len(waiting))
			// 뒤쪽부터 답하고, 2쪽은 가장 늦게 답한다.
			next := 2
			for number := range waiting {
				if number > next {
					next = number
				}
			}
			release := waiting[next]
			delete(waiting, next)
			mu.Unlock()
			if release == nil {
				break
			}
			close(release)
		}
		<-done
		if most != 5 {
			t.Errorf("%d pages were read at once, want 5", most)
		}
		if err != nil || truncated || !slices.Equal(branches, numbered("branch-%04d", pages*100)) {
			t.Errorf("got %d branches, truncated = %t, %v; want branch-0000 to branch-0999 in order", len(branches), truncated, err)
		}
	})
}

// 함께 읽던 가운데 쪽이 실패하면 나머지를 취소하고 그 오류를 돌려준다. 남은 쪽과 실패한 쪽을 더 부르지 않는다.
func TestPagesReadTogetherFail(t *testing.T) {
	for _, c := range []struct {
		status int
		want   func(error) bool
	}{
		{401, func(err error) bool { return errors.Is(err, ErrUnauthorized) }},
		{404, func(err error) bool { return errors.Is(err, ErrNotFound) }},
		{429, func(err error) bool { var limited *RateLimitError; return errors.As(err, &limited) }},
		{502, func(err error) bool { return strings.Contains(err.Error(), "status 502") }},
	} {
		t.Run(strconv.Itoa(c.status), func(t *testing.T) {
			var calls atomic.Int32
			together := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 6 { // 첫 쪽과 함께 읽는 다섯 쪽
					close(together)
				}
				switch r.URL.Query().Get("page") {
				case "1":
					w.Header().Set("Link", pageLink(1, 10))
					reply(200, jsonType, `[{"name":"main"}]`)(w, r)
				case "4":
					select {
					case <-together:
					case <-r.Context().Done():
					}
					reply(c.status, jsonType, "leaked-body")(w, r)
				default:
					<-r.Context().Done() // 취소될 때까지 답하지 않는다
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			branches, _, err := Login{APIURL: srv.URL}.Branches(ctx, testToken, "octo", "blog")
			if err == nil || branches != nil || !c.want(err) || errors.Is(err, context.Canceled) {
				t.Errorf("branches = %v, %v, want the error of status %d", branches, err, c.status)
			}
			if n := calls.Load(); n != 6 {
				t.Errorf("GitHub was called %d times, want 6", n)
			}
		})
	}
}

// 마지막 쪽 번호가 없고 다음 쪽만 있으면 차례로 읽는다.
func TestPagesWithoutLast(t *testing.T) {
	for _, c := range []struct {
		pages, want int
		truncated   bool
	}{{3, 3, false}, {11, 10, true}} {
		var read []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			page := r.URL.Query().Get("page")
			read = append(read, page) // 함께 부르면 -race가 잡는다
			if len(read) < c.pages {
				w.Header().Set("Link", `<https://api.github.test/x?page=2>; rel="next"`)
			}
			reply(200, jsonType, `[{"name":"`+page+`"}]`)(w, r)
		}))
		branches, truncated, err := Login{APIURL: srv.URL}.Branches(t.Context(), testToken, "octo", "blog")
		srv.Close()
		if err != nil || len(branches) != c.want || truncated != c.truncated || !slices.Equal(branches, read) {
			t.Errorf("%d pages: branches = %v, truncated = %t, %v after reading %v", c.pages, branches, truncated, err, read)
		}
	}
}

// 쪽 하나는 그 쪽만 GitHub의 순서로 읽고, 전체 개수와 마지막 쪽 번호를 함께 준다. 열 번째 뒤의 쪽도 같다.
func TestReadOnePage(t *testing.T) {
	const total = 1201
	for _, c := range []struct{ number, from, count, last int }{{1, 0, 100, 13}, {12, 1100, 100, 13}, {13, 1200, 1, 13}} {
		login, calls := listServer(t, "/user/installations/7/repositories", total, func(from, to int) string {
			return `{"total_count":1201,"repositories":[` + items(`{"id":%[1]d,"name":"repo-%[1]d","pushed_at":"2026-12-01T00:00:00Z"}`, from, to) + `]}`
		})
		repositories, err := login.RepositoriesPage(t.Context(), testToken, 7, c.number)
		if err != nil || len(repositories.Items) != c.count || repositories.Items[0].ID != int64(c.from) ||
			repositories.Items[0].PushedAt.IsZero() || repositories.Total != total || repositories.Last != c.last || calls.Load() != 1 {
			t.Errorf("repositories page %d = %d items, total %d, last %d in %d calls, %v", c.number, len(repositories.Items), repositories.Total, repositories.Last, calls.Load(), err)
		}

		login, _ = listServer(t, "/repos/octo/blog/branches", total, func(from, to int) string {
			return `[` + items(`{"name":"branch-%d"}`, from, to) + `]`
		})
		branches, err := login.BranchesPage(t.Context(), testToken, "octo", "blog", c.number)
		if err != nil || len(branches.Items) != c.count || branches.Items[0] != fmt.Sprintf("branch-%d", c.from) || branches.Last != c.last {
			t.Errorf("branches page %d = %d items, last %d, %v", c.number, len(branches.Items), branches.Last, err)
		}

		login, _ = listServer(t, "/user/installations", total, func(from, to int) string {
			return `{"installations":[` + items(`{"id":%d,"account":{"login":"octo"}}`, from, to) + `]}`
		})
		installations, err := login.InstallationsPage(t.Context(), testToken, c.number)
		if err != nil || len(installations.Items) != c.count || installations.Items[0].ID != int64(c.from) || installations.Last != c.last {
			t.Errorf("installations page %d = %d items, last %d, %v", c.number, len(installations.Items), installations.Last, err)
		}
		// 사용자의 설치인지 확인하는 데 쓰는 전체 목록은 개수 상한이 없다.
		if all, err := login.Installations(t.Context(), testToken); err != nil || len(all) != total {
			t.Errorf("installations = %d, %v, want %d", len(all), err, total)
		}
	}
}

// 저장소는 대소문자를 가리지 않는 이름순이다.
func TestRepositories(t *testing.T) {
	login, _ := listServer(t, "/user/installations/7/repositories", 1, func(int, int) string {
		return `{"total_count":3,"repositories":[
			{"id":3,"name":"web","full_name":"octo/web","private":false,"default_branch":"main","permissions":{"admin":true}},
			{"id":1,"name":"API","full_name":"octo/API","private":true,"default_branch":"trunk"},
			{"id":2,"name":"blog","full_name":"octo/blog","private":false,"default_branch":"main"}]}`
	})
	got, _, err := login.Repositories(t.Context(), testToken, 7)
	want := []Repository{
		{ID: 1, Name: "API", FullName: "octo/API", Private: true, DefaultBranch: "trunk"},
		{ID: 2, Name: "blog", FullName: "octo/blog", DefaultBranch: "main"},
		{ID: 3, Name: "web", FullName: "octo/web", DefaultBranch: "main"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("repositories = %+v, %v, want %+v", got, err, want)
	}
}

// findInstallation은 쪽마다 설치가 100개(번호는 0부터)인 13쪽에서 id를 찾고, 요청한 쪽을 번호순으로 돌려준다.
// 1번 설치는 일시 중지됐다. 쪽마다 1초 뒤에 답하고, special에 있는 쪽은 그 함수가 대신 답한다.
func findInstallation(t *testing.T, id int64, special map[int]roundTripFunc) (found bool, requested []int, err error) {
	t.Helper()
	const pages = 13
	var mu sync.Mutex
	useTransport(t, func(r *http.Request) (*http.Response, error) {
		number, _ := strconv.Atoi(r.URL.Query().Get("page"))
		mu.Lock()
		requested = append(requested, number)
		mu.Unlock()
		if respond := special[number]; respond != nil {
			return respond(r)
		}
		select {
		case <-time.After(time.Second):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return answer(r, func(w http.ResponseWriter, r *http.Request) {
			if number < pages {
				w.Header().Set("Link", pageLink(number, pages))
			}
			list := items(`{"id":%d,"account":{"login":"octo"}}`, (number-1)*100, number*100)
			list = strings.Replace(list, `{"id":1,`, `{"id":1,"suspended_at":"2026-12-01T00:00:00Z",`, 1)
			reply(200, jsonType, `{"installations":[`+list+`]}`)(w, r)
		}), nil
	})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		found, err = Login{APIURL: "https://api.github.test"}.HasInstallation(ctx, testToken, id)
		if ctx.Err() != nil {
			t.Error("did not answer before the deadline")
		}
	})
	slices.Sort(requested)
	return found, requested, err
}

// 1,000번째 뒤의 설치도 찾고, 찾으면 끝까지 읽지 않는다. 일시 중지된 설치는 없는 것과 같다.
func TestHasInstallation(t *testing.T) {
	all := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}
	for _, c := range []struct {
		name  string
		id    int64
		found bool
	}{
		{"first page", 0, true},
		{"middle page", 599, true},
		{"after 1,000", 1299, true},
		{"suspended", 1, false},
		{"unknown", 9999, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			found, requested, err := findInstallation(t, c.id, nil)
			if err != nil || found != c.found {
				t.Fatalf("found = %t, %v, want %t", found, err, c.found)
			}
			switch c.name {
			case "first page":
				if !slices.Equal(requested, []int{1}) {
					t.Errorf("requested pages %v, want only the first", requested)
				}
			case "middle page":
				if slices.Contains(requested, 13) {
					t.Errorf("requested pages %v, want to stop before the last", requested)
				}
			default:
				if !slices.Equal(requested, all) {
					t.Errorf("requested pages %v, want each page once", requested)
				}
			}
		})
	}
}

// 다른 쪽이 먼저 실패하거나 답하지 않아도 찾은 설치는 있다고 하고, 찾지 못했으면 없다고 하지 않고 오류를 돌려준다.
func TestHasInstallationWithBrokenPage(t *testing.T) {
	fails := func(r *http.Request) (*http.Response, error) { return answer(r, reply(503, jsonType, "")), nil }
	hangs := func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	for _, c := range []struct {
		name  string
		id    int64
		page3 roundTripFunc
		found bool
	}{
		{"found while another page fails", 150, fails, true},
		{"found while another page hangs", 150, hangs, true},
		{"not found and a page failed", 9999, fails, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			found, _, err := findInstallation(t, c.id, map[int]roundTripFunc{3: c.page3})
			if found != c.found || (err == nil) != c.found {
				t.Errorf("found = %t, %v, want %t", found, err, c.found)
			}
		})
	}
}

// 일시 중지된 설치는 목록에 없다.
func TestInstallations(t *testing.T) {
	login, _ := listServer(t, "/user/installations", 1, func(int, int) string {
		return `{"total_count":3,"installations":[
			{"id":1,"account":{"login":"octo","avatar_url":"https://avatars.test/octo"},"suspended_at":null},
			{"id":2,"account":{"login":"paused","avatar_url":"https://avatars.test/paused"},"suspended_at":"2026-12-01T00:00:00Z"},
			{"id":3,"account":{"login":"team","avatar_url":"https://avatars.test/team"}}]}`
	})
	got, err := login.Installations(t.Context(), testToken)
	want := []Installation{
		{ID: 1, Account: Account{Login: "octo", AvatarURL: "https://avatars.test/octo"}},
		{ID: 3, Account: Account{Login: "team", AvatarURL: "https://avatars.test/team"}},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("installations = %+v, %v, want %+v", got, err, want)
	}
	if got := login.InstallURL(); got != "https://github.test/apps/liftoff-test/installations/new" {
		t.Errorf("install URL = %s", got)
	}
}

// 실패의 종류를 구분하고, 오류에는 응답 본문과 토큰이 없다. 한 번만 부르고 둘째 쪽에서 실패해도 일부를 돌려주지 않는다.
func TestListErrors(t *testing.T) {
	const other = -1 // 한도, 거절, 없음이 아닌 오류
	for _, c := range []struct {
		name   string
		status int
		header map[string]string
		reset  time.Duration // 0이 아니면 응답하는 때부터 이 시간 뒤를 X-RateLimit-Reset으로 보낸다.
		is     error
		retry  time.Duration // 한도 오류면 다시 할 수 있을 때까지의 시간
	}{
		{"unauthorized", 401, nil, 0, ErrUnauthorized, 0},
		{"not found", 404, nil, 0, ErrNotFound, 0},
		{"forbidden", 403, map[string]string{"X-RateLimit-Remaining": "4999"}, 30 * time.Minute, nil, other},
		{"server error", 502, map[string]string{"Retry-After": "30"}, 0, nil, other},
		{"primary limit", 403, map[string]string{"X-RateLimit-Remaining": "0"}, 30 * time.Minute, nil, 30 * time.Minute},
		{"primary limit as 429", 429, map[string]string{"X-RateLimit-Remaining": "0"}, 30 * time.Minute, nil, 30 * time.Minute},
		{"limit already reset", 403, map[string]string{"X-RateLimit-Remaining": "0"}, -5 * time.Minute, nil, time.Second},
		{"limit without reset", 403, map[string]string{"X-RateLimit-Remaining": "0"}, 0, nil, time.Minute},
		{"secondary limit", 403, map[string]string{"Retry-After": "90", "X-RateLimit-Remaining": "4000"}, 30 * time.Minute, nil, 90 * time.Second},
		{"both", 429, map[string]string{"Retry-After": "90", "X-RateLimit-Remaining": "0"}, 30 * time.Minute, nil, 90 * time.Second},
		{"429 without headers", 429, map[string]string{"X-RateLimit-Remaining": "4000"}, 30 * time.Minute, nil, time.Minute},
		{"unreadable retry-after", 429, map[string]string{"Retry-After": "soon"}, 0, nil, time.Minute},
		{"not JSON", 200, nil, 0, nil, other},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls int
			var reset, answered time.Time
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Query().Get("page") == "1" {
					w.Header().Set("Link", `<https://api.github.test/x?page=2>; rel="next"`)
					reply(200, jsonType, `[{"name":"main"}]`)(w, r)
					return
				}
				for key, value := range c.header {
					w.Header().Set(key, value)
				}
				if c.reset != 0 {
					answered = time.Now()
					reset = time.Unix(answered.Add(c.reset).Unix(), 0)
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				}
				reply(c.status, jsonType, "leaked-body "+testToken)(w, r)
			}))
			defer srv.Close()
			branches, _, err := Login{APIURL: srv.URL}.Branches(t.Context(), testToken, "octo", "blog")
			returned := time.Now()
			if err == nil || branches != nil || calls != 2 {
				t.Fatalf("branches = %v, %v after %d calls, want an error after 2", branches, err, calls)
			}
			if errors.Is(err, ErrUnauthorized) != (c.is == ErrUnauthorized) || errors.Is(err, ErrNotFound) != (c.is == ErrNotFound) {
				t.Errorf("error = %v, want %v", err, c.is)
			}
			var limited *RateLimitError
			if errors.As(err, &limited) != (c.retry > 0) {
				t.Fatalf("error = %v, want a rate limit = %t", err, c.retry > 0)
			}
			if limited != nil {
				least, most := c.retry, c.retry
				if c.retry == c.reset { // reset까지의 시간은 응답을 보낸 때와 호출이 끝난 때 사이에 정해진다.
					least, most = reset.Sub(returned), reset.Sub(answered)
				}
				if limited.RetryAfter < least || limited.RetryAfter > most {
					t.Errorf("retry after %s, want %s to %s", limited.RetryAfter, least, most)
				}
			}
			if strings.Contains(err.Error(), "leaked-body") || strings.Contains(err.Error(), testToken) {
				t.Errorf("the error shows the response or the token: %v", err)
			}
		})
	}
}

func TestListTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := (Login{APIURL: srv.URL}).Installations(ctx, testToken); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want a deadline error", err)
	}
}

func TestReadAppSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer user" {
			t.Errorf("%s: Authorization is not the user's token", r.URL.Path)
		}
		switch r.URL.Path {
		case "/repos/o/r":
			fmt.Fprint(w, `{"id":1,"full_name":"o/r"}`)
		case "/repos/o/r/branches/feature/x":
			fmt.Fprint(w, `{"commit":{"sha":"abc","commit":{"message":"title\r\nbody"}}}`)
		case "/repos/o/r/contents/Dockerfile":
			if ref := r.URL.Query().Get("ref"); ref != "abc" {
				t.Errorf("%s: ref = %q, want the branch head abc", r.URL.Path, ref)
			}
			fmt.Fprint(w, `{"type":"file"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	l := Login{APIURL: srv.URL}
	repo, err := l.Repository(t.Context(), "user", "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	sha, message, err := l.BranchHead(t.Context(), "user", repo.FullName, "feature/x")
	if err != nil {
		t.Fatal(err)
	}
	if message != "title" {
		t.Fatalf("message = %q", message)
	}
	if err = l.Dockerfile(t.Context(), "user", repo.FullName, sha); err != nil {
		t.Fatal(err)
	}
}

func TestBranchHeadKeepsTheFirstLineUpTo200Characters(t *testing.T) {
	long := strings.Repeat("가", 300)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"name":"main","commit":{"sha":"abc","commit":{"message":"%s\nbody"}}}`, long)
	}))
	defer srv.Close()
	_, message, err := Login{APIURL: srv.URL}.BranchHead(t.Context(), "user", "o/r", "main")
	if err != nil || message != strings.Repeat("가", 200) {
		t.Fatalf("message = %d characters, %v; want the first 200", len([]rune(message)), err)
	}
}
