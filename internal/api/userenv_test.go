package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// envSecret은 비밀값으로 넣는 값이다. 어느 응답에도 나오면 안 된다.
const envSecret = "hidden-value-123"

const envPath = "/api/apps/blog/env"

func saveEnvPath(app store.UserApp) string { return fmt.Sprintf("%s?id=%d", envPath, app.ID) }
func deployEnvPath(app store.UserApp) string {
	return fmt.Sprintf("%s/deployments?id=%d", envPath, app.ID)
}

// wantVariables는 응답의 변수가 "이름=값"(값이 있을 때) 또는 "이름*"(비밀값)인지 본다.
func wantVariables(t *testing.T, resp map[string]any, want ...string) {
	t.Helper()
	list, ok := resp["variables"].([]any)
	got := []string{}
	for _, item := range list {
		v := fmt.Sprint(field(item, "name"))
		if field(item, "secret") == true {
			v += "*"
		}
		if value, ok := item.(map[string]any)["value"]; ok {
			v += "=" + fmt.Sprint(value)
		}
		got = append(got, v)
	}
	if !ok || !slices.Equal(got, append([]string{}, want...)) {
		t.Fatalf("variables = %q, want %q", got, want)
	}
	if strings.Contains(fmt.Sprint(resp), envSecret) {
		t.Fatalf("the response contains the secret: %v", resp)
	}
}

// 기준 2, 11, 18, 20: 두 서버에서 서로 다른 변수를 저장하면 둘 다 남고 같은 변수면 나중 것이 남는다. 저장은 배포를 만들지 않는다.
// 비밀값과 비밀값으로 바꾼 일반 변수의 값은 다시 볼 수 없고, 비밀값은 일반 변수로 바꿀 수 없다.
func TestUserEnvSaveAndRead(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	save := func(s *webServer, body string) map[string]any {
		t.Helper()
		return f.wantOK(f.owner, s, "PATCH", saveEnvPath(app), body, 200)
	}
	wantVariables(t, f.wantOK(f.owner, f.a, "GET", envPath, "", 200))
	wantVariables(t, save(f.a, `{"set":[{"name":"API_KEY","value":"`+envSecret+`"},{"name":"VITE_MODE","value":"dark"},{"name":"PORT","value":"9000"}]}`),
		"API_KEY*", "PORT=9000", "VITE_MODE=dark")
	save(f.b, `{"set":[{"name":"GREETING","value":" two\nlines\n","secret":false},{"name":"EMPTY","value":"","secret":false},{"name":"VITE_MODE","value":"light"}]}`)
	f.wantLogged(f.b, "environment variables saved", map[string]any{"user": f.ownerID, "app": app.ID, "set": 3, "unset": 0})
	wantVariables(t, f.wantOK(f.owner, f.a, "GET", envPath, "", 200),
		"API_KEY*", "EMPTY=", "GREETING= two\nlines\n", "PORT=9000", "VITE_MODE=light")

	wantVariables(t, save(f.a, `{"set":[{"name":"GREETING","secret":true}],"unset":["EMPTY","PORT","MISSING"]}`), "API_KEY*", "GREETING*", "VITE_MODE=light")
	f.wantError(f.owner, f.b, "PATCH", saveEnvPath(app), `{"set":[{"name":"GREETING","secret":false}]}`, 400, "env_secret_to_plain")
	wantVariables(t, save(f.b, `{"set":[{"name":"API_KEY","value":"plain","secret":false}],"unset":["API_KEY"]}`), "API_KEY=plain", "GREETING*", "VITE_MODE=light")

	if rows, err := f.a.store.ListDeployments(t.Context(), app.ID, 0, 10); err != nil || len(rows) != 1 {
		t.Fatalf("deployments = %+v, %v; want only the first one", rows, err)
	}
}

// badVariables는 넣을 수 없는 변수와 그 까닭의 코드, 응답에 있어야 할 변수 이름이다.
var badVariables = []struct{ variable, code, name string }{
	{`{"name":"1ST","value":"` + envSecret + `"}`, "invalid_env_name", "1ST"},
	{`{"name":"","value":"x"}`, "invalid_env_name", ""},
	{`{"name":"A-B","value":"x"}`, "invalid_env_name", "A-B"},
	{`{"name":"LIFTOFF_TOKEN","value":"x"}`, "reserved_env_name", "LIFTOFF_TOKEN"},
	{`{"name":"BAD","value":"` + envSecret + `\u0000"}`, "invalid_env_value", "BAD"},
	{`{"name":"NEW"}`, "env_value_required", "NEW"},
	{`{"name":"PORT","value":"0"}`, "invalid_env_port", "PORT"},
	{`{"name":"PORT","value":"65536"}`, "invalid_env_port", "PORT"},
	{`{"name":"PORT","value":"http"}`, "invalid_env_port", "PORT"},
	{`{"name":"PORT","value":"80","secret":true}`, "secret_env_port", "PORT"},
	{`{"name":"BIG","value":"` + strings.Repeat("x", 65536) + `"}`, "env_too_large", ""},
}

// wantEnvRejected는 응답이 code와 변수 이름으로 거절했고 값은 담지 않았는지 본다.
func wantEnvRejected(t *testing.T, what string, status int, resp map[string]any, code, name string) {
	t.Helper()
	got, _ := field(resp, "error", "name").(string)
	if status != 400 || field(resp, "error", "code") != code || got != name || field(resp, "error", "message") == "" {
		t.Errorf("%s = %d %v, want 400 %s for %q", what, status, resp, code, name)
	}
	if strings.Contains(fmt.Sprint(resp), envSecret) {
		t.Errorf("%s: the response contains the value: %v", what, resp)
	}
}

// 기준 15: 넣을 수 없는 변수가 하나라도 있으면 그 이름과 이유로 거절하고 아무것도 저장하지 않는다. 한도까지는 여러 줄과 기호가 든 값도 저장된다.
func TestUserEnvRejections(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	for _, tc := range badVariables {
		status, resp := f.call(f.owner, f.a, "PATCH", saveEnvPath(app), `{"set":[{"name":"GOOD","value":"x"},`+tc.variable+`]}`)
		wantEnvRejected(t, "PATCH "+tc.variable[:min(40, len(tc.variable))], status, resp, tc.code, tc.name)
	}
	for _, body := range []string{"", "[]", `{"set":{}}`, `{"variables":[]}`} {
		f.wantError(f.owner, f.a, "PATCH", saveEnvPath(app), body, 400, "invalid_request")
	}
	wantVariables(t, f.wantOK(f.owner, f.b, "GET", envPath, "", 200))

	// 이름(3바이트)까지 합쳐 65,536바이트다. 제어 문자는 JSON에서 여섯 배로 늘어난다.
	value := strings.Repeat("\x01", 65536-3)
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	f.wantOK(f.owner, f.a, "PATCH", saveEnvPath(app), `{"set":[{"name":"BIG","secret":false,"value":`+string(encoded)+`}]}`, 200)
	wantVariables(t, f.wantOK(f.owner, f.b, "GET", envPath, "", 200), "BIG="+value)
	status, resp := f.call(f.owner, f.a, "PATCH", saveEnvPath(app), `{"set":[{"name":"A","value":""}]}`)
	wantEnvRejected(t, "one byte over the limit", status, resp, "env_too_large", "")
}

// 기준 21, 22: 다른 사용자와 관리자에게는 없는 앱과 똑같이 답한다. 승인이 취소된 주인은 볼 수 있지만 저장하거나 배포할 수 없다.
func TestUserEnvAccess(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	const change = `{"set":[{"name":"MODE","value":"dark","secret":false},{"name":"KEY","value":"` + envSecret + `"}]}`
	f.wantOK(f.owner, f.a, "PATCH", saveEnvPath(app), change, 200)
	requests := []struct{ method, path, body string }{{"GET", envPath, ""}, {"PATCH", saveEnvPath(app), change}, {"POST", deployEnvPath(app), ""}}
	for _, r := range requests {
		f.wantError(f.guest, f.a, r.method, r.path, r.body, 401, "not_logged_in")
		for _, who := range []*browser{f.other, f.admin} {
			got := who.appRequest(f.b, r.method, r.path, r.body)
			missing := who.appRequest(f.b, r.method, strings.Replace(r.path, "blog", "missing", 1), r.body)
			if got.Code != 404 || got.Code != missing.Code || got.Body.String() != missing.Body.String() {
				t.Errorf("%s %s by another user = %d %s, want the answer of a missing app: %d %s", r.method, r.path, got.Code, got.Body, missing.Code, missing.Body)
			}
		}
	}
	for _, path := range []string{envPath, fmt.Sprintf("%s?id=%d", envPath, app.ID+1)} {
		f.wantError(f.owner, f.a, "PATCH", path, change, 404, "app_not_found")
		f.wantError(f.owner, f.a, "POST", strings.Replace(path, "env", "env/deployments", 1), "", 404, "app_not_found")
	}
	// 기준 29: 토큰 API로 등록한 앱에는 변수를 넣을 수 없다.
	operator, err := f.a.store.CreateApp(t.Context(), store.NewApp{Name: "ops", RepoURL: "/repos/ops", RepoKey: "/repos/ops", Branch: "main", HealthPath: "/up", Port: 80})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range requests {
		path := strings.Replace(strings.Replace(r.path, "blog", "ops", 1), fmt.Sprintf("id=%d", app.ID), fmt.Sprintf("id=%d", operator.ID), 1)
		f.wantError(f.owner, f.a, r.method, path, r.body, 404, "app_not_found")
	}
	f.wantOK(f.admin, f.a, "POST", revokePath(f.ownerID), "", 200)
	wantVariables(t, f.wantOK(f.owner, f.b, "GET", envPath, "", 200), "KEY*", "MODE=dark")
	f.wantError(f.owner, f.b, "PATCH", saveEnvPath(app), change, 403, "approval_required")
	f.wantError(f.owner, f.b, "POST", deployEnvPath(app), "", 403, "approval_required")
}

// deployNext는 다음 배포를 commit으로 시작한다. finish로 끝낸다.
func (f *removalFixture) deployNext(q *queue.Queue, commit string) queue.Job {
	f.t.Helper()
	ctx := f.t.Context()
	st := f.a.store
	if _, err := st.Pool().Exec(ctx, `UPDATE machines SET agent_seen_at = now(), reports_until = NULL`); err != nil {
		f.t.Fatal(err)
	}
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		f.t.Fatalf("turn = %+v, %v; want a deployment to start", turn, err)
	}
	job, err := q.StartChecked(ctx, *turn, 0, commit, "")
	if err != nil || job == nil {
		f.t.Fatalf("start = %+v, %v", job, err)
	}
	return *job
}

func (f *removalFixture) finish(q *queue.Queue, job queue.Job, res deploy.Result) {
	f.t.Helper()
	if res.Outcome == deploy.Succeeded {
		res.Image, res.Containers = fmt.Sprintf("sha256:image-%d", job.DeploymentID), []string{"blog-1"}
	}
	if err := q.Finish(f.t.Context(), job, res); err != nil {
		f.t.Fatal(err)
	}
	if err := q.Release(f.t.Context(), job); err != nil {
		f.t.Fatal(err)
	}
}

// wantEnvState는 앱과 앱 목록의 응답에서 적용되지 않은 변경이 있는지, 저장된 값을 쓰는 배포가 있는지를 본다.
func (f *removalFixture) wantEnvState(what string, unapplied, deploying bool) {
	f.t.Helper()
	got := f.wantOK(f.owner, f.b, "GET", "/api/apps/blog", "", 200)
	listed := field(f.wantOK(f.owner, f.a, "GET", "/api/apps", "", 200), "apps", "0")
	for _, app := range []any{got, listed} {
		if field(app, "env_unapplied") != unapplied || field(app, "env_deploying") != deploying {
			f.t.Fatalf("%s: env_unapplied %v, env_deploying %v; want %v, %v", what, field(app, "env_unapplied"), field(app, "env_deploying"), unapplied, deploying)
		}
	}
}

// 기준 2, 8, 9: 적용되지 않은 변경은 그 값으로 배포에 성공할 때까지 보이고, 배포하는 중에 다시 저장하면 그 배포가 새 값을 쓰지 않는 것도 보인다.
func TestUserEnvDeployment(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	q := queue.New(f.a.store, "worker")
	save := func(value string) {
		t.Helper()
		f.wantOK(f.owner, f.a, "PATCH", saveEnvPath(app), `{"set":[{"name":"MODE","value":"`+value+`","secret":false}]}`, 200)
	}
	request := func() int64 {
		t.Helper()
		resp := f.wantOK(f.owner, f.b, "POST", deployEnvPath(app), "", 202)
		if resp["auto_deploy_paused"] != false {
			t.Fatalf("response = %v", resp)
		}
		return int64(resp["deployment_id"].(float64))
	}
	save("zero")
	f.wantEnvState("before the first version serves", false, true)
	f.finish(q, f.deployNext(q, "first"), deploy.Result{Outcome: deploy.Succeeded})
	f.wantEnvState("after the first deployment", false, false)

	save("one")
	f.wantEnvState("saved only", true, false)
	id := request()
	f.wantLogged(f.b, "environment change accepted", map[string]any{"user": f.ownerID, "app": app.ID, "deployment": id})
	f.wantEnvState("waiting", true, true)
	job := f.deployNext(q, "")
	if job.DeploymentID != id || job.CommitSHA != "first" {
		t.Fatalf("started %+v, want deployment %d of the serving commit", job, id)
	}
	if got := f.wantOK(f.owner, f.a, "GET", "/api/apps/blog", "", 200); field(got, "last_deployment", "trigger") != "env_change" {
		t.Fatalf("last deployment = %v, want an environment change", field(got, "last_deployment"))
	}
	f.wantEnvState("running", true, true)
	save("two")
	f.wantEnvState("saved again while running", true, false)
	save("one")
	f.wantEnvState("taken back while running", true, true)
	f.finish(q, job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "it failed"})
	f.wantEnvState("failed", true, false)
	request()
	f.finish(q, f.deployNext(q, ""), deploy.Result{Outcome: deploy.Succeeded})
	f.wantEnvState("succeeded", false, false)

	save("three")
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE deployments SET build_charge = 'charged', build_minutes = 100000, build_charged_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	f.wantError(f.owner, f.a, "POST", deployEnvPath(app), "", 429, "build_minutes_exhausted")
	save("four")
	version := f.wantOK(f.admin, f.a, "GET", "/api/admin/apps", "", 200)
	f.wantOK(f.admin, f.a, "POST", takedownPath(app.ID), fmt.Sprintf(`{"version":%v,"reason":"maintenance"}`, field(version, "apps", "0", "version")), 200)
	save("five")
	f.wantError(f.owner, f.a, "POST", deployEnvPath(app), "", 409, "app_taken_down")
	wantVariables(t, f.wantOK(f.owner, f.b, "GET", envPath, "", 200), "MODE=five")
	f.wantOK(f.admin, f.b, "POST", restorePath(app.ID), fmt.Sprintf(`{"version":%v}`, field(version, "apps", "0", "version").(float64)+1), 200)
	f.wantOK(f.owner, f.a, "DELETE", deletePath(app.ID), "", 202)
	f.wantError(f.owner, f.a, "PATCH", saveEnvPath(app), `{"set":[{"name":"MODE","value":"six"}]}`, 409, "app_deleting")
	f.wantError(f.owner, f.a, "POST", deployEnvPath(app), "", 409, "app_deleting")
}

// 기준 20: 변수를 쓴 배포가 실패해 이유에 변수의 이름과 값이 들어가도 관리자 응답에는 이름도 값도, 변수에 관한 필드도 없다. 주인은 이유를 본다.
func TestAdminResponsesHaveNoEnv(t *testing.T) {
	f := newRemovalFixture(t)
	app := f.create()
	q := queue.New(f.a.store, "worker")
	f.wantOK(f.owner, f.a, "PATCH", saveEnvPath(app), `{"set":[{"name":"VITE_COLOR","value":"plum-value"},{"name":"PORT","value":"9143"},{"name":"API_KEY","value":"`+envSecret+`"}]}`, 200)
	for _, res := range []deploy.Result{
		{Stage: deploy.StageBuild, Code: deploy.BuildFailed, Reason: "build failed", Detail: &deploy.ReasonDetail{Output: "RUN echo $VITE_COLOR plum-value"}},
		{Stage: deploy.StageSwitch, Code: deploy.HealthFailed, Reason: "unhealthy", Detail: &deploy.ReasonDetail{Port: 9143, Path: "/"}},
	} {
		res.Outcome = deploy.Failed
		f.finish(q, f.deployNext(q, "first"), res)
		seen := fmt.Sprint(field(f.wantOK(f.owner, f.a, "GET", "/api/apps/blog", "", 200), "last_deployment", "reason"))
		if !strings.Contains(seen, "plum-value") && !strings.Contains(seen, "9143") {
			t.Fatalf("the owner sees %s, want the details of the failure", seen)
		}
		listed := f.wantOK(f.admin, f.b, "GET", "/api/admin/apps", "", 200)
		if field(listed, "apps", "0", "last_deployment", "reason", "code") != string(res.Code) {
			t.Fatalf("the admin sees %v, want the reason %s", listed, res.Code)
		}
		wantNoEnv(t, listed)
		f.wantOK(f.owner, f.a, "POST", deployEnvPath(app), "", 202)
	}
	down := f.wantOK(f.admin, f.a, "POST", takedownPath(app.ID), `{"version":0,"reason":"maintenance"}`, 200)
	wantNoEnv(t, down)
	wantNoEnv(t, f.wantOK(f.admin, f.a, "POST", restorePath(app.ID), fmt.Sprintf(`{"version":%v}`, down["version"]), 200))
}

// wantNoEnv는 관리자 응답에 변수의 이름이나 값, 변수에 관한 필드가 없는지 본다.
func wantNoEnv(t *testing.T, resp map[string]any) {
	t.Helper()
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	for _, found := range []string{"VITE_COLOR", "plum-value", "PORT", "9143", "API_KEY", envSecret, "env_unapplied", "env_deploying", "variables"} {
		if strings.Contains(string(raw), found) {
			t.Errorf("the admin response contains %q: %s", found, raw)
		}
	}
}

// 기준 1, 15: 앱을 만들 때 넣은 변수를 첫 배포가 쓴다. 넣을 수 없는 변수가 있으면 이름과 이유로 거절하고 앱을 만들지 않는다.
func TestCreateUserAppWithEnv(t *testing.T) {
	f := newUserAppsFixture(t, 3)
	body := func(env string) string { return strings.Replace(userAppBody, "}", `,"env":[`+env+`]}`, 1) }
	for _, tc := range badVariables {
		got := postAppResult(t, f.user, f.a, body(tc.variable))
		wantEnvRejected(t, "POST "+tc.variable[:min(40, len(tc.variable))], got.status, got.body, tc.code, tc.name)
	}
	f.user.wantError(f.a, "/api/apps/blog", 404, "app_not_found")

	created := postAppResult(t, f.user, f.a, body(`{"name":"API_KEY","value":"`+envSecret+`"},{"name":"VITE_MODE","value":"dark"},{"name":"PORT","value":"9000"}`))
	if created.status != 201 || strings.Contains(created.raw, envSecret) || created.body["env_unapplied"] != false || created.body["env_deploying"] != true {
		t.Fatalf("created = %d %s", created.status, created.raw)
	}
	w := f.user.appRequest(f.b, "GET", envPath, "")
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	wantVariables(t, env, "API_KEY*", "PORT=9000", "VITE_MODE=dark")

	r := &removalFixture{t: t, a: f.a}
	q := queue.New(f.a.store, "worker")
	if _, err := f.a.store.IssueMachineToken(t.Context(), "default"); err != nil {
		t.Fatal(err)
	}
	job := r.deployNext(q, "first")
	if !job.HasEnv || job.Port != 9000 {
		t.Fatalf("first deployment = %+v, want the variables and the port 9000", job)
	}
	var names map[string]bool
	if err := f.a.store.Pool().QueryRow(t.Context(), `SELECT jsonb_object_agg(v->>'name', v->'secret') FROM deployments d
		JOIN app_env_versions e ON e.id = d.env_version_id CROSS JOIN jsonb_array_elements(e.vars) v WHERE d.id = $1`, job.DeploymentID).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(names, map[string]bool{"API_KEY": true, "PORT": false, "VITE_MODE": false}) {
		t.Fatalf("the first deployment uses %v", names)
	}
}
