package store_test

import (
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
)

// 연결 문자열이 pool_max_conns를 정하지 않으면 8을 쓰고, 정하면 그 값을 쓴다. pgx가 받는 형식(여러 호스트 URL,
// 따옴표로 묶은 키=값)에서도 같다. 연결 없이 설정만 만든다.
func TestPoolMaxConns(t *testing.T) {
	for _, c := range []struct {
		conn string
		want int32
	}{
		{"postgres://u:p@h:5432/db?sslmode=disable", 8},
		{"postgresql://u:p@h:5432/db?sslmode=disable&pool_max_conns=3", 3},
		{"postgres://u:p@primary:5432,standby:5432/db?sslmode=disable&pool_max_conns=3", 3},
		{"postgres://u:p@primary:5432,standby:5432/db?sslmode=disable", 8},
		{"host=h dbname=db sslmode=disable pool_max_conns=3", 3},
		{"host=h dbname=db sslmode=disable application_name='liftoff pool_max_conns=1'", 8},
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
