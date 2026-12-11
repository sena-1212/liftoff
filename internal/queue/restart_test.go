package queue_test

import (
	"context"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// servingApp은 서비스 중인 기록이 있어 점검할 것이 있는 앱을 만든다.
func (f *fixture) servingApp(name string) store.App {
	f.t.Helper()
	app := f.app(name)
	if _, err := f.st.Pool().Exec(context.Background(), `
		WITH d AS (
			INSERT INTO deployments (app_id, commit_sha, kind, status, container, finished_at)
			VALUES ($1, 'sha', 'auto', 'succeeded', 'liftoff-' || $2 || '-1', now()) RETURNING id
		)
		UPDATE apps SET serving_deployment_id = (SELECT id FROM d) WHERE id = $1`, app.ID, name); err != nil {
		f.t.Fatal(err)
	}
	return app
}

// restartCommand는 차례 turn으로 restart 명령을 만들고 에이전트가 가져가게 한다.
func (f *fixture) restartCommand(q *queue.Queue, turn queue.Turn) string {
	f.t.Helper()
	ctx := context.Background()
	id, err := q.CreateCommand(ctx, turn.Job(), queue.CommandRestart, map[string]string{"container": turn.ServingContainer})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) grantRestart(id string) bool {
	f.t.Helper()
	ok, err := f.q.Grant(context.Background(), f.machine(), id, "agent-1", "", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

// grantedAt은 명령의 허락 시각이다. 허락받지 못했으면 영 값이다.
func (f *fixture) grantedAt(id string) time.Time {
	f.t.Helper()
	var at *time.Time
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT granted_at FROM commands WHERE id = $1`, id).Scan(&at); err != nil {
		f.t.Fatal(err)
	}
	if at == nil {
		return time.Time{}
	}
	return *at
}

func (f *fixture) restartDue(q *queue.Queue, turn queue.Turn) bool {
	f.t.Helper()
	due, err := q.RestartDue(context.Background(), turn)
	if err != nil {
		f.t.Fatal(err)
	}
	return due
}

// handOver는 지금 차례의 임대를 만료시키고 to가 넘겨받아 새 차례를 잡게 한다.
func (f *fixture) handOver(app store.App, to *queue.Queue) queue.Turn {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET turn_expires_at = now() - interval '1 second', next_check_at = NULL WHERE id = $1`, app.ID); err != nil {
		f.t.Fatal(err)
	}
	if took, err := to.TakeOverExpired(ctx); err != nil || !took {
		f.t.Fatalf("takeover = %v, %v", took, err)
	}
	turn, err := to.ClaimTurn(ctx, everything)
	if err != nil || turn == nil || turn.AppID != app.ID {
		f.t.Fatalf("claim after takeover = %+v, %v", turn, err)
	}
	return *turn
}

// 재시작 간격은 명령을 만든 때가 아니라 실행을 허락한 때로 잰다. 첫 명령의 전달이 늦어 늦게 허락받았으면, 두 번째
// 명령은 첫 명령을 만든 때로부터는 간격이 지났어도 첫 허락으로부터 간격이 지나기 전에는 허락받지 못하고 무효가 된다.
func TestRestartIntervalCountsFromGrant(t *testing.T) {
	const retry = 1500 * time.Millisecond
	f := newFixture(t)
	f.q.RestartRetry = retry
	app := f.servingApp("blog")
	turn := *f.turn()

	first := f.restartCommand(f.q, turn)
	time.Sleep(time.Second) // 전달이 늦다
	if !f.grantRestart(first) {
		t.Fatal("the first restart was not granted")
	}
	firstAt := f.grantedAt(first)
	if !f.query(`SELECT container_restart_at = $2 FROM apps WHERE id = $1`, app.ID, firstAt) {
		t.Fatal("the restart time is not the grant time")
	}

	second := f.restartCommand(f.q, turn)
	time.Sleep(600 * time.Millisecond) // 첫 명령을 만든 때로부터는 간격이 지났다
	if f.grantRestart(second) {
		t.Fatalf("the second restart was granted %s after the first grant", f.grantedAt(second).Sub(firstAt))
	}
	if !f.query(`SELECT status = 'void' FROM commands WHERE id = $1`, second) {
		t.Fatal("the refused restart is not void")
	}

	time.Sleep(time.Until(firstAt.Add(retry)) + 100*time.Millisecond)
	third := f.restartCommand(f.q, turn)
	if !f.grantRestart(third) {
		t.Fatal("the restart was not granted after the interval")
	}
	if gap := f.grantedAt(third).Sub(firstAt); gap < retry {
		t.Fatalf("restarts were granted %s apart, want at least %s", gap, retry)
	}
}

// 서버가 restart 명령을 만들기 전에 멈추면 아무것도 적히지 않아, 넘겨받은 서버가 기다리지 않고 바로 시작한다.
// 허락한 뒤 서버가 바뀌어도 간격은 앱 행의 허락 시각으로 지켜진다.
func TestRestartIntervalAcrossServers(t *testing.T) {
	const retry = 1500 * time.Millisecond
	f := newFixture(t)
	f.q.RestartRetry = retry
	app := f.servingApp("blog")
	server2 := queue.New(f.st.Pool(), "server-2")
	server2.RestartRetry = retry

	// server-1이 때가 됐다고 본 직후, 명령을 만들기 전에 멈췄다.
	turn := *f.turn()
	if !f.restartDue(f.q, turn) {
		t.Fatal("restart is not due before any attempt")
	}
	if !f.query(`SELECT container_restart_at IS NULL FROM apps WHERE id = $1`, app.ID) {
		t.Fatal("checking whether a restart is due recorded an attempt")
	}
	turn = f.handOver(app, server2)
	if !f.restartDue(server2, turn) {
		t.Fatal("the server that took over waits although no restart was made")
	}
	first := f.restartCommand(server2, turn)
	if !f.grantRestart(first) {
		t.Fatal("the restart of the server that took over was not granted")
	}
	firstAt := f.grantedAt(first)

	f.finishRestart(first, queue.OutcomeOK)
	// server-2가 재시작 결과를 받은 뒤 멈추고 server-1이 넘겨받는다. 간격 안에는 다시 허락하지 않는다.
	turn = f.handOver(app, f.q)
	if f.restartDue(f.q, turn) {
		t.Fatal("restart is due right after another server's restart was granted")
	}
	early := f.restartCommand(f.q, turn)
	if f.grantRestart(early) {
		t.Fatal("a restart was granted within the interval after a handover")
	}
	time.Sleep(time.Until(firstAt.Add(retry)) + 100*time.Millisecond)
	if !f.restartDue(f.q, turn) {
		t.Fatal("restart is not due after the interval")
	}
	later := f.restartCommand(f.q, turn)
	if !f.grantRestart(later) {
		t.Fatal("the restart was not granted after the interval")
	}
	if gap := f.grantedAt(later).Sub(firstAt); gap < retry {
		t.Fatalf("restarts were granted %s apart across servers, want at least %s", gap, retry)
	}
}

func TestRestartGrantTimeFollowsAppLock(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	app := f.servingApp("blog")
	turn := *f.turn()
	id := f.restartCommand(f.q, turn)
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SELECT id FROM apps WHERE id = $1 FOR UPDATE", app.ID); err != nil {
		t.Fatal(err)
	}
	type grantResult struct {
		ok  bool
		err error
	}
	result := make(chan grantResult, 1)
	machineID := f.machine()
	go func() {
		ok, err := f.q.Grant(ctx, machineID, id, "agent-1", "", nil)
		result <- grantResult{ok, err}
	}()
	var beforeUnlock time.Time
	for {
		var waiting bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))),
			       clock_timestamp()`).Scan(&waiting, &beforeUnlock)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	grant := <-result
	if !grant.ok || grant.err != nil {
		t.Fatalf("grant = %t, %v", grant.ok, grant.err)
	}
	if got := f.grantedAt(id); got.Before(beforeUnlock) {
		t.Fatalf("grant time %s precedes app lock release at %s", got, beforeUnlock)
	}
}

func (f *fixture) finishRestart(id, outcome string) {
	f.t.Helper()
	ok, err := f.q.FinishCommand(f.t.Context(), f.machine(), id, "agent-1", outcome, "", nil)
	if err != nil || !ok {
		f.t.Fatalf("finish restart (%s) = %t, %v", outcome, ok, err)
	}
}

func TestOpenRestartBlocksDeploymentAcrossTurns(t *testing.T) {
	for _, handoff := range []string{"release", "lease expiration"} {
		t.Run(handoff, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			app := f.servingApp("blog")
			turn := *f.turn()
			commandID := f.restartCommand(f.q, turn)
			if !f.grantRestart(commandID) {
				t.Fatal("restart was not granted")
			}
			next := f.push(app)
			if job, err := f.q.StartNext(ctx, turn); err != nil || job != nil {
				t.Fatalf("StartNext while restarting = %+v, %v", job, err)
			}

			peer := queue.New(f.st.Pool(), "server-2")
			if handoff == "release" {
				if err := f.q.ReleaseTurn(ctx, turn, 0, 0, ""); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := f.st.Pool().Exec(ctx, `
					UPDATE apps SET turn_expires_at = now() - interval '1 second' WHERE id = $1`, app.ID); err != nil {
					t.Fatal(err)
				}
				if took, err := peer.TakeOverExpired(ctx); !took || err != nil {
					t.Fatalf("takeover = %t, %v", took, err)
				}
			}
			assertBlocked := func() {
				t.Helper()
				if got, err := peer.ClaimTurn(ctx, everything); err != nil || got != nil {
					t.Fatalf("peer claimed turn before confirmed restart result: %+v, %v", got, err)
				}
				if got, err := peer.ClaimNext(ctx); err != nil || got != nil {
					t.Fatalf("peer claimed deployment before confirmed restart result: %+v, %v", got, err)
				}
			}
			assertBlocked()
			f.finishRestart(commandID, queue.OutcomeUnknown)
			assertBlocked()
			if err := peer.UpdateWaitingReasons(ctx); err != nil {
				t.Fatal(err)
			}
			if !f.query(`SELECT waiting_reason = 'waiting for the container restart result'
				FROM deployments WHERE id = $1`, next.ID) {
				t.Fatal("waiting deployment does not explain the restart fence")
			}
			f.finishRestart(commandID, queue.OutcomeOK)
			job, err := peer.ClaimNext(ctx)
			if err != nil || job == nil || job.DeploymentID != next.ID {
				t.Fatalf("peer could not claim queued deployment after restart result: %+v, %v", job, err)
			}
		})
	}
}
