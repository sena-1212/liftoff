package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// show는 연결의 설정 값을 SHOW로 읽는다.
func show(t *testing.T, ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, name string) string {
	t.Helper()
	var v string
	if err := q.QueryRowContext(ctx, "SHOW "+name).Scan(&v); err != nil {
		t.Fatalf("SHOW %s: %v", name, err)
	}
	return v
}

func showPool(t *testing.T, ctx context.Context, st *store.Store, name string) string {
	t.Helper()
	var v string
	if err := st.Pool().QueryRow(ctx, "SHOW "+name).Scan(&v); err != nil {
		t.Fatalf("SHOW %s: %v", name, err)
	}
	return v
}

func openStore(t *testing.T, ctx context.Context, dsn string) *store.Store {
	t.Helper()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// 서버 연결에는 기본 제한 시간 셋이, 마이그레이션 연결에는 그와 다른 값이 걸린다.
func TestConnectionTimeoutDefaults(t *testing.T) {
	st, _ := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for name, want := range map[string]string{
		"statement_timeout":                   "15s",
		"lock_timeout":                        "10s",
		"idle_in_transaction_session_timeout": "1min",
	} {
		if got := showPool(t, ctx, st, name); got != want {
			t.Errorf("server %s = %q, want %q", name, got, want)
		}
	}

	db := st.MigrationDB()
	defer db.Close()
	for name, want := range map[string]string{
		"statement_timeout":                   "1h",
		"lock_timeout":                        "10s",
		"idle_in_transaction_session_timeout": "0",
	} {
		if got := show(t, ctx, db, name); got != want {
			t.Errorf("migration %s = %q, want %q", name, got, want)
		}
	}
}

// 운영팀이 정한 값은 그대로 둔다. 연결 문자열의 같은 이름 설정도, options=-c로 정한 값(연결 직후 0이 아닌 값)도
// 서버 연결과 마이그레이션 연결 모두 그 값을 쓴다. ALTER ROLE/DATABASE ... SET으로 정한 값도 options와 같은 경로
// (0이 아니면 두기)를 지난다.
func TestConnectionTimeoutFromDatabaseURLWins(t *testing.T) {
	for _, c := range []struct {
		name, suffix, want string
	}{
		{"parameter", "&statement_timeout=3s", "3s"},
		// pgx는 URL의 +를 공백으로 풀지 않으므로 %20으로 적는다.
		{"options", "&options=-c%20statement_timeout%3D5s", "5s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, dsn := storetest.NewEmpty(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			st := openStore(t, ctx, dsn+c.suffix)

			if got := showPool(t, ctx, st, "statement_timeout"); got != c.want {
				t.Errorf("server statement_timeout = %q, want %s", got, c.want)
			}
			if got := showPool(t, ctx, st, "lock_timeout"); got != "10s" {
				t.Errorf("server lock_timeout = %q, want 10s", got)
			}
			db := st.MigrationDB()
			defer db.Close()
			if got := show(t, ctx, db, "statement_timeout"); got != c.want {
				t.Errorf("migration statement_timeout = %q, want %s", got, c.want)
			}
		})
	}
}
