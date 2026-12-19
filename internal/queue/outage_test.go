package queue_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// newProxiedFixture는 서버(q)만 프록시를 거쳐 DB에 연결한다. f.st는 직접 연결이라 장애 중에도 쓸 수 있다.
func newProxiedFixture(t *testing.T) (*fixture, *storetest.Proxy) {
	st, dsn := storetest.New(t)
	proxied, proxy := storetest.OpenProxied(t, dsn)
	f := &fixture{t: t, st: st, q: queue.New(proxied, "server-1")}
	f.connectAgent()
	return f, proxy
}

func (f *fixture) runningCommand() (queue.Job, string) {
	f.t.Helper()
	f.push(f.app("blog"))
	job := f.claim()
	if job == nil {
		f.t.Fatal("no job claimed")
	}
	id, err := f.q.CreateCommand(context.Background(), *job, queue.CommandBuild, struct{}{})
	if err != nil {
		f.t.Fatal(err)
	}
	return *job, id
}

type retryLog struct {
	bytes.Buffer
	retry chan struct{}
}

func (l *retryLog) Write(data []byte) (int, error) {
	n, err := l.Buffer.Write(data)
	if bytes.Contains(data, []byte("retrying")) {
		select {
		case l.retry <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (l *retryLog) wait(t *testing.T) {
	t.Helper()
	select {
	case <-l.retry:
	case <-time.After(10 * time.Second):
		t.Fatal("no retry after DB failure")
	}
}

type waited struct {
	cmd queue.Command
	err error
}

func (f *fixture) wait(id string, deliverWithin time.Duration) <-chan waited {
	ctx, cancel := context.WithCancel(context.Background())
	f.t.Cleanup(cancel)
	out := make(chan waited, 1)
	go func() {
		cmd, err := f.q.WaitCommandWithin(ctx, id, deliverWithin)
		out <- waited{cmd, err}
	}()
	return out
}

func receive(t *testing.T, ch <-chan waited) waited {
	t.Helper()
	select {
	case w := <-ch:
		return w
	case <-time.After(10 * time.Second):
		t.Fatal("WaitCommandWithin did not return")
		return waited{}
	}
}

// 명령을 기다리는 동안 DB 연결이 끊겼다 돌아오면 이어서 기다린다. 로그는 첫 실패와 복구만 남긴다.
func TestWaitCommandSurvivesDBOutage(t *testing.T) {
	f, proxy := newProxiedFixture(t)
	logs := retryLog{retry: make(chan struct{}, 1)}
	f.q.Log = slog.New(slog.NewTextHandler(&logs, nil))
	_, id := f.runningCommand()
	got := f.wait(id, 0)

	proxy.Cut()
	logs.wait(t)
	if _, err := f.st.Pool().Exec(context.Background(),
		`UPDATE commands SET status = 'finished', outcome = 'ok' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-got:
		t.Fatalf("returned during the outage: %+v, %v", w.cmd, w.err)
	default:
	}
	proxy.Restore()
	if w := receive(t, got); w.err != nil || w.cmd.Outcome != queue.OutcomeOK {
		t.Fatalf("wait = %+v, %v, want the finished command", w.cmd, w.err)
	}
	if out := logs.String(); strings.Count(out, "retrying") != 1 || strings.Count(out, "recovered") != 1 {
		t.Fatalf("logs = %s, want one failure and one recovery", out)
	}
}

// 조회 실패가 임대 시간 넘게 이어지면 오류로 끝난다. DB에 닿지 못하는 서버가 배포를 끝없이 쥐지 않는다.
func TestWaitCommandGivesUpAfterLease(t *testing.T) {
	f, proxy := newProxiedFixture(t)
	_, id := f.runningCommand()
	f.q.Lease = time.Second
	proxy.Cut()
	start := time.Now()
	w := receive(t, f.wait(id, 0))
	if w.err == nil || errors.Is(w.err, queue.ErrAgentLost) {
		t.Fatalf("wait = %+v, %v, want the database error", w.cmd, w.err)
	}
	if took := time.Since(start); took < f.q.Lease {
		t.Fatalf("gave up after %s, want at least the lease (%s)", took, f.q.Lease)
	}
}

// 없는 명령과 부른 쪽의 취소는 다시 조회하지 않고 바로 돌려준다.
func TestWaitCommandDoesNotRetryMissingCommandOrCancel(t *testing.T) {
	f, proxy := newProxiedFixture(t)
	_, id := f.runningCommand()
	start := time.Now()
	if w := receive(t, f.wait("00000000-0000-0000-0000-000000000000", 0)); w.err == nil {
		t.Fatal("waiting for a missing command succeeded")
	}
	proxy.Cut()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := f.q.WaitCommandWithin(ctx, id, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait = %v, want the caller's context error", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %s, want an immediate return", took)
	}
}

// 전달 기한이 지난 명령을 무효로 바꾸는 요청의 응답만 잃어도, 전달되지 않은 것으로 알린다.
func TestWaitCommandReportsNotDeliveredWhenVoidingWasUnclear(t *testing.T) {
	f := newFixture(t)
	f.q.SetCallTimeouts(5*time.Second, 300*time.Millisecond)
	ctx := context.Background()
	_, id := f.runningCommand()
	// 행을 잠가 두어 무효로 바꾸는 요청이 제한 시간을 넘기게 한다.
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE commands SET status = 'void' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	logs := retryLog{retry: make(chan struct{}, 1)}
	f.q.Log = slog.New(slog.NewTextHandler(&logs, nil))
	got := f.wait(id, time.Millisecond)
	logs.wait(t)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if w := receive(t, got); !errors.Is(w.err, queue.ErrNotDelivered) {
		t.Fatalf("wait = %+v, %v, want ErrNotDelivered", w.cmd, w.err)
	}
}

// 연결은 열려 있는데 DB가 답하지 않으면, Runner가 부르는 모든 호출이 제한 시간 뒤에 돌아온다.
func TestDBCallsReturnWhenTheConnectionStalls(t *testing.T) {
	f, proxy := newProxiedFixture(t)
	// 지울 컨테이너가 있어야 MarkContainersRemoved가 DB를 부른다.
	f.push(f.app("shop"))
	failed := f.claim()
	if failed == nil {
		t.Fatal("no job claimed")
	}
	f.finish(*failed, deploy.Failed)
	sweep, err := f.q.SweepPlan(context.Background(), queue.Turn{AppID: failed.AppID, AppName: failed.AppName})
	if err != nil || sweep.Empty() {
		t.Fatalf("sweep plan = %+v, %v, want a candidate", sweep, err)
	}
	job, id := f.runningCommand()
	turn := queue.Turn{AppID: job.AppID, MachineID: job.MachineID, Generation: job.Generation, AppName: job.AppName}
	f.q.SetCallTimeouts(300*time.Millisecond, 300*time.Millisecond)
	f.q.Lease = time.Second // 명령 조회는 임대 시간까지 다시 시도한다
	proxy.Stall()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := []struct {
		name string
		call func() error
	}{
		{"ClaimTurn", func() error { _, err := f.q.ClaimTurn(ctx, everything); return err }},
		{"TakeOverExpired", func() error { _, err := f.q.TakeOverExpired(ctx); return err }},
		{"UpdateWaitingReasons", func() error { return f.q.UpdateWaitingReasons(ctx) }},
		{"StartNext", func() error { _, err := f.q.StartNext(ctx, turn); return err }},
		{"CreateCommand", func() error {
			_, err := f.q.CreateCommand(ctx, job, queue.CommandBuild, struct{}{})
			return err
		}},
		{"StageCompleted", func() error { return f.q.StageCompleted(ctx, job, deploy.StageBuild, deploy.Result{}) }},
		{"Finish", func() error { return f.q.Finish(ctx, job, deploy.Result{Outcome: deploy.Succeeded}) }},
		{"Renew", func() error { return f.q.Renew(ctx, job) }},
		{"WaitCommandWithin", func() error { _, err := f.q.WaitCommandWithin(ctx, id, 0); return err }},
		{"MarkVerifying", func() error { return f.q.MarkVerifying(ctx, job, "unknown") }},
		{"ReleaseTurn", func() error { return f.q.ReleaseTurn(ctx, turn, 0, 0, "") }},
		{"HasFreeCommands", func() error { _, err := f.q.HasFreeCommands(ctx, job.MachineID); return err }},
		{"StartSettled", func() error { _, err := f.q.StartSettled(ctx, job.DeploymentID); return err }},
		{"CanceledBy", func() error { _, err := f.q.CanceledBy(ctx, job); return err }},
		{"PruneCheckCommands", func() error { return f.q.PruneCheckCommands(ctx, turn, time.Hour) }},
		{"AbortAttempted", func() error { _, err := f.q.AbortAttempted(ctx, turn, "c"); return err }},
		{"Unsettled", func() error { _, err := f.q.Unsettled(ctx, turn); return err }},
		{"SettleCommand", func() error { _, err := f.q.SettleCommand(ctx, turn, id, nil); return err }},
		{"FinishVerifying", func() error {
			return f.q.FinishVerifying(ctx, turn, job.DeploymentID, deploy.Result{Outcome: deploy.Succeeded}, 0)
		}},
		{"RecordProxyCheck", func() error { return f.q.RecordProxyCheck(ctx, turn, false) }},
		{"RecordContainerState", func() error { return f.q.RecordContainerState(ctx, turn, "c", "running") }},
		{"RestartDue", func() error { _, err := f.q.RestartDue(ctx, turn); return err }},
		{"RestartOpen", func() error { _, err := f.q.RestartOpen(ctx, turn); return err }},
		{"SweepPlan", func() error { _, err := f.q.SweepPlan(ctx, turn); return err }},
		{"MarkContainersRemoved", func() error {
			return f.q.MarkContainersRemoved(ctx, turn, sweep, sweep.Remove, nil)
		}},
		{"PrunePlan", func() error { _, _, err := f.q.PrunePlan(ctx, turn, 5); return err }},
		{"MarkPruned", func() error { return f.q.MarkPruned(ctx, turn) }},
	}
	// 호출이 많으므로 함께 시작하고 한 기한 안에 모두 돌아오는지 본다.
	results := make([]chan error, len(calls))
	for i, c := range calls {
		results[i] = make(chan error, 1)
		go func() { results[i] <- c.call() }()
	}
	limit, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	for i, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			select {
			case err := <-results[i]:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("err = %v, want a deadline error", err)
				}
			case <-limit.Done():
				t.Fatal("still blocked on a stalled connection")
			}
		})
	}
}

// 빌드 출력의 NUL이 실패 이유에 섞여도 나머지 이유가 기록된다. PostgreSQL text는 NUL을 거절한다.
func TestFailureReasonWithNULIsRecorded(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	job, id := f.runningCommand()
	if cmds, err := f.q.Poll(ctx, job.MachineID, "agent-nul", nil, nil); err != nil || len(cmds) != 1 {
		t.Fatalf("poll = %v, %v", cmds, err)
	}
	const raw, want = "build failed: a\x00b", "build failed: ab"
	if ok, err := f.q.FinishCommand(ctx, job.MachineID, id, "agent-nul", queue.OutcomeFailed, raw, nil); err != nil || !ok {
		t.Fatalf("FinishCommand = %v, %v", ok, err)
	}
	if err := f.q.Finish(ctx, job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: raw}); err != nil {
		t.Fatal(err)
	}
	var command, deployment string
	if err := f.st.Pool().QueryRow(ctx, `
		SELECT c.reason, d.failure_reason FROM commands c JOIN deployments d ON d.id = c.deployment_id WHERE c.id = $1`,
		id).Scan(&command, &deployment); err != nil {
		t.Fatal(err)
	}
	if command != want || deployment != want {
		t.Fatalf("reasons = %q and %q, want %q", command, deployment, want)
	}
}
