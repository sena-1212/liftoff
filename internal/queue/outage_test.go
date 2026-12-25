package queue_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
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

// logLevels는 서버가 남긴 로그의 수준만 모은다. 문구가 아니라 실패와 복구를 몇 번 남겼는지를 본다.
type logLevels struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (l *logLevels) Enabled(context.Context, slog.Level) bool { return true }
func (l *logLevels) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *logLevels) WithGroup(string) slog.Handler            { return l }

func (l *logLevels) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.levels = append(l.levels, r.Level)
	return nil
}

func (l *logLevels) count(level slog.Level) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, got := range l.levels {
		if got == level {
			n++
		}
	}
	return n
}

// rejected는 Cut 뒤 서버가 DB에 다시 연결하려다 거절당할 때까지 기다린다. 이 Store를 쓰는 것은 서버뿐이므로
// 서버의 조회가 장애를 만났다는 뜻이다.
func rejected(t *testing.T, proxy *storetest.Proxy) {
	t.Helper()
	select {
	case <-proxy.Rejected():
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not reach the database during the outage")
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
	logs := new(logLevels)
	f.q.Log = slog.New(logs)
	_, id := f.runningCommand()
	got := f.wait(id, 0)

	proxy.Cut()
	rejected(t, proxy)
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
	if warn, info := logs.count(slog.LevelWarn), logs.count(slog.LevelInfo); warn != 1 || info != 1 {
		t.Fatalf("logged %d warnings and %d infos, want one failure and one recovery", warn, info)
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

// 이 풀의 연결을 모두 빌려 두면 조회마다 연결을 기다리다 제한 시간이 끝난다.
// 다른 사용자가 없는 풀이라 취소된 획득 횟수의 증가분이 곧 실패한 조회 시도 수다.
func blockDatabase(t *testing.T, st *store.Store) (attempts func() int64) {
	t.Helper()
	pool := st.Pool()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range pool.Stat().MaxConns() {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Release)
	}
	before := pool.Stat().CanceledAcquireCount()
	return func() int64 { return pool.Stat().CanceledAcquireCount() - before }
}

// 없는 명령과 부른 쪽의 취소는 다시 조회하지 않고 바로 돌려준다. 임대를 길게 잡아 두었으므로 다시 조회하면
// 돌아오지 않아 멈춤 방지 기한에 걸린다.
func TestWaitCommandDoesNotRetryMissingCommandOrCancel(t *testing.T) {
	f := newFixture(t)
	_, id := f.runningCommand()
	f.q.Lease = time.Hour
	if w := receive(t, f.wait("00000000-0000-0000-0000-000000000000", 0)); w.err == nil {
		t.Fatal("waiting for a missing command succeeded")
	}

	f.q.SetCallTimeouts(5*time.Second, 100*time.Millisecond)
	attempts := blockDatabase(t, f.st)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan error, 1)
	go func() {
		_, err := f.q.WaitCommandWithin(ctx, id, 0)
		got <- err
	}()
	deadline := time.After(10 * time.Second)
	for attempts() < 2 {
		select {
		case err := <-got:
			t.Fatalf("wait returned %v before retrying during the outage", err)
		case <-deadline:
			t.Fatalf("database attempts = %d, want a retry", attempts())
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case err := <-got:
		t.Fatalf("wait returned %v during the outage before the caller canceled", err)
	default:
	}
	cancel()
	// 취소가 진행 중이던 조회와 겹치면 그 조회의 오류가 돌아온다. 부르는 쪽(remote.Executor)은 어느 오류든 같게 다루므로
	// 오류로 바로 돌아오는지만 본다.
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("wait succeeded after the caller canceled during the outage")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitCommandWithin kept retrying after the caller canceled")
	}
}

// failVoiding은 void 변경만 거절한다. nextval은 롤백해도 되돌아가지 않아 실패를 뒤늦게 확인할 수 있다.
func failVoiding(t *testing.T, st *store.Store) (commitVoid func(string)) {
	t.Helper()
	pool := st.Pool()
	if _, err := pool.Exec(t.Context(), `
		CREATE SEQUENCE void_attempts;
		CREATE FUNCTION reject_void() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('void_attempts');
			RAISE EXCEPTION 'void rejected';
		END $$;
		CREATE TRIGGER reject_void AFTER UPDATE ON commands
			FOR EACH ROW WHEN (NEW.status = 'void') EXECUTE FUNCTION reject_void()`); err != nil {
		t.Fatal(err)
	}
	return func(id string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for {
			var attempted bool
			if err := pool.QueryRow(ctx, "SELECT is_called FROM void_attempts").Scan(&attempted); err != nil {
				t.Fatalf("waiting for a failed void update: %v", err)
			}
			if attempted {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		// 트리거 제거는 실패한 UPDATE의 잠금이 풀릴 때까지 기다린다. 같은 트랜잭션에서
		// 변경을 반영해 큐의 재시도가 직접 무효화에 성공할 틈을 주지 않는다.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "DROP TRIGGER reject_void ON commands"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "UPDATE commands SET status = 'void' WHERE id = $1", id); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// 전달 기한이 지난 명령을 무효로 바꾸는 요청의 응답만 잃어도, 전달되지 않은 것으로 알린다.
func TestWaitCommandReportsNotDeliveredWhenVoidingWasUnclear(t *testing.T) {
	f := newTimedFixture(t)
	_, id := f.runningCommand()
	f.clock.Advance(time.Second)
	commitVoid := failVoiding(t, f.st)
	got := f.wait(id, time.Millisecond)
	commitVoid(id)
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
		{"HousekeepingDue", func() error { _, err := f.q.HousekeepingDue(ctx); return err }},
		{"TakeOverExpired", func() error { _, err := f.q.TakeOverExpired(ctx); return err }},
		{"NextDue", func() error { _, err := f.q.NextDue(ctx, time.Now(), everything, time.Minute); return err }},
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
		{"OpenStart", func() error { _, err := f.q.OpenStart(ctx, job.DeploymentID); return err }},
		{"CanceledBy", func() error { _, err := f.q.CanceledBy(ctx, job); return err }},
		{"PruneCheckCommands", func() error { return f.q.PruneCheckCommands(ctx, turn, time.Hour) }},
		{"AbortAttempted", func() error { _, err := f.q.AbortAttempted(ctx, turn, 0, "c"); return err }},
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
		{"InterruptedBuilds", func() error { _, err := f.q.InterruptedBuilds(ctx); return err }},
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
	command := f.command(id).Reason
	deployment := f.deployment(store.App{ID: job.AppID}, job.DeploymentID).FailureReason
	if command != want || deployment == nil || *deployment != want {
		t.Fatalf("reasons = %q and %v, want %q", command, deployment, want)
	}
}
