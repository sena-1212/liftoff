package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

func (b *browser) appRequest(s *webServer, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range b.cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	if strings.HasPrefix(path, "/apps/") {
		req.Header.Set("Authorization", "Bearer "+testOperator)
	}
	w := httptest.NewRecorder()
	s.Config.Handler.ServeHTTP(w, req)
	return w
}

// field는 JSON 본문에서 keys를 차례로 따라간 값이다. 없으면 nil이다. 숫자 열쇠는 배열의 순번이다.
func field(body any, keys ...string) any {
	for _, key := range keys {
		switch v := body.(type) {
		case map[string]any:
			body = v[key]
		case []any:
			var i int
			if _, err := fmt.Sscan(key, &i); err != nil || i < 0 || i >= len(v) {
				return nil
			}
			body = v[i]
		default:
			return nil
		}
	}
	return body
}

// takedownSecret은 거절되는 이유에 넣는 문구다. 응답과 로그, 배포 기록에 나오면 안 된다.
const takedownSecret = "test-secrET-123"

// removalFixture는 앱 일시 중지·삭제를 켠 서버 두 대(a, b)와 끈 서버, 관리자·주인·다른 사용자·손님 브라우저를 준비한다.
type removalFixture struct {
	t                          *testing.T
	a, b, disabled             *webServer
	admin, owner, other, guest *browser
	ownerID                    int64
}

func newRemovalFixture(t *testing.T) *removalFixture {
	t.Helper()
	configure := func(s *Server) {
		s.AdminGitHubIDs = []int64{1}
		s.AppRemovalEnabled = true
		s.DeployLatestEnabled = true
	}
	a, gh, dsn := newWebServer(t, configure)
	f := &removalFixture{t: t, a: a, b: startWebServer(t, dsn, gh, configure), disabled: startWebServer(t, dsn, gh, withAdmins(1)),
		admin: newBrowser(t), owner: newBrowser(t), other: newBrowser(t), guest: newBrowser(t)}
	f.admin.login(a, gh, account(1, "admin"))
	f.owner.login(a, gh, account(2, "owner"))
	f.other.login(a, gh, account(3, "other"))
	f.ownerID = userID(t, a, 2)
	f.admin.send(a, "POST", approvePath(f.ownerID), nil)
	f.admin.send(a, "POST", approvePath(userID(t, a, 3)), nil)
	return f
}

// create는 주인의 앱 blog를 만든다. 첫 배포가 대기한다.
func (f *removalFixture) create() store.UserApp {
	f.t.Helper()
	app, err := f.a.store.CreateUserApp(f.t.Context(), store.UserApp{NewApp: store.NewApp{Name: "blog", Branch: "main", Port: 8080, RepoURL: "https://github.com/o/r"}, FullName: "o/r", OwnerID: f.ownerID, RepoID: 2, InstallationID: 3}, "first", 1)
	if err != nil {
		f.t.Fatal(err)
	}
	return app
}

// call은 요청을 보내 상태와 JSON 본문을 돌려준다. 응답에 takedownSecret이 있으면 실패로 적는다.
func (f *removalFixture) call(who *browser, s *webServer, method, path, body string) (int, map[string]any) {
	f.t.Helper()
	w := who.appRequest(s, method, path, body)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			f.t.Fatalf("%s %s: the response is not JSON: %s", method, path, w.Body)
		}
	}
	if strings.Contains(w.Body.String(), takedownSecret) {
		f.t.Errorf("%s %s: the response contains the rejected reason: %s", method, path, w.Body)
	}
	return w.Code, out
}

// wantError는 응답이 status와 error.code인지 본다.
func (f *removalFixture) wantError(who *browser, s *webServer, method, path, body string, status int, code string) {
	f.t.Helper()
	got, resp := f.call(who, s, method, path, body)
	if got != status || field(resp, "error", "code") != code {
		f.t.Errorf("%s %s = %d %v, want %d %s", method, path, got, resp, status, code)
	}
}

// wantOK는 응답이 status인지 보고 본문을 돌려준다. 다른 상태면 뒤의 확인이 뜻이 없어 멈춘다.
func (f *removalFixture) wantOK(who *browser, s *webServer, method, path, body string, status int) map[string]any {
	f.t.Helper()
	got, resp := f.call(who, s, method, path, body)
	if got != status {
		f.t.Fatalf("%s %s = %d %v, want %d", method, path, got, resp, status)
	}
	return resp
}

// wantBlocked는 토큰 API의 배포·롤백·다시 배포·재개 요청이 409와 code로 거절되는지 본다.
func (f *removalFixture) wantBlocked(code string) {
	f.t.Helper()
	for _, action := range []string{"deployments", "rollbacks", "deployments/1/redeploy", "auto-deploy/resume"} {
		payload := ""
		if action == "rollbacks" {
			payload = `{"deployment_id":1}`
		}
		f.wantError(f.other, f.b, "POST", "/apps/blog/"+action, payload, 409, code)
	}
}

func takedownPath(id int64) string { return fmt.Sprintf("/api/admin/apps/%d/takedown", id) }
func restorePath(id int64) string  { return fmt.Sprintf("/api/admin/apps/%d/restore", id) }
func deletePath(id int64) string   { return fmt.Sprintf("/api/apps/blog?id=%d", id) }

// offlineTurn은 앱이 놓인 머신의 에이전트를 연결된 것으로 만들고, Runner처럼 appID의 앱을 일시 중지하는 차례를 잡는다.
func offlineTurn(t *testing.T, st *store.Store, appID int64) (*queue.Queue, queue.Turn) {
	t.Helper()
	ctx := t.Context()
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "runner")
	if _, err := q.Poll(ctx, machine, "agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Maintenance: true})
	if err != nil || turn == nil || turn.AppID != appID || turn.Purpose != queue.PurposeOffline {
		t.Fatalf("turn = %+v, %v, want the offline turn of app %d", turn, err, appID)
	}
	return q, *turn
}

// 관리자 앱 목록·일시 중지·재개는 로그인과 관리자가 필요하고, 삭제는 주인만 한다. 기능을 끈 서버에서는 없는 앱과 같다.
func TestAppRemovalAccess(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	for _, p := range []struct{ method, path string }{
		{"GET", "/api/admin/apps"}, {"POST", takedownPath(app.ID)}, {"POST", restorePath(app.ID)},
	} {
		f.wantError(f.guest, f.a, p.method, p.path, "", 401, "not_logged_in")
		f.wantError(f.owner, f.b, p.method, p.path, "", 403, "admin_required")
		if p.method == "POST" {
			f.wantError(f.admin, f.disabled, p.method, p.path, "", 404, "app_not_found")
		}
	}
	f.wantError(f.owner, f.disabled, "DELETE", deletePath(app.ID), "", 404, "app_not_found")
	f.wantError(f.other, f.b, "DELETE", deletePath(app.ID), "", 404, "app_not_found")
	f.wantError(f.owner, f.a, "DELETE", "/api/apps/blog?id=0", "", 404, "app_not_found")
	list := f.wantOK(f.admin, f.a, "GET", "/api/admin/apps?filter=all&page=1&limit=1", "", 200)
	if login := field(list, "apps", "0", "owner", "login"); login != "owner" || field(list, "total") != float64(1) {
		t.Errorf("admin app list = %v, want the app of owner", list)
	}
}

// 일시 중지 이유는 공백이 아닌 1~512자이고 버전이 있어야 한다. 받은 이유는 앞뒤 공백을 떼어 보이고, 거절한 이유는
// 응답과 로그, 배포 기록에 남지 않는다.
func TestTakedownReason(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	for _, reason := range []string{"   ", "\x00", takedownSecret + strings.Repeat("가", 512)} {
		body, _ := json.Marshal(map[string]any{"reason": reason, "version": 0})
		f.wantError(f.admin, f.a, "POST", takedownPath(app.ID), string(body), 400, "invalid_reason")
	}
	f.wantError(f.admin, f.b, "POST", takedownPath(app.ID), `{"reason":"reason"}`, 400, "invalid_request")
	resp := f.wantOK(f.admin, f.a, "POST", takedownPath(app.ID), `{"reason":"  정책 위반  ","version":0}`, 200)
	if got := field(resp, "takedown", "reason"); got != "정책 위반" {
		t.Errorf("takedown reason = %v, want 정책 위반", got)
	}
	records, err := f.a.store.ListDeployments(t.Context(), app.ID, 0, 100)
	data, _ := json.Marshal(records)
	if err != nil || strings.Contains(f.a.logs.String()+f.b.logs.String()+string(data), takedownSecret) {
		t.Errorf("the rejected reason is in the logs or deployments (%v)", err)
	}
}

// 일시 중지·재개·삭제의 상태 전이: 버전이 다르거나 상태가 맞지 않는 요청은 거절하고, 일시 중지한 동안과 삭제 중에는 토큰 API
// 배포 요청도 막는다. 주인은 이유를 보지만 누가 일시 중지했는지는 보지 않는다. 삭제가 끝나면 앱이 사라지고 이름을 다시 쓴다.
func TestAppRemovalLifecycle(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	take, restore, del := takedownPath(app.ID), restorePath(app.ID), deletePath(app.ID)
	const body = `{"reason":"정책 위반","version":0}`
	takenDown := func() any {
		return field(f.wantOK(f.admin, f.b, "GET", "/api/admin/apps?filter=taken_down", "", 200), "total")
	}

	if got := takenDown(); got != float64(0) {
		t.Errorf("taken down apps before the takedown = %v, want 0", got)
	}
	resp := f.wantOK(f.admin, f.a, "POST", take, body, 200)
	if field(resp, "version") != float64(1) || field(resp, "state") != "taking_down" || field(resp, "takedown", "by_login") != "admin" {
		t.Errorf("takedown = %v, want version 1, taking_down by admin", resp)
	}
	if got := takenDown(); got != float64(1) {
		t.Errorf("taken down apps after the takedown = %v, want 1", got)
	}
	f.wantError(f.admin, f.b, "POST", take, body, 409, "app_changed")
	f.wantError(f.admin, f.b, "POST", take, `{"version":1,"reason":"x"}`, 409, "app_taken_down")

	// 승인이 취소된 주인도 이유를 본다. 누가 일시 중지했는지는 보지 않는다.
	if resp := f.wantOK(f.admin, f.b, "POST", revokePath(f.ownerID), "", 200); field(resp, "status") != "revoked" {
		t.Errorf("revoke = %v", resp)
	}
	for path, takedown := range map[string][]string{"/api/apps": {"apps", "0", "takedown"}, "/api/apps/blog": {"takedown"}} {
		got := field(f.wantOK(f.owner, f.a, "GET", path, "", 200), takedown...)
		if field(got, "reason") != "정책 위반" || field(got, "by_login") != nil {
			t.Errorf("GET %s: takedown = %v, want the reason without by_login", path, got)
		}
	}
	f.wantError(f.owner, f.b, "POST", "/api/apps", "{}", 403, "approval_required")
	f.wantError(f.owner, f.b, "DELETE", del, "", 409, "app_taken_down")
	f.wantBlocked("app_taken_down")

	if resp := f.wantOK(f.admin, f.b, "POST", restore, `{"version":1}`, 200); field(resp, "state") != "active" {
		t.Errorf("restore = %v, want active", resp)
	}
	f.wantError(f.admin, f.a, "POST", take, body, 409, "app_changed")
	for _, s := range []*webServer{f.a, f.b} { // 두 서버에 다시 보내도 삭제 중이다
		if resp := f.wantOK(f.owner, s, "DELETE", del, "", 202); field(resp, "state") != "deleting" {
			t.Errorf("delete = %v, want deleting", resp)
		}
	}
	f.wantError(f.admin, f.b, "POST", restore, `{"version":1}`, 409, "app_deleting")
	f.wantError(f.admin, f.a, "POST", take, body, 409, "app_deleting")
	f.wantBlocked("app_deleting")

	count := func() any { return field(f.wantOK(f.owner, f.a, "GET", "/api/apps", "", 200), "count") }
	if got := count(); got != float64(1) {
		t.Errorf("apps of the owner while deleting = %v, want 1", got)
	}
	// Runner처럼 그 앱을 일시 중지하는 차례를 잡아 경로와 컨테이너를 지운 것으로 적으면 상한에서 빠지고, 삭제를 끝내면 사라진다.
	q, turn := offlineTurn(t, f.a.store, app.ID)
	if _, err := q.BeginOffline(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	if _, err := q.MarkOffline(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != float64(0) {
		t.Errorf("apps of the owner after going offline = %v, want 0", got)
	}
	if err := q.FinishDelete(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	f.wantError(f.other, f.b, "POST", "/apps/blog/deployments", "", 404, "app_not_found")
	if got := field(f.wantOK(f.admin, f.b, "GET", "/api/admin/apps", "", 200), "total"); got != float64(0) {
		t.Errorf("admin apps after the delete = %v, want 0", got)
	}

	// 같은 이름으로 다시 만든 앱은 옛 앱 ID의 요청으로 바뀌지 않는다.
	next := f.create()
	f.wantError(f.owner, f.b, "DELETE", del, "", 404, "app_not_found")
	f.wantError(f.admin, f.a, "POST", take, body, 404, "app_not_found")
	f.wantError(f.admin, f.b, "POST", restore, `{"version":1}`, 404, "app_not_found")
	if got := field(f.wantOK(f.owner, f.b, "GET", "/api/apps/blog", "", 200), "id"); got != float64(next.ID) {
		t.Errorf("app blog = %v, want the new app %d", got, next.ID)
	}
}

// 일시 중지·재개·삭제는 누가 어느 앱을 바꿨는지 로그로 추적할 수 있지만 이유 본문은 남기지 않는다.
func TestAppRemovalAuditLog(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	f.wantOK(f.admin, f.a, "POST", takedownPath(app.ID), `{"reason":"정책 위반","version":0}`, 200)
	f.wantOK(f.admin, f.b, "POST", restorePath(app.ID), `{"version":1}`, 200)
	f.wantOK(f.owner, f.a, "DELETE", deletePath(app.ID), "", 202)
	logs := f.a.logs.String() + f.b.logs.String()
	if strings.Contains(logs, "정책 위반") {
		t.Error("the reason is in the request log")
	}
	adminID := userID(t, f.a, 1)
	for action, actor := range map[string]int64{"takedown": adminID, "restore": adminID, "delete": f.ownerID} {
		found := false
		for line := range strings.Lines(logs) {
			var entry struct {
				Action     string
				Actor, App int64
				Version    *int64
			}
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Action == action && entry.Actor == actor && entry.App == app.ID && (action == "delete" || entry.Version != nil) {
				found = true
			}
		}
		if !found {
			t.Errorf("no log line with the actor %d and app %d for %s", actor, app.ID, action)
		}
	}
}

// 두 서버에 같은 앱의 일시 중지와 삭제가 동시에 오면 한쪽만 바꾸고, 다른 쪽은 먼저 처리된 상태를 보고 거절한다.
func TestTakedownAndDeleteRace(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	taken := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		taken <- f.admin.appRequest(f.a, "POST", takedownPath(app.ID), fmt.Sprintf(`{"reason":%q,"version":0}`, strings.Repeat("가", 512)))
	}()
	deleted := f.owner.appRequest(f.b, "DELETE", deletePath(app.ID), "")
	down := <-taken
	code := func(w *httptest.ResponseRecorder) any {
		var body map[string]any
		json.Unmarshal(w.Body.Bytes(), &body)
		return field(body, "error", "code")
	}
	state := func() any { return field(f.wantOK(f.owner, f.a, "GET", "/api/apps/blog", "", 200), "state") }
	switch {
	case down.Code == 200 && deleted.Code == 409 && code(deleted) == "app_taken_down":
		if got := state(); got != "taking_down" {
			t.Errorf("the takedown went first, but the state is %v", got)
		}
	case deleted.Code == 202 && down.Code == 409 && code(down) == "app_deleting":
		if got := state(); got != "deleting" {
			t.Errorf("the delete went first, but the state is %v", got)
		}
	default:
		t.Fatalf("takedown %d %s, delete %d %s, want one of them accepted", down.Code, down.Body, deleted.Code, deleted.Body)
	}
}
