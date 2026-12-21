package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func TestUserLimitsAndBuildUsage(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	owner, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.SignInUser(ctx, 2, "other", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE users SET app_limit=2, build_concurrency=3, monthly_build_minutes=45 WHERE id=$1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	defaults := store.LimitDefaults{AppLimit: 1, BuildConcurrency: 1, MonthlyBuildMinutes: 200}
	create := func(id int64, name string) (store.UserApp, error) {
		return st.CreateUserApp(ctx, store.UserApp{NewApp: newApp(name), OwnerID: id, RepoID: 5, InstallationID: 7, FullName: "o/r"}, "a", defaults.AppLimit)
	}
	app, err := create(owner.ID, "one")
	if err != nil {
		t.Fatal(err)
	}
	if app.Last.Origin == nil || *app.Last.Origin != "app_create" {
		t.Fatalf("first deployment = %+v", app.Last)
	}
	if _, err := create(owner.ID, "two"); err != nil {
		t.Fatal(err)
	}
	if _, err := create(owner.ID, "three"); !errors.Is(err, store.ErrAppLimit) {
		t.Fatalf("third app: %v", err)
	}
	if _, err := create(other.ID, "four"); err != nil {
		t.Fatal(err)
	}
	if _, err := create(other.ID, "five"); !errors.Is(err, store.ErrAppLimit) {
		t.Fatalf("second app of other owner: %v", err)
	}

	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for id, want := range map[int64]store.LimitDefaults{
		owner.ID: {AppLimit: 2, BuildConcurrency: 3, MonthlyBuildMinutes: 45},
		other.ID: defaults,
	} {
		got, err := store.LimitsFor(ctx, tx, id, defaults)
		if err != nil || got != want {
			t.Fatalf("limits for %d = %+v, %v, want %+v", id, got, err, want)
		}
	}

	// 한국 시간 1월 1일 자정 전후. 실패한 빌드도 세고 면제된 빌드는 빼야 한다.
	_, err = tx.Exec(ctx, `INSERT INTO deployments(app_id, origin, kind, status, commit_sha, build_charge, build_minutes, build_charged_at) VALUES
		($1,'push','auto','failed','a','charged',4,'2026-12-31 14:59:59Z'),
		($1,'push','auto','failed','b','charged',2,'2026-12-31 15:00:00Z'),
		($1,'push','auto','failed','c','waived',9,'2026-12-31 15:01:00Z'),
		($1,'push','auto','canceled','d','charged',1,'2026-12-31 15:02:00Z')`, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	boundary := time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	next := boundary.AddDate(0, 1, 0)
	for _, tc := range []struct {
		id         int64
		now, reset time.Time
		minutes    int
	}{
		{owner.ID, boundary.Add(-time.Second), boundary, 4},
		{owner.ID, boundary.Add(time.Hour), next, 3},
		{other.ID, boundary.Add(time.Hour), next, 0},
		{owner.ID, next, next.AddDate(0, 0, 28), 0},
	} {
		got, err := store.BuildUsage(ctx, tx, tc.id, &tc.now)
		if err != nil || got.UsedMinutes != tc.minutes || !got.ResetAt.Equal(tc.reset) {
			t.Fatalf("usage for %d at %v = %+v, %v, want %d minutes resetting at %v", tc.id, tc.now, got, err, tc.minutes, tc.reset)
		}
	}
}
