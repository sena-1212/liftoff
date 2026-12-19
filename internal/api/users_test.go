package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// userID는 로그인한 계정의 사용자 ID다.
func userID(t *testing.T, srv *webServer, githubID int64) int64 {
	t.Helper()
	users, _, err := srv.store.ListUsers(context.Background(), store.UserFilter{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.GitHubID == githubID {
			return u.ID
		}
	}
	t.Fatalf("no user with GitHub ID %d", githubID)
	return 0
}

// userCount는 가입한 사용자 수다.
func userCount(t *testing.T, srv *webServer) int {
	t.Helper()
	_, total, err := srv.store.ListUsers(context.Background(), store.UserFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func approvePath(id int64) string { return fmt.Sprintf("/api/admin/users/%d/approve", id) }
func revokePath(id int64) string  { return fmt.Sprintf("/api/admin/users/%d/revoke", id) }

// wantUser는 승인이나 취소의 응답이 이 상태로 바뀐 사용자인지 본다.
func (r webResponse) wantUser(t *testing.T, id int64, login, status string, admin bool) {
	t.Helper()
	if r.status != http.StatusOK || len(r.body) != 6 || r.body["id"] != float64(id) || r.body["login"] != login ||
		r.body["avatar_url"] != "https://avatars.test/"+login || r.body["status"] != status || r.body["admin"] != admin || r.body["created_at"] == nil {
		t.Fatalf("response = %d %s, want user %d %s, %s, admin = %t", r.status, r.raw, id, login, status, admin)
	}
}

// 한 서버에서 한 로그인, 승인, 승인 취소, 로그아웃이 다른 서버의 다음 요청부터 적용된다.
func TestTwoServersShareSessionsAndStatus(t *testing.T) {
	one, gh, dsn := newWebServer(t, withAdmins(1))
	two := startWebServer(t, dsn, gh, withAdmins(1))
	admin, user := newBrowser(t), newBrowser(t)
	admin.login(one, gh, account(1, "admin"))
	admin.wantMe(two, "admin", "approved", true)

	// 로그인을 시작한 서버와 완료 요청을 받은 서버가 달라도 된다.
	callback := user.startLogin(one, gh, account(101, "octo"))
	if resp := user.send(two, "GET", callback, nil); resp.header.Get("Location") != testWebURL+"/" {
		t.Fatalf("callback on the other server: Location %q", resp.header.Get("Location"))
	}
	id := userID(t, one, 101)
	user.wantMe(one, "octo", "pending", false)

	admin.send(one, "POST", approvePath(id), nil).wantUser(t, id, "octo", "approved", false)
	user.wantMe(two, "octo", "approved", false)
	user.wantMe(one, "octo", "approved", false)
	admin.send(two, "POST", revokePath(id), nil).wantUser(t, id, "octo", "revoked", false)
	user.wantMe(one, "octo", "revoked", false)
	user.wantMe(two, "octo", "revoked", false)
	admin.send(one, "POST", approvePath(id), nil).wantUser(t, id, "octo", "approved", false)
	user.wantMe(two, "octo", "approved", false)

	session := user.cookies[prodSessionCookie]
	if resp := user.send(one, "POST", "/api/auth/logout", nil); resp.status != http.StatusNoContent || user.cookies[prodSessionCookie] != "" {
		t.Fatalf("logout = %d, cookies %v", resp.status, user.cookies)
	}
	user.cookies[prodSessionCookie] = session
	user.wantMe(one, "", "", false)
	user.wantMe(two, "", "", false)
	if resp := user.send(two, "POST", "/api/auth/logout", nil); resp.status != http.StatusNoContent {
		t.Errorf("logging out again = %d, want 204", resp.status)
	}
	admin.wantMe(two, "admin", "approved", true) // 다른 사용자의 세션은 그대로다
}

// 7일 동안 쓰지 않았거나 로그인한 지 30일이 지난 세션은 401이다.
func TestExpiredSessions(t *testing.T) {
	clock := storetest.NewClock()
	srv, gh, _ := newWebServer(t, withClock(clock, nil))
	const day = 24 * time.Hour
	for _, c := range []struct {
		age    time.Duration
		active bool
		status string
	}{
		{7*day - time.Hour, false, "pending"},
		{7 * day, false, ""},
		{30*day - time.Hour, true, "pending"},
		{30 * day, true, ""},
	} {
		b := newBrowser(t)
		b.login(srv, gh, account(101, "octo"))
		if c.active {
			for range 5 {
				clock.Advance(5 * day)
				b.wantMe(srv, "octo", "pending", false)
			}
			c.age -= 25 * day
		}
		clock.Advance(c.age)
		b.wantMe(srv, "octo", c.status, false)
	}
}

// 사용자 관리 API는 로그인하지 않았으면 401, 관리자가 아니면 승인된 사용자라도 403이다. 사용자 정보를 담지 않고 상태도 바꾸지 않는다.
// 가장 먼저 가입한 사용자도 설정에 없으면 관리자가 아니다.
func TestUserAdminRequiresAdmin(t *testing.T) {
	srv, gh, _ := newWebServer(t, withAdmins(1))
	first, approved, admin := newBrowser(t), newBrowser(t), newBrowser(t)
	first.login(srv, gh, account(101, "first-user"))
	approved.login(srv, gh, account(102, "approved-user"))
	admin.login(srv, gh, account(1, "admin"))
	firstID, approvedID := userID(t, srv, 101), userID(t, srv, 102)
	admin.send(srv, "POST", approvePath(approvedID), nil).wantUser(t, approvedID, "approved-user", "approved", false)
	badSession := newBrowser(t)
	badSession.cookies[prodSessionCookie] = strings.Repeat("0", 64)

	for _, who := range []struct {
		name    string
		browser *browser
		status  int
		code    string
	}{
		{"no session", newBrowser(t), http.StatusUnauthorized, "not_logged_in"},
		{"unknown session", badSession, http.StatusUnauthorized, "not_logged_in"},
		{"first user", first, http.StatusForbidden, "admin_required"},
		{"approved user", approved, http.StatusForbidden, "admin_required"},
	} {
		for _, req := range [][2]string{
			{"GET", "/api/admin/users"},
			{"GET", "/api/admin/users?status=bad&limit=0"},
			{"POST", approvePath(firstID)},
			{"POST", revokePath(approvedID)},
			{"POST", approvePath(999999)},
		} {
			resp := who.browser.send(srv, req[0], req[1], nil)
			if resp.status != who.status || resp.errorCode() != who.code || len(resp.body) != 1 {
				t.Errorf("%s: %s %s = %d %s, want %d", who.name, req[0], req[1], resp.status, resp.raw, who.status)
			}
			for _, info := range []string{"first-user", "approved-user", "avatars.test"} {
				if strings.Contains(resp.raw, info) {
					t.Errorf("%s: %s %s shows user information: %s", who.name, req[0], req[1], resp.raw)
				}
			}
		}
	}
	first.wantMe(srv, "first-user", "pending", false)
	approved.wantMe(srv, "approved-user", "approved", false)
}

// 이미 그 상태면 그대로 200이고, 승인된 적 없는 사용자의 취소와 관리자의 취소는 409다.
// 승인과 취소마다 남는 이력은 store 시험(TestUserStatusChanges)이 확인한다.
func TestApproveAndRevoke(t *testing.T) {
	srv, gh, _ := newWebServer(t, withAdmins(1, 2))
	one, two, user := newBrowser(t), newBrowser(t), newBrowser(t)
	one.login(srv, gh, account(1, "admin-1"))
	two.login(srv, gh, account(2, "admin-2"))
	user.login(srv, gh, account(101, "octo"))
	oneID, twoID, id := userID(t, srv, 1), userID(t, srv, 2), userID(t, srv, 101)

	if resp := one.send(srv, "POST", revokePath(id), nil); resp.status != http.StatusConflict || resp.errorCode() != "user_not_approved" {
		t.Errorf("revoking a pending user = %d %s, want 409", resp.status, resp.raw)
	}
	user.wantMe(srv, "octo", "pending", false)
	one.send(srv, "POST", approvePath(id), nil).wantUser(t, id, "octo", "approved", false)
	two.send(srv, "POST", approvePath(id), nil).wantUser(t, id, "octo", "approved", false)
	two.send(srv, "POST", revokePath(id), nil).wantUser(t, id, "octo", "revoked", false)
	one.send(srv, "POST", revokePath(id), nil).wantUser(t, id, "octo", "revoked", false)

	for _, target := range []int64{oneID, twoID} { // 자기 자신과 다른 관리자
		if resp := one.send(srv, "POST", revokePath(target), nil); resp.status != http.StatusConflict || resp.errorCode() != "user_is_admin" {
			t.Errorf("revoking administrator %d = %d %s, want 409", target, resp.status, resp.raw)
		}
	}
	one.send(srv, "POST", approvePath(twoID), nil).wantUser(t, twoID, "admin-2", "approved", true)
	two.wantMe(srv, "admin-2", "approved", true)

	for _, bad := range []string{"999999", "0", "-1", "abc", "99999999999999999999"} {
		for _, action := range []string{"approve", "revoke"} {
			if resp := one.send(srv, "POST", "/api/admin/users/"+bad+"/"+action, nil); resp.status != http.StatusNotFound || resp.errorCode() != "user_not_found" {
				t.Errorf("%s of user %s = %d %s, want 404", action, bad, resp.status, resp.raw)
			}
		}
	}
}

// 설정에서 뺀 관리자는 새 설정으로 띄운 서버에서 403이고 저장된 자기 상태로 돌아간다.
func TestRemovedAdminFollowsStoredStatus(t *testing.T) {
	before, gh, dsn := newWebServer(t, withAdmins(1, 2))
	after := startWebServer(t, dsn, gh, withAdmins(2))
	removed, kept := newBrowser(t), newBrowser(t)
	removed.login(before, gh, account(1, "removed"))
	kept.login(before, gh, account(2, "kept"))
	removed.wantMe(before, "removed", "approved", true)
	id := userID(t, before, 1)

	removed.wantMe(after, "removed", "pending", false)
	if resp := removed.send(after, "GET", "/api/admin/users", nil); resp.status != http.StatusForbidden {
		t.Errorf("the removed administrator listed users: %d %s", resp.status, resp.raw)
	}
	kept.wantMe(after, "kept", "approved", true)
	kept.send(after, "POST", approvePath(id), nil).wantUser(t, id, "removed", "approved", false)
	kept.send(after, "POST", revokePath(id), nil).wantUser(t, id, "removed", "revoked", false)
	removed.wantMe(after, "removed", "revoked", false)
	// 다시 설정에 넣으면 저장된 상태가 취소여도 관리자다.
	removed.wantMe(before, "removed", "approved", true)
}

// 목록은 최근에 가입한 순서이고 상태로 고르고 페이지로 나눠 읽는다. 관리자는 저장된 상태와 상관없이 승인으로 보인다.
func TestListUsersAPI(t *testing.T) {
	srv, gh, _ := newWebServer(t, withAdmins(1))
	admin := newBrowser(t)
	admin.login(srv, gh, account(1, "admin"))
	for i, login := range []string{"waiting", "member", "former"} {
		newBrowser(t).login(srv, gh, account(int64(101+i), login))
	}
	memberID, formerID := userID(t, srv, 102), userID(t, srv, 103)
	admin.send(srv, "POST", approvePath(memberID), nil).wantUser(t, memberID, "member", "approved", false)
	admin.send(srv, "POST", approvePath(formerID), nil).wantUser(t, formerID, "former", "approved", false)
	admin.send(srv, "POST", revokePath(formerID), nil).wantUser(t, formerID, "former", "revoked", false)

	for query, want := range map[string][]string{
		"":                                {"former revoked false", "member approved false", "waiting pending false", "admin approved true"},
		"?status=pending":                 {"waiting pending false"},
		"?status=approved":                {"member approved false", "admin approved true"},
		"?status=revoked":                 {"former revoked false"},
		"?limit=2":                        {"former revoked false", "member approved false"},
		"?limit=2&page=2":                 {"waiting pending false", "admin approved true"},
		"?status=revoked&page=2":          nil,
		"?status=approved&limit=1&page=2": {"admin approved true"},
	} {
		resp := admin.send(srv, "GET", "/api/admin/users"+query, nil)
		users, ok := resp.body["users"].([]any)
		if resp.status != http.StatusOK || !ok { // 비어 있어도 null이 아니라 빈 목록이다
			t.Fatalf("users%s = %d %s", query, resp.status, resp.raw)
		}
		var got []string
		for _, u := range users {
			u := u.(map[string]any)
			if len(u) != 6 || u["id"] == nil || u["created_at"] == nil || u["avatar_url"] == nil {
				t.Errorf("users%s: user = %v", query, u)
			}
			got = append(got, fmt.Sprintf("%v %v %v", u["login"], u["status"], u["admin"]))
		}
		if !slices.Equal(got, want) {
			t.Errorf("users%s = %q, want %q", query, got, want)
		}
	}
	for _, query := range []string{"?status=blocked", "?limit=0", "?limit=201", "?limit=x", "?page=0", "?page=-1", "?page=x", "?page=2147483648", "?page=99999999999999999999"} {
		if resp := admin.send(srv, "GET", "/api/admin/users"+query, nil); resp.status != http.StatusBadRequest || resp.errorCode() != "invalid_request" {
			t.Errorf("users%s = %d %s, want 400", query, resp.status, resp.raw)
		}
	}
}

// 한 페이지는 기본 10명이고, total은 페이지와 상관없이 같은 상태의 전체 인원이다.
func TestListUsersPages(t *testing.T) {
	srv, gh, _ := newWebServer(t, withAdmins(1))
	admin := newBrowser(t)
	admin.login(srv, gh, account(1, "admin")) // 저장된 상태는 대기지만 승인으로 센다
	adminID := userID(t, srv, 1)
	githubID := int64(1000)
	addUsers := func(status store.UserStatus, n int) {
		t.Helper()
		ctx := context.Background()
		for range n {
			githubID++
			u, err := srv.store.SignInUser(ctx, githubID, fmt.Sprintf("user-%d", githubID), "https://avatars.test/user")
			if err == nil && status != store.UserPending {
				_, err = srv.store.ApproveUser(ctx, u.ID, adminID)
			}
			if err == nil && status == store.UserRevoked {
				_, err = srv.store.RevokeUser(ctx, u.ID, adminID)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	// wantPages는 1페이지부터 차례로 사용자 수를 보고, 겹치거나 빠진 사용자가 없는지 본다.
	wantPages := func(query string, total int, pages ...int) {
		t.Helper()
		seen := map[any]bool{}
		for i, want := range pages {
			path := fmt.Sprintf("/api/admin/users?%s&page=%d", query, i+1)
			resp := admin.send(srv, "GET", path, nil)
			users, ok := resp.body["users"].([]any)
			if resp.status != http.StatusOK || !ok || len(users) != want || resp.body["total"] != float64(total) {
				t.Fatalf("%s = %d, %d users, total %v, want %d users, total %d", path, resp.status, len(users), resp.body["total"], want, total)
			}
			for _, u := range users {
				seen[u.(map[string]any)["id"]] = true
			}
		}
		if len(seen) != total {
			t.Fatalf("%s: the pages have %d different users, want %d", query, len(seen), total)
		}
	}

	wantPages("status=pending", 0, 0)
	addUsers(store.UserPending, 10)
	addUsers(store.UserApproved, 9) // 관리자까지 10명
	wantPages("status=pending", 10, 10, 0)
	wantPages("status=approved", 10, 10, 0)
	wantPages("status=", 20, 10, 10, 0)

	addUsers(store.UserPending, 1)
	addUsers(store.UserApproved, 1)
	addUsers(store.UserRevoked, 21)
	wantPages("status=pending", 11, 10, 1, 0)
	wantPages("status=approved", 11, 10, 1, 0)
	wantPages("status=revoked", 21, 10, 10, 1, 0)
	wantPages("status=revoked&limit=200", 21, 21, 0)

	// 가장 큰 page와 limit에서도 자리 계산이 넘치지 않는다.
	resp := admin.send(srv, "GET", "/api/admin/users?page=2147483647&limit=200", nil)
	if users, ok := resp.body["users"].([]any); resp.status != http.StatusOK || !ok || len(users) != 0 || resp.body["total"] != float64(43) {
		t.Fatalf("the largest page = %d %s, want no users, total 43", resp.status, resp.raw)
	}
}

// 화면의 주소가 아닌 곳에서 브라우저로 보낸 로그아웃, 승인, 승인 취소는 403이고 아무것도 바꾸지 않는다.
// 앞단의 프록시가 Host를 바꿔도 화면에서 보낸 것은 받는다.
func TestCrossOriginRequestsAreRejected(t *testing.T) {
	srv, gh, _ := newWebServer(t, withAdmins(1))
	admin, waiting, member := newBrowser(t), newBrowser(t), newBrowser(t)
	admin.login(srv, gh, account(1, "admin"))
	waiting.login(srv, gh, account(101, "waiting"))
	member.login(srv, gh, account(102, "member"))
	waitingID, memberID := userID(t, srv, 101), userID(t, srv, 102)
	admin.send(srv, "POST", approvePath(memberID), nil).wantUser(t, memberID, "member", "approved", false)

	paths := []string{"/api/auth/logout", approvePath(waitingID), revokePath(memberID)}
	for name, header := range map[string]map[string]string{
		"cross-site":             {"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.test"},
		"same-site":              {"Sec-Fetch-Site": "same-site", "Origin": "https://blog.liftoff.test"},
		"same-site, no origin":   {"Sec-Fetch-Site": "same-site"},
		"only origin":            {"Origin": "https://evil.test"},
		"opaque origin":          {"Origin": "null"},
		"same host, http origin": {"Sec-Fetch-Site": "cross-site", "Origin": "http://liftoff.test"},
	} {
		for _, path := range paths {
			resp := admin.send(srv, "POST", path, header)
			if resp.status != http.StatusForbidden || resp.errorCode() != "cross_origin_request" || len(resp.set) != 0 {
				t.Errorf("%s: POST %s = %d %s, want 403", name, path, resp.status, resp.raw)
			}
		}
	}
	admin.wantMe(srv, "admin", "approved", true)
	waiting.wantMe(srv, "waiting", "pending", false)
	member.wantMe(srv, "member", "approved", false)

	for name, header := range map[string]map[string]string{
		"same-origin":                      {"Sec-Fetch-Site": "same-origin", "Origin": testWebURL},
		"web origin, rewritten host":       {"Origin": testWebURL, "Host": "backend.internal"},
		"cross-site label, rewritten host": {"Sec-Fetch-Site": "cross-site", "Origin": testWebURL, "Host": "backend.internal"},
	} {
		for _, path := range []string{approvePath(memberID), revokePath(memberID)} {
			if resp := admin.send(srv, "POST", path, header); resp.status != http.StatusOK {
				t.Errorf("%s: POST %s = %d %s, want 200", name, path, resp.status, resp.raw)
			}
		}
	}
	if resp := admin.send(srv, "POST", "/api/auth/logout", map[string]string{"Origin": testWebURL, "Host": "backend.internal"}); resp.status != http.StatusNoContent {
		t.Errorf("logout from the web app = %d %s", resp.status, resp.raw)
	}
}

// 세션 쿠키로는 운영자 토큰 API를, 운영자 토큰으로는 사용자 관리 API를 쓸 수 없다.
func TestSessionAndOperatorTokenAreSeparate(t *testing.T) {
	srv, gh, _ := newWebServer(t, withAdmins(1))
	admin := newBrowser(t)
	session := admin.login(srv, gh, account(1, "admin"))
	id := userID(t, srv, 1)

	for _, req := range [][2]string{{"GET", "/apps/blog"}, {"POST", "/apps"}, {"GET", "/apps/blog/deployments"}, {"POST", "/apps/blog/rollbacks"}} {
		for name, header := range map[string]map[string]string{"cookie": nil, "session as token": {"Authorization": "Bearer " + session}} {
			if resp := admin.send(srv, req[0], req[1], header); resp.status != http.StatusUnauthorized || resp.errorCode() != "invalid_operator_token" {
				t.Errorf("%s: %s %s = %d %s, want 401", name, req[0], req[1], resp.status, resp.raw)
			}
		}
	}

	operator := newBrowser(t)
	header := map[string]string{"Authorization": "Bearer " + testOperator}
	if resp := operator.send(srv, "GET", "/apps/blog", header); resp.status != http.StatusNotFound {
		t.Fatalf("the operator token does not work on its own API: %d %s", resp.status, resp.raw)
	}
	for _, withCookie := range []bool{false, true} {
		if withCookie {
			operator.cookies[prodSessionCookie] = testOperator
		}
		for _, req := range [][2]string{{"GET", "/api/me"}, {"GET", "/api/admin/users"}, {"POST", approvePath(id)}, {"POST", revokePath(id)}} {
			if resp := operator.send(srv, req[0], req[1], header); resp.status != http.StatusUnauthorized || resp.errorCode() != "not_logged_in" {
				t.Errorf("operator token: %s %s = %d %s, want 401", req[0], req[1], resp.status, resp.raw)
			}
		}
	}
}
