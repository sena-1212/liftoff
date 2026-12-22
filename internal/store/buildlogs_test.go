package store_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// logFixture는 주인의 앱과 진행 중인 배포 하나다.
type logFixture struct {
	st         *store.Store
	clock      *storetest.Clock
	owner, app int64
	deployment int64
}

func newLogFixture(t *testing.T) logFixture {
	t.Helper()
	st, _ := storetest.New(t)
	clock := storetest.Freeze(st)
	ctx := t.Context()
	u := signIn(t, st, 1, "owner")
	a, err := st.CreateUserApp(ctx, userApp("logs", u.ID), "sha", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE deployments SET status='running', started_at=$2, build_started_at=$2, generation=1 WHERE id=$1`,
		a.Last.ID, st.Now()); err != nil {
		t.Fatal(err)
	}
	return logFixture{st: st, clock: clock, owner: u.ID, app: a.ID, deployment: a.Last.ID}
}

func (f logFixture) start(t *testing.T, generation int64) string {
	t.Helper()
	ctx := t.Context()
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	token, err := f.st.StartBuildLog(ctx, tx, f.deployment, generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return token
}

func (f logFixture) append(t *testing.T, generation, seq int64, stage deploy.LogStage, body string, end bool) bool {
	t.Helper()
	ok, err := f.st.AppendBuildLog(t.Context(), store.BuildLogRef{DeploymentID: f.deployment, Generation: generation},
		store.LogAppend{Seq: seq, Stage: stage, Body: []byte(body), End: end})
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func (f logFixture) finish(t *testing.T) {
	t.Helper()
	if _, err := f.st.Pool().Exec(t.Context(), `UPDATE deployments SET status='failed', failure_stage='build', finished_at=$2, build_finished_at=$2 WHERE id=$1`,
		f.deployment, f.st.Now()); err != nil {
		t.Fatal(err)
	}
}

// readAll은 커서를 따라 끝까지 읽고 줄 번호와 줄을 돌려준다.
func (f logFixture) readAll(t *testing.T) (store.BuildLogPage, []string) {
	t.Helper()
	var after int64
	var lines []string
	var last store.BuildLogPage
	for {
		page, err := f.st.ReadBuildLog(t.Context(), f.owner, f.deployment, after)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page.Chunks {
			for i, line := range strings.Split(c.Text, "\n") {
				lines = append(lines, fmt.Sprintf("%d %s %s", c.FirstLine+int64(i), c.Stage, line))
			}
			after = c.Seq
		}
		last = page
		if page.Next == nil {
			return last, lines
		}
	}
}

func (f logFixture) state(t *testing.T) store.UserDeploymentDetail {
	t.Helper()
	d, err := f.st.GetUserDeployment(t.Context(), f.owner, f.deployment)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestBuildLogDropsDuplicateLateAndOldChunks(t *testing.T) {
	f := newLogFixture(t)
	f.start(t, 1)
	if !f.append(t, 1, 1, deploy.LogStageSource, "clone\n", false) || !f.append(t, 1, 2, deploy.LogStageBuild, "step 1\nstep 2\n", false) {
		t.Fatal("chunks in order were not accepted")
	}
	f.append(t, 1, 1, deploy.LogStageSource, "clone again\n", false) // 응답을 잃은 재전송
	if f.append(t, 0, 3, deploy.LogStageBuild, "older attempt\n", false) {
		t.Fatal("a chunk of an older attempt was accepted")
	}
	if got := f.state(t); got.Log == nil || got.Log.Gap || got.Log.BuildStageAt == nil {
		t.Fatalf("log state = %+v", got.Log)
	}
	f.append(t, 1, 4, deploy.LogStageBuild, "step 4\n", false) // 3번이 빠졌다
	f.append(t, 1, 5, deploy.LogStageBuild, "", true)
	page, lines := f.readAll(t)
	want := []string{"1 source clone", "2 build step 1", "3 build step 2", "4 build step 4"}
	if strings.Join(lines, "|") != strings.Join(want, "|") || page.Generation != 1 || page.Complete {
		t.Fatalf("lines = %q, page = %+v", lines, page)
	}
	if got := f.state(t); !got.Log.Gap || !got.Log.Ended {
		t.Fatalf("log state = %+v, want gap and end", got.Log)
	}
	if f.append(t, 1, 6, deploy.LogStageBuild, "after end\n", false) {
		t.Fatal("a chunk after the end mark was accepted")
	}

	// 다시 빌드하면 새 시도의 로그로 바꾸고, 앞 시도의 늦은 조각은 버린다.
	f.start(t, 2)
	f.append(t, 2, 1, deploy.LogStageSource, "retry\n", false)
	if f.append(t, 1, 7, deploy.LogStageBuild, "late from attempt 1\n", false) {
		t.Fatal("a late chunk of the previous attempt was accepted")
	}
	page, lines = f.readAll(t)
	if strings.Join(lines, "|") != "1 source retry" || page.Generation != 2 {
		t.Fatalf("after retry lines = %q, generation %d", lines, page.Generation)
	}
	if got := f.state(t); got.Log.Gap || got.Log.Ended || got.Log.BuildStageAt != nil {
		t.Fatalf("new attempt state = %+v", got.Log)
	}

	// 끝난 뒤에도 잠시 남은 조각을 받고, 그 뒤에는 버린다.
	f.finish(t)
	f.clock.Advance(store.LogLateWindow - time.Second)
	if !f.append(t, 2, 2, deploy.LogStageBuild, "tail\n", true) {
		t.Fatal("a chunk right after the end was not accepted")
	}
	if page, _ := f.readAll(t); !page.Complete {
		t.Fatalf("finished and ended log is not complete: %+v", page)
	}
	f.clock.Advance(time.Second)
	if f.append(t, 2, 3, deploy.LogStageBuild, "too late\n", false) {
		t.Fatal("a chunk after the late window was accepted")
	}
}

func TestBuildLogTokenAppends(t *testing.T) {
	f := newLogFixture(t)
	token := f.start(t, 1)
	ctx := t.Context()
	if ok, err := f.st.AppendBuildLogByToken(ctx, "wrong", store.LogAppend{Seq: 1, Stage: deploy.LogStageSource, Body: []byte("x\n")}); ok || err != nil {
		t.Fatalf("wrong token = %v, %v", ok, err)
	}
	if ok, err := f.st.AppendBuildLogByToken(ctx, token, store.LogAppend{Seq: 1, Stage: deploy.LogStageSource, Body: []byte("password=hunter22\n")}); !ok || err != nil {
		t.Fatalf("token append = %v, %v", ok, err)
	}
	// 같은 세대로 다시 시작하면(대기열 만료 뒤 다시 시작) 번호와 줄은 이어지고 앞 토큰은 쓸 수 없다.
	next := f.start(t, 1)
	if ok, _ := f.st.AppendBuildLogByToken(ctx, token, store.LogAppend{Seq: 2, Stage: deploy.LogStageSource, Body: []byte("old\n")}); ok {
		t.Fatal("the replaced token still appends")
	}
	if ok, _ := f.st.AppendBuildLogByToken(ctx, next, store.LogAppend{Seq: 2, Stage: deploy.LogStageSource, Body: []byte("new\n")}); !ok {
		t.Fatal("the new token does not append")
	}
	_, lines := f.readAll(t)
	if strings.Join(lines, "|") != "1 source [redacted]|2 source new" {
		t.Fatalf("lines = %q", lines)
	}
	f.finish(t)
	f.clock.Advance(store.LogLateWindow)
	if ok, _ := f.st.AppendBuildLogByToken(ctx, next, store.LogAppend{Seq: 3, Stage: deploy.LogStageBuild, Body: []byte("x\n")}); ok {
		t.Fatal("the token still appends after the late window")
	}
}

func TestBuildLogTrimsOldestLinesAtLimit(t *testing.T) {
	chunk := strings.Repeat(strings.Repeat("a", 1023)+"\n", 256) // 1KiB 줄 256개
	for _, tc := range []struct {
		name    string
		extra   string
		trimmed int64 // 남은 첫 줄. 0이면 지운 것이 없다
		last    int64
	}{
		{"exactly the limit", "", 0, 4096},
		{"one byte over", "\n", 2, 4097},
		{"long line over", strings.Repeat("c", deploy.MaxLogLine-1) + "\n", 65, 4097},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLogFixture(t)
			f.start(t, 1)
			seq := int64(1)
			for ; seq <= store.MaxBuildLogBytes/int64(len(chunk)); seq++ {
				f.append(t, 1, seq, deploy.LogStageBuild, chunk, false)
			}
			if tc.extra != "" {
				f.append(t, 1, seq, deploy.LogStageBuild, tc.extra, false)
			}
			_, lines := f.readAll(t)
			state := f.state(t).Log
			size := 0
			for _, l := range lines {
				_, rest, _ := strings.Cut(l, " build ")
				size += len(rest) + 1
			}
			if state.TrimmedBeforeLine != tc.trimmed || size > store.MaxBuildLogBytes {
				t.Fatalf("trimmed before %d (want %d), %d bytes left", state.TrimmedBeforeLine, tc.trimmed, size)
			}
			first := max(tc.trimmed, 1)
			if !strings.HasPrefix(lines[0], fmt.Sprintf("%d build a", first)) || !strings.HasPrefix(lines[len(lines)-1], fmt.Sprintf("%d build ", tc.last)) {
				t.Fatalf("first line %.30q (want %d), last %.30q (want %d)", lines[0], first, lines[len(lines)-1], tc.last)
			}
		})
	}
}

func TestBuildLogAccess(t *testing.T) {
	f := newLogFixture(t)
	f.start(t, 1)
	f.append(t, 1, 1, deploy.LogStageSource, "x\n", false)
	ctx := t.Context()
	other := signIn(t, f.st, 2, "other")
	if _, err := f.st.ReadBuildLog(ctx, other.ID, f.deployment, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other user read = %v", err)
	}
	if _, err := f.st.ReadBuildLog(ctx, f.owner, f.deployment+1000, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing deployment read = %v", err)
	}
	finishDeletion(t, f.st, f.app, "logs")
	if _, err := f.st.ReadBuildLog(ctx, f.owner, f.deployment, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted app read = %v", err)
	}
}

func TestBuildLogRetention(t *testing.T) {
	f := newLogFixture(t)
	ctx := t.Context()
	f.start(t, 1)
	f.append(t, 1, 1, deploy.LogStageBuild, "secret build output\n", true)
	output := "#5 ERROR: exit code 1"
	if _, err := f.st.Pool().Exec(ctx, `UPDATE deployments SET status='failed', failure_stage='build', finished_at=$2, build_finished_at=$2,
		reason_code='build_failed', reason_detail=$3, failure_reason=$4, build_minutes=3, build_charge='charged', build_charged_at=$2 WHERE id=$1`,
		f.deployment, f.st.Now(), deploy.ReasonDetail{Output: output}, "docker build failed: "+output); err != nil {
		t.Fatal(err)
	}
	// 이 기능 전에 만든 배포(로그 행 없음)와 삭제한 앱의 배포도 같다.
	legacy, deleted := legacyDeployment(t, f, f.app), deletedAppDeployment(t, f)
	usage := func() int {
		tx, err := f.st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		u, err := store.BuildUsage(ctx, tx, f.owner, f.st.Now())
		if err != nil {
			t.Fatal(err)
		}
		return u.UsedMinutes
	}
	before := usage()

	f.clock.Advance(store.LogRetention - time.Second)
	d := f.state(t)
	if d.LogsExpired || d.ReasonDetail == nil || d.ReasonDetail.Output != output {
		t.Fatalf("just before the retention: expired %v, detail %+v", d.LogsExpired, d.ReasonDetail)
	}
	if _, lines := f.readAll(t); len(lines) != 1 {
		t.Fatalf("lines before the retention = %q", lines)
	}

	f.clock.Advance(time.Second)
	d = f.state(t)
	if !d.LogsExpired || d.ReasonDetail == nil || d.ReasonDetail.Output != "" || d.ReasonCode != deploy.BuildFailed {
		t.Fatalf("at the retention: expired %v, code %q, detail %+v", d.LogsExpired, d.ReasonCode, d.ReasonDetail)
	}
	if page, lines := f.readAll(t); len(lines) != 0 || !page.Complete {
		t.Fatalf("at the retention: %q, %+v", lines, page)
	}
	h, err := f.st.History(ctx, f.app, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range h.Deployments {
		if got.ID == f.deployment && (got.FailureReason == nil || *got.FailureReason != "docker build failed" || got.ReasonDetail.Output != "") {
			t.Fatalf("token history still shows the output: %v", *got.FailureReason)
		}
	}

	// 두 연결이 함께 정리해도 결과는 같다.
	var wg sync.WaitGroup
	var pruned [2]int64
	var errs [2]error
	for i := range 2 {
		wg.Go(func() { pruned[i], _, errs[i] = f.st.PruneBuildLogs(context.Background()) })
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if again, ran, err := f.st.PruneBuildLogs(ctx); err != nil || !ran || again != 0 {
		t.Fatalf("second prune = %d, %v, %v", again, ran, err)
	}
	if pruned[0]+pruned[1] < 3 {
		t.Fatalf("pruned %v, want the three deployments", pruned)
	}
	for _, id := range []int64{f.deployment, legacy, deleted} {
		var rows int
		var prunedAt *time.Time
		var detail *deploy.ReasonDetail
		var reason, code *string
		if err := f.st.Pool().QueryRow(ctx, `SELECT (SELECT count(*) FROM build_log_chunks WHERE deployment_id=$1)+(SELECT count(*) FROM build_logs WHERE deployment_id=$1),
			logs_pruned_at, reason_detail, failure_reason, reason_code FROM deployments WHERE id=$1`, id).Scan(&rows, &prunedAt, &detail, &reason, &code); err != nil {
			t.Fatal(err)
		}
		if rows != 0 || prunedAt == nil || (detail != nil && detail.Output != "") || (reason != nil && strings.Contains(*reason, "ERROR")) || code == nil || *code != "build_failed" {
			t.Fatalf("deployment %d after prune: rows %d, pruned %v, detail %+v, reason %v", id, rows, prunedAt, detail, *reason)
		}
	}
	var commandReason string
	if err := f.st.Pool().QueryRow(ctx, `SELECT reason FROM commands WHERE deployment_id=$1`, legacy).Scan(&commandReason); err != nil || commandReason != "docker build failed" {
		t.Fatalf("command reason after prune = %q, %v", commandReason, err)
	}
	if after := usage(); after != before {
		t.Fatalf("build minutes %d after prune, %d before", after, before)
	}
}

// legacyDeployment는 로그 행 없이 출력 끝부분만 남긴, 같은 때 끝난 실패 배포와 그 빌드 명령이다.
func legacyDeployment(t *testing.T, f logFixture, app int64) int64 {
	t.Helper()
	ctx := t.Context()
	var id int64
	if err := f.st.Pool().QueryRow(ctx, `INSERT INTO deployments(app_id,kind,status,commit_sha,failure_stage,failure_reason,reason_code,reason_detail,finished_at)
		VALUES($1,'auto','failed','abc','build','docker build failed: old ERROR','build_failed',$2,$3) RETURNING id`,
		app, deploy.ReasonDetail{Output: "old ERROR"}, f.st.Now()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Pool().Exec(ctx, `INSERT INTO commands(machine_id,app_id,deployment_id,generation,kind,payload,status,outcome,reason,result)
		SELECT machine_id,id,$2,1,'build','{}','finished','failed','docker build failed: old ERROR','{"detail":{"output":"old ERROR"},"code":"build_failed"}'
		FROM apps WHERE id=$1`, app, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func deletedAppDeployment(t *testing.T, f logFixture) int64 {
	t.Helper()
	a, err := f.st.CreateUserApp(t.Context(), userApp("gone", f.owner), "sha", 3)
	if err != nil {
		t.Fatal(err)
	}
	id := legacyDeployment(t, f, a.ID)
	finishDeletion(t, f.st, a.ID, "gone")
	return id
}

func TestMigrateBuildLogs(t *testing.T) {
	st, _ := storetest.NewEmpty(t)
	ctx := t.Context()
	if err := st.MigrateTo(ctx, 22); err != nil {
		t.Fatal(err)
	}
	u, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	var app int64
	if err := st.Pool().QueryRow(ctx, `INSERT INTO apps(name,repo_url,repo_key,branch,health_path,port,machine_id,owner_id)
		SELECT 'old','https://example.com/r','example.com/r','main','/',8080,id,$1 FROM machines LIMIT 1 RETURNING id`, u.ID).Scan(&app); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `INSERT INTO deployments(app_id,kind,status,commit_sha,reason_code,reason_detail,finished_at)
		VALUES($1,'auto','failed','abc','build_failed','{"output":"kept"}',now())`, app); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("restart: %v", err)
	}
	var output string
	var valid bool
	if err := st.Pool().QueryRow(ctx, `SELECT d.reason_detail->>'output', i.indisvalid FROM deployments d, pg_index i
		WHERE d.app_id=$1 AND i.indexrelid='deployments_logs_unpruned_idx'::regclass`, app).Scan(&output, &valid); err != nil || output != "kept" || !valid {
		t.Fatalf("after upgrade: output %q, index valid %v, %v", output, valid, err)
	}
	page, err := st.ReadBuildLog(ctx, u.ID, 1, 0)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	_ = page
}

// 크기 상한으로 첫 조각의 줄이 모두 지워지면 그 조각은 남지 않고 줄 번호가 겹치지 않는다.
func TestBuildLogTrimsWholeFirstChunk(t *testing.T) {
	f := newLogFixture(t)
	f.start(t, 1)
	f.append(t, 1, 1, deploy.LogStageSource, "clone\n", false)
	line := strings.Repeat("a", 1023) + "\n"
	rest := store.MaxBuildLogBytes - len("clone\n") + 1 // 합계가 상한보다 1바이트 많다.
	seq := int64(2)
	for rest > 0 {
		n := min(rest, 256*len(line))
		body := strings.Repeat(line, n/len(line))
		if r := n % len(line); r > 0 {
			body += strings.Repeat("b", r-1) + "\n"
		}
		f.append(t, 1, seq, deploy.LogStageBuild, body, false)
		rest -= n
		seq++
	}
	_, lines := f.readAll(t)
	var previous int64
	for i, l := range lines {
		var n int64
		fmt.Sscanf(l, "%d", &n)
		if n <= previous {
			t.Fatalf("line %d is numbered %d after %d: %.20q", i, n, previous, l)
		}
		previous = n
	}
	if !strings.HasPrefix(lines[0], "2 build a") || f.state(t).Log.TrimmedBeforeLine != 2 {
		t.Fatalf("first line %.20q, trimmed before %d", lines[0], f.state(t).Log.TrimmedBeforeLine)
	}
}

// 서버는 외부 빌더의 로그 토큰과 그 인코딩도 가린다.
func TestBuildLogTokenRedactsItself(t *testing.T) {
	f := newLogFixture(t)
	token := f.start(t, 1)
	encoded := base64.StdEncoding.EncodeToString([]byte(token))
	if ok, err := f.st.AppendBuildLogByToken(t.Context(), token, store.LogAppend{Seq: 1, Stage: deploy.LogStageSource,
		Body: []byte("raw " + token + " base64 " + encoded + "\n")}); !ok || err != nil {
		t.Fatalf("append = %v, %v", ok, err)
	}
	_, lines := f.readAll(t)
	if strings.Join(lines, "|") != "1 source raw [redacted] base64 [redacted]" {
		t.Fatalf("lines = %q", lines)
	}
}

// 끝까지 받은 로그에서 마지막 명령 머리 줄 뒤의 가린 출력 끝부분을 실패 요약으로 읽는다.
func TestBuildLogTail(t *testing.T) {
	f := newLogFixture(t)
	ctx := t.Context()
	f.start(t, 1)
	f.append(t, 1, 1, deploy.LogStageSource, "==> fetch repository\nclone\n", false)
	f.append(t, 1, 2, deploy.LogStageBuild, "==> docker build\nstep 1 token=hunter22\nERROR: boom\n", false)
	if _, ok, err := f.st.BuildLogTail(ctx, f.deployment, 1, "==> docker build"); err != nil || ok {
		t.Fatalf("before the end mark: ok %v, %v", ok, err)
	}
	f.append(t, 1, 3, deploy.LogStageBuild, "", true)
	if got, ok, err := f.st.BuildLogTail(ctx, f.deployment, 1, "==> docker build"); err != nil || !ok || got != "step 1 [redacted]\nERROR: boom" {
		t.Fatalf("tail = %q, %v, %v", got, ok, err)
	}
	if _, ok, err := f.st.BuildLogTail(ctx, f.deployment, 2, "==> docker build"); err != nil || ok {
		t.Fatalf("other generation: ok %v, %v", ok, err)
	}

	// 길면 끝 LogSummaryBytes만 남기고 앞에 ...를 붙인다. 빠진 조각이 있으면 쓰지 않는다.
	g := newLogFixture(t)
	g.start(t, 1)
	g.append(t, 1, 1, deploy.LogStageBuild, "==> docker build\n"+strings.Repeat("0123456789\n", 300)+"last\n", false)
	g.append(t, 1, 2, deploy.LogStageBuild, "", true)
	got, ok, err := g.st.BuildLogTail(ctx, g.deployment, 1, "==> docker build")
	if err != nil || !ok || !strings.HasPrefix(got, "...") || !strings.HasSuffix(got, "\nlast") || len(got) > deploy.LogSummaryBytes+3 {
		t.Fatalf("long tail = %.40q (%d bytes), %v, %v", got, len(got), ok, err)
	}
	h := newLogFixture(t)
	h.start(t, 1)
	h.append(t, 1, 2, deploy.LogStageBuild, "==> docker build\nboom\n", true)
	if _, ok, err := h.st.BuildLogTail(ctx, h.deployment, 1, "==> docker build"); err != nil || ok {
		t.Fatalf("log with a gap: ok %v, %v", ok, err)
	}
}
