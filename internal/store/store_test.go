package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func newApp(name string) store.NewApp {
	return store.NewApp{
		Name:       name,
		RepoURL:    "https://example.com/o/" + name + ".git",
		RepoKey:    "https://example.com/o/" + name,
		Branch:     "main",
		HealthPath: "/up",
		Port:       80,
	}
}

func TestCreateApp(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()

	app, err := st.CreateApp(ctx, newApp("blog"))
	if err != nil {
		t.Fatal(err)
	}
	if app.ID == 0 || app.Name != "blog" || app.ServingDeploymentID != nil || app.ProxyMismatch {
		t.Fatalf("unexpected app: %+v", app)
	}
	if _, err := st.CreateApp(ctx, newApp("blog")); !errors.Is(err, store.ErrAppNameTaken) {
		t.Fatalf("second CreateApp error = %v, want ErrAppNameTaken", err)
	}
	got, err := st.AppByName(ctx, "blog")
	if err != nil || got.ID != app.ID {
		t.Fatalf("AppByName = %+v, %v", got, err)
	}
	if _, err := st.AppByName(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("AppByName(nope) error = %v, want ErrNotFound", err)
	}
}

func TestMigrateTwice(t *testing.T) {
	st, _ := storetest.New(t) // 이미 한 번 적용됐다
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = st.Migrate(context.Background())
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("Migrate: %v", err)
		}
	}
}

func TestCreateAutoDeployments(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	blog, err := st.CreateApp(ctx, newApp("blog"))
	if err != nil {
		t.Fatal(err)
	}
	// 같은 저장소와 브랜치를 등록한 두 번째 앱
	mirror := newApp("mirror")
	mirror.RepoURL, mirror.RepoKey = blog.RepoURL, blog.RepoKey
	if _, err := st.CreateApp(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	push := store.Push{DeliveryID: "d-1", RepoKey: blog.RepoKey, Branch: "main", CommitSHA: "abc123"}

	created, err := st.CreateAutoDeployments(ctx, push)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 {
		t.Fatalf("created %d deployments, want 2", len(created))
	}
	for _, d := range created {
		if d.Kind != store.KindAuto || d.Status != store.StatusQueued || d.CommitSHA != "abc123" ||
			d.DeliveryID == nil || *d.DeliveryID != "d-1" {
			t.Fatalf("unexpected deployment: %+v", d)
		}
	}

	if _, err := st.CreateAutoDeployments(ctx, push); !errors.Is(err, store.ErrDuplicateDelivery) {
		t.Fatalf("redelivery error = %v, want ErrDuplicateDelivery", err)
	}

	other := store.Push{DeliveryID: "d-2", RepoKey: blog.RepoKey, Branch: "main", CommitSHA: "def"}
	if got, err := st.CreateAutoDeployments(ctx, other); err != nil || len(got) != 2 {
		t.Fatalf("second delivery: %v, %v", got, err)
	}

	list, err := st.ListDeployments(ctx, blog.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID <= list[1].ID {
		t.Fatalf("ListDeployments not newest-first: %+v", list)
	}
	older, err := st.ListDeployments(ctx, blog.ID, list[0].ID, 50)
	if err != nil || len(older) != 1 || older[0].ID != list[1].ID {
		t.Fatalf("ListDeployments(before) = %+v, %v", older, err)
	}
	if limited, err := st.ListDeployments(ctx, blog.ID, 0, 1); err != nil || len(limited) != 1 {
		t.Fatalf("ListDeployments(limit 1) = %+v, %v", limited, err)
	}
	// 32비트를 넘는 커서도 오류 없이 처리한다.
	if big, err := st.ListDeployments(ctx, blog.ID, 1<<40, 50); err != nil || len(big) != 2 {
		t.Fatalf("ListDeployments(before 1<<40) = %+v, %v", big, err)
	}
	// History는 같은 목록을 서비스 중 표시와 함께 준다.
	history, err := st.History(ctx, blog.ID, list[0].ID, 50)
	if err != nil || len(history.Deployments) != 1 || history.Deployments[0].ID != list[1].ID ||
		history.ServingID != nil || history.ProxyMismatch {
		t.Fatalf("History = %+v, %v", history, err)
	}
}

// 같은 전달 ID가 여러 서버에 동시에 도착해도 배포는 한 번만 만들어진다.
func TestCreateAutoDeploymentsConcurrentSameDelivery(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	app, err := st.CreateApp(ctx, newApp("blog"))
	if err != nil {
		t.Fatal(err)
	}
	push := store.Push{DeliveryID: "same", RepoKey: app.RepoKey, Branch: "main", CommitSHA: "abc"}

	const n = 16
	var wg sync.WaitGroup
	results := make([]error, n)
	counts := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created, err := st.CreateAutoDeployments(ctx, push)
			results[i], counts[i] = err, len(created)
		}()
	}
	wg.Wait()

	accepted := 0
	for i, err := range results {
		switch {
		case err == nil && counts[i] == 1:
			accepted++
		case errors.Is(err, store.ErrDuplicateDelivery):
		default:
			t.Fatalf("goroutine %d: %d created, error %v", i, counts[i], err)
		}
	}
	if accepted != 1 {
		t.Fatalf("%d goroutines created deployments, want 1", accepted)
	}
	list, err := st.ListDeployments(ctx, app.ID, 0, 50)
	if err != nil || len(list) != 1 {
		t.Fatalf("history has %d records (%v), want 1", len(list), err)
	}
}

// 에이전트 토큰은 해시로만 저장되고, 다시 발급하면 예전 토큰은 쓸 수 없다.
func TestMachineTokens(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()

	if _, err := st.MachineByToken(ctx, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("empty token: %v, want ErrNotFound", err)
	}
	first, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.IssueMachineToken(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}
	defaultID, err := st.MachineByToken(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := st.MachineByToken(ctx, other)
	if err != nil || otherID == defaultID {
		t.Fatalf("second machine = %d, %v; default machine = %d", otherID, err, defaultID)
	}
	var stored string
	if err := st.Pool().QueryRow(ctx, `SELECT token_hash FROM machines WHERE id = $1`, defaultID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == first || stored != store.HashToken(first) {
		t.Fatalf("stored value %q is not the hash of the token", stored)
	}

	second, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MachineByToken(ctx, first); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old token after reissue: %v, want ErrNotFound", err)
	}
	if id, err := st.MachineByToken(ctx, second); err != nil || id != defaultID {
		t.Fatalf("new token = machine %d, %v; want %d", id, err, defaultID)
	}
}
