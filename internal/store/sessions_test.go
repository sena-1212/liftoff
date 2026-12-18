package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func newSession(t *testing.T, st *store.Store, userID int64) string {
	t.Helper()
	token, err := st.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// 세션은 값으로만 찾을 수 있고 DB에는 해시만 있다. 지운 세션과 모르는 값은 찾지 못한다.
func TestSessionLifecycle(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	user := signIn(t, st, 101, "octo")
	token, other := newSession(t, st, user.ID), newSession(t, st, user.ID)
	if token == other || len(token) != 64 {
		t.Fatalf("tokens %q and %q, want two different 32-byte values", token, other)
	}

	if got, err := st.UserBySession(ctx, token); err != nil || got != user {
		t.Fatalf("user by session = %+v, %v, want %+v", got, err, user)
	}
	var rows string
	if err := st.Pool().QueryRow(ctx, `SELECT string_agg(sessions::text, ' ') FROM sessions`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rows, token) || !strings.Contains(rows, store.HashToken(token)) {
		t.Fatalf("stored sessions = %s, want only the hash of the token", rows)
	}

	for range 2 { // 이미 지운 세션을 다시 지워도 오류가 아니다
		if err := st.DeleteSession(ctx, token); err != nil {
			t.Fatal(err)
		}
	}
	// 해시를 세션 값으로 보내도 맞지 않는다.
	for _, bad := range []string{token, "", store.HashToken(other)} {
		if got, err := st.UserBySession(ctx, bad); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("user by session %q = %+v, %v, want ErrNotFound", bad, got, err)
		}
	}
	if _, err := st.UserBySession(ctx, other); err != nil {
		t.Errorf("the user's other session: %v, want it to keep working", err)
	}
}

// 7일 동안 쓰지 않았거나 로그인한 지 30일이 지난 세션은 끝나고, 정리하면 그것만 지워진다.
func TestSessionExpiry(t *testing.T) {
	st, _ := storetest.New(t)
	clock := storetest.Freeze(st)
	ctx := context.Background()
	user := signIn(t, st, 101, "octo")
	valid := map[string]bool{}
	end := *clock.Now()
	const day = 24 * time.Hour
	for _, c := range []struct {
		age           time.Duration
		active, valid bool
	}{
		{7*day - time.Hour, false, true},
		{7 * day, false, false},
		{30*day - time.Hour, true, true},
		{30 * day, true, false},
	} {
		clock.Set(end.Add(-c.age))
		token := newSession(t, st, user.ID)
		if c.active {
			for range 5 {
				clock.Advance(5 * day)
				if _, err := st.UserBySession(ctx, token); err != nil {
					t.Fatal(err)
				}
			}
		}
		clock.Set(end)
		valid[token] = c.valid
		// 두 번째 조회는 첫 조회가 마지막 사용 시각을 갱신한 뒤에도 결과가 같은지 본다.
		for range 2 {
			if _, err := st.UserBySession(ctx, token); (err == nil) != c.valid || (err != nil && !errors.Is(err, store.ErrNotFound)) {
				t.Errorf("session created %s ago (active=%t): %v, want valid = %t", c.age, c.active, err, c.valid)
			}
		}
	}

	if deleted, err := st.PruneSessions(ctx); err != nil || deleted != 2 {
		t.Fatalf("prune = %d, %v, want 2", deleted, err)
	}
	for token, want := range valid {
		if _, err := st.UserBySession(ctx, token); (err == nil) != want {
			t.Errorf("after pruning: %v, want valid = %t", err, want)
		}
	}
}

// 쓰는 세션은 이어진다. 마지막 사용 시각은 한 시간이 지났을 때만 갱신하고, 로그인한 시각은 바꾸지 않는다.
func TestSessionTouch(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	clock := storetest.Freeze(st)
	start := clock.Now()
	token := newSession(t, st, signIn(t, st, 101, "octo").ID)
	for _, c := range []struct {
		used    time.Duration
		touched bool
	}{
		{59 * time.Minute, false},
		{2 * time.Minute, true},
		{7*24*time.Hour - time.Hour, true},
	} {
		clock.Advance(c.used)
		if _, err := st.UserBySession(ctx, token); err != nil {
			t.Fatal(err)
		}
		var touched, createdKept bool
		if err := st.Pool().QueryRow(ctx, `
			SELECT last_used_at = $1, created_at = $2
			FROM sessions`, clock.Now(), start).Scan(&touched, &createdKept); err != nil {
			t.Fatal(err)
		}
		if touched != c.touched || !createdKept {
			t.Errorf("used %s ago: touched = %t (want %t), created_at kept = %t", c.used, touched, c.touched, createdKept)
		}
	}
}
