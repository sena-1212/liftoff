package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// 끝나지 못한 실행이 남긴 오래된 시험 DB만 지운다. 방금 만든 DB(함께 도는 다른 패키지의 것)는 남긴다.
func TestDropStaleKeepsRecentDatabases(t *testing.T) {
	base := databaseURL(t)
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) }) // 아래 정리보다 나중에 닫힌다
	now := time.Now()
	stale, recent := databaseName(now.Add(-staleAfter-time.Minute)), databaseName(now)
	for _, name := range []string{stale, recent} {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE template0"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		})
	}
	if err := dropStale(ctx, base, now); err != nil {
		t.Fatal(err)
	}
	exists := func(name string) bool {
		var found bool
		if err := admin.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if exists(stale) || !exists(recent) {
		t.Fatalf("stale exists = %t, recent exists = %t; want only the stale database dropped", exists(stale), exists(recent))
	}
}
