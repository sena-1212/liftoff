package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

func TestAppRemovalAPI(t *testing.T) {
	ctx := t.Context()
	configure := func(s *Server) {
		s.AdminGitHubIDs = []int64{1}
		s.AppRemovalEnabled = true
		s.DeployLatestEnabled = true
	}
	a, gh, dsn := newWebServer(t, configure)
	b := startWebServer(t, dsn, gh, configure)
	disabled := startWebServer(t, dsn, gh, withAdmins(1))
	admin, owner, other, guest := newBrowser(t), newBrowser(t), newBrowser(t), newBrowser(t)
	admin.login(a, gh, account(1, "admin"))
	owner.login(a, gh, account(2, "owner"))
	other.login(a, gh, account(3, "other"))
	uid := userID(t, a, 2)
	admin.send(a, "POST", approvePath(uid), nil)
	admin.send(a, "POST", approvePath(userID(t, a, 3)), nil)
	create := func() store.UserApp {
		app, err := a.store.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "blog", Branch: "main", Port: 8080, RepoURL: "https://github.com/o/r"}, FullName: "o/r", OwnerID: uid, RepoID: 2, InstallationID: 3}, "first", 1)
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	app := create()
	base := fmt.Sprintf("/api/admin/apps/%d", app.ID)
	take, restore, del := base+"/takedown", base+"/restore", fmt.Sprintf("/api/apps/blog?id=%d", app.ID)
	const secret = "test-secrET-123"
	check := func(who *browser, s *webServer, method, path, body string, status int, contains string) string {
		t.Helper()
		w := who.appRequest(s, method, path, body)
		raw := w.Body.String()
		if w.Code != status || !strings.Contains(raw, contains) || strings.Contains(raw, secret) {
			t.Fatalf("%s %s: %d %s, want %d %s", method, path, w.Code, raw, status, contains)
		}
		return raw
	}
	for _, p := range []string{"/api/admin/apps", take, restore} {
		method := "POST"
		if p == "/api/admin/apps" {
			method = "GET"
		}
		check(guest, a, method, p, "", 401, "not_logged_in")
		check(owner, b, method, p, "", 403, "admin_required")
		if method == "POST" {
			check(admin, disabled, method, p, "", 404, "app_not_found")
		}
	}
	check(owner, disabled, "DELETE", del, "", 404, "app_not_found")
	check(other, b, "DELETE", del, "", 404, "app_not_found")
	check(owner, a, "DELETE", "/api/apps/blog?id=0", "", 404, "app_not_found")
	check(admin, a, "GET", "/api/admin/apps?filter=all&page=1&limit=1", "", 200, `"login":"owner"`)
	check(admin, b, "GET", "/api/admin/apps?filter=taken_down", "", 200, `"total":0`)
	for _, reason := range []string{"   ", "\x00", secret + strings.Repeat("가", 512)} {
		body, _ := json.Marshal(map[string]any{"reason": reason, "version": 0})
		check(admin, a, "POST", take, string(body), 400, "invalid_reason")
	}
	check(admin, b, "POST", take, `{"reason":"reason"}`, 400, "invalid_request")
	body := `{"reason":"  정책 위반  ","version":0}`
	raw := check(admin, a, "POST", take, body, 200, `"by_login":"admin"`)
	if !strings.Contains(raw, `"version":1`) || !strings.Contains(raw, `"state":"taking_down"`) {
		t.Fatal(raw)
	}
	check(admin, b, "GET", "/api/admin/apps?filter=taken_down", "", 200, `"total":1`)
	check(admin, b, "POST", take, body, 409, "app_changed")
	check(admin, b, "POST", take, `{"version":1,"reason":"x"}`, 409, "app_taken_down")
	check(admin, b, "POST", revokePath(uid), "", 200, "revoked")
	for _, path := range []string{"/api/apps", "/api/apps/blog"} {
		raw := check(owner, a, "GET", path, "", 200, `"reason":"정책 위반"`)
		if strings.Contains(raw, "by_login") {
			t.Fatal(raw)
		}
	}
	check(owner, b, "POST", "/api/apps", "{}", 403, "approval_required")
	check(owner, b, "DELETE", del, "", 409, "app_taken_down")
	blocked := func(code string) {
		for _, action := range []string{"deployments", "rollbacks", "deployments/1/redeploy", "auto-deploy/resume"} {
			payload := ""
			if action == "rollbacks" {
				payload = `{"deployment_id":1}`
			}
			check(other, b, "POST", "/apps/blog/"+action, payload, 409, code)
		}
	}
	blocked("app_taken_down")
	check(admin, b, "POST", restore, `{"version":1}`, 200, `"state":"active"`)
	check(admin, a, "POST", take, body, 409, "app_changed")
	check(owner, a, "DELETE", del, "", 202, `"state":"deleting"`)
	check(owner, b, "DELETE", del, "", 202, `"state":"deleting"`)
	// 액션과 계정은 로그로 추적할 수 있지만 이유 본문은 남기지 않는다.
	logs := a.logs.String() + b.logs.String()
	if strings.Contains(logs, "정책 위반") {
		t.Fatal("reason in request log")
	}
	for action, actor := range map[string]int64{"takedown": userID(t, a, 1), "restore": userID(t, a, 1), "delete": uid} {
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
			t.Errorf("missing actor and app for %s", action)
		}
	}
	check(admin, b, "POST", restore, `{"version":1}`, 409, "app_deleting")
	check(admin, a, "POST", take, body, 409, "app_deleting")
	blocked("app_deleting")
	check(owner, b, "GET", "/api/apps", "", 200, `"count":1`)
	if _, err := a.store.Pool().Exec(ctx, "UPDATE apps SET offline_at=now() WHERE id=$1", app.ID); err != nil {
		t.Fatal(err)
	}
	check(owner, a, "GET", "/api/apps", "", 200, `"count":0`)
	if _, err := a.store.Pool().Exec(ctx, "UPDATE apps SET delete_finished_at=now() WHERE id=$1", app.ID); err != nil {
		t.Fatal(err)
	}
	check(other, b, "POST", "/apps/blog/deployments", "", 404, "app_not_found")
	check(admin, b, "GET", "/api/admin/apps", "", 200, `"total":0`)
	next := create()
	check(owner, b, "DELETE", del, "", 404, "app_not_found")
	check(admin, a, "POST", take, body, 404, "app_not_found")
	check(admin, b, "POST", restore, `{"version":1}`, 404, "app_not_found")
	check(owner, b, "GET", "/api/apps/blog", "", 200, fmt.Sprintf(`"id":%d`, next.ID))
	// 두 서버 중 한 곳만 변경하고, 다른 쪽은 먼저 처리된 상태를 보고 거절한다.
	taken := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		taken <- admin.appRequest(a, "POST", fmt.Sprintf("/api/admin/apps/%d/takedown", next.ID),
			fmt.Sprintf(`{"reason":%q,"version":0}`, strings.Repeat("가", 512)))
	}()
	deleted := owner.appRequest(b, "DELETE", fmt.Sprintf("/api/apps/blog?id=%d", next.ID), "")
	down := <-taken
	switch {
	case down.Code == 200 && deleted.Code == 409 && strings.Contains(deleted.Body.String(), "app_taken_down"):
		check(owner, b, "GET", "/api/apps/blog", "", 200, `"state":"taking_down"`)
	case deleted.Code == 202 && down.Code == 409 && strings.Contains(down.Body.String(), "app_deleting"):
		check(owner, a, "GET", "/api/apps/blog", "", 200, `"state":"deleting"`)
	default:
		t.Fatalf("takedown %d %s, delete %d %s", down.Code, down.Body, deleted.Code, deleted.Body)
	}
	records, err := a.store.ListDeployments(ctx, app.ID, 0, 100)
	data, _ := json.Marshal(records)
	if err != nil || strings.Contains(a.logs.String()+b.logs.String()+string(data), secret) {
		t.Fatal("failed checking secret exposure", err)
	}
}
