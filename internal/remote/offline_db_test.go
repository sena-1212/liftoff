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
			f.agent.set(func(a *fakeAgent) { a.targets[app.Name] = "old"; a.startFails = true; a.imageMissing = missing })
			f.clock.Advance(f.checkInterval)
			f.eventually("dry run followed by cleanup", func() bool { return len(f.agent.answeredOf(queue.CommandRetire, app.Name, queue.OutcomeOK)) == 3 })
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
				if f.servingID(app) != 0 {
					t.Fatal("missing image served")
				}
			} else {
				f.waitState(app, store.AppRestoring)
				f.clock.Advance(10 * time.Second)
				f.eventually("restored", func() bool { return f.servingID(app) != 0 })
				if f.startedImage(app, f.servingID(app)) != f.startedImage(app, first) {
					t.Fatal("different image")
				}
			}
			if gate.calls.Load() != 1 || len(f.agent.commandsOf(queue.CommandBuild, app.Name)) != 1 {
				t.Fatal("restore went through gate or build")
			}
		})
	}
}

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
	<-ctx.Done()
	return deploy.BuildResult{}, ctx.Err()
}
func (b *removalBuilder) StopBuild(context.Context, string) error {
	if b.stops.Add(1) == 1 {
		return errors.New("temporary")
	}
	return nil
}
func (b *removalBuilder) BuildFinished(context.Context, string) (bool, error) {
	return b.done.Load(), nil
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
	for n := int32(1); n <= 2; n++ {
		f.eventually("stop requested", func() bool { return b.stops.Load() == n })
		f.waitReleased(app)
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
	if images.calls.Load() != 2 || f.status(first) != "canceled" {
		t.Fatal("cleanup incomplete")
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
	f.clock.Advance(time.Minute + time.Second)
	f.eventually("takeover", func() bool {
		var waiting bool
		return f.st.Pool().QueryRow(ctx, "SELECT retry_after IS NOT NULL FROM apps WHERE id=$1", app.ID).Scan(&waiting) == nil && waiting
	})
	if f.status(*id) != "queued" {
		t.Fatal("restore before retire finished")
	}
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
func TestRunnerRemovalBackoffSurvivesSettle(t *testing.T) {
	ctx := t.Context()
	f := startTimedRunner(t, func(*Runner) {})
	app, owner, first := f.ownerApp()
	f.eventually("serving", func() bool { return f.servingID(app) == first })
	f.waitReleased(app)
	f.agent.set(func(a *fakeAgent) { a.retireFails = true })
	if err := queue.New(f.st, "server-2").TakeDown(ctx, app.ID, "reason", owner, 0); err != nil {
		t.Fatal(err)
	}
	// 이 앱의 연속 실패 횟수와 다음 시도까지 남은 시간(가짜 시계 기준)
	deferred := func() (int, time.Duration) {
		var n int
		var secs float64
		if err := f.st.Pool().QueryRow(ctx, `SELECT removal_attempts, COALESCE(extract(epoch FROM retry_after - $2::timestamptz), 0)::float8
			FROM apps WHERE id = $1`, app.ID, f.clock.Now()).Scan(&n, &secs); err != nil {
			t.Fatal(err)
		}
		return n, time.Duration(secs * float64(time.Second))
	}
	for attempt, wait := range []time.Duration{retryDelay, 2 * retryDelay, 4 * retryDelay} {
		f.eventually(fmt.Sprintf("cleanup deferred %d times", attempt+1), func() bool {
			n, left := deferred()
			return n == attempt+1 && left == wait
		})
		f.clock.Advance(wait)
	}
}
