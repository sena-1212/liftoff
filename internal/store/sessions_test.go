package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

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

// ageSession은 세션을 로그인한 지 created, 마지막으로 쓴 지 used가 지난 것으로 바꾼다.
func ageSession(t *testing.T, st *store.Store, token, created, used string) {
	t.Helper()
	tag, err := st.Pool().Exec(context.Background(), `
		UPDATE sessions SET created_at = now() - $2::text::interval, last_used_at = now() - $3::text::interval
		WHERE token_hash = $1`, store.HashToken(token), created, used)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age session: %v, %v", tag, err)
	}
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
	ctx := context.Background()
	user := signIn(t, st, 101, "octo")
	valid := map[string]bool{}
	for _, c := range []struct {
		created, used string
		valid         bool
	}{
		{"6 days 23 hours", "6 days 23 hours", true},
		{"7 days", "7 days", false},
		{"29 days 23 hours", "1 minute", true},
		{"30 days", "1 minute", false},
	} {
		token := newSession(t, st, user.ID)
		ageSession(t, st, token, c.created, c.used)
		valid[token] = c.valid
		// 두 번째 조회는 첫 조회가 마지막 사용 시각을 갱신한 뒤에도 결과가 같은지 본다.
		for range 2 {
			if _, err := st.UserBySession(ctx, token); (err == nil) != c.valid || (err != nil && !errors.Is(err, store.ErrNotFound)) {
				t.Errorf("session created %s ago and used %s ago: %v, want valid = %t", c.created, c.used, err, c.valid)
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
	token := newSession(t, st, signIn(t, st, 101, "octo").ID)
	for _, c := range []struct {
		used    string
		touched bool
	}{
		{"59 minutes", false},
		{"61 minutes", true},
		{"6 days 23 hours", true},
	} {
		ageSession(t, st, token, "20 days", c.used)
		if _, err := st.UserBySession(ctx, token); err != nil {
			t.Fatal(err)
		}
		var touched, createdKept bool
		if err := st.Pool().QueryRow(ctx, `
			SELECT last_used_at > now() - interval '1 minute', created_at < now() - interval '19 days'
			FROM sessions`).Scan(&touched, &createdKept); err != nil {
			t.Fatal(err)
		}
		if touched != c.touched || !createdKept {
			t.Errorf("used %s ago: touched = %t (want %t), created_at kept = %t", c.used, touched, c.touched, createdKept)
		}
	}
}
