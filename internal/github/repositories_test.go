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
		if size != 100 || number < 1 || number > 10 || r.Header.Get("Authorization") != "Bearer "+testToken {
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

// 목록은 100개씩 이어 읽고 1,000개에서 멈춘다. 정확히 1,000개면 일부가 아니다.
func TestListPages(t *testing.T) {
	for _, c := range []struct {
		total, want int
		calls       int32
		truncated   bool
	}{{0, 0, 1, false}, {100, 100, 1, false}, {101, 101, 2, false}, {1000, 1000, 10, false}, {1001, 1000, 10, true}} {
		login, calls := listServer(t, "/user/installations/7/repositories", c.total, func(from, to int) string {
			return `{"total_count":` + strconv.Itoa(c.total) + `,"repositories":[` + items(`{"id":%d,"name":"repo"}`, from, to) + `]}`
		})
		repositories, truncated, err := login.Repositories(t.Context(), testToken, 7)
		if err != nil || len(repositories) != c.want || truncated != c.truncated || calls.Load() != c.calls {
			t.Errorf("%d repositories: got %d, truncated = %t in %d calls, %v", c.total, len(repositories), truncated, calls.Load(), err)
		}

		login, calls = listServer(t, "/repos/octo/blog.js/branches", c.total, func(from, to int) string {
			return `[` + items(`{"name":"branch-%d","protected":false}`, from, to) + `]`
		})
		branches, truncated, err := login.Branches(t.Context(), testToken, "octo", "blog.js")
		if err != nil || len(branches) != c.want || truncated != c.truncated || calls.Load() != c.calls ||
			(c.want > 0 && branches[c.want-1] != fmt.Sprintf("branch-%d", c.want-1)) {
			t.Errorf("%d branches: got %d, truncated = %t in %d calls, %v", c.total, len(branches), truncated, calls.Load(), err)
		}
	}
}

// 첫 쪽 뒤의 나머지는 다섯 쪽씩 함께 읽고, 늦게 온 쪽이 있어도 순서는 그대로다.
// 다섯 요청이 모여야 답하므로 차례로 읽으면 끝나지 않는다.
func TestPagesAreReadTogether(t *testing.T) {
	const pages = 10
	var inFlight, most atomic.Int32
	var answered sync.WaitGroup // 2쪽을 뺀 나머지
	answered.Add(pages - 2)
	var once sync.Once
	together := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if number == 1 {
			w.Header().Set("Link", pageLink(1, pages))
		} else {
			now := inFlight.Add(1)
			defer inFlight.Add(-1)
			for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
			}
			if now == 5 {
				once.Do(func() { time.AfterFunc(100*time.Millisecond, func() { close(together) }) }) // 여섯 번째 요청이 있으면 그동안 온다
			}
			select {
			case <-together:
			case <-r.Context().Done():
				return
			}
			if number == 2 { // 가장 늦게 온다
				answered.Wait()
			} else {
				defer answered.Done()
			}
		}
		reply(200, jsonType, `[`+items(`{"name":"branch-%04d"}`, (number-1)*100, number*100)+`]`)(w, r)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	branches, truncated, err := Login{APIURL: srv.URL}.Branches(ctx, testToken, "octo", "blog")
	if err != nil || truncated || len(branches) != pages*100 || !slices.IsSorted(branches) {
		t.Errorf("got %d branches, truncated = %t, sorted = %t, %v", len(branches), truncated, slices.IsSorted(branches), err)
	}
	if n := most.Load(); n != 5 {
		t.Errorf("%d pages were read at once, want 5", n)
	}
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
	inMinutes := func(minutes int) string {
		return strconv.FormatInt(time.Now().Add(time.Duration(minutes)*time.Minute).Unix(), 10)
	}
	const other = -1 // 한도, 거절, 없음이 아닌 오류
	for _, c := range []struct {
		name   string
		status int
		header map[string]string
		is     error
		retry  time.Duration // 한도 오류면 다시 할 수 있을 때까지의 시간
	}{
		{"unauthorized", 401, nil, ErrUnauthorized, 0},
		{"not found", 404, nil, ErrNotFound, 0},
		{"forbidden", 403, map[string]string{"X-RateLimit-Remaining": "4999", "X-RateLimit-Reset": inMinutes(30)}, nil, other},
		{"server error", 502, map[string]string{"Retry-After": "30"}, nil, other},
		{"primary limit", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": inMinutes(30)}, nil, 30 * time.Minute},
		{"primary limit as 429", 429, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": inMinutes(30)}, nil, 30 * time.Minute},
		{"limit already reset", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": inMinutes(-5)}, nil, time.Second},
		{"limit without reset", 403, map[string]string{"X-RateLimit-Remaining": "0"}, nil, time.Minute},
		{"secondary limit", 403, map[string]string{"Retry-After": "90", "X-RateLimit-Remaining": "4000", "X-RateLimit-Reset": inMinutes(30)}, nil, 90 * time.Second},
		{"both", 429, map[string]string{"Retry-After": "90", "X-RateLimit-Remaining": "0", "X-RateLimit-Reset": inMinutes(30)}, nil, 90 * time.Second},
		{"429 without headers", 429, map[string]string{"X-RateLimit-Remaining": "4000", "X-RateLimit-Reset": inMinutes(30)}, nil, time.Minute},
		{"unreadable retry-after", 429, map[string]string{"Retry-After": "soon"}, nil, time.Minute},
		{"not JSON", 200, nil, nil, other},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls int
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
				reply(c.status, jsonType, "leaked-body "+testToken)(w, r)
			}))
			defer srv.Close()
			branches, _, err := Login{APIURL: srv.URL}.Branches(t.Context(), testToken, "octo", "blog")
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
			if limited != nil && (limited.RetryAfter > c.retry || limited.RetryAfter < c.retry-5*time.Second) {
				t.Errorf("retry after %s, want %s", limited.RetryAfter, c.retry)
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
			t.Error("token")
		}
		switch r.URL.Path {
		case "/repos/o/r":
			fmt.Fprint(w, `{"id":1,"full_name":"o/r"}`)
		case "/repos/o/r/branches/feature/x":
			fmt.Fprint(w, `{"commit":{"sha":"abc"}}`)
		case "/repos/o/r/contents/Dockerfile":
			if r.URL.Query().Get("ref") != "abc" {
				t.Error("ref")
			}
			fmt.Fprint(w, `{"type":"file"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	l := Login{APIURL: srv.URL}
	repo, err := l.Repository(t.Context(), "user", "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	sha, err := l.BranchHead(t.Context(), "user", repo.FullName, "feature/x")
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Dockerfile(t.Context(), "user", repo.FullName, sha); err != nil {
		t.Fatal(err)
	}
}
