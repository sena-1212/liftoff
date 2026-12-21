package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 서버 여러 대가 빈 DB에서 동시에 시작해도 모두 성공하고, 같은 스키마를 함께 쓴다. 다시 시작해도 성공한다.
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

	// 한 서버가 만든 앱을 다른 서버가 읽는다.
	created, err := stores[0].CreateApp(ctx, newApp("blog"))
	if err != nil {
		t.Fatalf("CreateApp after the concurrent migration: %v", err)
	}
	if got, err := stores[servers-1].AppByName(ctx, "blog"); err != nil || got.ID != created.ID {
		t.Fatalf("AppByName on another server = %+v, %v, want app %d", got, err, created.ID)
	}
	// 이미 마이그레이션한 DB로 다시 시작해도 성공하고 데이터는 남는다.
	if err := stores[1].Migrate(ctx); err != nil {
		t.Fatalf("Migrate again: %v", err)
	}
	if _, err := stores[1].AppByName(ctx, "blog"); err != nil {
		t.Fatalf("AppByName after migrating again: %v", err)
	}
}
