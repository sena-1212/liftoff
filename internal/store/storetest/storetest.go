// Package storetest는 테스트마다 빈 스키마를 가진 Store를 만든다.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/store"
)

// EnvDatabaseURL은 테스트 DB의 주소를 담는 환경 변수 이름이다.
const EnvDatabaseURL = "LIFTOFF_TEST_DATABASE_URL"

// New는 테스트 전용 스키마를 만들어 마이그레이션을 적용한 Store와 그 접속 주소를 돌려준다.
// 스키마는 테스트가 끝나면 지운다. 환경 변수가 없으면 테스트를 건너뛰고, CI에서는 실패시킨다.
func New(t *testing.T) (*store.Store, string) {
	t.Helper()
	s, dsn := NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s, dsn
}

// NewEmpty는 New와 같지만 마이그레이션을 적용하지 않은 빈 스키마를 돌려준다.
func NewEmpty(t *testing.T) (*store.Store, string) {
	t.Helper()
	base := os.Getenv(EnvDatabaseURL)
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is required in CI", EnvDatabaseURL)
		}
		t.Skipf("%s is not set (run `make test`)", EnvDatabaseURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	schema := "t_" + hex.EncodeToString(suffix)

	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, base)
		if err != nil {
			t.Logf("drop schema %s: %v", schema, err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Logf("drop schema %s: %v", schema, err)
		}
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse %s: %v", EnvDatabaseURL, err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	dsn := u.String()

	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, dsn
}
