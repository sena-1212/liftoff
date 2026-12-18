package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 맞는 앱이 없던 전달도 받은 것으로 남는다. 그 뒤에 앱을 등록하고 같은 전달을 다시 보내도 배포를 만들지 않는다.
func TestRedeliveryAfterAppRegistration(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	in := newApp("blog")
	push := store.Push{DeliveryID: "d-early", RepoKey: in.RepoKey, Branch: in.Branch, CommitSHA: "abc"}

	if got, err := st.CreateAutoDeployments(ctx, push); err != nil || len(got) != 0 {
		t.Fatalf("delivery before registration: %v, %v", got, err)
	}
	app, err := st.CreateApp(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAutoDeployments(ctx, push); !errors.Is(err, store.ErrDuplicateDelivery) {
		t.Fatalf("redelivery after registration: error = %v, want ErrDuplicateDelivery", err)
	}
	if list, err := st.ListDeployments(ctx, app.ID, 0, 50); err != nil || len(list) != 0 {
		t.Fatalf("deployments after redelivery = %+v, %v, want none", list, err)
	}

	// 새 전달 ID로 온 push는 배포를 만든다.
	push.DeliveryID = "d-later"
	if got, err := st.CreateAutoDeployments(ctx, push); err != nil || len(got) != 1 {
		t.Fatalf("new delivery after registration: %v, %v", got, err)
	}
}

// 보관 기간이 지난 전달 ID만 지운다. 기간 안의 전달은 다시 와도 여전히 중복으로 본다.
func TestPruneDeliveries(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	clock := storetest.Freeze(st)
	if _, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: "d-old"}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Hour)
	if _, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: "d-recent"}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(store.DeliveryRetention - time.Hour)

	if deleted, ran, err := st.PruneDeliveries(ctx, store.DeliveryRetention); err != nil || !ran || deleted != 1 {
		t.Fatalf("prune = %d, %v, %v, want 1, true, nil", deleted, ran, err)
	}
	var left string
	if err := st.Pool().QueryRow(ctx,
		`SELECT string_agg(delivery_id, ',') FROM webhook_deliveries`).Scan(&left); err != nil || left != "d-recent" {
		t.Fatalf("left = %q, %v, want d-recent", left, err)
	}
	push := store.Push{DeliveryID: "d-recent", RepoKey: "github.com/x/y", Branch: "main", CommitSHA: "abc"}
	if _, err := st.CreateAutoDeployments(ctx, push); !errors.Is(err, store.ErrDuplicateDelivery) {
		t.Fatalf("redelivery within retention: error = %v, want ErrDuplicateDelivery", err)
	}
}

// 다른 서버가 지우는 중이면 기다리지 않고 건너뛴다. 그 서버의 트랜잭션이 끝나면 다시 지울 수 있다.
func TestPruneDeliveriesSkipsWhileAnotherServerPrunes(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	clock := storetest.Freeze(st)
	if _, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: "d-old"}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(store.DeliveryRetention + time.Hour)
	other, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	if _, err := other.Exec(ctx,
		`SELECT pg_advisory_xact_lock('webhook_deliveries'::regclass::oid::bigint)`); err != nil {
		t.Fatal(err)
	}

	if deleted, ran, err := st.PruneDeliveries(ctx, store.DeliveryRetention); err != nil || ran || deleted != 0 {
		t.Fatalf("prune while locked = %d, %v, %v, want 0, false, nil", deleted, ran, err)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if deleted, ran, err := st.PruneDeliveries(ctx, store.DeliveryRetention); err != nil || !ran || deleted != 1 {
		t.Fatalf("prune after unlock = %d, %v, %v, want 1, true, nil", deleted, ran, err)
	}
}
