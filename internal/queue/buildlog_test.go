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

// 외부 빌더의 토큰은 그 기록을 아직 맡은 실행만 받는다. 다시 받으면 같은 시도의 로그를 이어 쓴다.
func TestBuildLogTokenFollowsGeneration(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	first, err := f.q.BuildLogToken(ctx, *job)
	if err != nil || first == "" {
		t.Fatalf("token = %q, %v", first, err)
	}
	if ok, err := f.st.AppendBuildLogByToken(ctx, first, store.LogAppend{Seq: 1, Stage: deploy.LogStageSource, Body: []byte("one\n")}); err != nil || !ok {
		t.Fatalf("append = %v, %v", ok, err)
	}
	second, err := f.q.BuildLogToken(ctx, *job)
	if err != nil || second == "" || second == first {
		t.Fatalf("second token = %q, %v", second, err)
	}
	if ok, err := f.st.AppendBuildLogByToken(ctx, second, store.LogAppend{Seq: 2, Stage: deploy.LogStageBuild, Body: []byte("two\n")}); err != nil || !ok {
		t.Fatalf("append with the renewed token = %v, %v", ok, err)
	}
	// 다른 서버가 넘겨받은 뒤에는 앞 실행이 토큰을 받지 못한다.
	f.clock.Advance(f.q.Lease + time.Second)
	f.connectAgent()
	if took, err := queue.New(f.st, "server-2").TakeOverExpired(ctx); err != nil || !took {
		t.Fatalf("takeover = %v, %v", took, err)
	}
	if token, err := f.q.BuildLogToken(ctx, *job); !errors.Is(err, queue.ErrLost) || token != "" {
		t.Fatalf("token after takeover = %q, %v; want ErrLost", token, err)
	}
}

// 다른 요청이 로그 행을 오래 잠그고 있어도 빌드 명령은 제한 시간 안에 만들어진다.
func TestBuildCommandWhileLogLocked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	if _, err := f.q.BuildLogToken(ctx, *job); err != nil {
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
