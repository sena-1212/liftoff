package queue_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
)

// 요구 15: 에이전트가 명령을 가져가기 전에 연결이 끊겨도(그 머신에서 명령을 가져간 지 오래됨) 결과를 알 수 없는 것으로 본다.
// 에이전트가 명령을 가져가고 있는 동안에는 기다린다.
func TestWaitCommandDetectsAgentLostBeforeDelivery(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.push(blog)
	job := f.claim()
	f.q.CommandSilence = time.Second
	id, err := f.q.CreateCommand(ctx, *job, queue.CommandSwitch, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.st.Pool().Exec(ctx, `UPDATE machines SET agent_seen_at = now() - interval '2 seconds'`); err != nil {
		t.Fatal(err)
	}
	cmd, err := f.q.WaitCommand(ctx, id)
	if !errors.Is(err, queue.ErrAgentLost) || cmd.Status != queue.CommandPending {
		t.Fatalf("WaitCommand = %+v, %v; want ErrAgentLost for a pending command of a silent agent", cmd, err)
	}

	if _, err := f.st.Pool().Exec(ctx, `UPDATE machines SET agent_seen_at = now()`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := f.q.WaitCommand(short, id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitCommand while the agent is connected: %v, want it to keep waiting", err)
	}
}

// 서비스한 적이 없는 앱도 컨테이너를 만든 기록이 있으면 점검 차례를 잡는다. 첫 배포의 실패를 기록한 뒤
// 컨테이너를 지우기 전에 서버가 멈춰도 다음 점검의 정리가 지울 수 있다.
func TestCheckTurnForAppThatNeverServed(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.push(blog)
	turn := f.turn()
	job, err := f.q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("StartNext = %+v, %v", job, err)
	}
	container := deploy.ContainerName(blog.Name, job.DeploymentID)
	if err := f.q.StageCompleted(ctx, *job, deploy.StageStart, deploy.Result{Image: "img", Containers: []string{container}}); err != nil {
		t.Fatal(err)
	}
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "unhealthy", Image: "img", Containers: []string{container}}); err != nil {
		t.Fatal(err)
	}
	f.releaseTurn(*turn, 0)

	next := f.turn()
	if next == nil || next.Purpose != queue.PurposeCheck || len(next.ServingContainers) != 0 {
		t.Fatalf("turn = %+v, want a check turn for an app that never served", next)
	}
}

// 대기 중인 작업을 시작하지 못하고 차례를 놓으면 그 까닭이 대기 사유로 보이고, 다음에 까닭 없이 놓으면 사라진다.
func TestWaitReasonShownOnQueuedDeployment(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	dep := f.push(blog)
	reason := func() string {
		t.Helper()
		if err := f.q.UpdateWaitingReasons(ctx); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := f.st.Pool().QueryRow(ctx, `SELECT COALESCE(waiting_reason, '') FROM deployments WHERE id = $1`, dep.ID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	turn := f.turn()
	if err := f.q.ReleaseTurn(ctx, *turn, -1, time.Millisecond, "the proxy could not be read"); err != nil {
		t.Fatal(err)
	}
	if got := reason(); got != "the proxy could not be read" {
		t.Fatalf("waiting reason = %q, want the reason the turn was released with", got)
	}
	time.Sleep(10 * time.Millisecond)
	turn = f.turn()
	if turn == nil {
		t.Fatal("the app turn was not claimed again")
	}
	f.releaseTurn(*turn, -1)
	if got := reason(); got != "" {
		t.Fatalf("waiting reason = %q after a release without a reason, want none", got)
	}
}

// 그 컨테이너를 일시 정지하는 abort 명령을 만든 적이 있는지는 앱과 컨테이너로 가려낸다.
// 확정 절차는 이것이 참이면, 새 컨테이너가 정지된 채로 남지 않았는지 확인한 뒤에 성공으로 기록한다.
func TestAbortAttempted(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.push(blog)
	turn := f.turn()
	job, err := f.q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("StartNext = %+v, %v", job, err)
	}
	attempted := func(container string) bool {
		t.Helper()
		got, err := f.q.AbortAttempted(ctx, *turn, container)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if attempted("liftoff-blog-1") {
		t.Fatal("AbortAttempted = true before any abort command was created")
	}
	if _, err := f.q.CreateCommand(ctx, *job, queue.CommandAbort, map[string]string{"container": "liftoff-blog-1", "app_name": "blog"}); err != nil {
		t.Fatal(err)
	}
	if !attempted("liftoff-blog-1") || attempted("liftoff-blog-2") {
		t.Fatal("AbortAttempted must be true for the container named in the abort command and false for another one")
	}
}
