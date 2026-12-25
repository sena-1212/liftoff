package api

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/remote"
	"github.com/sena-1212/liftoff/internal/store"
)

func TestUserDeploymentRequests(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	latest := fmt.Sprintf("/api/apps/blog/deployments?id=%d", app.ID)
	again := fmt.Sprintf("/api/apps/blog/deployments/%d/redeploy?id=%d", app.Last.ID, app.ID)
	for _, path := range []string{latest, again} {
		f.wantError(f.guest, f.a, "POST", path, "", 401, "not_logged_in")
		f.wantError(f.other, f.disabled, "POST", path, "", 404, "app_not_found")
		f.wantError(f.admin, f.a, "POST", path, "", 404, "app_not_found")
	}
	f.wantError(f.owner, f.disabled, "POST", latest, "", 503, "deploy_latest_disabled")
	f.wantError(f.owner, f.b, "POST", again, "", 409, "not_redeployable")
	f.wantOK(f.admin, f.a, "POST", revokePath(f.ownerID), "", 200)
	f.wantOK(f.owner, f.b, "GET", "/api/apps/blog", "", 200)
	for _, path := range []string{latest, again} {
		f.wantError(f.owner, f.b, "POST", path, "", 403, "approval_required")
	}
	f.wantOK(f.admin, f.a, "POST", approvePath(f.ownerID), "", 200)
	rows, err := f.a.store.ListDeployments(t.Context(), app.ID, 0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	f.wantOK(f.owner, f.b, "POST", latest, "", 202)
	unresolved := f.wantOK(f.owner, f.a, "GET", "/api/apps/blog", "", 200)
	pendingID := int64(field(unresolved, "last_deployment", "id").(float64))
	f.wantLogged(f.b, "deploy latest accepted", map[string]any{"user": f.ownerID, "app": app.ID, "deployment": pendingID})
	redeployed := int64(field(f.wantOK(f.owner, f.a, "POST", again, "", 202), "deployment_id").(float64))
	f.wantLogged(f.a, "redeploy accepted", map[string]any{"user": f.ownerID, "app": app.ID, "source": app.Last.ID, "deployment": redeployed})
	f.wantError(f.owner, f.b, "POST", fmt.Sprintf("/api/apps/blog/deployments/%d/redeploy?id=%d", pendingID, app.ID), "", 409, "not_redeployable")
	got := f.wantOK(f.owner, f.b, "GET", "/api/apps/blog", "", 200)
	if field(got, "last_deployment", "trigger") != "redeploy" || field(got, "last_deployment", "commit_sha") != "first" || field(got, "last_deployment", "redeployable") != false {
		t.Fatal(got)
	}
	f.wantOK(f.owner, f.a, "DELETE", deletePath(app.ID), "", 202)
	for _, path := range []string{latest, again} {
		f.wantError(f.owner, f.a, "POST", path, "", 409, "app_deleting")
	}
}

// wantLogged는 서버가 msg를 그 값들과 함께 한 번 남겼는지 본다.
func (f *removalFixture) wantLogged(s *webServer, msg string, want map[string]any) {
	f.t.Helper()
	found := 0
	for line := range strings.Lines(s.logs.String()) {
		var got map[string]any
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			f.t.Fatal(err)
		}
		if got["msg"] != msg {
			continue
		}
		found++
		for key, value := range want {
			if fmt.Sprint(got[key]) != fmt.Sprint(value) {
				f.t.Errorf("%q has %s=%v, want %v: %s", msg, key, got[key], value, line)
			}
		}
	}
	if found != 1 {
		f.t.Errorf("%q is logged %d times, want once", msg, found)
	}
}

// signUpOn15th는 가입한 날을 15일(한국 시간)로 바꾼다.
func signUpOn15th(t *testing.T, st *store.Store, userID int64) {
	t.Helper()
	if _, err := st.Pool().Exec(t.Context(), `UPDATE users SET created_at = '2026-01-15 12:00+09' WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
}

// wantRetryOn15th는 Retry-After가 다음 15일 0시(한국 시간)까지 남은 초인지 본다.
func wantRetryOn15th(t *testing.T, header string) {
	t.Helper()
	now := time.Now().In(time.FixedZone("KST", 9*60*60))
	reset := time.Date(now.Year(), now.Month(), 15, 0, 0, 0, 0, now.Location())
	if !reset.After(now) {
		reset = reset.AddDate(0, 1, 0)
	}
	seconds, err := strconv.Atoi(header)
	if off := time.Duration(seconds)*time.Second - reset.Sub(now); err != nil || off.Abs() > time.Minute {
		t.Fatalf("Retry-After = %q, want the seconds until %v", header, reset)
	}
}

func TestUserDeploymentFailureAndUsage(t *testing.T) {
	f := newRemovalFixture(t)
	ctx := t.Context()
	st := f.a.store
	if _, err := st.Pool().Exec(ctx, `UPDATE users SET app_limit=5,monthly_build_minutes=2 WHERE id=$1`, f.ownerID); err != nil {
		t.Fatal(err)
	}
	signUpOn15th(t, st, f.ownerID)
	empty := f.wantOK(f.owner, f.b, "GET", "/api/apps", "", 200)
	if field(empty, "limit") != float64(5) || field(empty, "usage", "limit_minutes") != float64(2) || field(empty, "usage", "reset_at") == nil {
		t.Fatal(empty)
	}
	app := f.create()
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "worker")
	run := func(failure error, sha string) *queue.Job {
		if _, err := q.Poll(ctx, machine, "agent", nil, nil); err != nil {
			t.Fatal(err)
		}
		turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
		if err != nil || turn == nil {
			t.Fatal(turn, err)
		}
		job, err := q.StartChecked(ctx, *turn, 0, sha, "title "+sha)
		if err != nil || job == nil {
			t.Fatal(job, err)
		}
		flow := deploy.Flow{Builder: &deploytest.FakeBuilder{Err: failure}, Runtime: &deploytest.FakeRuntime{}, Proxy: &deploytest.FakeProxy{}}
		res := flow.Run(ctx, job.DeployJob(""), remote.For(q, *job))
		if res.Outcome == deploy.Unknown {
			t.Fatalf("result: %+v", res)
		}
		if err := q.Release(ctx, *job); err != nil {
			t.Fatal(err)
		}
		return job
	}
	first := run(nil, "a")
	latest := fmt.Sprintf("/api/apps/blog/deployments?id=%d", app.ID)
	f.wantOK(f.owner, f.a, "POST", latest, "", 202)
	run(deploy.Failf("internal-db-host %s", takedownSecret), "b")
	for _, p := range []string{"/api/apps/blog", "/api/apps"} {
		got := f.wantOK(f.owner, f.b, "GET", p, "", 200)
		if strings.Contains(fmt.Sprint(got), "internal-db-host") {
			t.Fatal("internal address leaked")
		}
		var item any = got
		if p == "/api/apps" {
			item = field(got, "apps", "0")
		}
		if field(item, "service_state") != "serving" || field(item, "serving_version", "commit_message") != "title a" || field(item, "last_deployment", "reason", "code") != "liftoff" || field(item, "last_deployment", "redeployable") != true || field(item, "last_deployment", "commit_sha") != "b" {
			t.Fatal(item)
		}
	}
	f.wantOK(f.owner, f.b, "POST", latest, "", 202)
	failed := run(deploy.BuildError("compile failed AKIAAAAAAAAAAAAAAAAA"), "c")
	history := f.wantOK(f.owner, f.b, "GET", "/api/deployments", "", 200)
	if field(history, "deployments", "2", "serving") != true || field(history, "deployments", "0", "reason", "detail") != nil {
		t.Fatal(history)
	}
	detail := f.wantOK(f.owner, f.a, "GET", fmt.Sprintf("/api/deployments/%d", failed.DeploymentID), "", 200)
	if detail["latest"] != true || detail["serving"] != false || field(detail, "serving_version", "commit_sha") != "a" || field(detail, "serving_version", "commit_message") != "title a" || field(detail, "serving_version", "started_at") == nil || field(detail, "reason", "detail", "output") != "compile failed [redacted]" {
		t.Fatal(detail)
	}
	got := f.wantOK(f.owner, f.a, "GET", "/api/apps/blog", "", 200)
	if field(got, "last_deployment", "reason", "detail", "output") != "compile failed [redacted]" {
		t.Fatal(got)
	}
	f.wantOK(f.owner, f.a, "POST", latest, "", 202)
	run(nil, "d")
	if _, err := q.RequestRollback(ctx, app.ID, first.DeploymentID); err != nil {
		t.Fatal(err)
	}
	f.wantError(f.owner, f.b, "POST", latest, "", 409, "rollback_unfinished")
	f.wantError(f.owner, f.a, "POST", fmt.Sprintf("/api/apps/blog/deployments/%d/redeploy?id=%d", first.DeploymentID, app.ID), "", 409, "rollback_unfinished")
	if _, err := st.Pool().Exec(ctx, `UPDATE deployments SET build_charge='charged',build_minutes=2,build_charged_at=now() WHERE id=$1`, first.DeploymentID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{latest, fmt.Sprintf("/api/apps/blog/deployments/%d/redeploy?id=%d", first.DeploymentID, app.ID)} {
		w := f.owner.appRequest(f.b, "POST", path, "")
		if w.Code != 429 || !strings.Contains(w.Body.String(), "build_minutes_exhausted") {
			t.Fatal(w.Code, w.Body)
		}
		wantRetryOn15th(t, w.Header().Get("Retry-After"))
	}
}

func TestLegacyDeploymentReason(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	if _, err := f.a.store.Pool().Exec(t.Context(), `INSERT INTO deployments(app_id,kind,status,commit_sha,failure_reason) VALUES($1,'auto','skipped','a',$2)`, app.ID, takedownSecret); err != nil {
		t.Fatal(err)
	}
	got := f.wantOK(f.owner, f.b, "GET", "/api/apps/blog", "", 200)
	if field(got, "last_deployment", "trigger") != "push" || field(got, "last_deployment", "reason") != nil {
		t.Fatal(got)
	}
}

func TestAdminBuildLimitAndCreateRejection(t *testing.T) {
	f := newUserAppsFixture(t, 3)
	f.a.api.DeployLatestEnabled = true
	created := postAppResult(t, f.admin, f.b, userAppBody)
	if created.status != 201 || field(created.body, "last_deployment", "trigger") != "app_create" {
		t.Fatal(created)
	}
	id := int64(created.body["id"].(float64))
	path := fmt.Sprintf("/api/apps/blog/deployments?id=%d", id)
	if w := f.admin.appRequest(f.a, "POST", path, ""); w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE deployments SET build_charge='charged',build_minutes=200,build_charged_at=now() WHERE app_id=$1 AND status='skipped'`, id); err != nil {
		t.Fatal(err)
	}
	signUpOn15th(t, f.a.store, userID(t, f.a, 1))
	w := f.admin.postApp(f.b, strings.Replace(userAppBody, "blog", "second", 1))
	wantRetryOn15th(t, w.Header().Get("Retry-After"))
	if w.Code != 429 || !strings.Contains(w.Body.String(), "build_minutes_exhausted") {
		t.Fatal(w.Code, w.Body)
	}
	f.admin.wantError(f.a, "/api/apps/second", 404, "app_not_found")
	unavailable := strings.Replace(userAppBody, `"repo":"r"`, `"repo":"error"`, 1)
	if w := f.admin.postApp(f.a, unavailable); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal(w.Code, w.Body)
	}
}

func TestUserDeployTakenDown(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	f.wantOK(f.admin, f.a, "POST", takedownPath(app.ID), `{"version":0,"reason":"maintenance"}`, 200)
	for _, path := range []string{fmt.Sprintf("/api/apps/blog/deployments?id=%d", app.ID), fmt.Sprintf("/api/apps/blog/deployments/%d/redeploy?id=%d", app.Last.ID, app.ID)} {
		f.wantError(f.owner, f.b, "POST", path, "", 409, "app_taken_down")
	}
}
