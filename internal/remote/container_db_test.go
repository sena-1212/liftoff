package remote

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// serving은 앱을 한 번 배포해 서비스 중인 컨테이너 이름을 돌려준다.
func (f *runnerFixture) serving(app store.App) string {
	f.t.Helper()
	id := f.push(app)
	f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
	return deploy.ContainerName(app.Name, id)
}

// setContainer는 시험용 에이전트가 그 컨테이너에 대해 알리는 상태를 정한다.
func (f *runnerFixture) setContainer(name, state string) {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	f.agent.containers[name] = state
}

func (f *runnerFixture) setRestart(hook func(container string) (protocol.RestartResult, bool)) {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	f.agent.restart = hook
}

func (f *runnerFixture) containerState(app store.App) store.ContainerCheck {
	f.t.Helper()
	got, err := f.st.AppByName(context.Background(), app.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	if got.Container == nil {
		return store.ContainerCheck{}
	}
	return *got.Container
}

func (f *runnerFixture) restarts(app store.App) int {
	return len(f.agent.commandsOf(queue.CommandRestart, app.Name))
}

func (f *runnerFixture) checkNow(app store.App) {
	f.t.Helper()
	f.waitReleased(app)
	f.clock.Advance(f.checkInterval)
}

// checkedTwice는 지금부터 점검이 두 번 더 그 컨테이너의 상태를 적을 때까지 기다린다. 시계를 멈춘 시험이면 점검 때마다 시계를 민다.
func (f *runnerFixture) checkedTwice(app store.App) {
	f.t.Helper()
	for range 2 {
		before := f.containerState(app).CheckedAt
		if f.clock != nil {
			f.checkNow(app)
		}
		f.eventually("the next check records the container state", func() bool {
			return f.containerState(app).CheckedAt.After(before)
		})
	}
}

// advanceBeforeRestartGrant는 에이전트가 restart의 허락을 요청하기 전에 시계를 d만큼 밀게 한다(명령을 만든 때와 허락한 때를 가른다).
// 돌려주는 함수는 첫 restart의 허락을 요청한 시각(민 뒤의 시각)이다. 아직 요청하지 않았으면 0이다.
func (f *runnerFixture) advanceBeforeRestartGrant(d time.Duration) (firstGrantAt func() time.Time) {
	var (
		mu    sync.Mutex
		first time.Time
	)
	f.agent.set(func(fa *fakeAgent) {
		fa.beforeGrant = func(cmd queue.Command) {
			if cmd.Kind == queue.CommandRestart {
				f.clock.Advance(d)
				mu.Lock()
				if first.IsZero() {
					first = *f.clock.Now()
				}
				mu.Unlock()
			}
		}
	})
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return first
	}
}

// 주기 점검이 서비스 중인 컨테이너가 멈춘 것을 보면 다시 시작하고, 돈다는 상태와 시도 시각(허락 시각)을 적는다.
func TestRunnerRestartsStoppedServingContainer(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
	app := f.app("blog")
	container := f.serving(app)
	f.setContainer(container, protocol.ContainerRunning)
	f.checkNow(app)
	f.eventually("the running state is recorded", func() bool { return f.containerState(app).State == protocol.ContainerRunning })
	if got := f.containerState(app); got.Name != container || got.RestartAt != nil || f.restarts(app) != 0 {
		t.Fatalf("container = %+v, restarts = %d before it stopped", got, f.restarts(app))
	}

	f.setContainer(container, protocol.ContainerStopped)
	grantAt := f.advanceBeforeRestartGrant(time.Second)
	f.checkNow(app)
	f.eventually("the container is started again", func() bool {
		got := f.containerState(app)
		return got.State == protocol.ContainerRunning && got.RestartAt != nil
	})
	f.checkedTwice(app)
	if n := f.restarts(app); n != 1 {
		t.Fatalf("%d restart commands, want 1", n)
	}
	// 에이전트가 허락을 요청한 때의 가짜 시각이다. 시계는 시험과 에이전트만 밀고, 요청과 허락 사이에는 밀지 않는다.
	if got, granted := f.containerState(app).RestartAt, grantAt(); granted.IsZero() || !got.Equal(granted) {
		t.Fatalf("the recorded restart time is %s, want the time the restart was granted (%s)", got, granted)
	}
}

// 다시 시작이 계속 실패하면 재시도 간격에 한 번만 다시 해 본다. 간격은 실행을 허락한 때로 재고, 그 사이의 점검은
// 명령을 만들지 않고 멈춘 상태만 적는다.
func TestRunnerRetriesFailedRestartAtInterval(t *testing.T) {
	const retry = 10 * time.Second
	f := startTimedRunner(t, func(r *Runner) { fixtureQueue(r).RestartRetry = retry; r.CheckInterval = time.Second })
	app := f.app("blog")
	container := f.serving(app)
	f.setRestart(func(string) (protocol.RestartResult, bool) { return protocol.RestartResult{}, false })
	f.setContainer(container, protocol.ContainerStopped)
	f.advanceBeforeRestartGrant(time.Second)
	failed := func() int { return len(f.agent.answeredOf(queue.CommandRestart, app.Name, queue.OutcomeFailed)) }

	f.checkNow(app)
	f.eventually("the first restart fails", func() bool { return failed() == 1 })
	f.checkedTwice(app)
	// 허락한 때부터 잰 간격이 끝나기 직전의 점검이다. 명령을 만든 때부터 쟀다면 이미 지났다.
	f.waitReleased(app)
	before := f.containerState(app).CheckedAt
	f.clock.Advance(retry - 2*f.checkInterval - time.Microsecond)
	f.eventually("a check just before the retry interval ends", func() bool { return f.containerState(app).CheckedAt.After(before) })
	if got := f.containerState(app); got.State != protocol.ContainerStopped || f.restarts(app) != 1 {
		t.Fatalf("container = %+v, restarts = %d within the retry interval; want stopped and 1", got, f.restarts(app))
	}
	f.checkNow(app)
	f.eventually("the restart is tried again", func() bool { return failed() == 2 })

	f.setRestart(nil)
	f.waitReleased(app)
	f.clock.Advance(retry)
	f.eventually("the restart succeeds after the next interval", func() bool {
		return f.containerState(app).State == protocol.ContainerRunning
	})
}

// 프록시의 대상이 기록과 다르거나(불일치) 대상을 읽지 못했으면, 멈춘 서비스 기록의 컨테이너를 다시 시작하지 않고
// 상태만 적는다. 그 컨테이너가 트래픽을 받는다는 근거가 없고, 되살리면 큐 소비자 같은 일이 다시 돈다.
func TestRunnerDoesNotRestartWithoutProxyTarget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mismatch bool
	}{
		{"other target", true},
		{"target unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startRunner(t, func(r *Runner) {})
			app := f.app("blog")
			container := f.serving(app)
			f.agent.mu.Lock()
			if tc.mismatch {
				f.agent.targets[app.Name] = "liftoff-blog-999"
			} else {
				f.agent.targetUnknown = true
			}
			f.agent.mu.Unlock()
			f.setContainer(container, protocol.ContainerStopped)
			f.eventually("the stopped state is recorded", func() bool { return f.containerState(app).State == protocol.ContainerStopped })
			f.checkedTwice(app)
			if n := f.restarts(app); n != 0 {
				t.Fatalf("%d restart commands, want 0", n)
			}
			if got := f.containerState(app); got.RestartAt != nil {
				t.Fatalf("container = %+v, want no restart attempt", got)
			}
			if got, err := f.st.AppByName(t.Context(), app.Name); err != nil || got.ProxyMismatch != tc.mismatch {
				t.Fatalf("proxy mismatch = %t, %v, want %t", got.ProxyMismatch, err, tc.mismatch)
			}
		})
	}
}

// restart 명령의 결과에서 한 일과 마지막으로 읽은 상태를 나눠 적는다.
//   - 시작은 됐는데 다시 읽지 못했으면 running을 지어내지 않고 점검이 읽은 stopped를 그대로 둔다.
//   - 점검에서 stopped였다가 허락 직전에 지워져 다시 읽은 상태가 missing이면 missing을 적는다.
func TestRunnerRecordsOnlyStatesTheRestartRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result protocol.RestartResult
		want   string
	}{
		{"started but not read", protocol.RestartResult{Started: true}, protocol.ContainerStopped},
		{"removed before the grant", protocol.RestartResult{State: protocol.ContainerMissing}, protocol.ContainerMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startTimedRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
			app := f.app("blog")
			container := f.serving(app)
			f.setContainer(container, protocol.ContainerStopped)
			f.setRestart(func(string) (protocol.RestartResult, bool) { return tc.result, true })
			f.checkNow(app)
			f.eventually("the restart finishes", func() bool {
				return len(f.agent.answeredOf(queue.CommandRestart, app.Name, queue.OutcomeOK)) == 1
			})
			f.waitReleased(app)
			if got := f.containerState(app); got.State != tc.want {
				t.Fatalf("container = %+v, want %s", got, tc.want)
			}
		})
	}
}

// 없거나, 지우다 실패했거나(dead), 지우는 중이거나, 일시 정지됐거나, Docker가 다시 시작하는 중인 컨테이너는 다시
// 시작하지 않고 상태만 적는다. 상태를 알리지 않는 옛 에이전트면 아무것도 적지 않는다.
func TestRunnerLeavesOtherContainerStates(t *testing.T) {
	states := []string{protocol.ContainerMissing, protocol.ContainerDead, protocol.ContainerRemoving, protocol.ContainerPaused,
		protocol.ContainerRestarting, ""}
	for _, state := range states {
		name := state
		if name == "" {
			name = "not reported"
		}
		t.Run(name, func(t *testing.T) {
			f := startRunner(t, func(r *Runner) {})
			app := f.app("blog")
			container := f.serving(app)
			if state == "" {
				observes := func() int {
					return len(f.agent.answeredOf(queue.CommandObserve, app.Name, queue.OutcomeOK))
				}
				before := observes()
				f.eventually("checks run", func() bool { return observes() >= before+3 })
				if got := f.containerState(app); got != (store.ContainerCheck{}) {
					t.Fatalf("container = %+v, want nothing recorded", got)
				}
			} else {
				f.setContainer(container, state)
				f.eventually("the state is recorded", func() bool { return f.containerState(app).State == state })
				f.checkedTwice(app)
				if got := f.containerState(app); got.State != state || got.Name != container || got.RestartAt != nil {
					t.Fatalf("container = %+v, want %s of %s without a restart", got, state, container)
				}
			}
			if n := f.restarts(app); n != 0 {
				t.Fatalf("%d restart commands, want 0", n)
			}
		})
	}
}

func TestRunnerObservesStoppedContainerWithRestartDisabled(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.RestartEnabled = false })
	app := f.app("blog")
	container := f.serving(app)
	f.setContainer(container, protocol.ContainerStopped)
	f.eventually("the stopped state is recorded", func() bool { return f.containerState(app).State == protocol.ContainerStopped })
	f.checkedTwice(app)
	if got := f.containerState(app); got.RestartAt != nil || f.restarts(app) != 0 {
		t.Fatalf("disabled restart: container = %+v, commands = %d", got, f.restarts(app))
	}
}

// 에이전트가 restart 결과를 알리지 못하면(unknown) 그 앱의 배포는 확정 기한(허락 + GrantTimeout + RestartSettleMargin)까지
// 대기하고, 그동안 확정 차례는 기한까지 쉰다. 기한 뒤 확정 차례가 컨테이너 상태를 읽어(읽지 못하면 없이) restart를 결과
// 모름으로 끝내고, 대기 배포가 진행된다.
func TestRunnerSettlesLostRestartAfterDeadline(t *testing.T) {
	for _, tc := range []struct {
		name         string
		observeFails bool
	}{
		{"observed", false},
		{"observe fails", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startTimedRunner(t, func(*Runner) {})
			app := f.app("blog")
			container, id := f.openLostRestart(app)
			f.eventually("the deployment explains why it waits", func() bool {
				reason := f.deployment(id).WaitingReason
				return reason != nil && *reason == "waiting for the container restart result"
			})
			if got := f.status(id); got != "queued" || f.restarts(app) != 1 {
				t.Fatalf("deployment = %s, restarts = %d while the restart is open; want queued and 1", got, f.restarts(app))
			}

			f.agent.set(func(fa *fakeAgent) {
				fa.restartUnknown = false
				fa.failNextObserve = tc.observeFails
			})
			inspected := func() (n int) {
				for _, cmd := range f.agent.answeredOf(queue.CommandObserve, app.Name, "") {
					// 확정의 조회는 프록시의 네트워크 연결을 바꾸지 않는다(주기 점검의 조회와 다르다).
					if p := payloadOf[protocol.ObservePayload](t, cmd); p.InspectContainer == container && p.EnsureNetworkFor == "" {
						n++
					}
				}
				return n
			}
			before := inspected()
			f.clock.Advance(queue.GrantTimeout + queue.RestartSettleMargin - retryDelay)
			// 확정 차례는 기한 뒤에 컨테이너 상태를 읽는다. 무엇을 적는지는 queue 시험(TestSettleCommand...)이 본다.
			f.eventually("the settle turn reads the container state", func() bool { return inspected() > before })
			f.eventually("the queued deployment proceeds", func() bool { return f.status(id) == "succeeded" })
			if n := f.restarts(app); n != 1 {
				t.Fatalf("%d restart commands, want 1", n)
			}
		})
	}
}

// openLostRestart는 멈춘 서비스 중인 컨테이너의 restart가 결과 모름(unknown)으로 남게 하고 배포 하나를 대기시킨 뒤,
// 확정 차례가 기한 전이라 쉬기 시작할 때까지 기다린다. restart는 계속 결과 모름으로 끝난다.
func (f *runnerFixture) openLostRestart(app store.App) (container string, id int64) {
	f.t.Helper()
	container = f.serving(app)
	f.agent.set(func(fa *fakeAgent) { fa.restartUnknown = true })
	f.setContainer(container, protocol.ContainerStopped)
	f.checkNow(app)
	f.eventually("the restart result is unknown", func() bool {
		return len(f.agent.answeredOf(queue.CommandRestart, app.Name, queue.OutcomeUnknown)) == 1
	})
	f.waitReleased(app)
	id = f.push(app)
	turns := f.turnsEnded(app)
	f.clock.Advance(retryDelay)
	f.eventually("the settle turn waits for the restart deadline", func() bool { return f.turnsEnded(app) > turns })
	return container, id
}

// restart가 매번 결과 모름으로 끝나도 대기 중인 배포가 먼저다. 확정 뒤의 차례는 다시 시작하지 않고 배포를 시작한다
// (재시도 간격이 지나도). 그러지 않으면 재시작과 확정 대기가 되풀이돼 배포·롤백이 시작하지 못한다.
func TestRunnerQueuedDeploymentBeatsUnknownRestarts(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) { fixtureQueue(r).RestartRetry = 200 * time.Millisecond })
	app := f.app("blog")
	_, id := f.openLostRestart(app)
	f.clock.Advance(queue.GrantTimeout + queue.RestartSettleMargin - retryDelay)
	f.eventually("the queued deployment succeeds", func() bool { return f.status(id) == "succeeded" })
	if n := f.restarts(app); n != 1 {
		t.Fatalf("%d restart commands, want 1: a restart was issued while a deployment was queued", n)
	}
}

// 확정 기한 전에 에이전트의 확실한 결과가 오면, 확정 차례가 기한보다 자주(restartRecheck) 다시 보므로 배포가 기한을
// 기다리지 않고 진행된다.
func TestRunnerDefiniteRestartResultUnblocksBeforeDeadline(t *testing.T) {
	const recheck = 5 * time.Second
	f := startTimedRunner(t, func(r *Runner) { r.restartRecheck = recheck })
	app := f.app("blog")
	container, id := f.openLostRestart(app)
	restart := f.agent.commandsOf(queue.CommandRestart, app.Name)[0].ID
	if ok, err := f.agent.q.FinishCommand(context.Background(), f.agent.machine, restart, "fake-agent", queue.OutcomeOK, "",
		json.RawMessage(`{"started":true,"state":"running"}`)); err != nil || !ok {
		t.Fatalf("late definite result = %t, %v", ok, err)
	}
	f.clock.Advance(recheck)
	f.eventually("the queued deployment succeeds before the restart deadline", func() bool { return f.status(id) == "succeeded" })
	// 확정 차례가 에이전트의 결과를 바꿨다면 컨테이너 상태를 읽었을 것이다.
	for _, cmd := range f.agent.commandsOf(queue.CommandObserve, app.Name) {
		if p := payloadOf[protocol.ObservePayload](t, cmd); p.InspectContainer == container && p.EnsureNetworkFor == "" {
			t.Fatal("the restart was settled although the agent had reported its result")
		}
	}
}

// restart의 결과를 모르는 차례는 그 자리에서 놓는다. 남은 컨테이너 정리와 이미지 정리를 하지 않는다.
func TestRunnerTurnWithUnknownRestartDoesNotSweepOrPrune(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
	app := f.app("blog")
	// 다음 점검에 정리할 컨테이너(이전 배포의 것)가 있고 이미지 정리 주기도 지나게 한다.
	f.serving(app)
	f.waitReleased(app)
	container := f.serving(app)
	f.waitReleased(app)
	f.clock.Advance(time.Microsecond)
	f.agent.set(func(fa *fakeAgent) { fa.restartUnknown = true })
	f.setContainer(container, protocol.ContainerStopped)
	before := len(f.agent.commandsOf(queue.CommandSweep, app.Name)) + len(f.agent.commandsOf(queue.CommandPrune, app.Name))
	f.checkNow(app)
	f.eventually("the restart result is unknown", func() bool {
		return len(f.agent.answeredOf(queue.CommandRestart, app.Name, queue.OutcomeUnknown)) == 1
	})
	f.waitReleased(app)
	turns := f.turnsEnded(app)
	f.clock.Advance(retryDelay)
	f.eventually("the settle turn waits for the restart deadline", func() bool { return f.turnsEnded(app) > turns })
	if n := len(f.agent.commandsOf(queue.CommandSweep, app.Name)) + len(f.agent.commandsOf(queue.CommandPrune, app.Name)); n != before {
		t.Fatalf("%d sweep or prune commands after a restart whose result is unknown, want 0", n-before)
	}
}
