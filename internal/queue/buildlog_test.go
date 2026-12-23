package queue_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// 빌드 명령을 만들면 그 시도의 로그가 시작되어 에이전트가 보낸 조각을 받는다.
func TestBuildCommandStartsLog(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	id, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{DeploymentID: job.DeploymentID})
	if err != nil {
		t.Fatal(err)
	}
	ref, void, err := f.st.AgentBuildLog(ctx, f.machine(), id)
	if err != nil || void || ref.DeploymentID != job.DeploymentID || ref.Generation != job.Generation {
		t.Fatalf("build log of the command = %+v, void %v, %v", ref, void, err)
	}
	if ok, err := f.st.AppendBuildLog(ctx, ref, store.LogAppend{Seq: 1, Stage: deploy.LogStageSource, Body: []byte("cloning\n")}); err != nil || !ok {
		t.Fatalf("append = %v, %v", ok, err)
	}
}

// 로그를 시작하지 못해도 빌드 명령은 만들어진다.
func TestBuildCommandWithoutLog(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	if _, err := f.st.Pool().Exec(ctx, `ALTER TABLE build_logs RENAME TO build_logs_unavailable`); err != nil {
		t.Fatal(err)
	}
	id, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{DeploymentID: job.DeploymentID})
	if err != nil || id == "" {
		t.Fatalf("CreateCommand = %q, %v", id, err)
	}
	var status string
	if err := f.st.Pool().QueryRow(ctx, `SELECT status FROM commands WHERE id = $1`, id).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("command status = %q, %v", status, err)
	}
}

// 외부 빌더의 로그는 그 기록을 아직 맡은 실행만 시작한다. 다시 시작하면 같은 시도의 로그를 이어 쓴다.
func TestExternalLogFollowsGeneration(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	ref := store.BuildLogRef{DeploymentID: job.DeploymentID, Generation: job.Generation}
	for seq := int64(1); seq <= 2; seq++ {
		if err := f.q.StartExternalLog(ctx, *job); err != nil {
			t.Fatal(err)
		}
		if ok, err := f.st.AppendBuildLog(ctx, ref, store.LogAppend{Seq: seq, Stage: deploy.LogStageSource, Body: []byte("line\n")}); err != nil || !ok {
			t.Fatalf("append %d = %v, %v", seq, ok, err)
		}
	}
	var chunks int
	if err := f.st.Pool().QueryRow(ctx, `SELECT count(*) FROM build_log_chunks WHERE deployment_id = $1`, job.DeploymentID).Scan(&chunks); err != nil || chunks != 2 {
		t.Fatalf("%d chunks, %v; want both kept", chunks, err)
	}
	// 다른 서버가 이어받은 빌드의 출력은 같은 로그에 이어 붙고, 앞 실행은 로그를 시작하지 못한다.
	if err := f.q.RecordBuild(ctx, *job, "build-1"); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(f.q.Lease + time.Second)
	f.connectAgent()
	second := f.server("server-2")
	resumed := f.resume(second)
	if err := f.q.StartExternalLog(ctx, *job); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("starting after takeover = %v; want ErrLost", err)
	}
	if err := second.StartExternalLog(ctx, resumed.Job); err != nil {
		t.Fatal(err)
	}
	logged := func(ref store.BuildLogRef, seq int64) (chunks int) {
		t.Helper()
		if ok, err := f.st.AppendBuildLog(ctx, ref, store.LogAppend{Seq: seq, Stage: deploy.LogStageSource, Body: []byte("line\n")}); err != nil || !ok {
			t.Fatalf("append %d = %v, %v", seq, ok, err)
		}
		if err := f.st.Pool().QueryRow(ctx, `SELECT count(*) FROM build_log_chunks WHERE deployment_id = $1`, job.DeploymentID).Scan(&chunks); err != nil {
			t.Fatal(err)
		}
		return chunks
	}
	if chunks := logged(ref, 3); chunks != 3 {
		t.Fatalf("%d chunks after the build was resumed, want the earlier two and the new one", chunks)
	}
	// 새로 빌드하면 새 로그로 바뀐다.
	f.lose(second, *resumed)
	again := f.resume(second)
	if err := second.StartExternalLog(ctx, again.Job); err != nil {
		t.Fatal(err)
	}
	if chunks := logged(store.BuildLogRef{DeploymentID: job.DeploymentID, Generation: again.Job.BuildGeneration}, 1); chunks != 1 {
		t.Fatalf("%d chunks after building again, want only the new log", chunks)
	}
}

// 토큰을 요청하는 사이에 다른 서버가 이어받아도 그 빌드는 토큰을 받고, 취소되면 받지 못한다.
func TestExternalLogTokenDuringTakeover(t *testing.T) {
	for name, tc := range map[string]struct {
		update string
		want   error
	}{
		"resumed":  {`UPDATE deployments SET build_generation = generation, generation = generation + 1 WHERE app_id = $1`, nil},
		"canceled": {`UPDATE deployments SET status = 'canceled' WHERE app_id = $1`, store.ErrBuildNotRunning},
	} {
		t.Run(name, func(t *testing.T) { testLogTokenDuring(t, tc.update, tc.want) })
	}
}

func testLogTokenDuring(t *testing.T, update string, want error) {
	f := newFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	if err := f.q.RecordBuild(ctx, *job, "build-1"); err != nil {
		t.Fatal(err)
	}
	takeover, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer takeover.Rollback(ctx)
	var pid int
	if err := takeover.QueryRow(ctx, `UPDATE apps SET generation = generation + 1 WHERE id = $1 RETURNING pg_backend_pid()`, job.AppID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := takeover.Exec(ctx, update, job.AppID); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		_, err := f.st.ExternalLogToken(ctx, "build-1")
		got <- err
	}()
	f.waitBlocked(pid, 1)
	if err := takeover.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-got; !errors.Is(err, want) {
		t.Fatalf("token during takeover = %v; want %v", err, want)
	}
}

// 다른 요청이 로그 행을 오래 잠그고 있어도 빌드 명령은 제한 시간 안에 만들어진다.
func TestBuildCommandWhileLogLocked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	if err := f.q.StartExternalLog(ctx, *job); err != nil {
		t.Fatal(err)
	}
	f.q.SetCallTimeouts(3*time.Second, 3*time.Second)
	holder, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `SELECT 1 FROM build_logs WHERE deployment_id = $1 FOR UPDATE`, job.DeploymentID); err != nil {
		t.Fatal(err)
	}
	id, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{DeploymentID: job.DeploymentID})
	if err != nil || id == "" {
		t.Fatalf("CreateCommand = %q, %v", id, err)
	}
}
