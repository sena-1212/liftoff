package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// server는 같은 DB를 쓰는 다른 서버다. 빌드하는 곳은 f.q와 같게 외부다.
func (f *fixture) server(name string) *queue.Queue {
	q := queue.New(f.st, name)
	q.SetExternalBuilds(true)
	return q
}

// resume은 q가 중단된 배포를 이어받게 한다.
func (f *fixture) resume(q *queue.Queue) *queue.Resume {
	f.t.Helper()
	turn, err := q.ClaimTurn(f.t.Context(), workOnly)
	if err != nil || turn == nil || turn.Purpose != queue.PurposeResume {
		f.t.Fatalf("claim = %+v, %v; want an interrupted deployment", turn, err)
	}
	return turn.Resume
}

// noResume은 q가 지금 이어받을 배포가 없는지 본다.
func (f *fixture) noResume(q *queue.Queue, why string) {
	f.t.Helper()
	turn, err := q.ClaimTurn(f.t.Context(), workOnly)
	if err != nil || (turn != nil && turn.Purpose == queue.PurposeResume) {
		f.t.Fatalf("%s: claim = %+v, %v; want nothing to resume", why, turn, err)
	}
	if turn != nil {
		if err := q.ReleaseTurn(f.t.Context(), *turn, -1, 0, ""); err != nil {
			f.t.Fatal(err)
		}
	}
}

// lose는 이어받은 빌드를 잃은 것으로 하고 다시 시도하게 한다.
func (f *fixture) lose(q *queue.Queue, r queue.Resume) {
	f.t.Helper()
	if retrying, err := q.RetryBuild(f.t.Context(), r.Job, r.BuildID); err != nil || !retrying {
		f.t.Fatalf("retry = %v, %v; want another build", retrying, err)
	}
}

// expire는 차례를 쥔 서버가 강제로 꺼져 임대가 만료된 것으로 만든다.
func (f *fixture) expire() {
	f.t.Helper()
	f.clock.Advance(queue.DefaultLease + time.Second)
	f.connectAgent()
}

// externalJob은 외부 빌드 id를 시작한 배포다.
func (f *fixture) externalJob(id string) queue.Job {
	f.t.Helper()
	f.q.SetExternalBuilds(true)
	job := f.claim()
	if job == nil {
		f.t.Fatal("nothing to start")
	}
	if err := f.q.ReserveBuild(f.t.Context(), *job, time.Hour); err != nil {
		f.t.Fatal(err)
	}
	if id != "" {
		if err := f.q.RecordBuild(f.t.Context(), *job, id); err != nil {
			f.t.Fatal(err)
		}
	}
	return *job
}

func (f *fixture) usedMinutes(owner store.User) int {
	f.t.Helper()
	tx, err := f.st.Pool().Begin(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback(f.t.Context())
	usage, err := store.BuildUsage(f.t.Context(), tx, owner.ID, f.st.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return usage.UsedMinutes
}

// 기준 1·5·10·13: 이어받은 서버는 같은 배포로 같은 빌드를 기다리고, 앞 서버는 아무것도 바꾸지 못한다.
// 빌드가 끝난 뒤 결과를 적기 전에 다시 멈춰도 그 결과를 읽을 수 있고, 시간은 한 번만 센다.
func TestResumeExternalBuild(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	_, owner := f.people()
	app := f.userApp("blog", owner)
	job := f.externalJob("build-1")
	before := f.deployment(app, job.DeploymentID)
	second := f.server("server-2")
	f.noResume(second, "while the first server holds the lease")

	f.expire()
	if took, err := second.TakeOverExpired(ctx); err != nil || took {
		t.Fatalf("takeover = %v, %v; want the build left for resuming", took, err)
	}
	resumed := f.resume(second)
	if resumed.BuildID != "build-1" || resumed.Lost || resumed.Job.DeploymentID != job.DeploymentID || resumed.Job.CommitSHA != job.CommitSHA {
		t.Fatalf("resumed %+v, want build-1 of deployment %d", resumed, job.DeploymentID)
	}
	if after := f.deployment(app, job.DeploymentID); after.Status != store.StatusRunning || !after.StartedAt.Equal(*before.StartedAt) {
		t.Fatalf("deployment = %+v, want it running since %v", after, before.StartedAt)
	}
	for name, err := range map[string]error{
		"Finish":         f.q.Finish(ctx, job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild}),
		"StageCompleted": f.q.StageCompleted(ctx, job, deploy.StageBuild, deploy.Result{Image: "old"}),
		"MarkVerifying":  f.q.MarkVerifying(ctx, job, "unknown"),
	} {
		if !errors.Is(err, queue.ErrLost) {
			t.Errorf("%s by the first server = %v, want ErrLost", name, err)
		}
	}
	if _, err := f.q.RetryBuild(ctx, job, "build-1"); !errors.Is(err, queue.ErrLost) {
		t.Errorf("RetryBuild by the first server = %v, want ErrLost", err)
	}
	if ids, err := second.InterruptedBuilds(ctx); err != nil || len(ids) != 0 {
		t.Errorf("builds to stop = %v, %v; want none", ids, err)
	}

	timing := &deploy.BuildTiming{StartedAt: *f.st.Now(), FinishedAt: f.st.Now().Add(61 * time.Second)}
	for _, name := range []string{"server-2", "server-3"} {
		if err := second.CompleteBuild(ctx, job.DeploymentID, resumed.Job.BuildGeneration, timing); err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(2 * time.Minute)
		f.connectAgent()
		if got := f.usedMinutes(owner); got != 2 {
			t.Fatalf("used %d minutes after %s finished the build, want 2", got, name)
		}
		if name == "server-2" {
			second = f.server("server-3")
			if resumed = f.resume(second); resumed.BuildID != "build-1" {
				t.Fatalf("resumed %+v after the result was lost, want build-1 again", resumed)
			}
		}
	}
	if err := second.StageCompleted(ctx, resumed.Job, deploy.StageBuild, deploy.Result{Image: "img"}); err != nil {
		t.Fatal(err)
	}
	if !f.query(`SELECT external_build_id IS NULL AND external_build_until IS NULL AND coalesce(retries, 0) = 0 FROM deployments WHERE id = $1`, job.DeploymentID) {
		t.Error("the finished build is still recorded, or the takeover counted as a retry")
	}
	// 기준 18: 빌드 결과를 적은 뒤에 멈추면 지금처럼 확정한다.
	f.expire()
	if took, err := f.server("server-4").TakeOverExpired(ctx); err != nil || !took || f.status(job.DeploymentID) != store.StatusVerifying {
		t.Fatalf("takeover after the build = %v, %v; want the deployment verifying", took, err)
	}
}

// 기준 6: 넘긴 배포는 임대 만료를 기다리지 않고 다른 서버가 잡는다.
func TestHandOffBuild(t *testing.T) {
	f := newTimedFixture(t)
	f.push(f.app("blog"))
	job := f.externalJob("build-1")
	if err := f.q.HandOffBuild(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if resumed := f.resume(f.server("server-2")); resumed.BuildID != "build-1" {
		t.Fatalf("resumed %+v, want build-1", resumed)
	}
}

// 기준 3·4·16: 에이전트가 하고 있거나 끝낸 빌드만 이어받고, 나머지는 잃은 것으로 본다. 연결이 끊긴 동안은 이어받지 않는다.
func TestResumeAgentBuild(t *testing.T) {
	const agent = "agent-1"
	for _, tc := range []struct {
		name  string
		do    func(f *fixture, job queue.Job, id string)
		agent string // 다시 연결된 에이전트
		quiet bool   // 연결됐지만 빌드를 하고 있다고 알리지 않는다
		lost  bool
	}{
		{name: "not delivered", do: func(*fixture, queue.Job, string) {}, agent: agent, lost: true},
		{name: "not granted", do: func(f *fixture, _ queue.Job, _ string) { f.poll(agent, nil, nil) }, agent: agent, lost: true},
		{name: "running", do: startBuild, agent: agent},
		{name: "running, agent restarted", do: startBuild, agent: "agent-2", lost: true},
		{name: "running, not reported", do: startBuild, agent: agent, quiet: true, lost: true},
		{name: "finished", do: func(f *fixture, job queue.Job, id string) {
			startBuild(f, job, id)
			if ok, err := f.q.FinishCommand(f.t.Context(), job.MachineID, id, agent, queue.OutcomeOK, "", json.RawMessage(`{"image":"img"}`)); err != nil || !ok {
				f.t.Fatal(ok, err)
			}
		}, agent: "agent-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			f.push(f.app("blog"))
			job := f.claim()
			id := f.create(*job, queue.CommandBuild)[0]
			tc.do(f, *job, id)
			f.clock.Advance(time.Minute)
			second := queue.New(f.st, "server-2")
			f.noResume(second, "while the agent is disconnected")
			var running []string
			if !tc.quiet {
				running = []string{id}
			}
			if _, err := f.q.Poll(t.Context(), job.MachineID, tc.agent, running, &queue.Capacity{}); err != nil {
				t.Fatal(err)
			}
			resumed := f.resume(second)
			if resumed.Lost != tc.lost || (!tc.lost && resumed.CommandID != id) {
				t.Fatalf("resumed %+v, want lost %v or command %s", resumed, tc.lost, id)
			}
		})
	}
}

// 침묵 한도가 연결 끊김 판정보다 짧아도, 방금 끊긴 에이전트의 빌드를 버리지 않고 다시 연결되기를 기다린다.
func TestResumeWaitsForJustDisconnectedAgent(t *testing.T) {
	f := newTimedFixture(t)
	f.q.CommandSilence = queue.AgentTimeout - time.Second
	f.push(f.app("blog"))
	job := f.claim()
	id := f.create(*job, queue.CommandBuild)[0]
	startBuild(f, *job, id)
	f.clock.Advance(f.q.CommandSilence + time.Millisecond)
	if err := f.q.HandOffBuild(t.Context(), *job); err != nil {
		t.Fatal(err)
	}
	f.noResume(f.q, "after the agent went silent")
	if _, err := f.q.Poll(t.Context(), job.MachineID, "agent-1", []string{id}, nil); err != nil {
		t.Fatal(err)
	}
	if resumed := f.resume(f.q); resumed.Lost || resumed.CommandID != id {
		t.Fatalf("resumed %+v, want command %s", resumed, id)
	}
}

func startBuild(f *fixture, job queue.Job, id string) {
	f.t.Helper()
	f.poll("agent-1", nil, nil)
	if ok, err := f.q.Grant(f.t.Context(), job.MachineID, id, "agent-1", "", nil); err != nil || !ok {
		f.t.Fatal(ok, err)
	}
}

// 기준 7·9·11·13: 잃은 빌드는 정한 간격으로 5번까지 새로 하고, 버린 빌드의 ID·결과·시간은 쓰지 않는다. 기다리는 동안 그 앱의
// 다음 push는 시작하지 않고 다른 앱은 시작한다. 5번을 넘겨 실패하면 다음 배포가 진행된다.
func TestRetryLostBuild(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	_, owner := f.people()
	app := f.userApp("blog", owner)
	first := f.externalJob("build-0")
	next := f.pushUser(app)[0]
	second := f.server("server-2")
	f.expire()
	resumed := f.resume(second)
	for _, wait := range []time.Duration{0, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second} {
		lost := *resumed
		f.lose(second, lost)
		if err := second.RecordBuild(ctx, lost.Job, "late"); !errors.Is(err, queue.ErrLost) {
			t.Fatalf("recording a late ID of the lost build = %v, want ErrLost", err)
		}
		if wait > 0 {
			f.clock.Advance(wait - time.Second)
			f.connectAgent()
			f.noResume(second, "before the next attempt is due")
			f.clock.Advance(time.Second)
			f.connectAgent()
		}
		resumed = f.resume(second)
		if resumed.Job.DeploymentID != first.DeploymentID || resumed.BuildID != "" || resumed.CommandID != "" || resumed.Lost {
			t.Fatalf("resumed %+v after %s, want a new build of deployment %d", resumed, wait, first.DeploymentID)
		}
		// 앞 빌드의 늦은 결과는 새 빌드의 자리와 시간을 바꾸지 않는다.
		timing := &deploy.BuildTiming{StartedAt: *f.st.Now(), FinishedAt: f.st.Now().Add(time.Hour)}
		if err := second.CompleteBuild(ctx, lost.Job.DeploymentID, lost.Job.BuildGeneration, timing); err != nil {
			t.Fatal(err)
		}
		if !f.query(`SELECT build_finished_at IS NULL AND build_charge IS NULL FROM deployments WHERE id = $1`, first.DeploymentID) {
			t.Fatal("the late result of the lost build finished the new one")
		}
	}
	if retrying, err := second.RetryBuild(ctx, resumed.Job, ""); err != nil || retrying {
		t.Fatalf("sixth retry = %v, %v; want no more", retrying, err)
	}
	if err := second.Finish(ctx, resumed.Job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	if err := second.Release(ctx, resumed.Job); err != nil {
		t.Fatal(err)
	}
	if got := f.usedMinutes(owner); got != 0 {
		t.Errorf("used %d minutes for lost builds, want 0", got)
	}
	if job := f.claim(); job == nil || job.DeploymentID != next.ID {
		t.Fatalf("started %+v after the failure, want deployment %d", job, next.ID)
	}
}

// 잃었다고 본 뒤 앞 서버의 시작 요청이 늦게 끝나 ID가 기록됐으면, 버리지 않고 그 빌드를 이어받는다.
func TestLateBuildIDIsResumed(t *testing.T) {
	f := newTimedFixture(t)
	f.push(f.app("blog"))
	job := f.externalJob("")
	f.expire()
	second := f.server("server-2")
	resumed := f.resume(second)
	if !resumed.Lost {
		t.Fatalf("resumed %+v, want a build that may not have started", resumed)
	}
	if err := f.q.RecordBuild(t.Context(), job, "late"); err != nil {
		t.Fatal(err)
	}
	f.lose(second, *resumed)
	if again := f.resume(second); again.BuildID != "late" {
		t.Fatalf("resumed %+v, want the build recorded late", again)
	}
	if !f.query(`SELECT coalesce(retries, 0) = 0 FROM deployments WHERE id = $1`, job.DeploymentID) {
		t.Error("waiting for the late build counted as a retry")
	}
}

// 기준 10: 늦은 빌드 ID가 버리는 것과 동시에 적혀도 잃지 않고 이어받는다.
func TestBuildIDRecordedWhileRetrying(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	f.push(f.app("blog"))
	job := f.externalJob("")
	f.expire()
	second := f.server("server-2")
	resumed := f.resume(second)

	hold, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	var pid int
	if err := hold.QueryRow(ctx, `SELECT pg_backend_pid() FROM deployments WHERE id = $1 FOR UPDATE`, job.DeploymentID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	record, retry := make(chan error, 1), make(chan error, 1)
	go func() { record <- f.q.RecordBuild(ctx, job, "late") }()
	f.waitBlocked(pid, 1)
	go func() { _, err := second.RetryBuild(ctx, resumed.Job, resumed.BuildID); retry <- err }()
	f.waitBlocked(pid, 2)
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(<-record, <-retry); err != nil {
		t.Fatal(err)
	}
	if again := f.resume(second); again.BuildID != "late" {
		t.Fatalf("resumed %+v, want the build recorded while retrying", again)
	}
}

// 자리를 놓은 뒤에 도착한 빌드 ID는 받지 않는다. 받으면 빌더가 그 빌드를 중지하지 않아 끝까지 돈다.
func TestBuildIDAfterSlotReleased(t *testing.T) {
	for _, name := range []string{"gave up", "reservation expired"} {
		t.Run(name, func(t *testing.T) {
			f := newTimedFixture(t)
			ctx := t.Context()
			admin, owner := f.people()
			app := f.userApp("blog", owner)
			job := f.externalJob("")
			if name == "gave up" {
				if _, err := f.st.Pool().Exec(ctx, `UPDATE deployments SET retries = $2 WHERE id = $1`, job.DeploymentID, queue.MaxBuildRetries); err != nil {
					t.Fatal(err)
				}
				f.expire()
				second := f.server("server-2")
				resumed := f.resume(second)
				if retrying, err := second.RetryBuild(ctx, resumed.Job, ""); err != nil || retrying {
					t.Fatalf("retry = %v, %v; want no more builds", retrying, err)
				}
				if err := second.Finish(ctx, resumed.Job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.takeDown(app, admin)
				f.clock.Advance(time.Hour + time.Second)
				if err := f.q.UpdateWaitingReasons(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.q.RecordBuild(ctx, job, "late"); !errors.Is(err, queue.ErrLost) {
				t.Fatalf("recording a late build = %v, want ErrLost", err)
			}
		})
	}
}

// 기준 12: 자리를 놓고 다음 시도를 기다리는 D1과, 그 자리로 빌드하던 D2가 함께 중단되면 D2가 먼저 이어지고 그다음이 D1이다.
// 새 배포는 둘보다 나중이고, 다른 사용자의 앱은 막히지 않는다.
func TestResumeWaitsForBuildSlot(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	admin, owner := f.people()
	f.userApp("d1", owner)
	d1 := f.externalJob("") // 예약만 남기고 멈춘다
	f.expire()
	second := f.server("server-2")
	resumed := f.resume(second)
	f.lose(second, *resumed)
	resumed = f.resume(second) // 자기 예약이 남아 있어도 바로 새로 빌드한다
	if resumed.Job.DeploymentID != d1.DeploymentID || resumed.Lost {
		t.Fatalf("resumed %+v, want a new build of d1", resumed)
	}
	f.lose(second, *resumed) // 이제 10초를 기다린다

	f.userApp("d2", owner)
	d2 := f.externalJob("build-2")
	f.userApp("d3", owner)
	f.expire()
	resumed = f.resume(second)
	if resumed.Job.DeploymentID != d2.DeploymentID || resumed.BuildID != "build-2" {
		t.Fatalf("resumed %+v, want d2, which holds the slot", resumed)
	}
	f.noResume(second, "while d2 uses the only build slot")
	other := f.userApp("other", admin)
	if job, err := startWork(ctx, second); err != nil || job != nil {
		t.Fatalf("started %+v, %v; want d3 to wait for the slot", job, err)
	}
	if job, err := startWork(ctx, second); err != nil || job == nil || job.AppID != other.ID {
		t.Fatalf("started %+v, %v; want the other user's app", job, err)
	}
	if err := second.CompleteBuild(ctx, d2.DeploymentID, resumed.Job.BuildGeneration, nil); err != nil {
		t.Fatal(err)
	}
	if resumed = f.resume(second); resumed.Job.DeploymentID != d1.DeploymentID {
		t.Fatalf("resumed %+v after d2, want d1 before the queued d3", resumed)
	}
	if job, err := startWork(ctx, second); err != nil || job != nil {
		t.Fatalf("started %+v, %v while d1 builds", job, err)
	}
}

// 점검하다가 배포 자리를 얻은 차례도 이어받을 배포를 앞지르지 않는다.
func TestCheckTurnDoesNotOvertakeResume(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	f.push(f.app("interrupted"))
	f.externalJob("build-1")
	f.expire()
	checked := f.app("checked")
	f.push(checked)
	second := f.server("server-2")
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET next_check_at = NULL WHERE id = $1`, checked.ID); err != nil {
		t.Fatal(err)
	}
	f.failedRecord(checked)
	turn, err := second.ClaimTurn(ctx, maintenanceOnly)
	if err != nil || turn == nil || turn.AppID != checked.ID {
		t.Fatalf("claim = %+v, %v; want a check of the other app", turn, err)
	}
	if job, err := second.StartNext(ctx, *turn); err != nil || job != nil {
		t.Fatalf("started %+v, %v before the interrupted deployment", job, err)
	}
	f.resume(second)
	if job, err := second.StartNext(ctx, *turn); err != nil || job == nil {
		t.Fatalf("StartNext = %+v, %v after the resume; want the queued deployment", job, err)
	}
}

// failedRecord는 앱에 끝난 기록을 남겨 정리 차례를 얻게 한다.
func (f *fixture) failedRecord(app store.App) {
	f.t.Helper()
	if _, err := f.st.Pool().Exec(f.t.Context(), `INSERT INTO deployments (app_id, commit_sha, kind, status, finished_at)
		VALUES ($1, 'sha', 'redeploy', 'failed', $2)`, app.ID, f.st.Now()); err != nil {
		f.t.Fatal(err)
	}
}

// 에이전트가 빌드하면 새 빌드는 머신의 빌드 자리도 기다리고, 기다리는 배포는 그 자리를 쓰지 않는다.
func TestRetryUsesAgentBuildSlot(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	f.push(f.app("blog"))
	job := f.claim()
	f.expire()
	resumed := f.resume(f.q)
	f.lose(f.q, *resumed)
	poll := func(builds int) {
		t.Helper()
		if _, err := f.q.Poll(ctx, job.MachineID, "agent-1", nil, &queue.Capacity{Commands: 4, Builds: builds}); err != nil {
			t.Fatal(err)
		}
	}
	poll(0)
	f.noResume(f.q, "without a build slot")
	poll(1)
	f.resume(f.q)
	if !f.query(`SELECT free_builds = 0 FROM machines WHERE id = $1`, job.MachineID) {
		t.Error("the new build did not reserve the machine's build slot")
	}
}

// 기준 8: 이어받기나 다음 시도를 기다리는 사이 일시 중지·삭제하거나 롤백하면 이어받지 않고, 도는 외부 빌드는 멈춘다.
func TestCanceledBuildIsNotResumed(t *testing.T) {
	for name, cancel := range map[string]func(*fixture, store.App, store.User, store.User, int64){
		"take down": func(f *fixture, app store.App, admin, _ store.User, _ int64) { f.takeDown(app, admin) },
		"delete": func(f *fixture, app store.App, _, owner store.User, _ int64) {
			if err := f.q.Delete(context.Background(), app.ID, owner.ID); err != nil {
				f.t.Fatal(err)
			}
		},
		"rollback": func(f *fixture, app store.App, _, _ store.User, target int64) { f.rollbackTo(app, target) },
	} {
		for _, retrying := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/waiting for the next attempt=%t", name, retrying), func(t *testing.T) {
				f := newTimedFixture(t)
				admin, owner := f.people()
				app, first := f.servingUserApp("blog", owner)
				f.pushUser(app)
				f.finish(*f.claim(), deploy.Succeeded)
				f.pushUser(app)
				job := f.externalJob("build-1")
				f.expire()
				second, stop := f.server("server-2"), "build-1"
				if retrying {
					f.lose(second, *f.resume(second))
					stop = ""
				}
				cancel(f, app, admin, owner, first)
				f.noResume(second, name)
				if ids, err := f.q.InterruptedBuilds(t.Context()); err != nil || ids[job.DeploymentID] != stop {
					t.Fatalf("builds to stop = %v, %v; want %q", ids, err, stop)
				}
				if got := f.status(job.DeploymentID); got != store.StatusCanceled {
					t.Fatalf("status = %s, want canceled", got)
				}
			})
		}
	}
}

// 기준 5: 중단된 사이 앱의 설정을 바꿔도 이어받은 배포는 시작할 때 고정한 값을 쓴다.
func TestResumeKeepsPinnedTimeouts(t *testing.T) {
	f := newTimedFixture(t)
	app := f.app("blog")
	f.patchTimeouts(app.Name, ptr(100), ptr(120))
	f.push(app)
	f.externalJob("build-1")
	f.patchTimeouts(app.Name, ptr(1), ptr(1))
	f.expire()
	if job := f.resume(f.server("server-2")).Job; job.DeployTimeout != 100*time.Second || job.StopTimeout != 120*time.Second {
		t.Fatalf("timeouts = %s and %s, want 100s and 120s", job.DeployTimeout, job.StopTimeout)
	}
}

// 기준 13: 중단된 사이 빌드 시간을 다 써도 이어받기와 새 빌드는 진행된다. 아직 시작하지 않은 배포는 건너뛴다.
func TestResumeAfterMinutesAreUsedUp(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	f.pushUser(app)
	job := f.externalJob("build-1")
	next := f.pushUser(app)[0]
	if _, err := f.st.Pool().Exec(t.Context(), `UPDATE deployments SET build_charge = 'charged', build_minutes = 100000, build_charged_at = $2 WHERE id = $1`,
		first, f.st.Now()); err != nil {
		t.Fatal(err)
	}
	f.expire()
	second := f.server("server-2")
	resumed := f.resume(second)
	if resumed.BuildID != "build-1" {
		t.Fatalf("resumed %+v, want build-1", resumed)
	}
	f.lose(second, *resumed)
	if resumed = f.resume(second); resumed.Job.DeploymentID != job.DeploymentID || resumed.Lost {
		t.Fatalf("resumed %+v, want a new build", resumed)
	}
	f.q = second
	f.finish(resumed.Job, deploy.Succeeded)
	if started := f.claim(); started != nil || f.status(next.ID) != store.StatusSkipped {
		t.Fatalf("started %+v, next deployment %s; want it skipped", started, f.status(next.ID))
	}
}

// 요구 2: 커밋을 정하기 전에 잃은 최신 배포는 새로 빌드할 때의 최신 커밋을 쓴다. 정한 뒤면 그 커밋을 쓴다.
func TestRetryKeepsCommit(t *testing.T) {
	for _, latest := range []bool{true, false} {
		f := newTimedFixture(t)
		app, want := f.app("blog"), ""
		if latest {
			if _, _, err := f.q.RequestDeployLatest(t.Context(), app.ID); err != nil {
				t.Fatal(err)
			}
		} else {
			want = f.push(app).CommitSHA
		}
		f.externalJob("")
		f.expire()
		f.lose(f.q, *f.resume(f.q))
		if got := f.resume(f.q).Job.CommitSHA; got != want {
			t.Errorf("latest=%t: the new build uses commit %q, want %q", latest, got, want)
		}
	}
}
