package store_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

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

// withParam은 접속 주소에 시작 파라미터를 더한다.
func withParam(t *testing.T, dsn, name, value string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set(name, value)
	u.RawQuery = q.Encode()
	return u.String()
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

// 연결 문자열에 같은 이름의 설정이 있으면 서버 연결과 마이그레이션 연결 모두 그 값을 쓴다.
func TestConnectionTimeoutFromDatabaseURLWins(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st := openStore(t, ctx, withParam(t, dsn, "statement_timeout", "3s"))

	if got := showPool(t, ctx, st, "statement_timeout"); got != "3s" {
		t.Errorf("server statement_timeout = %q, want 3s", got)
	}
	if got := showPool(t, ctx, st, "lock_timeout"); got != "10s" {
		t.Errorf("server lock_timeout = %q, want 10s", got)
	}
	db := st.MigrationDB()
	defer db.Close()
	if got := show(t, ctx, db, "statement_timeout"); got != "3s" {
		t.Errorf("migration statement_timeout = %q, want 3s", got)
	}
}

// 연결 문자열의 options=-c로 정한 값(연결 직후 0이 아닌 값)은 그대로 둔다.
// ALTER ROLE/DATABASE ... SET으로 정한 값도 같은 경로(0이 아니면 두기)를 지난다.
func TestConnectionTimeoutFromOptionsWins(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// pgx는 URL의 +를 공백으로 풀지 않으므로 %20으로 적는다.
	st := openStore(t, ctx, dsn+"&options=-c%20statement_timeout%3D5s")

	if got := showPool(t, ctx, st, "statement_timeout"); got != "5s" {
		t.Errorf("server statement_timeout = %q, want 5s", got)
	}
	if got := showPool(t, ctx, st, "lock_timeout"); got != "10s" {
		t.Errorf("server lock_timeout = %q, want 10s", got)
	}
	db := st.MigrationDB()
	defer db.Close()
	if got := show(t, ctx, db, "statement_timeout"); got != "5s" {
		t.Errorf("migration statement_timeout = %q, want 5s", got)
	}
}

// isCode는 err가 SQLSTATE code의 PostgreSQL 오류인지 본다.
func isCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// 제한 시간보다 긴 쿼리는 끊기고, 트랜잭션을 연 채 제한 시간보다 오래 쉬면 연결이 끊긴다.
func TestConnectionTimeoutsCancel(t *testing.T) {
	store.SetTimeouts(t,
		map[string]string{"statement_timeout": "200ms", "lock_timeout": "100ms", "idle_in_transaction_session_timeout": "300ms"},
		map[string]string{"statement_timeout": "2s", "lock_timeout": "100ms"})
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st := openStore(t, ctx, dsn)

	// 57014: query_canceled(statement_timeout)
	if _, err := st.Pool().Exec(ctx, `SELECT pg_sleep(1)`); !isCode(err, "57014") {
		t.Fatalf("server pg_sleep(1) error = %v, want statement timeout", err)
	}

	db := st.MigrationDB()
	defer db.Close()
	if _, err := db.ExecContext(ctx, `SELECT pg_sleep(0.5)`); err != nil {
		t.Fatalf("migration pg_sleep(0.5): %v (server timeout must not apply)", err)
	}
	if _, err := db.ExecContext(ctx, `SELECT pg_sleep(3)`); !isCode(err, "57014") {
		t.Fatalf("migration pg_sleep(3) error = %v, want statement timeout", err)
	}

	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if _, err := tx.Exec(ctx, `SELECT 1`); err == nil {
		t.Fatal("query after idle_in_transaction_session_timeout succeeded, want connection terminated")
	}
}
