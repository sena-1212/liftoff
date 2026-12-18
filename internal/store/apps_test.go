package store_test

import (
	"context"
	"github.com/sena-1212/liftoff/internal/store"
	"testing"

	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 등록한 주소와 정규화한 키는 서로 다른 열에 그대로 저장된다.
func TestCreateAppStoresRepoURLAndKey(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	in := newApp("blog")
	if _, err := st.CreateApp(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := st.AppByName(ctx, "blog")
	if err != nil {
		t.Fatal(err)
	}
	if got.RepoURL != in.RepoURL || got.RepoKey != in.RepoKey || got.RepoURL == got.RepoKey {
		t.Fatalf("stored url %q, key %q, want url %q, key %q", got.RepoURL, got.RepoKey, in.RepoURL, in.RepoKey)
	}
}

func TestUserAppConcurrency(t *testing.T) {
	for _, same := range []bool{true, false} {
		st, dsn := storetest.New(t)
		ctx := t.Context()
		other, err := store.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		u, err := st.SignInUser(ctx, 1, "user", "")
		if err != nil {
			t.Fatal(err)
		}
		errs := make(chan error, 2)
		names := []string{"one", "two"}
		limit, want := 1, store.ErrAppLimit
		if same {
			names[1] = "one"
			limit, want = 2, store.ErrAppNameTaken
		}
		for i, s := range []*store.Store{st, other} {
			go func() {
				_, err := s.CreateUserApp(ctx, store.UserApp{NewApp: newApp(names[i]), OwnerID: u.ID, RepoID: 5, InstallationID: 7, FullName: "o/r"}, "a", limit)
				errs <- err
			}()
		}
		a, b := <-errs, <-errs
		if a == nil {
			a, b = b, a
		}
		if a != want || b != nil {
			t.Fatalf("%v %v", a, b)
		}
	}
}

func TestUserAppAccessAndPush(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	u, err := st.SignInUser(ctx, 1, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	op, err := st.CreateApp(ctx, newApp("op"))
	if err != nil {
		t.Fatal(err)
	}
	in := newApp("mine")
	in.RepoKey = op.RepoKey
	a, err := st.CreateUserApp(ctx, store.UserApp{NewApp: in, OwnerID: u.ID, RepoID: 5, InstallationID: 7, FullName: "o/r"}, "a", 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id            int64
		key, delivery string
		want          int64
	}{{0, op.RepoKey, "one", op.ID}, {5, "new", "two", a.ID}, {6, op.RepoKey, "three", 0}} {
		ds, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: tc.delivery, RepoID: tc.id, RepoKey: tc.key, Branch: "main", CommitSHA: tc.delivery})
		if err != nil || tc.want == 0 && len(ds) != 0 || tc.want != 0 && (len(ds) != 1 || ds[0].AppID != tc.want) {
			t.Fatalf("%v %v", ds, err)
		}
	}
	if err = st.RequestAccessCheck(ctx, 7, nil); err != nil {
		t.Fatal(err)
	}
	old, err := st.ClaimAccessCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.ClaimAccessCheck(ctx); err != store.ErrNotFound {
		t.Fatal(err)
	}
	if err = st.RequestAccessCheck(ctx, 0, []int64{5}); err != nil {
		t.Fatal(err)
	}
	newer := old
	newer.Requested = nil
	newer.Started = newer.Started.Add(1000000)
	newer.FullName = "o/new"
	if err = st.SaveAccess(ctx, newer, ""); err != nil {
		t.Fatal(err)
	}
	if err = st.SaveAccess(ctx, old, "lost"); err != nil {
		t.Fatal(err)
	}
	c, err := st.ClaimAccessCheck(ctx)
	if err != nil || c.FullName != "o/new" {
		t.Fatalf("%+v %v", c, err)
	}
	got, err := st.UserAppByName(ctx, u.ID, a.Name)
	if err != nil || got.AccessLostReason != "" || got.Last.CommitSHA != "two" {
		t.Fatalf("%+v %v", got, err)
	}
}
