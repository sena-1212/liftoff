package queue_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// settleTurnOf는 임대가 만료된 app을 q가 넘겨받아 확정 차례를 잡게 한다. 그 배포는 확인 중이 된다.
func (f *fixture) settleTurnOf(q *queue.Queue, app store.App) queue.Turn {
	f.t.Helper()
	f.expire()
	if took, err := q.TakeOverExpired(f.t.Context()); err != nil || !took {
		f.t.Fatalf("takeover = %v, %v; want the interrupted deployment", took, err)
	}
	turn, err := q.ClaimTurn(f.t.Context(), maintenanceOnly)
	if err != nil || turn == nil || turn.AppID != app.ID || turn.Purpose != queue.PurposeSettle {
		f.t.Fatalf("claim = %+v, %v; want a settle turn of %s", turn, err, app.Name)
	}
	return *turn
}

// continueFrom은 확인 중인 배포를 진행 중으로 되돌린다.
func (f *fixture) continueFrom(q *queue.Queue, turn queue.Turn, id int64, from deploy.Stage, lost bool) {
	f.t.Helper()
	if ok, err := q.Continue(f.t.Context(), turn, id, from, lost); err != nil || !ok {
		f.t.Fatalf("continue = %v, %v; want the deployment continued", ok, err)
	}
}

// unsettled는 확정 차례가 읽는 것이다.
func (f *fixture) unsettled(q *queue.Queue, turn queue.Turn) queue.Unsettled {
	f.t.Helper()
	u, err := q.Unsettled(f.t.Context(), turn)
	if err != nil {
		f.t.Fatal(err)
	}
	return u
}

// 기준 3·8·15: 되돌린 배포는 같은 기록·이미지·설정으로 이어지고, 빌드 시간은 다시 세지 않는다. 앞 서버들은 아무것도 바꾸지 못한다.
func TestContinueDeployment(t *testing.T) {
	for _, tc := range []struct {
		name    string
		from    deploy.Stage
		lost    bool
		retries int
	}{
		{"start was never granted", deploy.StageStart, false, 0},
		{"container is running", deploy.StageSwitch, false, 0},
		{"work was lost", deploy.StageStart, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			ctx := t.Context()
			_, owner := f.people()
			app := f.userApp("blog", owner)
			f.patchTimeouts(app.Name, ptr(100), ptr(120))
			job := f.externalJob("build-1")
			timing := &deploy.BuildTiming{StartedAt: *f.st.Now(), FinishedAt: f.st.Now().Add(61 * time.Second)}
			if err := f.q.CompleteBuild(ctx, job.DeploymentID, job.BuildGeneration, timing); err != nil {
				t.Fatal(err)
			}
			f.built(job)
			f.clock.Advance(time.Second)
			before := f.deployment(app, job.DeploymentID)
			f.patchTimeouts(app.Name, ptr(1), ptr(1))

			second, third := f.server("server-2"), f.server("server-3")
			turn := f.settleTurnOf(second, app)
			f.continueFrom(second, turn, job.DeploymentID, tc.from, tc.lost)
			if got := f.status(job.DeploymentID); got != store.StatusRunning {
				t.Fatalf("status = %s after continuing, want running", got)
			}
			if took, err := third.TakeOverExpired(ctx); err != nil || took {
				t.Fatalf("takeover = %v, %v; want the deployment left for resuming", took, err)
			}
			resumed := f.resume(third)
			got := resumed.Job
			if resumed.From != tc.from || got.DeploymentID != job.DeploymentID || got.Image != image(job.DeploymentID) || got.CommitSHA != job.CommitSHA ||
				got.DeployTimeout != 100*time.Second || got.StopTimeout != 120*time.Second {
				t.Fatalf("resumed %+v, want deployment %d from %s with its image and timeouts", resumed, job.DeploymentID, tc.from)
			}
			after := f.deployment(app, job.DeploymentID)
			if after.Status != store.StatusRunning || !after.StartedAt.Equal(*before.StartedAt) {
				t.Fatalf("deployment = %+v, want it running since %v", after, before.StartedAt)
			}
			if !f.query(`SELECT coalesce(retries, 0) = $2 FROM deployments WHERE id = $1`, job.DeploymentID, tc.retries) {
				t.Errorf("the number of retries is not %d", tc.retries)
			}
			if minutes := f.usedMinutes(owner); minutes != 2 {
				t.Errorf("used %d minutes, want the 2 of the only build", minutes)
			}
			for name, err := range map[string]error{
				"Finish by the first server":         f.q.Finish(ctx, job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageStart}),
				"StageCompleted by the first server": f.q.StageCompleted(ctx, job, deploy.StageStart, deploy.Result{Image: "old"}),
				"FinishVerifying by the second":      second.FinishVerifying(ctx, turn, job.DeploymentID, deploy.Result{Outcome: deploy.Failed}, 0),
			} {
				if !errors.Is(err, queue.ErrLost) {
					t.Errorf("%s = %v, want ErrLost", name, err)
				}
			}
			if _, err := second.Continue(ctx, turn, job.DeploymentID, deploy.StageStart, true); !errors.Is(err, queue.ErrLost) {
				t.Errorf("Continue by the second server = %v, want ErrLost", err)
			}
		})
	}
}

// 기준 9·10·13: 다시 띄우기는 앞의 새 빌드와 합쳐 세고 정한 간격을 기다린다. 기다리는 동안 그 앱의 다음 push는 시작하지 않고
// 다른 앱은 시작한다. 때가 되면 다른 앱의 새 배포보다 먼저 이어진다.
func TestContinueWaitsBetweenRetries(t *testing.T) {
	f := newTimedFixture(t)
	app, other := f.app("blog"), f.app("other")
	first := f.push(app)
	f.externalJob("build-1")
	next := f.push(app)
	second := f.server("server-2")
	f.expire()
	f.lose(second, *f.resume(second)) // 첫 번째 다시 시도는 새 빌드다
	job := f.resume(second).Job
	if err := second.StageCompleted(t.Context(), job, deploy.StageBuild, deploy.Result{Image: image(first.ID)}); err != nil {
		t.Fatal(err)
	}
	for i, wait := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second} {
		turn := f.settleTurnOf(second, app)
		if got := f.unsettled(second, turn).Deployment.Retries; got != i+1 {
			t.Fatalf("%d retries before attempt %d, want %d", got, i+2, i+1)
		}
		f.continueFrom(second, turn, first.ID, deploy.StageStart, true)
		f.clock.Advance(wait - time.Second)
		f.connectAgent()
		f.noResume(second, fmt.Sprintf("before attempt %d is due", i+2))
		queued := f.push(other)
		if job, err := startWork(t.Context(), second); err != nil || job == nil || job.DeploymentID != queued.ID {
			t.Fatalf("started %+v, %v while waiting; want the other app", job, err)
		} else if err := second.Finish(t.Context(), *job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild}); err != nil {
			t.Fatal(err)
		} else if err := second.Release(t.Context(), *job); err != nil {
			t.Fatal(err)
		}
		f.push(other)
		f.clock.Advance(time.Second)
		f.connectAgent()
		if resumed := f.resume(second); resumed.Job.DeploymentID != first.ID || resumed.From != deploy.StageStart {
			t.Fatalf("resumed %+v, want deployment %d before the other app", resumed, first.ID)
		}
	}
	turn := f.settleTurnOf(second, app)
	if got := f.unsettled(second, turn).Deployment.Retries; got != queue.MaxRetries {
		t.Fatalf("%d retries, want %d including the build", got, queue.MaxRetries)
	}
	if err := second.FinishVerifying(t.Context(), turn, first.ID, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageStart}, 0); err != nil {
		t.Fatal(err)
	}
	if err := second.ReleaseTurn(t.Context(), turn, time.Hour, 0, ""); err != nil {
		t.Fatal(err)
	}
	for {
		job, err := startWork(t.Context(), second)
		if err != nil || job == nil {
			t.Fatalf("started %+v, %v; want deployment %d after the failure", job, err, next.ID)
		}
		if job.DeploymentID == next.ID {
			return
		}
	}
}

// 확정할 때는 마지막으로 다시 띄우기로 한 뒤의 명령만 본다. 다시 띄우지 않고 이어갔으면 앞의 실행 명령을 그대로 본다.
func TestUnsettledReadsTheLastLaunch(t *testing.T) {
	for _, lost := range []bool{true, false} {
		t.Run(fmt.Sprintf("lost=%t", lost), func(t *testing.T) {
			f := newTimedFixture(t)
			ctx := t.Context()
			app := f.app("blog")
			f.push(app)
			job := *f.claim()
			f.built(job)
			start := f.grantCommand(job, queue.CommandStart, "")
			sent := f.switchSent(job)
			container := deploy.ContainerName(app.Name, job.DeploymentID)
			second := f.server("server-2")
			turn := f.settleTurnOf(second, app)
			u := f.unsettled(second, turn)
			if u.Start == nil || u.Start.ID != start || u.Switch == nil || u.Switch.ID != sent {
				t.Fatalf("unsettled = %+v, want the start %s and the switch %s", u, start, sent)
			}
			if _, err := second.CreateCommand(ctx, turn.Job(), queue.CommandAbort, map[string]string{"container": container, "app_name": app.Name}); err != nil {
				t.Fatal(err)
			}
			aborted := func(turn queue.Turn) bool {
				t.Helper()
				attempted, err := second.AbortAttempted(ctx, turn, job.DeploymentID, container)
				if err != nil {
					t.Fatal(err)
				}
				return attempted
			}
			if !aborted(turn) {
				t.Fatal("the abort of this launch is not seen")
			}
			from := deploy.StageSwitch
			if lost {
				from = deploy.StageStart
			}
			f.continueFrom(second, turn, job.DeploymentID, from, lost)
			f.resume(second)
			turn = f.settleTurnOf(second, app)
			u = f.unsettled(second, turn)
			if seen := u.Start != nil && u.Switch != nil; seen == lost || aborted(turn) == lost {
				t.Fatalf("after continuing: start %v, switch %v, aborted %v; want them ignored only when launched again", u.Start, u.Switch, aborted(turn))
			}
		})
	}
}

// 허락받은 실행을 에이전트가 하고 있는지 알리고, 가져가지 않아 무효가 된 명령은 보지 않는다.
func TestUnsettledTellsWhetherTheStartIsRunning(t *testing.T) {
	for _, tc := range []struct {
		name            string
		granted         bool
		agent           string // 다시 폴링한 에이전트
		start, starting bool
	}{
		{"still running", true, "agent-1", true, true},
		{"agent restarted", true, "agent-2", true, false},
		{"never delivered", false, "agent-1", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			app := f.app("blog")
			f.push(app)
			job := *f.claim()
			f.built(job)
			var running []string
			if tc.granted {
				running = []string{f.grantCommand(job, queue.CommandStart, "")}
			} else if _, err := f.q.CreateCommand(t.Context(), job, queue.CommandStart, map[string]string{}); err != nil {
				t.Fatal(err)
			}
			second := f.server("server-2")
			f.clock.Advance(queue.DefaultLease + time.Second)
			if _, err := second.TakeOverExpired(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := f.q.Poll(t.Context(), job.MachineID, tc.agent, running, nil); err != nil {
				t.Fatal(err)
			}
			turn, err := second.ClaimTurn(t.Context(), maintenanceOnly)
			if err != nil || turn == nil {
				t.Fatalf("claim = %+v, %v; want a settle turn", turn, err)
			}
			if u := f.unsettled(second, *turn); (u.Start != nil) != tc.start || u.Starting != tc.starting {
				t.Fatalf("start = %+v, starting %v; want seen %v, starting %v", u.Start, u.Starting, tc.start, tc.starting)
			}
		})
	}
}

// 기준 11·12: 확인 중에는 롤백을 거절한다. 되돌린 뒤 새 전환 명령을 만들기 전에는 앞에서 전환을 보냈어도 롤백·일시 중지·삭제가 배포를
// 취소하고, 새 전환 명령을 만든 뒤의 롤백은 거절한다.
func TestCancelContinuedDeployment(t *testing.T) {
	const waiting, resumed, switching = "waiting", "resumed", "switching"
	cancels := map[string]func(*fixture, store.App, store.User, store.User, int64) error{
		"take down": func(f *fixture, app store.App, admin, _ store.User, _ int64) error {
			return f.q.TakeDown(f.t.Context(), app.ID, "abuse", admin.ID, f.removal(app).Version)
		},
		"delete": func(f *fixture, app store.App, _, owner store.User, _ int64) error {
			return f.q.Delete(f.t.Context(), app.ID, owner.ID)
		},
		"rollback": func(f *fixture, app store.App, _, _ store.User, target int64) error {
			_, err := f.q.RequestRollback(f.t.Context(), app.ID, target)
			return err
		},
	}
	for name, cancel := range cancels {
		for _, when := range []string{waiting, resumed, switching} {
			t.Run(name+"/"+when, func(t *testing.T) {
				f := newTimedFixture(t)
				admin, owner := f.people()
				app, target := f.servingUserApp("blog", owner)
				f.pushUser(app)
				f.finish(*f.claim(), deploy.Succeeded)
				f.pushUser(app)
				job := *f.claim()
				f.built(job)
				f.switchSent(job)
				second := f.server("server-2")
				turn := f.settleTurnOf(second, app)
				if _, err := f.q.RequestRollback(t.Context(), app.ID, target); !errors.Is(err, queue.ErrVerifying) {
					t.Fatalf("rollback while verifying = %v, want ErrVerifying", err)
				}
				f.continueFrom(second, turn, job.DeploymentID, deploy.StageStart, true)
				want := store.StatusCanceled
				var wantErr error
				if when != waiting {
					next := f.resume(second).Job
					if when == switching {
						if _, err := second.CreateCommand(t.Context(), next, queue.CommandSwitch, map[string]string{}); err != nil {
							t.Fatal(err)
						}
						if name == "rollback" {
							want, wantErr = store.StatusRunning, queue.ErrSwitchSent
						}
					}
				}
				if err := cancel(f, app, admin, owner, target); !errors.Is(err, wantErr) {
					t.Fatalf("%s = %v, want %v", name, err, wantErr)
				}
				if got := f.status(job.DeploymentID); got != want {
					t.Fatalf("status = %s, want %s", got, want)
				}
				f.noResume(second, "after "+name)
			})
		}
	}
}

// 기준 10·11: 이어가는 것이 롤백이면 새 롤백 요청은 거절하고 자동 배포는 멈춘 채로 둔다.
func TestContinuedRollbackStaysTheOnlyRollback(t *testing.T) {
	f := newTimedFixture(t)
	app := f.app("blog")
	target := f.serve(app)
	f.serve(app)
	id := f.rollbackTo(app, target.ID)
	job := f.claim()
	if job == nil || job.DeploymentID != id {
		t.Fatalf("claim = %+v, want the rollback", job)
	}
	second := f.server("server-2")
	turn := f.settleTurnOf(second, app)
	f.continueFrom(second, turn, id, deploy.StageStart, false)
	if _, err := f.q.RequestRollback(t.Context(), app.ID, target.ID); !errors.Is(err, queue.ErrRollbackUnfinished) {
		t.Fatalf("another rollback = %v, want ErrRollbackUnfinished", err)
	}
	if resumed := f.resume(second); resumed.Job.DeploymentID != id || resumed.Job.Image != image(target.ID) || resumed.From != deploy.StageStart {
		t.Fatalf("resumed %+v, want the rollback with the image of deployment %d", resumed, target.ID)
	}
	if !f.paused(app) {
		t.Fatal("automatic deployments resumed while the rollback is unfinished")
	}
}

// 기준 12: 확인 중에 일시 중지한 앱의 배포는 되돌리지 않는다.
func TestContinueRefusesTakenDownApp(t *testing.T) {
	f := newTimedFixture(t)
	admin, owner := f.people()
	app := f.userApp("blog", owner)
	job := *f.claim()
	f.built(job)
	second := f.server("server-2")
	turn := f.settleTurnOf(second, app)
	f.takeDown(app, admin)
	if ok, err := second.Continue(t.Context(), turn, job.DeploymentID, deploy.StageStart, true); err != nil || ok {
		t.Fatalf("continue = %v, %v; want it refused", ok, err)
	}
	if got := f.status(job.DeploymentID); got != store.StatusVerifying {
		t.Fatalf("status = %s, want verifying", got)
	}
}

// 기준 13: 이어가는 배포는 빌드하지 않으므로 사용자와 머신의 빌드 자리가 차 있어도 진행된다. 명령 자리가 없는 머신에서는 기다린다.
func TestContinueNeedsNoBuildSlot(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	app := f.userApp("blog", owner)
	job := *f.claim()
	f.built(job)
	if err := f.q.CompleteBuild(t.Context(), job.DeploymentID, job.BuildGeneration, nil); err != nil {
		t.Fatal(err)
	}
	second := f.q
	turn := f.settleTurnOf(second, app)
	f.userApp("building", owner)
	if other := f.claim(); other == nil || other.AppName != "building" {
		t.Fatalf("claim = %+v, want the other app building", other)
	}
	f.continueFrom(second, turn, job.DeploymentID, deploy.StageStart, true)
	poll := func(commands int) {
		t.Helper()
		if _, err := f.q.Poll(t.Context(), job.MachineID, "agent-1", nil, &queue.Capacity{Commands: commands}); err != nil {
			t.Fatal(err)
		}
	}
	poll(0)
	f.noResume(second, "without a command slot")
	poll(1)
	if resumed := f.resume(second); resumed.Job.DeploymentID != job.DeploymentID {
		t.Fatalf("resumed %+v, want deployment %d", resumed, job.DeploymentID)
	}
}

// 기준 15: 두 서버가 동시에 이어가려 해도 한 서버만 잡는다.
func TestOnlyOneServerContinues(t *testing.T) {
	f := newTimedFixture(t)
	app := f.app("blog")
	f.push(app)
	job := *f.claim()
	f.built(job)
	second := f.server("server-2")
	f.continueFrom(second, f.settleTurnOf(second, app), job.DeploymentID, deploy.StageStart, true)
	turns := make([]*queue.Turn, 8)
	var wg sync.WaitGroup
	for i := range turns {
		wg.Go(func() {
			turn, err := f.server(fmt.Sprintf("racer-%d", i)).ClaimTurn(t.Context(), workOnly)
			if err != nil {
				t.Error(err)
			}
			turns[i] = turn
		})
	}
	wg.Wait()
	claimed := 0
	for _, turn := range turns {
		if turn != nil {
			claimed++
		}
	}
	if claimed != 1 {
		t.Fatalf("%d servers continue the deployment, want 1", claimed)
	}
}

// 기준 16: 빌드 세대가 없는 이전 서버의 배포도 이어가고, 그 빌드가 에이전트의 빌드 자리를 다시 쓰는 것으로 세지 않는다.
func TestContinueDeploymentOfPreviousServer(t *testing.T) {
	f := newTimedFixture(t)
	app := f.app("blog")
	f.push(app)
	job := *f.claim()
	f.built(job)
	previousServer{f}.exec(`UPDATE deployments SET build_generation = NULL WHERE id = $1`, job.DeploymentID)
	second := f.server("server-2")
	f.continueFrom(second, f.settleTurnOf(second, app), job.DeploymentID, deploy.StageStart, true)
	if resumed := f.resume(second); resumed.Job.DeploymentID != job.DeploymentID || resumed.Job.BuildGeneration != job.Generation {
		t.Fatalf("resumed %+v, want the build of generation %d", resumed, job.Generation)
	}
}
