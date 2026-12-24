package remote

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

func (f *runnerFixture) ownerApp() (store.App, int64, int64) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	u, err := f.st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "blog", Branch: "main", Port: 8080}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	app, err := f.st.AppByName(ctx, a.Name)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.apps = append(f.apps, app)
	f.mu.Unlock()
	return app, u.ID, a.Last.ID
}

func (f *runnerFixture) waitState(app store.App, state store.AppState) {
	f.t.Helper()
	f.eventually(string(state), func() bool { a, err := f.st.AdminAppByID(f.t.Context(), app.ID); return err == nil && a.State == state })
}

type firstGate struct{ calls atomic.Int32 }

func (g *firstGate) BeforeBuild(context.Context, queue.Pending) (queue.Decision, error) {
	if g.calls.Add(1) > 1 {
		return queue.Decision{Skip: true}, nil
	}
	return queue.Decision{}, nil
}

func TestRunnerOfflineReconcileAndRestore(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "missing"}[missing], func(t *testing.T) {
			ctx := t.Context()
			gate := &firstGate{}
			f := startTimedRunner(t, func(r *Runner) { r.Gate = gate })
			app, owner, first := f.ownerApp()
			q := queue.New(f.st, "server-2")
			f.eventually("serving", func() bool { return f.servingID(app) == first })
			f.waitReleased(app)
			f.agent.set(func(a *fakeAgent) { a.retireFails = true })
			if err := q.TakeDown(ctx, app.ID, "reason", owner, 0); err != nil {
				t.Fatal(err)
			}
			f.eventually("retire failed", func() bool { return len(f.agent.answeredOf(queue.CommandRetire, app.Name, queue.OutcomeUnknown)) > 0 })
			f.waitReleased(app)
			f.waitState(app, store.AppTakingDown)
			f.agent.set(func(a *fakeAgent) { a.retireFails = false })
			f.clock.Advance(retryDelay)
			f.waitState(app, store.AppDown)
			f.waitReleased(app)
			// 일시 중지한 앱의 경로가 프록시에 다시 생겼다. 점검이 이를 찾아 지운다.
			f.agent.set(func(a *fakeAgent) { a.targets[app.Name] = "old"; a.startFails = true; a.imageMissing = missing })
			f.clock.Advance(f.checkInterval)
			f.eventually("the reappeared route is removed", func() bool {
				f.agent.mu.Lock()
				defer f.agent.mu.Unlock()
				return f.agent.targets[app.Name] == ""
			})
			f.waitReleased(app)
			id, err := q.Restore(ctx, app.ID, 1)
			if err != nil || id == nil {
				t.Fatal(id, err)
			}
			f.eventually("failed start", func() bool { return f.status(*id) == "failed" })
			f.waitReleased(app)
			f.agent.set(func(a *fakeAgent) { a.startFails = false })
			if missing {
				f.waitState(app, store.AppActive)
				if id := f.servingID(app); id != 0 {
					t.Fatalf("deployment %d serves although its image is missing", id)
				}
			} else {
				f.waitState(app, store.AppRestoring)
				f.clock.Advance(10 * time.Second)
				f.eventually("restored", func() bool { return f.servingID(app) != 0 })
				if got, want := f.startedImage(app, f.servingID(app)), f.startedImage(app, first); got != want {
					t.Fatalf("the restored app started image %q, want the image it served before %q", got, want)
				}
			}
			if calls, builds := gate.calls.Load(), len(f.agent.commandsOf(queue.CommandBuild, app.Name)); calls != 1 || builds != 1 {
				t.Fatalf("gate checks %d, builds %d; want 1 each from the first deployment (the restore uses neither)", calls, builds)
			}
		})
	}
}

var _ deploy.ExternalBuilder = (*removalBuilder)(nil)

type removalBuilder struct {
	fakeBuilder
	stops atomic.Int32
	done  atomic.Bool
}

func (b *removalBuilder) BuildTracked(ctx context.Context, req deploy.BuildRequest, tracker deploy.BuildTracker) (deploy.BuildResult, error) {
	if err := tracker.Reserve(ctx, time.Minute); err != nil {
		return deploy.BuildResult{}, err
	}
	if err := tracker.Record(ctx, "external"); err != nil {
		return deploy.BuildResult{}, err
	}
	return b.ResumeBuild(ctx, "external", req, tracker)
}
func (b *removalBuilder) ResumeBuild(ctx context.Context, _ string, _ deploy.BuildRequest, _ deploy.BuildTracker) (deploy.BuildResult, error) {
	<-ctx.Done()
	return deploy.BuildResult{}, ctx.Err()
}
func (b *removalBuilder) StopBuild(context.Context, string) error {
	if b.stops.Add(1) == 1 {
		return errors.New("temporary")
	}
	return nil
}
func (b *removalBuilder) BuildFinished(context.Context, string) (bool, *deploy.BuildTiming, error) {
	return b.done.Load(), nil, nil
}

type removalImages struct {
	fakeImages
	calls atomic.Int32
}

func (i *removalImages) RemoveRepository(context.Context, int64, string) error {
	if i.calls.Add(1) == 1 {
		return errors.New("registry unavailable")
	}
	return nil
}
func TestRunnerDeleteWaitsForBuildAndRegistry(t *testing.T) {
	ctx := t.Context()
	b := &removalBuilder{}
	images := &removalImages{}
	f := startTimedRunner(t, func(r *Runner) { r.Builder = b; r.Images = images; r.RenewInterval = 50 * time.Millisecond })
	app, owner, first := f.ownerApp()
	q := queue.New(f.st, "server-2")
	f.eventually("external build", func() bool {
		ids, _, err := q.ExternalBuilds(ctx, queue.Turn{AppID: app.ID})
		return err == nil && ids[first] == "external"
	})
	if err := q.Delete(ctx, app.ID, owner); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 2; n++ {
		f.eventually("the cleanup is deferred", func() bool {
			var attempts int
			err := f.st.Pool().QueryRow(ctx, `SELECT removal_attempts FROM apps WHERE id = $1`, app.ID).Scan(&attempts)
			return err == nil && attempts == n
		})
		f.waitReleased(app)
		// 정리할 때마다 요청한다. 멈출 빌드를 따로 찾는 쪽도 요청하므로 더 많을 수 있다.
		if stops := b.stops.Load(); int(stops) < n {
			t.Fatalf("the build was asked to stop %d times after %d cleanups", stops, n)
		}
		if len(f.agent.answeredOf(queue.CommandRetire, app.Name, queue.OutcomeOK)) == 0 || images.calls.Load() != 0 {
			t.Fatal("must retire before the build stops and keep its repository until then")
		}
		if n == 2 {
			b.done.Store(true)
		}
		f.clock.Advance((retryDelay << (n - 1)) - time.Microsecond)
		if turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Maintenance: true}); err != nil || turn != nil {
			t.Fatalf("cleanup retried before backoff ended: %+v %v", turn, err)
		}
		f.clock.Advance(time.Microsecond)
	}
	f.eventually("registry failure", func() bool { return images.calls.Load() == 1 })
	f.waitReleased(app)
	f.waitState(app, store.AppDeleting)
	f.clock.Advance(4 * retryDelay)
	f.eventually("deleted", func() bool { _, err := f.st.AppByName(ctx, app.Name); return errors.Is(err, store.ErrNotFound) })
	if calls, status := images.calls.Load(), f.status(first); calls != 2 || status != "canceled" {
		t.Fatalf("registry removals %d, first deployment %s; want 2 (one failed, one retried) and canceled", calls, status)
	}
}

func TestRunnerRestoreWaitsForStartedRetireAfterTakeover(t *testing.T) {
	ctx := t.Context()
	f := startTimedRunner(t, func(r *Runner) { fixtureQueue(r).Lease = time.Minute })
	app, owner, first := f.ownerApp()
	f.eventually("serving", func() bool { return f.servingID(app) == first })
	f.waitReleased(app)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	started := make(chan struct{})
	f.agent.set(func(a *fakeAgent) {
		a.afterGrant = func(c queue.Command) {
			if c.Kind == queue.CommandRetire {
				close(started)
				<-gate
			}
		}
	})
	q := queue.New(f.st, "server-2")
	if err := q.TakeDown(ctx, app.ID, "reason", owner, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no retire")
	}
	id, err := q.Restore(ctx, app.ID, 1)
	if err != nil || id == nil {
		t.Fatal(id, err)
	}
	// 임대 만료 뒤 새 차례가 이전 명령 때문에 복원을 미룬 것을 확인하고 retire를 끝낸다.
	f.clock.Advance(time.Minute + time.Second)
	f.eventually("the restore waits for earlier agent commands after takeover", func() bool {
		d := f.deployment(*id)
		if d.Status != "queued" {
			t.Fatalf("the restore is %s before the retire finished, want queued", d.Status)
		}
		return d.WaitingReason != nil && *d.WaitingReason == "waiting for earlier agent commands"
	})
	release()
	f.eventually("retire closed", func() bool { open, err := q.CommandsOpen(ctx, queue.Turn{AppID: app.ID}); return err == nil && !open })
	f.clock.Advance(retryDelay)
	f.eventually("restored", func() bool { return f.servingID(app) == *id })
}

func TestRunnerRemovalDuringDeployment(t *testing.T) {
	for _, kind := range []queue.CommandKind{queue.CommandBuild, queue.CommandStart, queue.CommandSwitch} {
		for _, deleting := range []bool{false, true} {
			action := "take down"
			if deleting {
				action = "delete"
			}
			t.Run(action+" during "+string(kind), func(t *testing.T) {
				ctx := t.Context()
				f := startRunner(t, func(r *Runner) {})
				gate := make(chan struct{})
				release := sync.OnceFunc(func() { close(gate) })
				defer release()
				started := make(chan struct{})
				hold := func(c queue.Command) {
					if c.Kind == kind {
						close(started)
						<-gate
					}
				}
				f.agent.set(func(a *fakeAgent) {
					if kind == queue.CommandStart {
						a.beforeGrant = hold
					} else {
						a.afterGrant = hold
					}
				})
				app, owner, id := f.ownerApp()
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("deployment did not start")
				}
				q := queue.New(f.st, "server-2")
				if deleting {
					if err := q.Delete(ctx, app.ID, owner); err != nil {
						t.Fatal(err)
					}
				} else if err := q.TakeDown(ctx, app.ID, "reason", owner, 0); err != nil {
					t.Fatal(err)
				}
				release()
				if deleting {
					f.eventually("deletion", func() bool { _, err := f.st.AppByName(ctx, app.Name); return errors.Is(err, store.ErrNotFound) })
				} else {
					f.waitState(app, store.AppDown)
				}
				want := "canceled"
				if kind == queue.CommandSwitch {
					want = "succeeded"
				}
				if got := f.status(id); got != want {
					t.Fatalf("deployment = %s, want %s", got, want)
				}
				f.agent.set(func(a *fakeAgent) {
					if a.targets[app.Name] != "" || deleting && len(a.images[app.ID]) > 0 {
						t.Error("app still present")
					}
				})
			})
		}
	}
}

func TestRestoreWaitsForProxyRemoval(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) {})
	app, owner, first := f.ownerApp()
	f.eventually("serving", func() bool { return f.servingID(app) == first })
	f.waitReleased(app)
	f.agent.set(func(a *fakeAgent) { a.retireFails = true; a.removeCall = deploy.CallRunning })
	q := queue.New(f.st, "other")
	if err := q.TakeDown(t.Context(), app.ID, "reason", owner, 0); err != nil {
		t.Fatal(err)
	}
	f.eventually("lost result", func() bool { return len(f.agent.answeredOf(queue.CommandRetire, app.Name, queue.OutcomeUnknown)) > 0 })
	f.waitReleased(app)
	before := f.turnsEnded(app)
	id, err := q.Restore(t.Context(), app.ID, 1)
	if id == nil || err != nil {
		t.Fatal(id, err)
	}
	f.eventually("checked the outstanding call", func() bool { return f.turnsEnded(app) > before })
	if got := f.status(*id); got != "queued" {
		t.Fatalf("restore while remove is running: %s", got)
	}
	f.agent.set(func(a *fakeAgent) { delete(a.targets, app.Name); a.removeCall = deploy.CallLost })
	f.clock.Advance(retryDelay)
	f.eventually("restored after remove exited", func() bool { return f.servingID(app) == *id })
}

func TestTakedownDoesNotWaitForDrainOrBuild(t *testing.T) {
	for _, cause := range []string{"drain", "unavailable builder", "start response lost"} {
		t.Run(cause, func(t *testing.T) {
			f := startTimedRunner(t, func(r *Runner) {})
			app, owner, first := f.ownerApp()
			f.eventually("serving", func() bool { return f.servingID(app) == first })
			f.waitReleased(app)
			ctx := t.Context()
			var err error
			switch cause {
			case "drain":
				_, err = f.st.Pool().Exec(ctx, "UPDATE apps SET sweep_after=$2 WHERE id=$1", app.ID, f.clock.Now().Add(time.Hour))
			case "unavailable builder":
				_, err = f.st.Pool().Exec(ctx, "UPDATE deployments SET external_build_id='old' WHERE id=$1", first)
			case "start response lost":
				_, err = f.st.Pool().Exec(ctx, "UPDATE deployments SET external_build_until=$2 WHERE id=$1", first, f.clock.Now().Add(time.Hour))
			}
			if err != nil {
				t.Fatal(err)
			}
			before := f.turnsEnded(app)
			if err := queue.New(f.st, "other").TakeDown(ctx, app.ID, "reason", owner, 0); err != nil {
				t.Fatal(err)
			}
			f.eventually("first cleanup turn", func() bool { return f.turnsEnded(app) > before })
			got, err := f.st.AdminAppByID(ctx, app.ID)
			if err != nil || got.State != store.AppDown {
				t.Fatalf("state after cleanup = %s, %v", got.State, err)
			}
			f.agent.set(func(a *fakeAgent) {
				if a.targets[app.Name] != "" {
					t.Error("target still registered")
				}
			})
		})
	}
}

// 허락 뒤 실패한 retire는 확정 차례가 닫는다. 그 차례가 놓아도 연속 실패 횟수가 이어져 간격이 늘어야 한다.
// 간격이 끝나기 직전에는 정리를 다시 시작하지 않고, 끝나면 다시 해 보며, 프록시가 돌아오면 정리를 마친다.
func TestRunnerRemovalBackoffSurvivesSettle(t *testing.T) {
	ctx := t.Context()
	f := startTimedRunner(t, func(*Runner) {})
	app, owner, first := f.ownerApp()
	f.eventually("serving", func() bool { return f.servingID(app) == first })
	f.waitReleased(app)
	f.agent.set(func(a *fakeAgent) { a.retireFails = true })
	q := queue.New(f.st, "server-2")
	if err := q.TakeDown(ctx, app.ID, "reason", owner, 0); err != nil {
		t.Fatal(err)
	}
	failed := func() int { return len(f.agent.answeredOf(queue.CommandRetire, app.Name, queue.OutcomeUnknown)) }
	for attempt, wait := range []time.Duration{retryDelay, 2 * retryDelay, 4 * retryDelay} {
		// 결과를 모르는 retire는 다음 차례가 확정한다. 이 차례가 놓인 뒤부터 간격을 잰다.
		f.eventually(fmt.Sprintf("cleanup attempt %d fails and its turn is released", attempt+1), func() bool {
			return failed() == attempt+1 && f.idle(app)
		})
		// 간격이 끝나기 직전이다. 그 앱의 차례를 잡을 수 없고, 정리도 다시 시작하지 않았다.
		f.clock.Advance(wait - time.Microsecond)
		if turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true, Maintenance: true}); err != nil || turn != nil {
			t.Fatalf("after %d failed cleanups the app could be handled again before the backoff of %s ended: turn %+v, %v", attempt+1, wait, turn, err)
		}
		if n := len(f.agent.commandsOf(queue.CommandRetire, app.Name)); n != attempt+1 || !f.idle(app) {
			t.Fatalf("after %d failed cleanups, %d retire commands before the backoff of %s ended", attempt+1, n, wait)
		}
		f.clock.Advance(time.Microsecond)
	}
	f.eventually("the fourth cleanup attempt fails", func() bool { return failed() == 4 })
	f.agent.set(func(a *fakeAgent) { a.retireFails = false })
	f.waitReleased(app)
	f.clock.Advance(8 * retryDelay)
	f.waitState(app, store.AppDown)
}
