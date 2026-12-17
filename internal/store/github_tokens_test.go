package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func sealed(name string, expiresIn time.Duration) store.SealedGitHubToken {
	return store.SealedGitHubToken{AccessToken: []byte("access-" + name), RefreshToken: []byte("refresh-" + name), ExpiresIn: expiresIn}
}

func saveGitHubToken(t *testing.T, st *store.Store, userID int64, token store.SealedGitHubToken) {
	t.Helper()
	if err := st.SaveGitHubToken(context.Background(), userID, token); err != nil {
		t.Fatal(err)
	}
}

// wantGitHubToken은 저장된 토큰이 name의 토큰이고 상태가 맞는지 본다. name이 비어 있으면 토큰이 없어야 한다.
func wantGitHubToken(t *testing.T, st *store.Store, userID int64, name string, needsRefresh, refreshing bool) {
	t.Helper()
	got, err := st.GitHubToken(context.Background(), userID)
	if name == "" {
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("token = %s, %v, want ErrNotFound", got.AccessToken, err)
		}
		return
	}
	if err != nil || string(got.AccessToken) != "access-"+name || string(got.RefreshToken) != "refresh-"+name ||
		got.NeedsRefresh != needsRefresh || got.Refreshing != refreshing {
		t.Fatalf("token = %s, %s, needs refresh = %t, refreshing = %t, %v, want %s, %t, %t",
			got.AccessToken, got.RefreshToken, got.NeedsRefresh, got.Refreshing, err, name, needsRefresh, refreshing)
	}
}

// change는 토큰을 바꾸는 호출이 want대로 되었는지 본다.
func change(t *testing.T, what string, want bool) func(bool, error) {
	t.Helper()
	return func(got bool, err error) {
		t.Helper()
		if err != nil || got != want {
			t.Fatalf("%s = %t, %v, want %t", what, got, err, want)
		}
	}
}

// 사용자마다 토큰은 하나이고 다시 저장하면 바뀐다. 만료 1분 전부터 갱신할 토큰으로 본다.
func TestGitHubTokenExpiry(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	user, other := signIn(t, st, 101, "octo").ID, signIn(t, st, 102, "other").ID
	wantGitHubToken(t, st, user, "", false, false)

	saveGitHubToken(t, st, user, sealed("long", 8*time.Hour))
	saveGitHubToken(t, st, other, sealed("other", 8*time.Hour))
	wantGitHubToken(t, st, user, "long", false, false)
	for _, c := range []struct {
		name         string
		expiresIn    time.Duration
		needsRefresh bool
	}{{"70s", 70 * time.Second, false}, {"55s", 55 * time.Second, true}, {"expired", -time.Hour, true}} {
		saveGitHubToken(t, st, user, sealed(c.name, c.expiresIn))
		wantGitHubToken(t, st, user, c.name, c.needsRefresh, false)
	}
	wantGitHubToken(t, st, other, "other", false, false)

	// 만료되지 않는 토큰은 갱신하지 않는다. 앞 토큰의 만료 시각과 refresh token이 남지 않는다.
	saveGitHubToken(t, st, user, store.SealedGitHubToken{AccessToken: []byte("forever")})
	if got, err := st.GitHubToken(ctx, user); err != nil || string(got.AccessToken) != "forever" || got.RefreshToken != nil || got.NeedsRefresh {
		t.Fatalf("a token without expiry = %+v, %v", got, err)
	}
}

// 서버 여러 대가 동시에 차례를 잡으면 하나만 잡는다. 임대가 지나거나 차례를 놓으면 다시 잡힌다.
func TestClaimGitHubTokenRefresh(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := context.Background()
	two, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(two.Close)
	user := signIn(t, st, 101, "octo").ID
	old := sealed("old", -time.Minute)
	saveGitHubToken(t, st, user, old)

	claimAll := func() (claimed int) {
		t.Helper()
		const callers = 8
		var wg sync.WaitGroup
		results, errs := make([]bool, callers), make([]error, callers)
		start := make(chan struct{})
		for i := range callers {
			wg.Go(func() {
				<-start
				results[i], errs[i] = []*store.Store{st, two}[i%2].ClaimGitHubTokenRefresh(ctx, user, old.AccessToken)
			})
		}
		close(start)
		wg.Wait()
		for i := range callers {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			if results[i] {
				claimed++
			}
		}
		return claimed
	}
	if n := claimAll(); n != 1 {
		t.Fatalf("%d callers claimed the refresh, want 1", n)
	}
	wantGitHubToken(t, two, user, "old", true, true)
	if n := claimAll(); n != 0 {
		t.Fatalf("%d callers claimed a refresh in progress", n)
	}

	var lease float64
	if err := st.Pool().QueryRow(ctx, `SELECT extract(epoch FROM refreshing_until - now())::float8 FROM github_tokens`).Scan(&lease); err != nil || lease < 15 || lease > 20 {
		t.Fatalf("the lease ends in %.1fs, %v, want 20s", lease, err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE github_tokens SET refreshing_until = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	wantGitHubToken(t, st, user, "old", true, false)
	if n := claimAll(); n != 1 {
		t.Fatalf("%d callers claimed the refresh after the lease ended, want 1", n)
	}

	change(t, "release", true)(st.ReleaseGitHubTokenRefresh(ctx, user, old.AccessToken))
	wantGitHubToken(t, st, user, "old", true, false)
	if n := claimAll(); n != 1 {
		t.Fatalf("%d callers claimed the refresh after it was released, want 1", n)
	}
}

// 갱신한 토큰으로 바꾸면 차례가 끝난다. 갱신하는 동안 새로 로그인했으면 옛 토큰을 읽은 호출은 새 토큰을 건드리지 못한다.
func TestGitHubTokenChangesKeepNewLogin(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	user := signIn(t, st, 101, "octo").ID
	old, refreshed, login := sealed("old", -time.Minute), sealed("refreshed", 8*time.Hour), sealed("login", -time.Minute)

	saveGitHubToken(t, st, user, old)
	change(t, "claim", true)(st.ClaimGitHubTokenRefresh(ctx, user, old.AccessToken))
	change(t, "replace", true)(st.ReplaceGitHubToken(ctx, user, old.AccessToken, refreshed))
	wantGitHubToken(t, st, user, "refreshed", false, false)

	saveGitHubToken(t, st, user, old)
	change(t, "claim", true)(st.ClaimGitHubTokenRefresh(ctx, user, old.AccessToken))
	saveGitHubToken(t, st, user, login)
	wantGitHubToken(t, st, user, "login", true, false) // 새 토큰에는 앞의 임대가 남지 않는다
	change(t, "replace after a login", false)(st.ReplaceGitHubToken(ctx, user, old.AccessToken, refreshed))
	change(t, "claim after a login", false)(st.ClaimGitHubTokenRefresh(ctx, user, old.AccessToken))
	change(t, "delete after a login", false)(st.DeleteGitHubToken(ctx, user, old.AccessToken))
	change(t, "delete of the rejected refresh after a login", false)(st.DeleteUnrefreshableGitHubToken(ctx, user, old.AccessToken))
	change(t, "claim of the new token", true)(st.ClaimGitHubTokenRefresh(ctx, user, login.AccessToken))
	change(t, "release after a login", false)(st.ReleaseGitHubTokenRefresh(ctx, user, old.AccessToken))
	wantGitHubToken(t, st, user, "login", true, true)
}

// GitHub가 거절한 토큰을 지운다. 다른 서버가 갱신하고 있으면 옛 토큰의 거절로는 지우지 않고, 차례를 잡은 서버만 지운다.
func TestDeleteGitHubToken(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	user, other := signIn(t, st, 101, "octo").ID, signIn(t, st, 102, "other").ID
	token := sealed("old", -time.Minute)
	saveGitHubToken(t, st, user, token)
	saveGitHubToken(t, st, other, token)

	change(t, "claim", true)(st.ClaimGitHubTokenRefresh(ctx, user, token.AccessToken))
	change(t, "delete during a refresh", false)(st.DeleteGitHubToken(ctx, user, token.AccessToken))
	change(t, "delete by the refreshing server", true)(st.DeleteUnrefreshableGitHubToken(ctx, user, token.AccessToken))
	wantGitHubToken(t, st, user, "", false, false)

	saveGitHubToken(t, st, user, token)
	change(t, "delete", true)(st.DeleteGitHubToken(ctx, user, token.AccessToken))
	wantGitHubToken(t, st, user, "", false, false)
	wantGitHubToken(t, st, other, "old", true, false)
}
