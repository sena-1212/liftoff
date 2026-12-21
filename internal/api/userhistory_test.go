package api

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sena-1212/liftoff/internal/store"
)

func TestUserHistoryAcrossServers(t *testing.T) {
	f := newRemovalFixture(t)
	one := f.create()
	two, err := f.a.store.CreateUserApp(t.Context(), store.UserApp{NewApp: store.NewApp{Name: "docs", Branch: "main", Port: 8080, RepoURL: "https://github.com/o/docs"}, OwnerID: f.ownerID, RepoID: 3, InstallationID: 3, FullName: "o/docs"}, "second", 2)
	if err != nil {
		t.Fatal(err)
	}
	type record struct {
		id, app int64
		status  string
	}
	records := []record{{one.Last.ID, one.ID, "queued"}, {two.Last.ID, two.ID, "queued"}}
	add := func(app int64, status string) {
		t.Helper()
		var id int64
		err := f.a.store.Pool().QueryRow(t.Context(), `INSERT INTO deployments(app_id,kind,status,commit_sha,failure_reason) VALUES($1,'auto',$2,'abc',$3) RETURNING id`, app, status, takedownSecret).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record{id, app, status})
	}
	for i := range 100 {
		for _, app := range []int64{one.ID, two.ID} {
			add(app, []string{"succeeded", "failed", "skipped", "canceled"}[i%4])
		}
	}
	add(one.ID, "running")
	add(two.ID, "verifying")
	slices.Reverse(records)
	for _, tc := range []struct {
		app    int64
		status string
	}{
		{}, {one.ID, ""}, {two.ID, "failed"}, {0, "in_progress"}, {0, "succeeded"}, {0, "failed"}, {0, "skipped"}, {0, "canceled"},
	} {
		path := "/api/deployments?status=" + tc.status
		if tc.app != 0 {
			path += fmt.Sprintf("&app=%d", tc.app)
		}
		var want []record
		for _, r := range records {
			progress := r.status == "queued" || r.status == "running" || r.status == "verifying"
			if (tc.app == 0 || r.app == tc.app) && (tc.status == "" || r.status == tc.status || tc.status == "in_progress" && progress) {
				want = append(want, r)
			}
		}
		a, b := f.a, f.b
		for offset := 0; offset < len(want); offset += 20 {
			url := path
			if offset > 0 {
				url += fmt.Sprintf("&before=%d", want[offset-1].id)
			}
			page := f.wantOK(f.owner, a, "GET", url, "", 200)
			items := page["deployments"].([]any)
			if len(items) != min(20, len(want)-offset) {
				t.Fatalf("%s: %d건", url, len(items))
			}
			for i, item := range items {
				r := want[offset+i]
				if field(item, "id") != float64(r.id) || field(item, "status") != r.status || field(item, "app", "id") != float64(r.app) || field(item, "serving") != false {
					t.Fatal(url, item, r)
				}
			}
			var cursor any
			if offset+20 < len(want) {
				cursor = float64(want[offset+19].id)
			}
			if next, ok := page["next_before"]; !ok || next != cursor {
				t.Fatal(url, page)
			}
			a, b = b, a
		}
	}
	page := f.wantOK(f.owner, f.a, "GET", "/api/deployments?limit=100", "", 200)
	if len(page["deployments"].([]any)) != 100 {
		t.Fatal(page)
	}
	// 완료 기준 16: 시작 방식·이유·커밋 메시지가 없는 기존 기록도 앱 화면과 같은 규칙으로 보인다.
	legacy := records[slices.IndexFunc(records, func(r record) bool { return r.status == "failed" })].id
	for _, item := range page["deployments"].([]any) {
		if field(item, "id") == float64(legacy) && (field(item, "trigger") != "push" || field(item, "commit_message") != nil || field(item, "redeployable") != true) {
			t.Fatal(item)
		}
	}
	if ld := f.wantOK(f.owner, f.b, "GET", fmt.Sprintf("/api/deployments/%d", legacy), "", 200); ld["trigger"] != "push" || ld["commit_message"] != nil || ld["latest"] != false || ld["status"] != "failed" {
		t.Fatal(ld)
	}
	path := fmt.Sprintf("/api/deployments/%d", records[0].id)
	d := f.wantOK(f.owner, f.a, "GET", path, "", 200)
	if !reflect.DeepEqual(d, f.wantOK(f.owner, f.b, "GET", path, "", 200)) || d["latest"] != true || d["trigger"] != "push" || field(d, "reason", "code") != "wait_liftoff" || d["redeployable"] != false {
		t.Fatal(d)
	}
	old := f.wantOK(f.owner, f.a, "GET", fmt.Sprintf("/api/deployments/%d", one.Last.ID), "", 200)
	if old["latest"] != false || old["trigger"] != "app_create" || old["reason"] != nil || field(old, "app", "name") != "blog" || field(old, "app", "branch") != "main" || field(old, "app", "repository_url") != "https://github.com/o/r" {
		t.Fatal(old)
	}
	if v, ok := old["serving_version"]; !ok || v != nil {
		t.Fatal(old)
	}
}

func TestUserHistoryAccess(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	const list = "/api/deployments"
	detail := fmt.Sprintf("%s/%d", list, app.Last.ID)
	for _, q := range []string{"limit=0", "limit=101", "status=running", "status=bad", "before=-1", "before=9223372036854775808", "app=0", "app=x"} {
		f.wantError(f.owner, f.a, "GET", list+"?"+q, "", 400, "invalid_request")
	}
	for _, who := range []*browser{f.other, f.admin} {
		for _, url := range []string{list, fmt.Sprintf("%s?app=%d", list, app.ID)} {
			page := f.wantOK(who, f.b, "GET", url, "", 200)
			if !reflect.DeepEqual(page, map[string]any{"deployments": []any{}, "next_before": nil}) {
				t.Fatal(page)
			}
		}
		other := who.appRequest(f.a, "GET", detail, "")
		missing := who.appRequest(f.b, "GET", list+"/999999", "")
		if other.Code != 404 || missing.Code != 404 || other.Body.String() != missing.Body.String() {
			t.Fatal(other, missing)
		}
	}
	f.wantOK(f.admin, f.a, "POST", revokePath(f.ownerID), "", 200)
	for _, path := range []string{list, detail} {
		f.wantError(f.guest, f.a, "GET", path, "", 401, "not_logged_in")
	}
	// 완료 기준 15: 승인이 취소돼도 자기 배포 이력과 상세는 그대로 보인다.
	if page := f.wantOK(f.owner, f.b, "GET", list, "", 200); field(page, "deployments", "0", "id") != float64(app.Last.ID) {
		t.Fatal(page)
	}
	if d := f.wantOK(f.owner, f.b, "GET", detail, "", 200); d["id"] != float64(app.Last.ID) {
		t.Fatal(d)
	}
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE users SET status='pending' WHERE id=$1`, f.ownerID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{list, detail} {
		f.wantError(f.owner, f.a, "GET", path, "", 403, "approval_required")
	}
}
