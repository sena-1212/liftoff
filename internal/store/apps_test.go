package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// waitFor는 cond가 참이 될 때까지 잠깐씩 기다린다.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition was not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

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
			t.Fatalf("concurrent CreateUserApp of %q with limit %d = %v and %v, want %v and nil", names, limit, a, b, want)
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
			t.Fatalf("push %q (repo %d, key %q) = %+v, %v; want a record for app %d (0: none)", tc.delivery, tc.id, tc.key, ds, err, tc.want)
		}
	}
	if err = st.RequestAccessCheck(ctx, 7, nil); err != nil {
		t.Fatal(err)
	}
	old, err := st.ClaimAccessCheck(ctx)
	if err != nil {
		t.Fatalf("first ClaimAccessCheck: %v", err)
	}
	if _, err = st.ClaimAccessCheck(ctx); err != store.ErrNotFound {
		t.Fatalf("second ClaimAccessCheck = %v, want ErrNotFound while the first check runs", err)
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
		t.Fatalf("ClaimAccessCheck after the newer check = %+v, %v; want full name o/new", c, err)
	}
	got, err := st.UserAppByName(ctx, u.ID, a.Name)
	if err != nil || got.AccessLostReason != "" || got.Last == nil || got.Last.CommitSHA != "two" {
		t.Fatalf("UserAppByName = %+v, %v; want access kept (an older lost result ignored) and the last commit two", got, err)
	}
}

func userApp(name string, owner int64) store.UserApp {
	return store.UserApp{NewApp: newApp(name), OwnerID: owner, RepoID: 5, InstallationID: 7, FullName: "o/r"}
}

// setApp은 앱 행의 일시 중지·삭제 열을 직접 적는다. 그 열을 적는 접수와 Runner는 queue와 remote에 있다.
func setApp(t *testing.T, st *store.Store, appID int64, set string, args ...any) {
	t.Helper()
	tag, err := st.Pool().Exec(t.Context(), `UPDATE apps SET `+set+` WHERE id = $1`, append([]any{appID}, args...)...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("UPDATE apps SET %s: %v, %v", set, tag, err)
	}
}

// finishDeletion은 Runner의 삭제 완료처럼 이름 잠금 아래에서 삭제가 끝난 시각을 적는다.
func finishDeletion(t *testing.T, st *store.Store, appID int64, name string) {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockAppName(ctx, tx, name); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE apps SET deleted_at = coalesce(deleted_at, $2), offline_at = coalesce(offline_at, $2), delete_finished_at = $2
		WHERE id = $1`, appID, st.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// 삭제가 끝나기 전에는 누구도 그 이름을 쓰지 못한다. 끝난 뒤 7일 동안은 삭제한 주인만 쓰고, 그 뒤에는 누구나 쓴다.
// 삭제 완료와 다른 주인·토큰 API의 생성이 겹쳐도 같다.
func TestAppNameReservation(t *testing.T) {
	st, dsn := storetest.New(t)
	clock := storetest.Freeze(st)
	ctx := t.Context()
	other, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	other.Clock = clock
	owner, stranger := signIn(t, st, 1, "owner"), signIn(t, st, 2, "stranger")

	first, err := st.CreateUserApp(ctx, userApp("site", owner.ID), "a", 3)
	if err != nil {
		t.Fatal(err)
	}
	setApp(t, st, first.ID, "deleted_at = $2, deleted_by = $3", clock.Now(), owner.ID)
	// 삭제 중: 주인도 다시 만들 수 없다.
	for _, u := range []store.User{owner, stranger} {
		if _, err := st.CreateUserApp(ctx, userApp("site", u.ID), "a", 3); !errors.Is(err, store.ErrAppNameTaken) {
			t.Fatalf("create by %s while the app is being deleted = %v, want ErrAppNameTaken", u.GitHubLogin, err)
		}
	}

	// 삭제 완료가 이름을 잠근 동안 온 생성은 완료가 커밋된 뒤에 예약을 본다.
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockAppName(ctx, tx, "site"); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	go func() {
		_, err := other.CreateUserApp(ctx, userApp("site", stranger.ID), "a", 3)
		errs <- err
	}()
	go func() {
		_, err := other.CreateApp(ctx, newApp("site"))
		errs <- err
	}()
	waitFor(t, func() bool {
		var waiting int
		if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting == 2
	})
	if _, err := tx.Exec(ctx, `UPDATE apps SET offline_at = $2, delete_finished_at = $2 WHERE id = $1`, first.ID, clock.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-errs; !errors.Is(err, store.ErrAppNameTaken) {
			t.Fatalf("create by another owner racing the end of the deletion = %v, want ErrAppNameTaken", err)
		}
	}

	// 삭제가 끝난 앱은 이름으로 찾지 못하고 목록에도 없다.
	if _, err := st.AppByName(ctx, "site"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("AppByName of a deleted app = %v, want ErrNotFound", err)
	}
	if _, err := st.UpdateApp(ctx, "site", store.AppUpdate{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateApp of a deleted app = %v, want ErrNotFound", err)
	}
	if _, err := st.UserAppByName(ctx, owner.ID, "site"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserAppByName of a deleted app = %v, want ErrNotFound", err)
	}
	if apps, err := st.ListUserApps(ctx, owner.ID); err != nil || len(apps) != 0 {
		t.Fatalf("ListUserApps = %+v, %v, want none", apps, err)
	}

	// 같은 주인은 바로 다시 쓴다. 새 앱은 다른 행이다.
	clock.Advance(time.Hour)
	second, err := st.CreateUserApp(ctx, userApp("site", owner.ID), "b", 3)
	if err != nil || second.ID == first.ID {
		t.Fatalf("recreate by the owner = %+v, %v", second, err)
	}
	if got, err := st.AppByName(ctx, "site"); err != nil || got.ID != second.ID {
		t.Fatalf("AppByName after the recreate = %+v, %v, want app %d", got, err, second.ID)
	}
	finishDeletion(t, st, second.ID, "site")

	// 예약은 마지막 삭제가 끝난 때부터 7일이다(spec 기준 23).
	const reservation = 7 * 24 * time.Hour
	clock.Advance(reservation - time.Second)
	if _, err := st.CreateUserApp(ctx, userApp("site", stranger.ID), "c", 3); !errors.Is(err, store.ErrAppNameTaken) {
		t.Fatalf("create by another owner within the reservation = %v, want ErrAppNameTaken", err)
	}
	if _, err := st.CreateApp(ctx, newApp("site")); !errors.Is(err, store.ErrAppNameTaken) {
		t.Fatalf("operator create within the reservation = %v, want ErrAppNameTaken", err)
	}
	clock.Advance(time.Second)
	third, err := st.CreateUserApp(ctx, userApp("site", stranger.ID), "c", 3)
	if err != nil || third.OwnerID != stranger.ID {
		t.Fatalf("create by another owner after the reservation = %+v, %v", third, err)
	}
}

// 삭제를 요청한 앱은 주소가 응답하지 않게 된 것을 확인하기 전에는 상한에서 빠지지 않는다.
func TestUserAppLimitCountsUntilOffline(t *testing.T) {
	st, _ := storetest.New(t)
	clock := storetest.Freeze(st)
	ctx := t.Context()
	owner := signIn(t, st, 1, "owner")
	one, err := st.CreateUserApp(ctx, userApp("one", owner.ID), "a", 1)
	if err != nil || one.State != store.AppActive || !one.CountsTowardLimit {
		t.Fatalf("created app = %+v, %v", one, err)
	}
	if _, err := st.CreateUserApp(ctx, userApp("two", owner.ID), "a", 1); !errors.Is(err, store.ErrAppLimit) {
		t.Fatalf("create at the limit = %v, want ErrAppLimit", err)
	}
	list := func(want ...string) []store.UserApp {
		t.Helper()
		apps, err := st.ListUserApps(ctx, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range apps {
			got = append(got, a.Name)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("listed apps = %v, want %v", got, want)
		}
		return apps
	}

	setApp(t, st, one.ID, "deleted_at = $2, deleted_by = $3", clock.Now(), owner.ID)
	if _, err := st.CreateUserApp(ctx, userApp("two", owner.ID), "a", 1); !errors.Is(err, store.ErrAppLimit) {
		t.Fatalf("create while the deleted app may still respond = %v, want ErrAppLimit", err)
	}
	if apps := list("one"); apps[0].State != store.AppDeleting || !apps[0].CountsTowardLimit {
		t.Fatalf("deleting app = %+v, want deleting and counted", apps[0])
	}

	setApp(t, st, one.ID, "offline_at = $2, serving_deployment_id = NULL", clock.Now())
	if _, err := st.CreateUserApp(ctx, userApp("two", owner.ID), "a", 1); err != nil {
		t.Fatalf("create after the deleted app went offline: %v", err)
	}
	apps := list("two", "one")
	if apps[1].State != store.AppDeleting || apps[1].CountsTowardLimit || !apps[0].CountsTowardLimit {
		t.Fatalf("apps = %+v, want the offline deleting app listed but not counted", apps)
	}
	if got, err := st.UserAppByName(ctx, owner.ID, "one"); err != nil || got.ID != one.ID || got.State != store.AppDeleting {
		t.Fatalf("UserAppByName of a deleting app = %+v, %v", got, err)
	}

	finishDeletion(t, st, one.ID, "one")
	list("two")
}

// 사용자 앱의 상태와 관리자 목록: 토큰으로 등록한 앱과 삭제가 끝난 앱은 없고, 일시 중지한 앱만 고를 수 있다.
func TestAppStatesAndAdminList(t *testing.T) {
	st, _ := storetest.New(t)
	clock := storetest.Freeze(st)
	ctx := t.Context()
	admin, alice, bob := signIn(t, st, 1, "admin"), signIn(t, st, 2, "alice"), signIn(t, st, 3, "bob")
	if _, err := st.CreateApp(ctx, newApp("operator-app")); err != nil {
		t.Fatal(err)
	}
	create := func(name string, owner store.User) store.UserApp {
		t.Helper()
		a, err := st.CreateUserApp(ctx, userApp(name, owner.ID), "a", 10)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	active, taking, down := create("active", alice), create("taking", alice), create("down", bob)
	restoring, deleting, gone := create("restoring", bob), create("deleting", alice), create("gone", alice)
	// 서비스 중인 기록이 있는 앱으로 만든다.
	for _, a := range []store.UserApp{active, taking, restoring} {
		setApp(t, st, a.ID, "serving_deployment_id = $2", a.Last.ID)
	}
	setApp(t, st, taking.ID, "taken_down_at = $2, takedown_reason = 'abuse', taken_down_by = $3, removal_version = 1", clock.Now(), admin.ID)
	setApp(t, st, down.ID, "taken_down_at = $2, takedown_reason = 'phishing', taken_down_by = $3, removal_version = 3, offline_at = $2", clock.Now(), admin.ID)
	setApp(t, st, restoring.ID, "restore_wanted = true, removal_version = 2, serving_deployment_id = NULL")
	setApp(t, st, deleting.ID, "deleted_at = $2, deleted_by = $3", clock.Now(), alice.ID)
	finishDeletion(t, st, gone.ID, "gone")

	all, total, err := st.ListAllUserApps(ctx, store.AdminAppFilter{Limit: 10})
	if err != nil || total != 5 || len(all) != 5 {
		t.Fatalf("ListAllUserApps = %d apps, total %d, %v, want 5", len(all), total, err)
	}
	type row struct {
		state   store.AppState
		owner   string
		serving bool
		version int64
	}
	want := map[string]row{
		"active":    {store.AppActive, "alice", true, 0},
		"taking":    {store.AppTakingDown, "alice", false, 1},
		"down":      {store.AppDown, "bob", false, 3},
		"restoring": {store.AppRestoring, "bob", false, 2},
		"deleting":  {store.AppDeleting, "alice", false, 0},
	}
	for i, a := range all {
		if got := (row{a.State, a.OwnerLogin, a.Serving, a.Version}); got != want[a.Name] {
			t.Errorf("admin app %s = %+v, want %+v", a.Name, got, want[a.Name])
		}
		if i > 0 && all[i-1].ID < a.ID {
			t.Errorf("admin apps are not newest first: %d before %d", all[i-1].ID, a.ID)
		}
		if (a.Takedown != nil) != (a.State == store.AppTakingDown || a.State == store.AppDown) {
			t.Errorf("admin app %s: takedown = %+v in state %s", a.Name, a.Takedown, a.State)
		}
	}
	downOnly, total, err := st.ListAllUserApps(ctx, store.AdminAppFilter{TakenDown: true, Limit: 1})
	if err != nil || total != 2 || len(downOnly) != 1 || downOnly[0].Name != "down" {
		t.Fatalf("taken-down page 1 = %+v, total %d, %v, want the newest taken-down app and total 2", downOnly, total, err)
	}
	if td := downOnly[0].Takedown; td == nil || td.Reason != "phishing" || td.ByLogin != "admin" || !td.At.Equal(*clock.Now()) {
		t.Fatalf("takedown = %+v", td)
	}
	next, _, err := st.ListAllUserApps(ctx, store.AdminAppFilter{TakenDown: true, Offset: 1, Limit: 1})
	if err != nil || len(next) != 1 || next[0].Name != "taking" {
		t.Fatalf("taken-down page 2 = %+v, %v", next, err)
	}

	// 주인은 자기 앱의 상태와 일시 중지 이유를 본다.
	mine, err := st.UserAppByName(ctx, bob.ID, "down")
	if err != nil || mine.State != store.AppDown || mine.Takedown == nil || mine.Takedown.Reason != "phishing" || mine.Serving {
		t.Fatalf("owner's view of a taken-down app = %+v, %v", mine, err)
	}
	if _, err := st.UserAppByName(ctx, alice.ID, "down"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another user's view = %v, want ErrNotFound", err)
	}
	// ID로 읽는 관리자 조회는 요청을 처리한 뒤의 응답에 쓰므로 그 사이 삭제가 끝난 앱도 읽는다.
	if got, err := st.AdminAppByID(ctx, gone.ID); err != nil || got.State != store.AppDeleting || got.OwnerLogin != "alice" {
		t.Fatalf("AdminAppByID of a deleted app = %+v, %v", got, err)
	}
	var operatorID int64
	if err := st.Pool().QueryRow(ctx, `SELECT id FROM apps WHERE name = 'operator-app'`).Scan(&operatorID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdminAppByID(ctx, operatorID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("AdminAppByID of an operator app = %v, want ErrNotFound", err)
	}
}

// 일시 중지한 앱의 push는 건너뜀으로만 남고 자동 배포 재개 후보가 되지 않는다. 삭제를 요청한 앱은 push와 접근 확인을 받지 않는다.
func TestPushAndAccessCheckSkipRemovedApps(t *testing.T) {
	st, _ := storetest.New(t)
	clock := storetest.Freeze(st)
	ctx := t.Context()
	admin, owner := signIn(t, st, 1, "admin"), signIn(t, st, 2, "owner")
	down, err := st.CreateUserApp(ctx, userApp("down", owner.ID), "a", 3)
	if err != nil {
		t.Fatal(err)
	}
	deleting := userApp("deleting", owner.ID)
	deleting.RepoID = 6
	deleting, err = st.CreateUserApp(ctx, deleting, "a", 3)
	if err != nil {
		t.Fatal(err)
	}
	setApp(t, st, down.ID, "taken_down_at = $2, takedown_reason = 'abuse', taken_down_by = $3, auto_deploy_paused = true", clock.Now(), admin.ID)
	setApp(t, st, deleting.ID, "deleted_at = $2, deleted_by = $3", clock.Now(), owner.ID)

	created, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: "d-1", RepoID: 5, Branch: "main", CommitSHA: "b"})
	if err != nil || len(created) != 1 {
		t.Fatalf("push to a taken-down app = %+v, %v, want one record", created, err)
	}
	d := created[0]
	if d.Status != store.StatusSkipped || d.FinishedAt == nil || d.FailureReason == nil || *d.FailureReason != store.TakenDownSkipReason {
		t.Fatalf("push to a taken-down app = %+v, want skipped with the takedown reason", d)
	}
	// 이 push가 관리자가 재개한 뒤 자동 배포 재개로 배포되지 않는 것은 queue의 TestTakenDownAppRefusesDeployments가 본다.
	if created, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: "d-2", RepoID: 6, Branch: "main", CommitSHA: "b"}); err != nil || len(created) != 0 {
		t.Fatalf("push to an app being deleted = %+v, %v, want no record", created, err)
	}

	if err := st.RequestAccessCheck(ctx, 7, nil); err != nil {
		t.Fatal(err)
	}
	check, err := st.ClaimAccessCheck(ctx)
	if err != nil || check.AppID != down.ID {
		t.Fatalf("claimed access check = %+v, %v, want the taken-down app", check, err)
	}
	if _, err := st.ClaimAccessCheck(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second access check = %v, want none for the app being deleted", err)
	}
	// 요청이 남은 채 삭제를 요청한 앱도 확인하지 않는다.
	setApp(t, st, deleting.ID, "access_check_requested_at = $2", clock.Now())
	if _, err := st.ClaimAccessCheck(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("access check left on an app being deleted = %v, want none", err)
	}
}
