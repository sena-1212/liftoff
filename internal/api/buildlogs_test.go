package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// logFixture는 같은 DB와 시계를 쓰는 서버 두 대, 주인·다른 사용자, 연결된 에이전트를 준비한다.
type logFixture struct {
	*removalFixture
	clock        *storetest.Clock
	gh           *fakeGitHub
	q            *queue.Queue
	machineToken string
}

func newLogFixture(t *testing.T) *logFixture {
	t.Helper()
	clock := storetest.NewClock()
	configure := withClock(clock, func(s *Server) {
		s.AdminGitHubIDs = []int64{1}
		s.AppRemovalEnabled = true
	})
	a, gh, dsn := newWebServer(t, configure)
	f := &logFixture{removalFixture: &removalFixture{t: t, a: a, b: startWebServer(t, dsn, gh, configure),
		admin: newBrowser(t), owner: newBrowser(t), other: newBrowser(t), guest: newBrowser(t)}, clock: clock, gh: gh}
	f.admin.login(a, gh, account(1, "admin"))
	f.owner.login(a, gh, account(2, "owner"))
	f.other.login(a, gh, account(3, "other"))
	f.ownerID = userID(t, a, 2)
	f.admin.send(a, "POST", approvePath(f.ownerID), nil)
	f.admin.send(a, "POST", approvePath(userID(t, a, 3)), nil)
	ctx := t.Context()
	token, err := a.store.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := a.store.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	f.machineToken = token
	f.q = queue.New(a.store, "server")
	if _, err := f.q.Poll(ctx, machine, "agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// createApp은 주인의 앱을 만든다. 첫 배포가 대기한다.
func (f *logFixture) createApp(name string, repo int64) store.UserApp {
	f.t.Helper()
	app, err := f.a.store.CreateUserApp(f.t.Context(), store.UserApp{NewApp: store.NewApp{Name: name, Branch: "main", Port: 8080, RepoURL: "https://github.com/o/" + name},
		FullName: "o/" + name, OwnerID: f.ownerID, RepoID: repo, InstallationID: 3}, "first", 5)
	if err != nil {
		f.t.Fatal(err)
	}
	return app
}

// start는 가장 오래 기다린 배포를 시작한다.
func (f *logFixture) start() queue.Job {
	f.t.Helper()
	turn, err := f.q.ClaimTurn(f.t.Context(), queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		f.t.Fatal(turn, err)
	}
	job, err := f.q.StartNext(f.t.Context(), *turn)
	if err != nil || job == nil {
		f.t.Fatal(job, err)
	}
	return *job
}

// agentBuild는 job의 빌드 명령을 에이전트에게 보낸다(로컬 Docker 경로).
func (f *logFixture) agentBuild(job queue.Job) string {
	f.t.Helper()
	id, err := f.q.CreateCommand(f.t.Context(), job, queue.CommandBuild, deploy.BuildRequest{AppID: job.AppID, AppName: job.AppName, DeploymentID: job.DeploymentID})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// externalID는 시험에서 job의 외부 빌드에 쓰는 ID다.
func externalID(job queue.Job) string { return fmt.Sprintf("liftoff:%d", job.DeploymentID) }

// externalBuild는 외부 빌드(CodeBuild 경로)를 기록하고 그 빌드가 받을 로그 토큰을 만든다.
func (f *logFixture) externalBuild(job queue.Job) string {
	f.t.Helper()
	if err := f.q.StartExternalLog(f.t.Context(), job); err != nil {
		f.t.Fatal(err)
	}
	if err := f.q.RecordBuild(f.t.Context(), job, externalID(job)); err != nil {
		f.t.Fatal(err)
	}
	token, err := f.a.store.ExternalLogToken(f.t.Context(), externalID(job))
	if err != nil || token == "" {
		f.t.Fatalf("log token = %q, %v", token, err)
	}
	return token
}

// post는 빌더처럼 로그 조각을 보내고 상태와 본문을 돌려준다.
func (f *logFixture) post(s *webServer, path, token, query, body string) (int, map[string]any) {
	f.t.Helper()
	req := httptest.NewRequest("POST", path+"?"+query, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	w := httptest.NewRecorder()
	s.Config.Handler.ServeHTTP(w, req)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			f.t.Fatalf("POST %s: the response is not JSON: %s", path, w.Body)
		}
	}
	return w.Code, out
}

// chunk는 조각 하나를 보내고 받아들였는지 돌려준다. 요청이 200이 아니면 멈춘다.
type chunkSender func(s *webServer, query, body string) bool

func (f *logFixture) agentSender(command string) chunkSender {
	return func(s *webServer, query, body string) bool {
		f.t.Helper()
		status, resp := f.post(s, "/agent/v1/commands/"+command+"/logs", f.machineToken, query, body)
		if status != 200 {
			f.t.Fatalf("agent log %s = %d %v", query, status, resp)
		}
		return resp["accepted"] == true
	}
}

func (f *logFixture) tokenSender(token string) chunkSender {
	return func(s *webServer, query, body string) bool {
		f.t.Helper()
		status, resp := f.post(s, "/build/v1/logs", token, query, body)
		if status != 200 {
			f.t.Fatalf("build log %s = %d %v", query, status, resp)
		}
		return resp["accepted"] == true
	}
}

func detailPath(id int64) string { return fmt.Sprintf("/api/deployments/%d", id) }
func logsPath(id int64) string   { return fmt.Sprintf("/api/deployments/%d/logs", id) }

// stageStatuses는 상세의 단계 이름과 상태다.
func stageStatuses(d map[string]any) string {
	var out []string
	for _, s := range d["stages"].([]any) {
		out = append(out, fmt.Sprintf("%s:%s", field(s, "name"), field(s, "status")))
	}
	return strings.Join(out, " ")
}

// logText는 로그 응답의 조각을 "seq stage first_line|text" 줄로 적는다.
func logText(page map[string]any) string {
	var out []string
	for _, c := range page["chunks"].([]any) {
		out = append(out, fmt.Sprintf("%v %v %v|%v", field(c, "seq"), field(c, "stage"), field(c, "first_line"), field(c, "text")))
	}
	return strings.Join(out, "\n")
}

// 두 서버에 번갈아, 중복으로, 늦게 보내도 어느 서버에서 읽든 같은 로그와 단계다.
func TestBuildLogAcrossServers(t *testing.T) {
	f := newLogFixture(t)
	app := f.createApp("blog", 2)
	job := f.start()
	send := f.agentSender(f.agentBuild(job))
	id := app.Last.ID

	d := f.wantOK(f.owner, f.a, "GET", detailPath(id), "", 200)
	if stageStatuses(d) != "source:running build:waiting deploy:waiting" || !reflect.DeepEqual(d["logs"], map[string]any{"state": "stored", "missing": false, "trimmed_before_line": nil}) {
		t.Fatalf("before output: stages %s, logs %v", stageStatuses(d), d["logs"])
	}
	if field(d, "stages", "0", "started_at") == nil || field(d, "stages", "1", "started_at") != nil {
		t.Fatalf("stage times = %v", d["stages"])
	}

	if !send(f.a, "stage=source&seq=1", "cloning\n") || !send(f.b, "stage=source&seq=1", "cloning\n") {
		t.Fatal("a chunk or its duplicate was not accepted")
	}
	f.clock.Advance(3 * time.Second)
	if !send(f.b, "stage=build&seq=2", "step 1\nkey AKIAABCDEFGHIJKLMNOP\n") { // gitleaks:allow 가리기 시험용 가짜 값
		t.Fatal("build chunk was not accepted")
	}
	d = f.wantOK(f.owner, f.a, "GET", detailPath(id), "", 200)
	if !reflect.DeepEqual(d, f.wantOK(f.owner, f.b, "GET", detailPath(id), "", 200)) {
		t.Fatal("servers disagree on the deployment")
	}
	if stageStatuses(d) != "source:succeeded build:running deploy:waiting" || field(d, "stages", "0", "finished_at") == nil ||
		field(d, "stages", "0", "finished_at") != field(d, "stages", "1", "started_at") || field(d, "stages", "1", "finished_at") != nil {
		t.Fatalf("after the build stage began: %v", d["stages"])
	}
	page := f.wantOK(f.owner, f.a, "GET", logsPath(id), "", 200)
	if !reflect.DeepEqual(page, f.wantOK(f.owner, f.b, "GET", logsPath(id), "", 200)) {
		t.Fatal("servers disagree on the log")
	}
	if logText(page) != "1 source 1|cloning\n2 build 2|step 1\nkey [redacted]" || page["complete"] != false || page["next"] != nil {
		t.Fatalf("log = %v", page)
	}
	if after := f.wantOK(f.owner, f.b, "GET", logsPath(id)+"?after=1", "", 200); logText(after) != "2 build 2|step 1\nkey [redacted]" || after["generation"] != page["generation"] {
		t.Fatalf("log after 1 = %v", after)
	}

	// 배포가 끝난 뒤 늦게 온 끝 조각도 2분 안이면 받는다.
	if err := f.q.Finish(t.Context(), job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "docker build failed: boom"}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute)
	if !send(f.a, "stage=build&seq=3&end=true", "boom\n") {
		t.Fatal("late end chunk was not accepted")
	}
	page = f.wantOK(f.owner, f.b, "GET", logsPath(id), "", 200)
	d = f.wantOK(f.owner, f.b, "GET", detailPath(id), "", 200)
	if logText(page) != "1 source 1|cloning\n2 build 2|step 1\nkey [redacted]\n3 build 4|boom" || page["complete"] != true {
		t.Fatalf("finished log = %v", page)
	}
	if stageStatuses(d) != "source:succeeded build:failed deploy:skipped" || field(d, "logs", "missing") != false ||
		field(d, "stages", "1", "finished_at") == nil || field(d, "stages", "2", "started_at") != nil {
		t.Fatalf("finished: %v %v", d["stages"], d["logs"])
	}
	// 2분이 지나면 늦은 조각은 버리고, 끝난 상태는 그대로다.
	f.clock.Advance(2 * time.Minute)
	if send(f.b, "stage=build&seq=4", "too late\n") {
		t.Fatal("a chunk more than 2 minutes after the deployment finished was accepted")
	}
	if again := f.wantOK(f.owner, f.a, "GET", logsPath(id), "", 200); !reflect.DeepEqual(again, page) {
		t.Fatalf("log changed after the deployment finished: %v", again)
	}
}

// 빠진 번호가 있거나 끝 표시 없이 2분이 지나면 받지 못한 부분이 있다고 알린다.
func TestBuildLogMissing(t *testing.T) {
	f := newLogFixture(t)
	fail := func(job queue.Job) {
		t.Helper()
		if err := f.q.Finish(t.Context(), job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "docker build failed: x"}); err != nil {
			t.Fatal(err)
		}
	}
	gap := f.createApp("gap", 2)
	gapJob := f.start()
	sendGap := f.agentSender(f.agentBuild(gapJob))
	sendGap(f.a, "stage=source&seq=1", "one\n")
	sendGap(f.b, "stage=build&seq=3", "three\n")
	if d := f.wantOK(f.owner, f.a, "GET", detailPath(gap.Last.ID), "", 200); field(d, "logs", "missing") != true {
		t.Fatalf("log with a skipped chunk: %v", d["logs"])
	}
	fail(gapJob)

	silent := f.createApp("silent", 3)
	silentJob := f.start()
	f.agentSender(f.agentBuild(silentJob))(f.a, "stage=source&seq=1", "one\n")
	fail(silentJob)
	f.clock.Advance(time.Minute)
	if d, page := f.wantOK(f.owner, f.a, "GET", detailPath(silent.Last.ID), "", 200), f.wantOK(f.owner, f.a, "GET", logsPath(silent.Last.ID), "", 200); field(d, "logs", "missing") != false || page["complete"] != false {
		t.Fatalf("within 2 minutes: %v %v", d["logs"], page)
	}
	f.clock.Advance(time.Minute)
	if d, page := f.wantOK(f.owner, f.b, "GET", detailPath(silent.Last.ID), "", 200), f.wantOK(f.owner, f.b, "GET", logsPath(silent.Last.ID), "", 200); field(d, "logs", "missing") != true || page["complete"] != true || logText(page) != "1 source 1|one" {
		t.Fatalf("after 2 minutes: %v %v", d["logs"], page)
	}
}

// 같은 입력(받기 성공·빌드 실패)을 주면 두 빌더 경로의 단계와 로그 응답 모양이 같다.
func TestBuildLogSameForBothBuilders(t *testing.T) {
	f := newLogFixture(t)
	run := func(name string, repo int64, sender func(queue.Job) chunkSender) int64 {
		t.Helper()
		app := f.createApp(name, repo)
		job := f.start()
		send := sender(job)
		send(f.a, "stage=source&seq=1", "Cloning into src\n")
		send(f.b, "stage=build&seq=2", "#1 [internal] load build definition\nERROR: failed to solve\n")
		if err := f.q.Finish(t.Context(), job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "docker build failed: ERROR: failed to solve"}); err != nil {
			t.Fatal(err)
		}
		send(f.a, "stage=build&seq=3&end=1", "")
		return app.Last.ID
	}
	local := run("local", 2, func(job queue.Job) chunkSender { return f.agentSender(f.agentBuild(job)) })
	external := run("external", 3, func(job queue.Job) chunkSender { return f.tokenSender(f.externalBuild(job)) })
	shape := func(id int64) (string, any, string, any) {
		d := f.wantOK(f.owner, f.a, "GET", detailPath(id), "", 200)
		page := f.wantOK(f.owner, f.b, "GET", logsPath(id), "", 200)
		return stageStatuses(d), d["logs"], logText(page), page["complete"]
	}
	ls, ll, lt, lc := shape(local)
	es, el, et, ec := shape(external)
	if ls != es || !reflect.DeepEqual(ll, el) || lt != et || lc != ec || ls != "source:succeeded build:failed deploy:skipped" {
		t.Fatalf("local: %s %v %q %v\nexternal: %s %v %q %v", ls, ll, lt, lc, es, el, et, ec)
	}
}

func TestAgentBuildLogRequests(t *testing.T) {
	f := newLogFixture(t)
	f.createApp("blog", 2)
	job := f.start()
	command := f.agentBuild(job)
	path := "/agent/v1/commands/" + command + "/logs"
	other, err := f.a.store.IssueMachineToken(t.Context(), "edge")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, token, query, body string
		status                         int
		code                           string
	}{
		{"no token", path, "", "stage=source&seq=1", "x\n", 401, ""},
		{"another machine", path, other, "stage=source&seq=1", "x\n", 404, "command_not_found"},
		{"unknown command", "/agent/v1/commands/00000000-0000-0000-0000-000000000001/logs", f.machineToken, "stage=source&seq=1", "x\n", 404, "command_not_found"},
		{"bad stage", path, f.machineToken, "stage=deploy&seq=1", "x\n", 400, "invalid_request"},
		{"zero seq", path, f.machineToken, "stage=source&seq=0", "x\n", 400, "invalid_request"},
		{"bad end", path, f.machineToken, "stage=source&seq=1&end=maybe", "x\n", 400, "invalid_request"},
		{"too large", path, f.machineToken, "stage=source&seq=1", strings.Repeat("x", 512<<10+1), 413, ""},
	} {
		status, resp := f.post(f.a, tc.path, tc.token, tc.query, tc.body)
		if status != tc.status || (tc.code != "" && field(resp, "error", "code") != tc.code) {
			t.Errorf("%s: %d %v, want %d %s", tc.name, status, resp, tc.status, tc.code)
		}
	}
	// 무효가 된 명령의 조각은 결과처럼 200 accepted:false다.
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE commands SET status='void' WHERE id=$1`, command); err != nil {
		t.Fatal(err)
	}
	if status, resp := f.post(f.b, path, f.machineToken, "stage=source&seq=1", "x\n"); status != 200 || resp["accepted"] != false {
		t.Fatalf("void command: %d %v", status, resp)
	}
	if page := f.wantOK(f.owner, f.a, "GET", logsPath(job.DeploymentID), "", 200); logText(page) != "" {
		t.Fatalf("log after rejected chunks = %v", page)
	}
}

func TestExternalBuildLogRequests(t *testing.T) {
	f := newLogFixture(t)
	f.createApp("blog", 2)
	job := f.start()
	token := f.externalBuild(job)
	for _, tc := range []struct {
		name, token, query, body string
		status                   int
		code                     string
	}{
		{"no token", "", "stage=source&seq=1", "x\n", 401, "invalid_log_token"},
		{"bad stage", token, "stage=other&seq=1", "x\n", 400, "invalid_request"},
		{"too large", token, "stage=source&seq=1", strings.Repeat("x", 512<<10+1), 413, ""},
	} {
		status, resp := f.post(f.a, "/build/v1/logs", tc.token, tc.query, tc.body)
		if status != tc.status || (tc.code != "" && field(resp, "error", "code") != tc.code) {
			t.Errorf("%s: %d %v, want %d %s", tc.name, status, resp, tc.status, tc.code)
		}
	}
	if status, resp := f.post(f.a, "/build/v1/logs", "unknown-token", "stage=source&seq=1", "x\n"); status != 200 || resp["accepted"] != false {
		t.Fatalf("unknown token: %d %v", status, resp)
	}
	// 같은 시도의 토큰을 다시 받으면 앞 토큰은 더 쓰지 못한다.
	renewed := f.externalBuild(job)
	if !f.tokenSender(renewed)(f.b, "stage=source&seq=1", "ok\n") || f.tokenSender(token)(f.a, "stage=source&seq=2", "old\n") {
		t.Fatal("only the latest token of an attempt appends to its log")
	}
	if page := f.wantOK(f.owner, f.a, "GET", logsPath(job.DeploymentID), "", 200); logText(page) != "1 source 1|ok" {
		t.Fatalf("log = %v", page)
	}
}

// 로그 조회는 배포 상세와 같은 접근 규칙이다.
func TestBuildLogAccess(t *testing.T) {
	f := newLogFixture(t)
	app := f.createApp("blog", 2)
	job := f.start()
	f.agentSender(f.agentBuild(job))(f.a, "stage=source&seq=1", "cloning\n")
	path := logsPath(app.Last.ID)
	for _, q := range []string{"after=-1", "after=x", "after=1.5"} {
		f.wantError(f.owner, f.a, "GET", path+"?"+q, "", 400, "invalid_request")
	}
	missing := f.owner.appRequest(f.b, "GET", logsPath(999999), "")
	for _, who := range []*browser{f.other, f.admin} {
		other := who.appRequest(f.a, "GET", path, "")
		if other.Code != 404 || missing.Code != 404 || other.Body.String() != missing.Body.String() {
			t.Fatal(other.Code, other.Body, missing.Body)
		}
	}
	f.wantError(f.guest, f.a, "GET", path, "", 401, "not_logged_in")
	if err := f.q.Finish(t.Context(), job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "docker build failed: x"}); err != nil {
		t.Fatal(err)
	}
	// 삭제가 끝난 앱의 배포와, 같은 이름으로 다시 만든 앱에서 본 옛 배포도 같은 404다.
	if _, err := f.a.store.Pool().Exec(t.Context(), `UPDATE apps SET deleted_at=now(), offline_at=now(), delete_finished_at=now() WHERE id=$1`, app.ID); err != nil {
		t.Fatal(err)
	}
	f.createApp("blog", 2)
	if deleted := f.owner.appRequest(f.a, "GET", path, ""); deleted.Code != 404 || deleted.Body.String() != missing.Body.String() {
		t.Fatal(deleted.Code, deleted.Body)
	}
}

// 끝난 지 30일이 되면 정리 전이라도 로그와 출력 끝부분을 내지 않고, 이 기능 전의 배포는 저장된 끝부분을 보인다.
func TestBuildLogRetentionAndLegacy(t *testing.T) {
	f := newLogFixture(t)
	app := f.createApp("blog", 2)
	job := f.start()
	f.agentSender(f.agentBuild(job))(f.a, "stage=build&seq=1&end=1", "ERROR: boom\n")
	if err := f.q.Finish(t.Context(), job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "docker build failed: ERROR: boom",
		Detail: &deploy.ReasonDetail{Output: "ERROR: boom"}}); err != nil {
		t.Fatal(err)
	}
	var legacy int64
	if err := f.a.store.Pool().QueryRow(t.Context(), `INSERT INTO deployments(app_id,kind,status,commit_sha,failure_stage,failure_reason,reason_code,reason_detail,started_at,finished_at,build_started_at,build_finished_at)
		VALUES($1,'auto','failed','abc','build','docker build failed: old output','build_failed','{"output":"old output"}',$2,$2,$2,$2) RETURNING id`, app.ID, f.clock.Now()).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	d := f.wantOK(f.owner, f.a, "GET", detailPath(legacy), "", 200)
	if !reflect.DeepEqual(d["logs"], map[string]any{"state": "legacy", "missing": false, "trimmed_before_line": nil}) || field(d, "reason", "detail", "output") == nil {
		t.Fatalf("legacy deployment: %v %v", d["logs"], d["reason"])
	}
	if stageStatuses(d) != "source:succeeded build:failed deploy:skipped" {
		t.Fatalf("legacy stages = %s", stageStatuses(d))
	}
	if page := f.wantOK(f.owner, f.a, "GET", logsPath(legacy), "", 200); logText(page) != "" || page["complete"] != true {
		t.Fatalf("legacy log = %v", page)
	}

	codes := map[int64]any{}
	for _, id := range []int64{app.Last.ID, legacy} {
		codes[id] = field(f.wantOK(f.owner, f.a, "GET", detailPath(id), "", 200), "reason", "code")
	}
	f.clock.Advance(store.LogRetention - time.Second)
	// 로그인 세션은 30일 안에 끝나므로 다시 로그인한다.
	f.owner.login(f.a, f.gh, account(2, "owner"))
	for _, id := range []int64{app.Last.ID, legacy} {
		if d := f.wantOK(f.owner, f.a, "GET", detailPath(id), "", 200); field(d, "logs", "state") == "expired" {
			t.Fatalf("expired one second early: %v", d["logs"])
		}
	}
	f.clock.Advance(time.Second)
	for _, id := range []int64{app.Last.ID, legacy} {
		d := f.wantOK(f.owner, f.b, "GET", detailPath(id), "", 200)
		page := f.wantOK(f.owner, f.b, "GET", logsPath(id), "", 200)
		body := fmt.Sprint(d)
		if field(d, "logs", "state") != "expired" || field(d, "reason", "detail", "output") != nil || strings.Contains(body, "boom") || strings.Contains(body, "old output") ||
			logText(page) != "" || page["complete"] != true || d["status"] != "failed" || field(d, "reason", "code") != codes[id] {
			t.Fatalf("after 30 days: %v %v", d, page)
		}
	}
	// 토큰 API의 배포 기록도 출력을 내지 않는다.
	w := f.owner.appRequest(f.a, "GET", "/apps/blog/deployments", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "boom") || strings.Contains(w.Body.String(), "old output") {
		t.Fatalf("token API history = %d %s", w.Code, w.Body)
	}
}

func TestDeploymentStages(t *testing.T) {
	at := func(m int) *time.Time { v := time.Date(2026, 1, 1, 0, m, 0, 0, time.UTC); return &v }
	str := func(s string) *string { return &s }
	detail := func(status store.Status, edit func(*store.UserDeploymentDetail)) store.UserDeploymentDetail {
		d := store.UserDeploymentDetail{}
		d.Status = status
		d.StartedAt, d.BuildStartedAt = at(1), at(1)
		if edit != nil {
			edit(&d)
		}
		return d
	}
	log := func(boundary *time.Time) *store.BuildLogState { return &store.BuildLogState{BuildStageAt: boundary} }
	finished := func(stage string) func(*store.UserDeploymentDetail) {
		return func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log = at(9), at(5), log(at(3))
			if stage != "" {
				d.FailureStage = str(stage)
			}
		}
	}
	type stage struct {
		status          string
		started, finish *time.Time
	}
	for _, tc := range []struct {
		name string
		d    store.UserDeploymentDetail
		want [3]stage
	}{
		{"queued", detail(store.StatusQueued, func(d *store.UserDeploymentDetail) { d.StartedAt, d.BuildStartedAt = nil, nil }),
			[3]stage{{"waiting", nil, nil}, {"waiting", nil, nil}, {"waiting", nil, nil}}},
		{"fetching source", detail(store.StatusRunning, func(d *store.UserDeploymentDetail) { d.Log = log(nil) }),
			[3]stage{{"running", at(1), nil}, {"waiting", nil, nil}, {"waiting", nil, nil}}},
		{"building", detail(store.StatusRunning, func(d *store.UserDeploymentDetail) { d.Log = log(at(3)) }),
			[3]stage{{"succeeded", at(1), at(3)}, {"running", at(3), nil}, {"waiting", nil, nil}}},
		{"building without a log boundary", detail(store.StatusRunning, nil),
			[3]stage{{"succeeded", at(1), nil}, {"running", nil, nil}, {"waiting", nil, nil}}},
		{"starting", detail(store.StatusRunning, func(d *store.UserDeploymentDetail) {
			d.Log, d.BuildFinishedAt, d.CompletedStage = log(at(3)), at(5), str("build")
		}), [3]stage{{"succeeded", at(1), at(3)}, {"succeeded", at(3), at(5)}, {"running", at(5), nil}}},
		{"verifying", detail(store.StatusVerifying, func(d *store.UserDeploymentDetail) {
			d.Log, d.BuildFinishedAt, d.CompletedStage = log(at(3)), at(5), str("start")
		}), [3]stage{{"succeeded", at(1), at(3)}, {"succeeded", at(3), at(5)}, {"verifying", at(5), nil}}},
		{"source failed", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log, d.FailureStage, d.ReasonCode = at(9), at(2), log(nil), str("build"), deploy.BranchMissing
		}), [3]stage{{"failed", at(1), at(2)}, {"skipped", nil, nil}, {"skipped", nil, nil}}},
		{"branch missing without a log", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.FailureStage, d.ReasonCode = at(9), at(2), str("build"), deploy.BranchMissing
		}), [3]stage{{"failed", at(1), at(2)}, {"skipped", nil, nil}, {"skipped", nil, nil}}},
		{"access lost while fetching source", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.FailureStage, d.ReasonCode = at(9), at(2), str("build"), deploy.AccessLost
		}), [3]stage{{"failed", at(1), at(2)}, {"skipped", nil, nil}, {"skipped", nil, nil}}},
		{"GitHub unavailable while fetching source", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.FailureStage, d.ReasonCode = at(9), at(2), str("build"), deploy.GitHubUnavailable
		}), [3]stage{{"failed", at(1), at(2)}, {"skipped", nil, nil}, {"skipped", nil, nil}}},
		// 배포 전 확인에서 막히면 소스를 받기 시작하지 않았다.
		{"access lost before the build", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.BuildStartedAt, d.FinishedAt, d.FailureStage, d.ReasonCode = nil, at(9), str("check"), deploy.AccessLost
		}), [3]stage{{"skipped", nil, nil}, {"skipped", nil, nil}, {"skipped", nil, nil}}},
		{"build failed", detail(store.StatusFailed, finished("build")),
			[3]stage{{"succeeded", at(1), at(3)}, {"failed", at(3), at(5)}, {"skipped", nil, nil}}},
		{"build failed without a log", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.FailureStage = at(9), at(5), str("build")
		}), [3]stage{{"succeeded", at(1), nil}, {"failed", nil, at(5)}, {"skipped", nil, nil}}},
		{"start failed", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			finished("start")(d)
			d.CompletedStage = str("build")
		}), [3]stage{{"succeeded", at(1), at(3)}, {"succeeded", at(3), at(5)}, {"failed", at(5), at(9)}}},
		{"switch failed", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			finished("switch")(d)
			d.CompletedStage = str("start")
		}), [3]stage{{"succeeded", at(1), at(3)}, {"succeeded", at(3), at(5)}, {"failed", at(5), at(9)}}},
		{"canceled while building", detail(store.StatusCanceled, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log = at(9), at(5), log(at(3))
		}), [3]stage{{"succeeded", at(1), at(3)}, {"canceled", at(3), at(5)}, {"skipped", nil, nil}}},
		{"succeeded", detail(store.StatusSucceeded, func(d *store.UserDeploymentDetail) {
			finished("")(d)
			d.CompletedStage = str("switch")
		}), [3]stage{{"succeeded", at(1), at(3)}, {"succeeded", at(3), at(5)}, {"succeeded", at(5), at(9)}}},
		{"resume without a build", detail(store.StatusSucceeded, func(d *store.UserDeploymentDetail) {
			d.BuildStartedAt, d.FinishedAt, d.CompletedStage = nil, at(9), str("switch")
		}), [3]stage{{"skipped", nil, nil}, {"skipped", nil, nil}, {"succeeded", at(1), at(9)}}},
		{"resume running", detail(store.StatusRunning, func(d *store.UserDeploymentDetail) { d.BuildStartedAt = nil }),
			[3]stage{{"skipped", nil, nil}, {"skipped", nil, nil}, {"running", at(1), nil}}},
		{"check failed", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.BuildStartedAt, d.FinishedAt, d.FailureStage = nil, at(9), str("check")
		}), [3]stage{{"skipped", nil, nil}, {"skipped", nil, nil}, {"skipped", nil, nil}}},
		{"skipped before starting", detail(store.StatusSkipped, func(d *store.UserDeploymentDetail) {
			d.StartedAt, d.BuildStartedAt, d.FinishedAt = nil, nil, at(9)
		}), [3]stage{{"skipped", nil, nil}, {"skipped", nil, nil}, {"skipped", nil, nil}}},
		// 로그를 보내지 않는 옛 에이전트의 빌드 실패도 실패 코드대로 빌드 단계다.
		{"build failed without log chunks", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log, d.FailureStage, d.ReasonCode = at(9), at(5), log(nil), str("build"), deploy.BuildFailed
		}), [3]stage{{"succeeded", at(1), nil}, {"failed", nil, at(5)}, {"skipped", nil, nil}}},
		{"build timed out without log chunks", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log, d.FailureStage, d.ReasonCode = at(9), at(5), log(nil), str("build"), deploy.BuildTimeout
		}), [3]stage{{"succeeded", at(1), nil}, {"failed", nil, at(5)}, {"skipped", nil, nil}}},
		{"build method missing without log chunks", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log, d.FailureStage, d.ReasonCode = at(9), at(5), log(nil), str("build"), deploy.BuildMethodMissing
		}), [3]stage{{"succeeded", at(1), nil}, {"failed", nil, at(5)}, {"skipped", nil, nil}}},
		{"start command missing without log chunks", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log, d.FailureStage, d.ReasonCode = at(9), at(5), log(nil), str("build"), deploy.StartCommandMissing
		}), [3]stage{{"succeeded", at(1), nil}, {"failed", nil, at(5)}, {"skipped", nil, nil}}},
		// 빌드 끝 시각 없이 취소된 뒤 늦게 온 첫 빌드 조각도 배포 끝보다 늦은 시작 시각을 만들지 않는다.
		{"build chunk after a cancel", detail(store.StatusCanceled, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.Log = at(4), log(at(7))
		}), [3]stage{{"succeeded", at(1), at(4)}, {"canceled", at(4), at(4)}, {"skipped", nil, nil}}},
		// 빌드가 끝난 뒤 늦게 온 첫 빌드 조각이 빌드 끝보다 늦은 시작 시각을 만들지 않는다.
		{"build chunk after the build finished", detail(store.StatusFailed, func(d *store.UserDeploymentDetail) {
			d.FinishedAt, d.BuildFinishedAt, d.Log, d.FailureStage, d.ReasonCode = at(9), at(5), log(at(7)), str("build"), deploy.BuildFailed
		}), [3]stage{{"succeeded", at(1), at(5)}, {"failed", at(5), at(5)}, {"skipped", nil, nil}}},
	} {
		got := deploymentStages(tc.d)
		for i, name := range []string{"source", "build", "deploy"} {
			w := tc.want[i]
			if got[i].Name != name || got[i].Status != w.status || !reflect.DeepEqual(got[i].StartedAt, w.started) || !reflect.DeepEqual(got[i].FinishedAt, w.finish) {
				t.Errorf("%s: %s = %s %v %v, want %s %v %v", tc.name, name, got[i].Status, got[i].StartedAt, got[i].FinishedAt, w.status, w.started, w.finish)
			}
		}
	}
}

// 에이전트 클라이언트가 보낸 조각을 서버가 그대로 받는다.
func TestAgentClientSendsBuildLog(t *testing.T) {
	f := newLogFixture(t)
	f.createApp("blog", 2)
	job := f.start()
	command := f.agentBuild(job)
	client := agent.NewHTTPServer(f.b.URL, f.machineToken)
	for _, c := range []protocol.LogChunk{
		{Stage: deploy.LogStageSource, Seq: 1, Body: []byte("cloning\n")},
		{Stage: deploy.LogStageBuild, Seq: 2, Body: []byte("step\n"), End: true},
	} {
		if ok, err := client.BuildLog(t.Context(), command, c); err != nil || !ok {
			t.Fatalf("chunk %d: %v, %v", c.Seq, ok, err)
		}
	}
	if page := f.wantOK(f.owner, f.a, "GET", logsPath(job.DeploymentID), "", 200); logText(page) != "1 source 1|cloning\n2 build 2|step" {
		t.Fatalf("log = %v", page)
	}
}

// 보관 기간이 지나 로그를 지운 뒤에도 단계는 그대로다.
func TestDeploymentStagesAfterLogsPruned(t *testing.T) {
	f := newLogFixture(t)
	app := f.createApp("blog", 2)
	job := f.start()
	send := f.tokenSender(f.externalBuild(job))
	if !send(f.a, "stage=source&seq=1", "cloning\n") {
		t.Fatal("chunk was not accepted")
	}
	if err := f.q.Finish(t.Context(), job, deploy.Result{Outcome: deploy.Canceled, Stage: deploy.StageBuild}); err != nil {
		t.Fatal(err)
	}
	before := f.wantOK(f.owner, f.a, "GET", detailPath(app.Last.ID), "", 200)
	if stageStatuses(before) != "source:canceled build:skipped deploy:skipped" {
		t.Fatalf("stages = %s", stageStatuses(before))
	}
	f.clock.Advance(store.LogRetention + time.Second)
	if n, _, err := f.a.store.PruneBuildLogs(t.Context()); err != nil || n == 0 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	f.owner.login(f.a, f.gh, account(2, "owner"))
	after := f.wantOK(f.owner, f.b, "GET", detailPath(app.Last.ID), "", 200)
	if field(after, "logs", "state") != "expired" || !reflect.DeepEqual(after["stages"], before["stages"]) {
		t.Fatalf("after prune: logs %v, stages %v, want %v", after["logs"], after["stages"], before["stages"])
	}
}
