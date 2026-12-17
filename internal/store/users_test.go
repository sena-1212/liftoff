package store_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func signIn(t *testing.T, st *store.Store, githubID int64, login string) store.User {
	t.Helper()
	u, err := st.SignInUser(context.Background(), githubID, login, "https://avatars.test/"+login)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// 같은 계정이 서버 여러 대에서 동시에 처음 로그인해도 사용자는 대기 상태로 하나만 생긴다.
func TestSignInUserConcurrently(t *testing.T) {
	st, dsn := storetest.New(t)
	other, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)

	const logins = 8
	users := make([]store.User, logins)
	errs := make([]error, logins)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range logins {
		wg.Go(func() {
			<-start
			users[i], errs[i] = []*store.Store{st, other}[i%2].SignInUser(context.Background(), 101, "octo", "https://avatars.test/octo")
		})
	}
	close(start)
	wg.Wait()
	for i := range logins {
		if errs[i] != nil || users[i].ID != users[0].ID || users[i].Status != store.UserPending {
			t.Fatalf("sign-in %d = %+v, %v, want the same pending user as %+v", i, users[i], errs[i], users[0])
		}
	}
	if list, total, err := st.ListUsers(context.Background(), store.UserFilter{Limit: 10}); err != nil || len(list) != 1 || total != 1 {
		t.Fatalf("users = %+v, total %d, %v, want one", list, total, err)
	}
}

// 이름을 바꾼 계정은 같은 사용자로 이어지고 상태도 그대로다. 옛 이름을 가져간 다른 계정은 다른 사용자다.
func TestSignInUserAfterRename(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	admin := signIn(t, st, 1, "admin")
	before := signIn(t, st, 101, "octo")
	if _, err := st.ApproveUser(ctx, before.ID, admin.ID); err != nil {
		t.Fatal(err)
	}

	renamed := signIn(t, st, 101, "octo-new")
	if renamed.ID != before.ID || renamed.GitHubLogin != "octo-new" || renamed.AvatarURL != "https://avatars.test/octo-new" ||
		renamed.Status != store.UserApproved || !renamed.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("after the rename = %+v, want the same approved user with the new name (before: %+v)", renamed, before)
	}
	taken := signIn(t, st, 202, "octo")
	if taken.ID == before.ID || taken.Status != store.UserPending {
		t.Fatalf("the account that took the old name = %+v, want a different pending user", taken)
	}
}

type statusChange struct {
	userID, adminID int64
	status          store.UserStatus
}

// statusChanges는 남은 상태 이력을 순서대로 읽고, 시각이 since부터 지금 사이인지 본다.
func statusChanges(t *testing.T, st *store.Store, since time.Time) []statusChange {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(),
		`SELECT user_id, changed_by, status, changed_at BETWEEN $1 AND now() FROM user_status_changes ORDER BY id`, since)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []statusChange
	for rows.Next() {
		var c statusChange
		var inTime bool
		if err := rows.Scan(&c.userID, &c.adminID, &c.status, &inTime); err != nil {
			t.Fatal(err)
		}
		if !inTime {
			t.Errorf("change %+v was not recorded with the time it happened", c)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// 승인, 취소, 다시 승인마다 대상·처리한 관리자·시각이 남는다. 이미 그 상태이거나 거절된 요청은 이력을 만들지 않는다.
func TestUserStatusChanges(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	var since time.Time
	if err := st.Pool().QueryRow(ctx, `SELECT now()`).Scan(&since); err != nil {
		t.Fatal(err)
	}
	first, second := signIn(t, st, 1, "admin-1"), signIn(t, st, 2, "admin-2")
	user := signIn(t, st, 101, "octo")

	if _, err := st.RevokeUser(ctx, user.ID, first.ID); !errors.Is(err, store.ErrUserNotApproved) {
		t.Fatalf("revoking a pending user: %v, want ErrUserNotApproved", err)
	}
	for _, step := range []struct {
		change func(context.Context, int64, int64) (store.User, error)
		admin  int64
		want   store.UserStatus
	}{
		{st.ApproveUser, first.ID, store.UserApproved},
		{st.ApproveUser, second.ID, store.UserApproved},
		{st.RevokeUser, second.ID, store.UserRevoked},
		{st.RevokeUser, first.ID, store.UserRevoked},
		{st.ApproveUser, first.ID, store.UserApproved},
	} {
		got, err := step.change(ctx, user.ID, step.admin)
		if err != nil || got.ID != user.ID || got.Status != step.want {
			t.Fatalf("change = %+v, %v, want %s", got, err, step.want)
		}
		if stored, err := st.UserByID(ctx, user.ID); err != nil || stored != got {
			t.Fatalf("stored user = %+v, %v, want %+v", stored, err, got)
		}
	}
	want := []statusChange{
		{user.ID, first.ID, store.UserApproved},
		{user.ID, second.ID, store.UserRevoked},
		{user.ID, first.ID, store.UserApproved},
	}
	if got := statusChanges(t, st, since); !slices.Equal(got, want) {
		t.Fatalf("status changes = %+v, want %+v", got, want)
	}

	for name, change := range map[string]func(context.Context, int64, int64) (store.User, error){"approve": st.ApproveUser, "revoke": st.RevokeUser} {
		if _, err := change(ctx, 999999, first.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s of an unknown user: %v, want ErrNotFound", name, err)
		}
	}
}

// 관리자 여러 명이 동시에 승인해도 상태는 한 번 바뀌고 이력도 하나다.
func TestApproveUserConcurrently(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	var since time.Time
	if err := st.Pool().QueryRow(ctx, `SELECT now()`).Scan(&since); err != nil {
		t.Fatal(err)
	}
	admin, user := signIn(t, st, 1, "admin"), signIn(t, st, 101, "octo")

	errs := make([]error, 6)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			<-start
			_, errs[i] = st.ApproveUser(ctx, user.ID, admin.ID)
		})
	}
	close(start)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if got := statusChanges(t, st, since); len(got) != 1 {
		t.Fatalf("status changes = %+v, want one", got)
	}
}

// 최근에 가입한 순서로, 상태로 고르고 나눠 읽는다. 전체 인원은 나눠 읽어도 같다.
// 관리자는 저장된 상태와 상관없이 승인된 사용자로 고르고 센다.
func TestListUsers(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	admin := signIn(t, st, 1, "admin") // 저장된 상태는 대기다
	pending := signIn(t, st, 101, "pending")
	approved := signIn(t, st, 102, "approved")
	revoked := signIn(t, st, 103, "revoked")
	for _, id := range []int64{approved.ID, revoked.ID} {
		if _, err := st.ApproveUser(ctx, id, admin.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.RevokeUser(ctx, revoked.ID, admin.ID); err != nil {
		t.Fatal(err)
	}
	// 다시 로그인해도 순서는 가입한 순서다.
	signIn(t, st, 101, "pending")

	admins := []int64{1}
	for _, c := range []struct {
		name   string
		filter store.UserFilter
		want   []int64
		total  int
	}{
		{"all", store.UserFilter{AdminGitHubIDs: admins, Limit: 10}, []int64{revoked.ID, approved.ID, pending.ID, admin.ID}, 4},
		{"pending", store.UserFilter{Status: store.UserPending, AdminGitHubIDs: admins, Limit: 10}, []int64{pending.ID}, 1},
		{"approved", store.UserFilter{Status: store.UserApproved, AdminGitHubIDs: admins, Limit: 10}, []int64{approved.ID, admin.ID}, 2},
		{"revoked", store.UserFilter{Status: store.UserRevoked, AdminGitHubIDs: admins, Limit: 10}, []int64{revoked.ID}, 1},
		{"pending without admins", store.UserFilter{Status: store.UserPending, Limit: 10}, []int64{pending.ID, admin.ID}, 2},
		{"first page", store.UserFilter{Limit: 2}, []int64{revoked.ID, approved.ID}, 4},
		{"next page", store.UserFilter{Offset: 2, Limit: 2}, []int64{pending.ID, admin.ID}, 4},
		{"next page of approved", store.UserFilter{Status: store.UserApproved, AdminGitHubIDs: admins, Offset: 1, Limit: 1}, []int64{admin.ID}, 2},
		{"past the end", store.UserFilter{Offset: 4, Limit: 2}, nil, 4},
	} {
		list, total, err := st.ListUsers(ctx, c.filter)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, u := range list {
			got = append(got, u.ID)
		}
		if !slices.Equal(got, c.want) || total != c.total {
			t.Errorf("%s = %v, total %d, want %v, total %d", c.name, got, total, c.want, c.total)
		}
	}
}
