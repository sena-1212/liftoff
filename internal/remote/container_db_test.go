package remote

import (
	"context"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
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

func (f *runnerFixture) setRestart(hook func(container string) (agent.RestartResult, bool)) {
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

func (f *runnerFixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.st.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *runnerFixture) restarts(app store.App) int {
	return f.count(`SELECT count(*) FROM commands WHERE app_id = $1 AND kind = 'restart'`, app.ID)
}

// checkNow는 차례가 놓이기를 기다린 뒤 다음 점검 기한을 지금으로 당긴다. 점검 주기를 길게 둔 시험이 점검을 한 번만
// 돌릴 때 쓴다(차례를 놓을 때 기한을 다시 적으므로 먼저 기다린다).
func (f *runnerFixture) checkNow(app store.App) {
	f.t.Helper()
	f.eventually("the turn is released", func() bool {
		return f.query(`SELECT turn_holder IS NULL FROM apps WHERE id = $1`, app.ID)
	})
	if _, err := f.st.Pool().Exec(context.Background(), `UPDATE apps SET next_check_at = now() WHERE id = $1`, app.ID); err != nil {
		f.t.Fatal(err)
	}
}

// checkedTwice는 지금부터 점검이 두 번 더 그 컨테이너의 상태를 적을 때까지 기다린다.
func (f *runnerFixture) checkedTwice(app store.App) {
	f.t.Helper()
	for range 2 {
		before := f.containerState(app).CheckedAt
		f.eventually("the next check records the container state", func() bool {
			return f.containerState(app).CheckedAt.After(before)
		})
	}
}

// 주기 점검이 서비스 중인 컨테이너가 멈춘 것을 보면 다시 시작하고, 돈다는 상태와 시도 시각(허락 시각)을 적는다.
func TestRunnerRestartsStoppedServingContainer(t *testing.T) {
	f := startRunner(t, func(r *Runner) {})
	app := f.app("blog")
	container := f.serving(app)
	f.setContainer(container, agent.ContainerRunning)
	f.eventually("the running state is recorded", func() bool { return f.containerState(app).State == agent.ContainerRunning })
	if got := f.containerState(app); got.Name != container || got.RestartAt != nil || f.restarts(app) != 0 {
		t.Fatalf("container = %+v, restarts = %d before it stopped", got, f.restarts(app))
	}

	f.setContainer(container, agent.ContainerStopped)
	f.eventually("the container is started again", func() bool {
		got := f.containerState(app)
		return got.State == agent.ContainerRunning && got.RestartAt != nil
	})
	f.checkedTwice(app)
	if n := f.restarts(app); n != 1 {
		t.Fatalf("%d restart commands, want 1", n)
	}
	if !f.query(`SELECT a.container_restart_at = c.granted_at FROM apps a JOIN commands c ON c.app_id = a.id
		WHERE a.id = $1 AND c.kind = 'restart'`, app.ID) {
		t.Fatal("the recorded restart time is not the time the restart was granted")
	}
}

// 다시 시작이 계속 실패하면 재시도 간격에 한 번만 다시 해 본다. 간격은 실행을 허락한 때로 재고, 그 사이의 점검은
// 명령을 만들지 않고 멈춘 상태만 적는다.
func TestRunnerRetriesFailedRestartAtInterval(t *testing.T) {
	const retry = 2 * time.Second
	f := startRunner(t, func(r *Runner) { r.Queue.RestartRetry = retry })
	app := f.app("blog")
	container := f.serving(app)
	f.setRestart(func(string) (agent.RestartResult, bool) { return agent.RestartResult{}, false })
	f.setContainer(container, agent.ContainerStopped)

	f.eventually("the first restart fails", func() bool {
		return f.count(`SELECT count(*) FROM commands WHERE app_id = $1 AND kind = 'restart' AND outcome = 'failed'`, app.ID) == 1
	})
	f.checkedTwice(app) // 점검 주기(300ms)가 재시도 간격보다 짧다
	if got := f.containerState(app); got.State != agent.ContainerStopped || f.restarts(app) != 1 {
		t.Fatalf("container = %+v, restarts = %d within the retry interval; want stopped and 1", got, f.restarts(app))
	}
	f.eventually("the restart is tried again", func() bool {
		return f.count(`SELECT count(*) FROM commands WHERE app_id = $1 AND kind = 'restart' AND granted_at IS NOT NULL`, app.ID) == 2
	})
	if gap := f.count(`
		SELECT (extract(epoch FROM max(granted_at) - min(granted_at)) * 1000)::int FROM commands
		WHERE app_id = $1 AND kind = 'restart' AND granted_at IS NOT NULL`, app.ID); gap < int(retry.Milliseconds()) {
		t.Fatalf("restarts were granted %dms apart, want at least %s", gap, retry)
	}

	f.setRestart(nil)
	f.eventually("the restart succeeds after the next interval", func() bool {
		return f.containerState(app).State == agent.ContainerRunning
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
			f.setContainer(container, agent.ContainerStopped)
			f.eventually("the stopped state is recorded", func() bool { return f.containerState(app).State == agent.ContainerStopped })
			f.checkedTwice(app)
			if n := f.restarts(app); n != 0 {
				t.Fatalf("%d restart commands, want 0", n)
			}
			if got := f.containerState(app); got.RestartAt != nil {
				t.Fatalf("container = %+v, want no restart attempt", got)
			}
			if mismatch := f.query(`SELECT proxy_mismatch FROM apps WHERE id = $1`, app.ID); mismatch != tc.mismatch {
				t.Fatalf("proxy mismatch = %t, want %t", mismatch, tc.mismatch)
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
		result agent.RestartResult
		want   string
	}{
		{"started but not read", agent.RestartResult{Started: true}, agent.ContainerStopped},
		{"removed before the grant", agent.RestartResult{State: agent.ContainerMissing}, agent.ContainerMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
			app := f.app("blog")
			container := f.serving(app)
			f.setContainer(container, agent.ContainerStopped)
			f.setRestart(func(string) (agent.RestartResult, bool) { return tc.result, true })
			f.checkNow(app)
			f.eventually("the restart finishes", func() bool {
				return f.count(`SELECT count(*) FROM commands WHERE app_id = $1 AND kind = 'restart' AND outcome = 'ok'`, app.ID) == 1
			})
			f.eventually("the check releases the turn", func() bool {
				return f.query(`SELECT turn_holder IS NULL FROM apps WHERE id = $1`, app.ID)
			})
			if got := f.containerState(app); got.State != tc.want {
				t.Fatalf("container = %+v, want %s", got, tc.want)
			}
		})
	}
}

// 없거나, 지우다 실패했거나(dead), 지우는 중이거나, 일시 정지됐거나, Docker가 다시 시작하는 중인 컨테이너는 다시
// 시작하지 않고 상태만 적는다. 상태를 알리지 않는 옛 에이전트면 아무것도 적지 않는다.
func TestRunnerLeavesOtherContainerStates(t *testing.T) {
	states := []string{agent.ContainerMissing, agent.ContainerDead, agent.ContainerRemoving, agent.ContainerPaused,
		agent.ContainerRestarting, ""}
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
					return f.count(`SELECT count(*) FROM commands WHERE app_id = $1 AND kind = 'observe' AND outcome = 'ok'`, app.ID)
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
	f.setContainer(container, agent.ContainerStopped)
	f.eventually("the stopped state is recorded", func() bool { return f.containerState(app).State == agent.ContainerStopped })
	f.checkedTwice(app)
	if got := f.containerState(app); got.RestartAt != nil || f.restarts(app) != 0 {
		t.Fatalf("disabled restart: container = %+v, commands = %d", got, f.restarts(app))
	}
}
