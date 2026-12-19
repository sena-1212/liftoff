// Package storetest는 테스트마다 독립된 Store를 만든다.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/store"
)

// EnvDatabaseURL은 테스트 DB의 주소를 담는 환경 변수 이름이다.
const EnvDatabaseURL = "LIFTOFF_TEST_DATABASE_URL"

// Run은 패키지의 첫 New에서 만든 원본 DB를 모든 시험이 끝난 뒤 지운다.
func Run(m *testing.M) int {
	code := m.Run()
	if template != "" {
		if err := dropDatabase(os.Getenv(EnvDatabaseURL), template); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return code
}

var (
	template   string
	prepare    sync.Once
	prepareErr error
)

func databaseURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv(EnvDatabaseURL)
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is required in CI", EnvDatabaseURL)
		}
		t.Skipf("%s is not set (run `make test`)", EnvDatabaseURL)
	}
	return base
}

func dropDatabase(base, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
	return err
}

// createDatabase는 직접 생성한 식별자만 SQL에 넣는다.
func createDatabase(ctx context.Context, base, source string) (string, string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", "", err
	}
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		return "", "", err
	}
	defer admin.Close(ctx)
	name := "t_" + rand.Text()[:16]
	name = strings.ToLower(name)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+source); err != nil {
		return "", "", err
	}
	u.Path = "/" + name
	return name, u.String(), nil
}

func prepareTemplate(ctx context.Context, base string) error {
	name, dsn, err := createDatabase(ctx, base, "template0")
	if err != nil {
		return err
	}
	template = name
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.Migrate(ctx)
}

// New는 패키지마다 한 번 마이그레이션한 DB를 복제한다. TestMain에서 Run으로 정리한다.
func New(t *testing.T) (*store.Store, string) {
	t.Helper()
	base := databaseURL(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	prepare.Do(func() { prepareErr = prepareTemplate(ctx, base) })
	if prepareErr != nil {
		t.Fatal(prepareErr)
	}
	name, dsn, err := createDatabase(ctx, base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dropDatabase(base, name); err != nil {
			t.Error(err)
		}
	})
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st, dsn
}

// NewEmpty는 마이그레이션 시험용 빈 스키마를 만든다.
func NewEmpty(t *testing.T) (*store.Store, string) {
	t.Helper()
	base := databaseURL(t)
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
