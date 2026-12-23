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

	// 한국 시간 12월 10일 8시(UTC로는 9일)와 12월 25일에 가입했다. 초기화 1초 전과 초기화 시각에 끝난 빌드가 갈린다.
	kst := time.FixedZone("KST", 9*60*60)
	day := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, kst)
	}
	signUp := func(id int64, at time.Time) {
		t.Helper()
		if _, err := tx.Exec(ctx, `UPDATE users SET created_at = $2 WHERE id = $1`, id, at); err != nil {
			t.Fatal(err)
		}
	}
	signUp(owner.ID, day(2026, 12, 10).Add(8*time.Hour))
	signUp(other.ID, day(2026, 12, 25).Add(15*time.Hour))
	reset := day(2027, 1, 10)
	_, err = tx.Exec(ctx, `INSERT INTO deployments(app_id, origin, kind, status, commit_sha, build_charge, build_minutes, build_charged_at) VALUES
		($1,'push','auto','failed','a','charged',4,$2::timestamptz - interval '1 second'),
		($1,'push','auto','failed','b','charged',2,$2),
		($1,'push','auto','failed','c','waived',9,$2::timestamptz + interval '1 minute'),
		($1,'push','auto','canceled','d','charged',1,$2::timestamptz + interval '2 minutes')`, app.ID, reset)
	if err != nil {
		t.Fatal(err)
	}
	usage := func(id int64, now, wantReset time.Time, minutes int) {
		t.Helper()
		got, err := store.BuildUsage(ctx, tx, id, &now)
		if err != nil || got.UsedMinutes != minutes || !got.ResetAt.Equal(wantReset) {
			t.Fatalf("usage for %d at %v = %+v, %v, want %d minutes resetting at %v", id, now, got, err, minutes, wantReset)
		}
	}
	usage(owner.ID, day(2026, 12, 10).Add(8*time.Hour), reset, 4)
	usage(owner.ID, day(2027, 1, 1), reset, 4)
	usage(owner.ID, reset.Add(-time.Second), reset, 4)
	usage(owner.ID, reset, day(2027, 2, 10), 3)
	usage(owner.ID, day(2027, 2, 10), day(2027, 3, 10), 0)
	usage(other.ID, reset, day(2027, 1, 25), 0)

	// 가입한 날이 없는 달은 마지막 날에 초기화하고, 다음 달에는 가입한 날로 돌아온다.
	signUp(other.ID, day(2027, 1, 31))
	resets := []time.Time{day(2027, 2, 28), day(2027, 3, 31), day(2027, 4, 30), day(2027, 5, 31)}
	for i, at := range resets[:len(resets)-1] {
		usage(other.ID, at.Add(-time.Second), at, 0)
		usage(other.ID, at, resets[i+1], 0)
	}
	usage(other.ID, day(2028, 2, 1), day(2028, 2, 29), 0)
}
