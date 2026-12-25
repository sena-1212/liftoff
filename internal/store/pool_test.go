package store_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// Open이 연 풀은 연결 문자열이 정하지 않은 값에 기본값(연결 5개, ping 제한 2초)을 쓰고, 정한 값은 그대로 쓴다.
func TestOpenAppliesPoolSettings(t *testing.T) {
	_, dsn := storetest.New(t)
	for _, c := range []struct {
		params   map[string]string
		maxConns int32
		ping     time.Duration
	}{
		{nil, 5, 2 * time.Second},
		{map[string]string{"pool_max_conns": "3", "pool_ping_timeout": "700ms"}, 3, 700 * time.Millisecond},
	} {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		for k, v := range c.params {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
		st, err := store.Open(context.Background(), u.String())
		if err != nil {
			t.Fatalf("Open with %v: %v", c.params, err)
		}
		cfg := st.Pool().Config()
		st.Close()
		if cfg.MaxConns != c.maxConns || cfg.PingTimeout != c.ping {
			t.Errorf("Open with %v: max conns %d, ping timeout %s; want %d and %s", c.params, cfg.MaxConns, cfg.PingTimeout, c.maxConns, c.ping)
		}
	}
}

// 연결 문자열이 pool_max_conns를 정하지 않으면 5를 쓰고, 정하면 그 값을 쓴다. pgx가 받는 형식(여러 호스트 URL,
// 따옴표로 묶은 키=값)에서도 같다. 연결 없이 설정만 만든다.
func TestPoolMaxConns(t *testing.T) {
	for _, c := range []struct {
		conn string
		want int32
	}{
		{"postgres://u:p@h:5432/db?sslmode=disable", 5},
		{"postgresql://u:p@h:5432/db?sslmode=disable&pool_max_conns=3", 3},
		{"postgres://u:p@primary:5432,standby:5432/db?sslmode=disable&pool_max_conns=3", 3},
		{"postgres://u:p@primary:5432,standby:5432/db?sslmode=disable", 5},
		{"host=h dbname=db sslmode=disable pool_max_conns=3", 3},
		{"host=h dbname=db sslmode=disable application_name='liftoff pool_max_conns=1'", 5},
	} {
		cfg, err := store.PoolConfig(c.conn)
		if err != nil {
			t.Errorf("PoolConfig(%q): %v", c.conn, err)
			continue
		}
		if cfg.MaxConns != c.want {
			t.Errorf("PoolConfig(%q).MaxConns = %d, want %d", c.conn, cfg.MaxConns, c.want)
		}
	}
}

// 연결 문자열이 pool_ping_timeout을 정하지 않으면 2초를 쓰고, 정하면 그 값(제한 없음인 0 포함)을 쓴다.
func TestPoolPingTimeout(t *testing.T) {
	for _, c := range []struct {
		conn string
		want time.Duration
	}{
		{"postgres://u:p@h:5432/db?sslmode=disable", 2 * time.Second},
		{"postgres://u:p@h:5432/db?sslmode=disable&pool_ping_timeout=700ms", 700 * time.Millisecond},
		{"host=h dbname=db sslmode=disable pool_ping_timeout=0s", 0},
	} {
		cfg, err := store.PoolConfig(c.conn)
		if err != nil {
			t.Errorf("PoolConfig(%q): %v", c.conn, err)
			continue
		}
		if cfg.PingTimeout != c.want {
			t.Errorf("PoolConfig(%q).PingTimeout = %s, want %s", c.conn, cfg.PingTimeout, c.want)
		}
	}
}

// 쉬는 사이 DB가 끊은 연결은 새 연결로 바꿔 요청이 실패하지 않는다. 폴링도 오래 쉰 연결이면 같다.
func TestClosedIdleConnectionIsReplaced(t *testing.T) {
	for name, c := range map[string]struct {
		ctx  func(context.Context) context.Context
		idle time.Duration
	}{
		"request": {func(ctx context.Context) context.Context { return ctx }, 1500 * time.Millisecond},
		"poll":    {store.PollContext, 6500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, dsn := storetest.New(t)
			st, err := store.Open(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var pid int
			if err := st.Pool().QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := admin.Pool().Exec(t.Context(), `SELECT pg_terminate_backend($1)`, pid); err != nil {
				t.Fatal(err)
			}
			time.Sleep(c.idle)
			if _, err := st.Pool().Exec(c.ctx(t.Context()), `SELECT 1`); err != nil {
				t.Errorf("after %s idle: %v", c.idle, err)
			}
		})
	}
}

// 연결 문자열이 jit을 정하지 않으면 끄고, 정하면 그 값을 쓴다.
func TestPoolJIT(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ set, want string }{{"", "off"}, {"on", "on"}} {
		q := u.Query()
		if c.set != "" {
			q.Set("jit", c.set)
		}
		u.RawQuery = q.Encode()
		st, err := store.Open(t.Context(), u.String())
		if err != nil {
			t.Fatal(err)
		}
		var got string
		err = st.Pool().QueryRow(t.Context(), "SHOW jit").Scan(&got)
		st.Close()
		if err != nil || got != c.want {
			t.Errorf("jit with %q in the connection string = %q, %v; want %q", c.set, got, err, c.want)
		}
	}
}
