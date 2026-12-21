package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// whoAmI는 가짜 GitHub에 토큰의 사용자를 묻는 호출이다. 쓴 토큰을 used에 남긴다.
func whoAmI(gh *fakeGitHub, login, used *string) func(context.Context, string) error {
	return func(ctx context.Context, token string) error {
		*used = token
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, gh.URL+"/user", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return github.ErrUnauthorized
		}
		var user github.User
		err = json.NewDecoder(resp.Body).Decode(&user)
		*login = user.Login
		return err
	}
}

// usedToken은 사용자의 저장된 토큰이 GitHub에서 login의 토큰으로 통하는지 보고 그 토큰을 돌려준다.
func usedToken(t *testing.T, srv *webServer, gh *fakeGitHub, userID int64, login string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got, used string
	if err := srv.api.withGitHubToken(ctx, userID, whoAmI(gh, &got, &used)); err != nil || got != login {
		t.Fatalf("the stored token belongs to %q, %v, want %s", got, err, login)
	}
	return used
}

// wantTokenError는 토큰을 쓰지 못하고 want로 끝나는지 본다.
func wantTokenError(t *testing.T, srv *webServer, gh *fakeGitHub, userID int64, want error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var login, used string
	if err := srv.api.withGitHubToken(ctx, userID, whoAmI(gh, &login, &used)); !errors.Is(err, want) {
		t.Fatalf("using the token = %v (as %q), want %v", err, login, want)
	}
}

// storedToken은 사용자의 저장된 토큰을 읽는다.
func storedToken(t *testing.T, srv *webServer, userID int64) store.StoredGitHubToken {
	t.Helper()
	token, err := srv.store.GitHubToken(context.Background(), userID)
	if err != nil {
		t.Fatalf("stored token of user %d: %v", userID, err)
	}
	return token
}

func expireTokens(t *testing.T, srv *webServer) {
	t.Helper()
	srv.store.Clock.(*storetest.Clock).Advance(9 * time.Hour)
}

// loggedIn은 로그인한 사용자 하나가 있는 서버를 띄운다.
func loggedIn(t *testing.T, configure func(*Server)) (srv *webServer, gh *fakeGitHub, dsn string, id int64) {
	t.Helper()
	srv, gh, dsn = newWebServer(t, withClock(storetest.NewClock(), configure))
	newBrowser(t).login(srv, gh, account(101, "octo"))
	return srv, gh, dsn, userID(t, srv, 101)
}

// stallGuard는 기다리던 신호가 오지 않아도 시험이 멈추지 않게 하는 상한이다. 정상이면 닿지 않고, 판정은 신호로 한다.
const stallGuard = 30 * time.Second

// hang은 서버가 요청을 끊을 때까지 답하지 않는 GitHub다. cancelled는 서버가 요청을 끊은 시각을 한 번 받는다.
// 서버가 끊지 않아도 시험이 멈추지 않게 stallGuard 뒤에는 빈 응답으로 끝낸다.
func hang() (handler http.HandlerFunc, cancelled <-chan time.Time) {
	at := make(chan time.Time, 1)
	var once sync.Once
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			once.Do(func() { at <- time.Now() })
		case <-time.After(stallGuard):
		}
	}, at
}

// limitBetween은 시험에서 정한 기한과 정하지 않았을 때의 기본 기한의 가운데다. 이보다 먼저 끝났으면 시험에서 정한
// 기한을 쓴 것이다. 양쪽에 같은 여유를 두어, 정한 기한을 쓰면 느린 기계에서도 넘지 않고 기본 기한을 쓰면 넘는다.
func limitBetween(set, fallback time.Duration) time.Duration { return (set + fallback) / 2 }

// wantCancelled는 서버가 start에서 within 안에 GitHub 요청을 끊었는지 본다. 끊긴 것을 가짜 GitHub가 알아채는 때는
// 서버가 답한 뒤일 수 있어 신호를 기다린다.
func wantCancelled(t *testing.T, cancelled <-chan time.Time, start time.Time, within time.Duration, what string) {
	t.Helper()
	select {
	case at := <-cancelled:
		if took := at.Sub(start); took > within {
			t.Errorf("%s: the server gave up on GitHub after %s, want before %s with the time limit set by the test", what, took.Round(time.Millisecond), within)
		}
	case <-time.After(stallGuard):
		t.Errorf("%s: the server did not give up on GitHub", what)
	}
}

// awaitStarted는 started가 닫힐 때까지 기다린다. 그 전에 요청이 끝나면(done) 그 결과로 시험을 멈춘다.
func awaitStarted(t *testing.T, started <-chan struct{}, done <-chan error) {
	t.Helper()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the request ended before its refresh reached GitHub: %v", err)
	}
}

// releaseOnce는 released를 한 번만 닫는 함수를 돌려주고, 시험이 끝날 때도 닫는다. 가짜 GitHub보다 나중에 등록되므로
// 시험이 중간에 멈춰도 잡아 둔 요청은 가짜 GitHub를 닫기 전에 풀린다.
func releaseOnce(t *testing.T, released chan struct{}) func() {
	var once sync.Once
	release := func() { once.Do(func() { close(released) }) }
	t.Cleanup(release)
	return release
}

// holdRefresh는 갱신 요청을 풀어 줄 때까지 잡아 둔다. started는 요청이 GitHub에 닿으면 닫힌다.
func holdRefresh(t *testing.T, gh *fakeGitHub) (started <-chan struct{}, release func()) {
	reached, released := make(chan struct{}), make(chan struct{})
	var once sync.Once
	gh.breakPath(githubTokenPath, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(reached) })
		<-released
		gh.breakPath(githubTokenPath, nil)
		gh.mu.Lock()
		gh.refreshes-- // 아래에서 다시 세는 같은 요청이다
		gh.mu.Unlock()
		gh.handle(w, r)
	})
	return reached, releaseOnce(t, released)
}

// 만료되지 않은 토큰과 만료 시각이 없는 토큰은 갱신하지 않고 그대로 쓴다.
func TestGitHubTokenIsUsedWithoutRefresh(t *testing.T) {
	srv, gh, _, id := loggedIn(t, nil)
	usedToken(t, srv, gh, id, "octo")

	gh.expiresIn = 0
	newBrowser(t).login(srv, gh, account(101, "octo"))
	if token := storedToken(t, srv, id); token.RefreshToken != nil || token.NeedsRefresh {
		t.Fatal("the token without expiry was stored as refreshable")
	}
	usedToken(t, srv, gh, id, "octo")
	if n := gh.refreshCount(); n != 0 {
		t.Errorf("%d refreshes, want none", n)
	}
}

// fetch는 browser.send처럼 쿠키를 붙여 GET을 보내지만 시험을 멈추지 않아 여러 고루틴에서 부를 수 있다. 쿠키는 바꾸지 않는다.
func (b *browser) fetch(srv *webServer, path string) (status int, body string, err error) {
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		return 0, "", err
	}
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw), err
}

// 서버 두 대에 온 여러 목록 요청이 만료된 토큰을 동시에 써도 GitHub에 갱신은 한 번이고 모두 목록을 받는다.
func TestExpiredGitHubTokenIsRefreshedOnce(t *testing.T) {
	one, gh, octo, _ := connected(t, nil)
	two := startWebServer(t, one.dsn, gh, withClock(one.store.Clock, nil))
	gh.installations[101] = []fakeInstallation{{id: 7, login: "octo", repositories: repositoriesNamed("web")}}
	for round := 1; round <= 2; round++ { // 갱신한 refresh token으로 다시 갱신할 수 있다
		expireTokens(t, one)
		const requests = 16
		statuses, bodies, errs := make([]int, requests), make([]string, requests), make([]error, requests)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range requests {
			wg.Go(func() {
				<-start
				statuses[i], bodies[i], errs[i] = octo.fetch([]*webServer{one, two}[i%2], repositoriesPath(7))
			})
		}
		close(start)
		wg.Wait()
		for i := range requests {
			var got repositoriesResponse
			if errs[i] != nil || statuses[i] != http.StatusOK || json.Unmarshal([]byte(bodies[i]), &got) != nil ||
				len(got.Repositories) != 1 || got.Repositories[0].FullName != "octo/web" {
				t.Fatalf("round %d: request %d = %d %s, %v, want the repository list", round, i, statuses[i], bodies[i], errs[i])
			}
		}
		if n := gh.refreshCount(); n != round {
			t.Fatalf("GitHub received %d refreshes after round %d, want %d", n, round, round)
		}
	}
}

// GitHub가 refresh token을 거절하면 토큰을 지우고 다시 연결하게 한다. 일시적인 오류와 앱 설정 오류는 토큰을 두고,
// GitHub가 돌아오면 임대가 끝나기를 기다리지 않고 바로 갱신된다. 시험의 시계는 멈춰 있어, 임대를 놓지 않았으면
// 임대가 끝나지 않아 다음 요청이 실패한다.
func TestGitHubTokenRefreshFailures(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
			w.WriteHeader(status)
			io.WriteString(w, body+"&error_description="+r.PostFormValue("refresh_token"))
		}
	}
	for _, c := range []struct {
		name   string
		broken http.HandlerFunc
		want   error
	}{
		{"rejected", answer(200, "error=bad_refresh_token"), errGitHubReconnect},
		{"rejected with 400", answer(400, "error=bad_refresh_token"), errGitHubReconnect},
		{"app settings", answer(200, "error=incorrect_client_credentials"), errGitHubUnavailable},
		{"unknown 400", answer(400, "error=something_new"), errGitHubUnavailable},
		{"server error", answer(503, ""), errGitHubUnavailable},
		{"timeout", nil, errGitHubUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, gh, _, id := loggedIn(t, nil)
			failed, broken := srv, c.broken
			const refreshTimeout = 2 * time.Second
			var cancelled <-chan time.Time
			if c.name == "timeout" {
				failed = startWebServerOn(t, srv.store, gh, func(s *Server) { s.refreshTimeout = refreshTimeout })
				broken, cancelled = hang()
			}
			expireTokens(t, srv)
			gh.breakPath(githubTokenPath, broken)
			start := time.Now()
			wantTokenError(t, failed, gh, id, c.want)
			if cancelled != nil {
				wantCancelled(t, cancelled, start, limitBetween(refreshTimeout, tokenRefreshTimeout), "refresh")
			}
			if n := gh.refreshCount(); n != 1 {
				t.Errorf("%d refreshes, want 1", n)
			}
			gh.breakPath(githubTokenPath, nil)

			if c.want == errGitHubReconnect {
				calls := gh.callCount()
				wantTokenError(t, srv, gh, id, errGitHubReconnect)
				if _, err := srv.store.GitHubToken(context.Background(), id); !errors.Is(err, store.ErrNotFound) || gh.callCount() != calls {
					t.Errorf("stored token: %v, %d more calls after the rejection, want no token and no calls", err, gh.callCount()-calls)
				}
				newBrowser(t).login(srv, gh, account(101, "octo")) // 다시 연결하면 쓸 수 있다
			}
			usedToken(t, srv, gh, id, "octo")
			if logs := srv.logs.String(); strings.Contains(logs, "token-for-") {
				t.Errorf("the log contains a token:\n%s", logs)
			}
		})
	}
}

// refreshWaits는 요청이 다른 요청의 토큰 갱신을 기다리기 시작할 때마다 신호를 받는 채널과 서버 설정을 돌려준다.
func refreshWaits() (<-chan struct{}, func(*Server)) {
	waits := make(chan struct{}, 16)
	return waits, func(s *Server) { s.refreshWaitStarted = func() { waits <- struct{}{} } }
}

// awaitRefreshWaits는 요청 n개가 갱신을 기다리기 시작할 때까지 기다린다.
func awaitRefreshWaits(t *testing.T, waits <-chan struct{}, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-waits:
		case <-time.After(10 * time.Second):
			t.Errorf("%d of %d requests started waiting for the refresh", i, n)
			return
		}
	}
}

// 기다리던 갱신이 실패하면 기다린 요청은 GitHub를 다시 부르지 않고 일시적인 오류로 끝난다.
func TestWaitingRequestsDoNotRepeatFailedRefresh(t *testing.T) {
	waits, configure := refreshWaits()
	one, gh, dsn, id := loggedIn(t, configure)
	two := startWebServer(t, dsn, gh, withClock(one.store.Clock, configure))
	expireTokens(t, one)
	started, released := make(chan struct{}), make(chan struct{})
	release := releaseOnce(t, released)
	var once sync.Once
	gh.breakPath(githubTokenPath, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-released
		w.WriteHeader(http.StatusInternalServerError)
	})
	errs := make([]error, 4)
	var wg sync.WaitGroup
	use := func(i int, srv *webServer) <-chan error {
		done := make(chan error, 1)
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var login, used string
			errs[i] = srv.api.withGitHubToken(ctx, id, whoAmI(gh, &login, &used))
			done <- errs[i]
		})
		return done
	}
	awaitStarted(t, started, use(0, one))
	for i := 1; i < len(errs); i++ {
		use(i, []*webServer{one, two}[i%2])
	}
	awaitRefreshWaits(t, waits, len(errs)-1)
	release()
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, errGitHubUnavailable) {
			t.Errorf("request %d = %v, want unavailable", i, err)
		}
	}
	if n := gh.refreshCount(); n != 1 {
		t.Errorf("%d refreshes, want 1", n)
	}
}

// 갱신하던 서버가 죽으면 다른 요청은 자기 기한까지만 기다리고, 임대가 끝나면 다음 요청이 이어받는다.
func TestAbandonedGitHubTokenRefresh(t *testing.T) {
	waits, configure := refreshWaits()
	srv, gh, _, id := loggedIn(t, configure)
	expireTokens(t, srv)
	token, err := srv.store.GitHubToken(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := srv.store.ClaimGitHubTokenRefresh(t.Context(), id, token.AccessToken); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	ctx, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	done := make(chan error, 1)
	go func() {
		var login, used string
		done <- srv.api.withGitHubToken(ctx, id, whoAmI(gh, &login, &used))
	}()
	awaitRefreshWaits(t, waits, 1)
	endRequest() // 기다리던 요청의 기한이 끝났다
	select {
	case err := <-done:
		if !errors.Is(err, errGitHubUnavailable) {
			t.Errorf("waiting for an abandoned refresh = %v, want unavailable", err)
		}
	case <-time.After(stallGuard):
		t.Fatal("the request kept waiting for the abandoned refresh after it ended")
	}
	if n := gh.refreshCount(); n != 0 {
		t.Errorf("%d refreshes while another server held the lease", n)
	}
	srv.store.Clock.(*storetest.Clock).Advance(20 * time.Second)
	usedToken(t, srv, gh, id, "octo")
}

// 갱신하는 동안 브라우저가 요청을 끊어도 새 토큰을 저장한다. 저장하지 못하면 한 번 쓴 refresh token만 남는다.
func TestGitHubTokenRefreshSurvivesDisconnect(t *testing.T) {
	srv, gh, _, id := loggedIn(t, nil)
	expireTokens(t, srv)
	started, release := holdRefresh(t, gh)
	ctx, disconnect := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var login, used string
		done <- srv.api.withGitHubToken(ctx, id, whoAmI(gh, &login, &used))
	}()
	awaitStarted(t, started, done)
	disconnect()
	release()
	if err := <-done; err == nil {
		t.Error("the disconnected request succeeded")
	}
	usedToken(t, srv, gh, id, "octo")
	if n := gh.refreshCount(); n != 1 {
		t.Errorf("%d refreshes, want 1", n)
	}
}

// 갱신하는 동안 새로 로그인하면 갱신의 결과가 성공이든 거절이든 로그인한 토큰이 남고, 기다리던 요청도 그 토큰을 쓴다.
func TestLoginDuringGitHubTokenRefresh(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejected=%t", rejected), func(t *testing.T) {
			srv, gh, _, id := loggedIn(t, nil)
			expireTokens(t, srv)
			started, released := make(chan struct{}), make(chan struct{})
			release := releaseOnce(t, released)
			gh.breakPath(githubTokenPath, func(w http.ResponseWriter, r *http.Request) {
				if r.PostFormValue("grant_type") != "refresh_token" { // 새 로그인은 그대로 처리한다
					gh.breakPath(githubTokenPath, nil)
					gh.handle(w, r)
					return
				}
				close(started)
				<-released
				if rejected {
					gh.mu.Lock()
					clear(gh.refreshTokens)
					gh.mu.Unlock()
				}
				gh.handle(w, r)
			})
			done := make(chan error, 1)
			var login, used string
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				done <- srv.api.withGitHubToken(ctx, id, whoAmI(gh, &login, &used))
			}()
			awaitStarted(t, started, done)
			newBrowser(t).login(srv, gh, account(101, "octo"))
			release()
			if err := <-done; err != nil || login != "octo" || !strings.HasPrefix(used, "user-token-for-login-code-") {
				t.Errorf("the waiting request used %q as %q, %v, want the token of the new login", used, login, err)
			}
			if got := usedToken(t, srv, gh, id, "octo"); got != used {
				t.Errorf("the stored token is %q, want the token of the new login", got)
			}
		})
	}
}

// GitHub가 access token을 거절하면 지우고 다시 연결하게 한다. 그사이 토큰이 바뀌었으면 새 토큰을 쓰고,
// 다른 서버가 갱신하고 있으면 지우지 않고 기다린다.
func TestRejectedGitHubToken(t *testing.T) {
	waits, configure := refreshWaits()
	srv, gh, dsn, id := loggedIn(t, configure)
	other := startWebServer(t, dsn, gh, withClock(srv.store.Clock, nil))

	old := usedToken(t, srv, gh, id, "octo")
	var login, used string
	var refreshDone chan error
	for name, between := range map[string]func(){
		"refreshed": func() { expireTokens(t, srv); usedToken(t, other, gh, id, "octo") },
		"refreshing": func() {
			expireTokens(t, srv)
			started, release := holdRefresh(t, gh)
			refreshDone = make(chan error, 1)
			go func() {
				var login, used string
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				refreshDone <- other.api.withGitHubToken(ctx, id, whoAmI(gh, &login, &used))
			}()
			select {
			case <-started:
				go func() { // 이 서버의 요청이 갱신을 기다리기 시작하면 갱신을 끝낸다
					awaitRefreshWaits(t, waits, 1)
					release()
				}()
			case err := <-refreshDone:
				release()
				t.Fatalf("refreshing request ended before reaching GitHub: %v", err)
			}
		},
		"logged in again": func() { newBrowser(t).login(other, gh, account(101, "octo")) },
	} {
		calls := 0
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := srv.api.withGitHubToken(ctx, id, func(ctx context.Context, token string) error {
			calls++
			if calls == 1 { // 토큰을 읽은 뒤 GitHub가 답하기 전에 바뀌었다
				old = token
				between()
				return github.ErrUnauthorized
			}
			return whoAmI(gh, &login, &used)(ctx, token)
		})
		cancel()
		if refreshDone != nil {
			if err := <-refreshDone; err != nil {
				t.Errorf("refreshing request: %v", err)
			}
			refreshDone = nil
		}
		if err != nil || calls != 2 || login != "octo" || used == old {
			t.Errorf("%s: %d calls, used a new token = %t, %v", name, calls, used != old, err)
		}
	}

	gh.mu.Lock()
	clear(gh.tokens) // 사용자가 GitHub에서 로그인 허용을 철회했다
	gh.mu.Unlock()
	before := gh.callCount()
	wantTokenError(t, srv, gh, id, errGitHubReconnect)
	wantTokenError(t, srv, gh, id, errGitHubReconnect)
	if calls := gh.callCount() - before; calls != 1 {
		t.Errorf("GitHub was called %d times with a revoked token, want once", calls)
	}
}

// 저장한 토큰이 없거나 풀 수 없으면 GitHub를 부르지 않고 다시 연결하게 한다. 풀 수 없는 암호문은 지우지 않아,
// 키가 맞는 서버에서는 그대로 쓴다.
func TestUnreadableGitHubToken(t *testing.T) {
	srv, gh, dsn, id := loggedIn(t, nil)
	otherKey := startWebServer(t, dsn, gh, withClock(srv.store.Clock, func(s *Server) { s.Secrets = testSecrets(t, 2) }))
	newBrowser(t).login(srv, gh, account(202, "other"))
	otherID := userID(t, srv, 202)

	before := gh.callCount()
	wantTokenError(t, otherKey, gh, id, errGitHubReconnect)
	expireTokens(t, srv)
	wantTokenError(t, otherKey, gh, id, errGitHubReconnect)
	if n := gh.callCount() - before; n != 0 {
		t.Errorf("GitHub was called %d times by the server with another key", n)
	}
	usedToken(t, srv, gh, id, "octo")

	// 다른 사용자의 행으로 옮긴 암호문은 풀리지 않는다.
	ctx := context.Background()
	own := storedToken(t, srv, id)
	moved := store.SealedGitHubToken{AccessToken: own.AccessToken, RefreshToken: own.RefreshToken, ExpiresIn: time.Hour}
	if err := srv.store.SaveGitHubToken(ctx, otherID, moved); err != nil {
		t.Fatal(err)
	}
	wantTokenError(t, srv, gh, otherID, errGitHubReconnect)
	storedToken(t, srv, otherID) // 풀지 못한 암호문은 지우지 않는다
	// 이 기능 전에 로그인한 사용자에게는 토큰이 없다.
	if deleted, err := srv.store.DeleteGitHubToken(ctx, id, storedToken(t, srv, id).AccessToken); err != nil || !deleted {
		t.Fatalf("delete the token: %t, %v", deleted, err)
	}
	wantTokenError(t, srv, gh, id, errGitHubReconnect)
}
