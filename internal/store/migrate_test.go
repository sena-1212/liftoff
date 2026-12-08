package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 서버 여러 대가 빈 DB에서 동시에 시작해도 모두 성공하고 마이그레이션은 한 번만 기록된다.
// 결과만 확인한다: goose가 버전 테이블 생성을 따로 재시도하므로, 이 시험은 세션 잠금을 빼도 통과할 수 있다.
func TestMigrateConcurrentFirstRun(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute) // DB가 멈춰도 시험이 끝나게 한다
	defer cancel()
	const servers = 4
	stores := make([]*store.Store, servers)
	for i := range stores {
		st, err := store.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		stores[i] = st
	}

	var wg sync.WaitGroup
	errs := make([]error, servers)
	start := make(chan struct{})
	for i, st := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = st.Migrate(ctx)
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Migrate on server %d: %v", i, err)
		}
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var applied int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM goose_db_version WHERE version_id = 1`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Fatalf("migration 1 recorded %d times, want once", applied)
	}
}
