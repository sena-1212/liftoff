package remote

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// deployKinds는 배포의 종류마다 그 배포를 접수하기 전의 준비와 접수다. prepare는 접수하는 함수를 돌려준다.
var deployKinds = map[string]func(f *runnerFixture) (app store.App, request func() int64){
	"push": func(f *runnerFixture) (store.App, func() int64) {
		app := f.app("blog")
		f.served(app)
		return app, func() int64 { return f.push(app) }
	},
	"first push": func(f *runnerFixture) (store.App, func() int64) {
		app := f.app("blog")
		return app, func() int64 { return f.push(app) }
	},
	"latest": func(f *runnerFixture) (store.App, func() int64) {
		app := f.app("blog")
		f.served(app)
		return app, func() int64 {
			id, _, err := f.agent.q.RequestDeployLatest(f.t.Context(), app.ID)
			return f.accepted(id, err)
		}
	},
	"redeploy": func(f *runnerFixture) (store.App, func() int64) {
		app := f.app("blog")
		source := f.served(app)
		return app, func() int64 {
			id, _, err := f.agent.q.RequestRedeploy(f.t.Context(), app.ID, source)
			return f.accepted(id, err)
		}
	},
	"rollback": func(f *runnerFixture) (store.App, func() int64) {
		app := f.app("blog")
		target := f.served(app)
		f.served(app)
		return app, func() int64 { return f.accepted(f.agent.q.RequestRollback(f.t.Context(), app.ID, target)) }
	},
	"restore": func(f *runnerFixture) (store.App, func() int64) {
		app, owner, first := f.ownerApp()
		f.eventually("the first deployment serves", func() bool { return f.servingID(app) == first })
		f.waitReleased(app)
		if err := f.agent.q.TakeDown(f.t.Context(), app.ID, "reason", owner, 0); err != nil {
			f.t.Fatal(err)
		}
		f.pass("the app is down", app, func() bool {
			a, err := f.st.AdminAppByID(f.t.Context(), app.ID)
			return err == nil && a.State == store.AppDown
		})
		f.waitReleased(app)
		return app, func() int64 {
			id, err := f.agent.q.Restore(f.t.Context(), app.ID, 1)
			if err != nil || id == nil {
				f.t.Fatal(id, err)
			}
			return *id
		}
	},
	"env change":              envChange(true),
	"env change with a build": envChange(false),
}

// envChange는 변수를 저장하고 배포한 뒤 다른 값을 한 번 더 저장한다. 비밀값만 바꾸면 빌드하지 않는다.
func envChange(secret bool) func(f *runnerFixture) (store.App, func() int64) {
	return func(f *runnerFixture) (store.App, func() int64) {
		app, owner, first := f.ownerApp()
		f.eventually("the first deployment serves", func() bool { return f.servingID(app) == first })
		f.waitReleased(app)
		return app, func() int64 {
			f.saveEnv(app, owner, "KEY", "one", secret)
			id, _, err := f.agent.q.RequestEnvDeploy(f.t.Context(), app.ID, nil)
			f.accepted(id, err)
			f.eventually("the environment change starts", func() bool { return f.status(id) != "queued" })
			f.saveEnv(app, owner, "KEY", "two", secret)
			return id
		}
	}
}

// served는 앱을 한 번 배포해 서비스 중으로 만들고 그 배포의 ID를 돌려준다.
func (f *runnerFixture) served(app store.App) int64 {
	f.t.Helper()
	id := f.push(app)
	f.eventually("the deployment serves", func() bool { return f.status(id) == "succeeded" })
	f.waitReleased(app)
	return id
}

func (f *runnerFixture) accepted(id int64, err error) int64 {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// hold는 에이전트가 다음 kind 명령에서 멈추게 한다. granted면 허락받은 뒤, 아니면 허락을 묻기 전이다. 멈추면 reached가 닫힌다.
func (f *runnerFixture) hold(kind queue.CommandKind, granted bool) (reached <-chan struct{}, release func()) {
	at, gate := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	hook := func(cmd queue.Command) {
		if cmd.Kind == kind && held.CompareAndSwap(false, true) {
			close(at)
			<-gate
		}
	}
	f.agent.set(func(a *fakeAgent) {
		if granted {
			a.afterGrant = hook
		} else {
			a.beforeGrant = hook
		}
	})
	release = sync.OnceFunc(func() { close(gate) })
	f.t.Cleanup(release)
	return at, release
}

func (f *runnerFixture) reach(what string, at <-chan struct{}) {
	f.t.Helper()
	select {
	case <-at:
	case <-time.After(15 * time.Second):
		f.t.Fatalf("the deployment did not reach %s", what)
	}
}

// granted는 그 배포에 대한 kind 명령을 에이전트가 허락받고 한 횟수다.
func (f *runnerFixture) granted(id int64, kind queue.CommandKind) (n int) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT count(*) FROM commands WHERE deployment_id = $1 AND kind = $2 AND granted_at IS NOT NULL`, id, string(kind)).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// interruptions는 서버와 에이전트를 끊는 세 가지 방법이다. release는 멈춰 둔 에이전트를 이어 가게 한다.
var interruptions = map[string]func(f *runnerFixture, release func()){
	"server killed": func(f *runnerFixture, release func()) {
		f.kill()
		f.secondServer(nil)
		f.expireLease()
		release()
	},
	"agent restarted": func(f *runnerFixture, release func()) {
		f.agent.restartNow()
		release()
	},
	"disconnected": func(f *runnerFixture, release func()) {
		if err := f.agent.starveNow(f.t.Context(), starveUnknown); err != nil {
			f.t.Fatal(err)
		}
		f.clock.Advance(f.agent.q.CommandSilence + time.Second)
		f.eventually("the server gives up waiting", func() bool { return f.idle(f.apps[0]) })
		f.agent.set(func(a *fakeAgent) { a.starve = starveNone })
		release()
	},
}

// killableNow는 강제로 끌 수 있는 서버다. 유예 없이 멈추고 아무것도 기록하지 못한다.
func killableNow(r *Runner) {
	killable(r)
	r.Grace = time.Millisecond
	r.ImageRetain = 5 // 롤백할 이미지를 남긴다
}

// succeeds는 배포가 끝까지 진행돼 서비스하는지 본다. 그동안 서비스 중이던 버전은 계속 트래픽을 받고, 끝난 뒤 다른 컨테이너는 남지 않는다.
func (f *runnerFixture) succeeds(app store.App, before store.Deployment, previous string) (passed time.Duration) {
	f.t.Helper()
	name := deploy.ContainerName(app.Name, before.ID)
	passed = f.pass("the deployment succeeds", app, func() bool {
		var target, state string
		f.agent.set(func(a *fakeAgent) { target, state = a.targets[app.Name], a.containers[a.targets[app.Name]] })
		if target != name && target != previous || target != "" && state != "running" {
			f.t.Fatalf("traffic goes to %q (%s), want %q or %q", target, state, previous, name)
		}
		switch got := f.status(before.ID); got {
		case "succeeded":
			return true
		case "running", "verifying":
		default:
			f.t.Fatalf("status = %s: %+v", got, f.deployment(before.ID))
		}
		return false
	})
	f.pass("only the new container is left", app, func() bool { return slices.Equal(f.agent.left(), []string{name}) })
	f.wantServing(app, before.ID)
	f.wantSame(before)
	f.agent.set(func(a *fakeAgent) {
		if len(a.host.broken) > 0 {
			f.t.Errorf("%v", a.host.broken)
		}
	})
	return passed
}

// target은 지금 트래픽을 받는 컨테이너다.
func (f *runnerFixture) target(app store.App) (name string) {
	f.agent.set(func(a *fakeAgent) { name = a.targets[app.Name] })
	return name
}

// 기준 1~4·8: 어느 종류의 배포든 컨테이너 실행 전, 전환 전, 전환 명령을 보낸 직후에 중단되면 같은 배포로 이어져 성공한다.
// 잃은 일이 없으므로 다시 띄우거나 다시 시도로 세지 않고, 이미 전환 중이던 것은 그 결과를 쓴다.
func TestRunnerContinuesInterruptedDeployment(t *testing.T) {
	points := map[string]struct {
		kind    queue.CommandKind
		granted bool
	}{
		"before the start":  {queue.CommandStart, false},
		"before the switch": {queue.CommandSwitch, false},
		"switch sent":       {queue.CommandSwitch, true},
	}
	for kind, prepare := range deployKinds {
		for point, at := range points {
			for how, interrupt := range interruptions {
				t.Run(kind+"/"+point+"/"+how, func(t *testing.T) {
					t.Parallel()
					f := startTimedRunner(t, killableNow)
					f.realHost()
					app, request := prepare(f)
					previous := f.target(app)
					reached, release := f.hold(at.kind, at.granted)
					id := request()
					f.reach(point, reached)
					before, env := f.deployment(id), f.fixedEnv(id)
					builds := len(f.agent.commandsOf(queue.CommandBuild, app.Name))
					interrupt(f, release)
					f.succeeds(app, before, previous)
					if got := f.fixedEnv(id); got != env {
						t.Errorf("finished with the variables %q, want %q fixed at the start", got, env)
					}
					if got := len(f.agent.commandsOf(queue.CommandBuild, app.Name)); got != builds {
						t.Errorf("built %d times, want %d", got, builds)
					}
					if starts, switches, retries := f.granted(id, queue.CommandStart), f.granted(id, queue.CommandSwitch), f.retries(id); starts != 1 || switches != 1 || retries != 0 {
						t.Errorf("started %d times, switched %d times, %d retries; want each once without a retry", starts, switches, retries)
					}
				})
			}
		}
	}
}

// 기준 1·7: 실행을 허락한 뒤 에이전트가 다시 시작해 컨테이너가 뜨지 않았으면 다시 시도로 세고 새로 띄운다.
func TestRunnerRelaunchesLostStart(t *testing.T) {
	f := startTimedRunner(t, func(*Runner) {})
	f.realHost()
	app := f.app("blog")
	previous := deploy.ContainerName(app.Name, f.served(app))
	reached, release := f.hold(queue.CommandStart, true)
	id := f.push(app)
	f.reach("the start", reached)
	before := f.deployment(id)
	interruptions["agent restarted"](f, release)
	f.succeeds(app, before, previous)
	if starts, retries := f.granted(id, queue.CommandStart), f.retries(id); starts != 2 || retries != 1 {
		t.Errorf("started %d times with %d retries, want a second start counted as a retry", starts, retries)
	}
}

// 기준 5: 전환 명령만 죽었을 때, 프록시가 전환을 마쳤으면 그대로 성공한다. 전환되지 않았으면 판정 기한까지 새 컨테이너를 멈추지 않고
// 기다린 뒤 다시 띄운다.
func TestRunnerSettlesDeadSwitchCall(t *testing.T) {
	const drain = 30 * time.Second
	deadline := deploy.GrantTimeout + drain + deploy.SwitchMargin
	for _, end := range []callEnd{callDiedSwitched, callDied} {
		t.Run(string(end), func(t *testing.T) {
			f := startTimedRunner(t, func(*Runner) {})
			h := f.realHost()
			app := f.app("blog")
			previous := deploy.ContainerName(app.Name, f.served(app))
			var once sync.Once
			f.agent.set(func(a *fakeAgent) {
				a.drainTimeout = drain
				h.call = func(queue.Command) (got callEnd) { once.Do(func() { got = end }); return got }
			})
			id := f.push(app)
			f.eventually("the switch is lost", func() bool { return f.status(id) != "queued" && f.status(id) != "running" })
			before := f.deployment(id)
			if end == callDied {
				passed := f.pass("the deployment is started again", app, func() bool { return f.granted(id, queue.CommandStart) == 2 })
				if passed < deadline-time.Second {
					t.Fatalf("started again after %s, want the switch deadline %s to pass first", passed, deadline)
				}
				aborts := f.agent.commandsOf(queue.CommandAbort, app.Name)
				if len(aborts) != 1 || aborts[0].CreatedAt.Before(before.StartedAt.Add(deadline)) {
					t.Fatalf("aborts = %+v, want one after the deadline", aborts)
				}
			}
			f.succeeds(app, before, previous)
			want := map[callEnd]int{callDiedSwitched: 1, callDied: 2}[end]
			if starts, retries := f.granted(id, queue.CommandStart), f.retries(id); starts != want || retries != want-1 {
				t.Errorf("started %d times with %d retries, want %d starts", starts, retries, want)
			}
		})
	}
}

// 기준 5: 전환 호출이 돌고 있으면 판정 기한이 지나도 확인 중으로 두고, 끝나면 그 결과를 쓴다.
func TestRunnerWaitsForRunningSwitch(t *testing.T) {
	f := startTimedRunner(t, func(*Runner) {})
	f.realHost()
	app := f.app("blog")
	previous := deploy.ContainerName(app.Name, f.served(app))
	reached, release := f.hold(queue.CommandSwitch, true)
	id := f.push(app)
	f.reach("the switch", reached)
	before := f.deployment(id)
	f.agent.restartNow()
	until := f.clock.Now().Add(2 * (deploy.GrantTimeout + deploy.SwitchMargin))
	f.pass("the deadline is long past", app, func() bool { return f.clock.Now().After(until) })
	if got := f.status(id); got != "verifying" || f.target(app) != previous {
		t.Fatalf("status = %s with traffic to %s, want verifying while the call runs", got, f.target(app))
	}
	release()
	f.succeeds(app, before, previous)
	if starts := f.granted(id, queue.CommandStart); starts != 1 {
		t.Errorf("started %d times, want once", starts)
	}
}

// 기준 6: 에이전트가 끝낸 일의 확정된 실패는 서버가 없는 동안 났어도 다시 시도하지 않고 그 이유로 실패한다.
func TestRunnerKeepsDefiniteFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind queue.CommandKind
		fail func(h *fakeHost)
		code deploy.ReasonCode
	}{
		{"start failed", queue.CommandStart, func(h *fakeHost) {
			h.startError = deploy.Failf("no start command specified").WithCode(deploy.StartFailed)
		}, deploy.StartFailed},
		{"health check failed", queue.CommandSwitch, func(h *fakeHost) {
			h.call = func(queue.Command) callEnd { return callUnhealthy }
		}, deploy.HealthFailed},
		{"settings conflict", queue.CommandSwitch, func(h *fakeHost) {
			h.call = func(queue.Command) callEnd { return callConflict }
		}, deploy.Liftoff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startTimedRunner(t, killableNow)
			h := f.realHost()
			app := f.app("blog")
			serving := f.served(app)
			reached, release := f.hold(tc.kind, true)
			f.agent.set(func(*fakeAgent) { tc.fail(h) })
			id := f.push(app)
			f.reach("the "+string(tc.kind), reached)
			f.kill()
			release()
			f.eventually("the agent reports the failure", func() bool { return len(f.agent.answeredOf(tc.kind, app.Name, "")) == 2 })
			f.secondServer(nil)
			f.expireLease()
			f.pass("the deployment fails", app, func() bool { return f.status(id) == "failed" })
			if d := f.deployment(id); d.ReasonCode != tc.code {
				t.Fatalf("reason = %s, want %s", d.ReasonCode, tc.code)
			}
			if starts, retries := f.granted(id, queue.CommandStart), f.retries(id); starts != 1 || retries != 0 {
				t.Errorf("started %d times with %d retries, want no retry", starts, retries)
			}
			f.pass("the failed container is removed", app, func() bool {
				return slices.Equal(f.agent.left(), []string{deploy.ContainerName(app.Name, serving)})
			})
			f.wantServing(app, serving)
		})
	}
}

// 기준 6: 다시 띄운 컨테이너의 헬스체크 실패는, 앞 시도에서 Liftoff가 컨테이너를 멈춘 적이 있어도 확정된 실패다.
func TestRunnerFailsWhenRelaunchedContainerIsUnhealthy(t *testing.T) {
	f := startTimedRunner(t, func(*Runner) {})
	h := f.realHost()
	app := f.app("blog")
	serving := f.served(app)
	var calls int
	var id int64
	f.agent.set(func(*fakeAgent) {
		h.call = func(queue.Command) callEnd {
			calls++
			if calls == 1 {
				return callDied
			}
			// 결과를 확정 차례가 정하게 한다. 서버가 바로 받으면 abort를 보지 않는다.
			f.agent.restartNow()
			return callUnhealthy
		}
	})
	id = f.push(app)
	f.pass("the deployment fails", app, func() bool { return f.status(id) == "failed" })
	if d := f.deployment(id); d.ReasonCode != deploy.HealthFailed {
		t.Fatalf("reason = %s, want %s", d.ReasonCode, deploy.HealthFailed)
	}
	if aborts, retries := len(f.agent.commandsOf(queue.CommandAbort, app.Name)), f.retries(id); aborts == 0 || retries != 1 {
		t.Fatalf("%d aborts and %d retries, want the first attempt stopped and one retry", aborts, retries)
	}
	f.wantServing(app, serving)
}

// 기준 7·16: 중단 때문에 하지 못했다는 보고는 새 에이전트가 따로 알리든 이전 에이전트가 문구로만 알리든 다시 시도한다.
// 문구는 2e48429 에이전트가 보내는 그대로다.
func TestRunnerRetriesInterruptedReports(t *testing.T) {
	const denied = "not started: could not ask the server for permission: Post \"https://api.example/grant\": connection refused"
	for _, tc := range []struct {
		name   string
		kind   queue.CommandKind
		reason string
	}{
		{"stopped while pulling", queue.CommandStart, "pull image registry.example/blog@sha256:abc: context canceled"},
		{"stopped while preparing", queue.CommandStart, "prepare app network for blog: list networks: context canceled"},
		{"start not granted", queue.CommandStart, denied},
		{"start granted too late", queue.CommandStart, "not started: more than 10s passed since permission was requested"},
		{"name in use", queue.CommandStart, `create container liftoff-blog-2: Error response from daemon: Conflict. The container name "/liftoff-blog-2" is already in use by container "abc". You have to remove (or rename) that container to be able to reuse that name.`},
		{"switch not granted", queue.CommandSwitch, denied},
		{"proxy not attached", queue.CommandSwitch, "switch could not attach proxy to app network: no such container: liftoff-proxy"},
		{"switch not prepared", queue.CommandSwitch, "switch could not be prepared: Error response from daemon: container abc is restarting"},
		{"proxy does not answer", queue.CommandSwitch, "proxy is not available: Error response from daemon: container abc is not running"},
	} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/previous agent=%t", tc.name, old), func(t *testing.T) {
				t.Parallel()
				f := startTimedRunner(t, func(*Runner) {})
				h := f.realHost()
				app := f.app("blog")
				previous := deploy.ContainerName(app.Name, f.served(app))
				var once sync.Once
				f.agent.set(func(*fakeAgent) {
					h.old = old
					h.refuse = func(cmd queue.Command) (reason string) {
						if cmd.Kind == tc.kind {
							once.Do(func() { reason = tc.reason })
						}
						return reason
					}
				})
				id := f.push(app)
				f.eventually("the deployment starts", func() bool { return f.status(id) != "queued" })
				f.succeeds(app, f.deployment(id), previous)
				if retries := f.retries(id); retries != 1 {
					t.Errorf("%d retries, want 1", retries)
				}
			})
		}
	}
}

// 이전 에이전트의 문구가 비슷해도 중단이 아닌 실패는 그대로 실패로 끝낸다.
func TestRunnerKeepsOtherFailuresOfPreviousAgent(t *testing.T) {
	for _, reason := range []string{
		"pull image registry.example/blog@sha256:abc: manifest unknown",
		"pull image registry.example/blog@sha256:abc: context deadline exceeded",
		"prepare app network for blog: all predefined address pools have been fully subnetted",
		"create container liftoff-blog-2: Error response from daemon: invalid reference format",
	} {
		if interrupted(queue.Command{Reason: reason}) {
			t.Errorf("%q is taken for an interruption", reason)
		}
	}
}

// 기준 9·10·13: 중단이 되풀이되면 5번까지 다시 시도하고 Liftoff 쪽 문제로 실패한다. 그동안 그 앱의 다음 push는 기다리고 다른 앱은 배포된다.
func TestRunnerGivesUpRelaunching(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) { r.MaxDeployments = 1 })
	h := f.realHost()
	app, other := f.app("blog"), f.app("other")
	serving := f.served(app)
	f.agent.set(func(*fakeAgent) {
		h.refuse = func(cmd queue.Command) string {
			if commandApp(cmd) == app.Name && f.servingID(app) == serving {
				return "not started: agent is stopping"
			}
			return ""
		}
	})
	id := f.push(app)
	f.eventually("the first attempt is interrupted", func() bool { return f.retries(id) > 0 })
	next := f.push(app)
	f.pass("the third retry waits", app, func() bool { return f.retries(id) == 3 && f.idle(app) })
	// 차례를 비워 두면 이전 버전의 서버로 되돌렸을 때 이 배포를 아무도 정리하지 못한다.
	var held bool
	if err := f.st.Pool().QueryRow(t.Context(), `SELECT turn_holder IS NOT NULL FROM apps WHERE id = $1`, app.ID).Scan(&held); err != nil || !held {
		t.Fatalf("the turn was released while the deployment waits (%v)", err)
	}
	f.served(other)
	if got := f.status(next); got != "queued" {
		t.Fatalf("the next deployment is %s while the interrupted one waits, want queued", got)
	}
	f.pass("the deployment fails", app, func() bool { return f.status(id) == "failed" })
	if d := f.deployment(id); d.ReasonCode != deploy.Liftoff || f.retries(id) != queue.MaxRetries {
		t.Fatalf("deployment = %+v after %d retries, want a failure on the Liftoff side after %d", d, f.retries(id), queue.MaxRetries)
	}
	f.agent.set(func(*fakeAgent) { h.refuse = nil })
	f.pass("the next deployment succeeds", app, func() bool { return f.status(next) == "succeeded" })
}

// 기준 9: 복원이 다시 시도를 다 쓰고 실패하면 다음 복원이 예약돼 앱이 돌아온다.
func TestRunnerSchedulesNextRestoreAfterGivingUp(t *testing.T) {
	f := startTimedRunner(t, func(*Runner) {})
	h := f.realHost()
	app, request := deployKinds["restore"](f)
	f.agent.set(func(*fakeAgent) {
		h.refuse = func(queue.Command) string { return "not started: agent is stopping" }
	})
	id := request()
	f.pass("the restore fails", app, func() bool { return f.status(id) == "failed" })
	if got := f.retries(id); got != queue.MaxRetries {
		t.Fatalf("%d retries, want %d", got, queue.MaxRetries)
	}
	f.agent.set(func(*fakeAgent) { h.refuse = nil })
	f.pass("the next restore serves", app, func() bool { return f.servingID(app) > id })
}

// 기준 11: 다음 시도를 기다리는 동안 롤백하거나 일시 중지하면, 앞에서 전환을 보냈어도 새 버전은 뜨지 않고 컨테이너가 지워진다.
func TestRunnerCancelsWaitingDeployment(t *testing.T) {
	for _, cancel := range []string{"rollback", "take down"} {
		t.Run(cancel, func(t *testing.T) {
			f := startTimedRunner(t, func(r *Runner) { r.ImageRetain = 5 })
			h := f.realHost()
			app, owner, first := f.ownerApp()
			f.eventually("the first deployment serves", func() bool { return f.servingID(app) == first })
			f.waitReleased(app)
			second, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.pass("the second deployment serves", app, func() bool { return f.servingID(app) == second })
			f.agent.set(func(*fakeAgent) { h.call = func(queue.Command) callEnd { return callDied } })
			id, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.pass("the third attempt waits", app, func() bool { return f.retries(id) == 2 && f.status(id) == "running" && f.idle(app) })
			f.agent.set(func(*fakeAgent) { h.call = nil })
			starts := f.granted(id, queue.CommandStart)
			var left []string
			if cancel == "rollback" {
				rollback, err := f.agent.q.RequestRollback(t.Context(), app.ID, first)
				if err != nil {
					t.Fatal(err)
				}
				f.pass("the rollback serves", app, func() bool { return f.servingID(app) == rollback })
				left = []string{deploy.ContainerName(app.Name, rollback)}
			} else if err := f.agent.q.TakeDown(t.Context(), app.ID, "abuse", owner, 0); err != nil {
				t.Fatal(err)
			}
			f.pass("the canceled container is gone", app, func() bool { return slices.Equal(f.agent.left(), left) })
			if got := f.status(id); got != "canceled" || f.granted(id, queue.CommandStart) != starts {
				t.Fatalf("status = %s after %d starts, want canceled without another start than %d", got, f.granted(id, queue.CommandStart), starts)
			}
		})
	}
}

// 기준 12: 확인 중에 일시 중지하면 이어가지 않고 바로 정리한다.
func TestRunnerTakesDownWhileVerifying(t *testing.T) {
	f := startTimedRunner(t, func(*Runner) {})
	h := f.realHost()
	app, owner, first := f.ownerApp()
	f.eventually("the first deployment serves", func() bool { return f.servingID(app) == first })
	f.waitReleased(app)
	f.agent.set(func(*fakeAgent) { h.call = func(queue.Command) callEnd { return callDied } })
	id, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("the switch is lost", func() bool { return f.status(id) == "verifying" })
	if err := f.agent.q.TakeDown(t.Context(), app.ID, "abuse", owner, 0); err != nil {
		t.Fatal(err)
	}
	passed := f.pass("the app is down", app, func() bool { return f.status(id) == "failed" && len(f.agent.left()) == 0 })
	if passed >= deploy.GrantTimeout+deploy.SwitchMargin {
		t.Errorf("taken down after %s, want it without waiting for the switch deadline", passed)
	}
	if starts := f.granted(id, queue.CommandStart); starts != 1 {
		t.Errorf("started %d times, want once", starts)
	}
}

// slotWait는 중단돼 되돌려졌지만 server-2의 하나뿐인 배포 자리를 다른 앱이 써서 기다리는 배포다.
type slotWait struct {
	app, other          store.App
	id, holder, waiting int64
	free, stop          func()
	done                <-chan struct{}
}

func (f *runnerFixture) waitForSlot(grace time.Duration) slotWait {
	f.t.Helper()
	f.realHost()
	app, busy, other := f.app("blog"), f.app("busy"), f.app("other")
	reached, release := f.hold(queue.CommandStart, false)
	id := f.push(app)
	f.reach("the start", reached)
	f.kill()

	occupied, free := f.hold(queue.CommandStart, true)
	holder := f.push(busy)
	stop, done := f.startServer(&Runner{Queue: queue.New(f.st, "server-2"), MaxDeployments: 1, RenewInterval: 20 * time.Millisecond, Grace: grace,
		Log: slog.New(slog.DiscardHandler), Interval: 20 * time.Millisecond, CheckInterval: time.Hour})
	f.t.Cleanup(func() { stop(); <-done })
	f.reach("the start of the app that uses the slot", occupied)
	waiting := f.push(other)
	// 중단된 앱의 임대만 만료되도록, 도는 배포가 임대를 갱신할 때마다 나눠서 민다.
	for range 4 {
		f.clock.Advance(f.agent.q.Lease / 3)
		f.eventually("the running deployment renews its lease", func() bool {
			var renewed bool
			if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT turn_expires_at = $2::timestamptz + make_interval(secs => $3) FROM apps WHERE id = $1`,
				busy.ID, f.st.Now(), f.agent.q.Lease.Seconds()).Scan(&renewed); err != nil {
				f.t.Fatal(err)
			}
			return renewed
		})
	}
	release()
	f.eventually("the interrupted deployment waits for the slot", func() bool { return f.waitsToContinue(id) })
	if f.status(holder) != "running" || f.status(waiting) != "queued" {
		f.t.Fatalf("the slot holder is %s and the new deployment %s, want running and queued", f.status(holder), f.status(waiting))
	}
	return slotWait{app: app, other: other, id: id, holder: holder, waiting: waiting, free: free, stop: stop, done: done}
}

// waitsToContinue는 되돌린 배포를 아직 아무 서버도 잡지 않았는지다.
func (f *runnerFixture) waitsToContinue(id int64) (waits bool) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT status = 'running' AND retry_at IS NOT NULL FROM deployments WHERE id = $1`, id).Scan(&waits); err != nil {
		f.t.Fatal(err)
	}
	return waits
}

// 기준 13: 동시 배포 자리가 찼으면 되돌린 배포는 기다렸다가, 자리가 나면 다른 앱의 새 배포보다 먼저 진행된다.
func TestRunnerContinuesBeforeNewDeployments(t *testing.T) {
	f := startTimedRunner(t, killableNow)
	w := f.waitForSlot(time.Second)
	w.free()
	f.eventually("all deployments succeed", func() bool {
		return f.status(w.holder) == "succeeded" && f.status(w.id) == "succeeded" && f.status(w.waiting) == "succeeded"
	})
	f.agent.set(func(a *fakeAgent) {
		switched := slices.IndexFunc(a.seen, func(cmd queue.Command) bool {
			return cmd.Kind == queue.CommandSwitch && commandApp(cmd) == w.app.Name
		})
		built := slices.IndexFunc(a.seen, func(cmd queue.Command) bool { return cmd.Kind == queue.CommandBuild && commandApp(cmd) == w.other.Name })
		if switched < 0 || built < switched {
			t.Errorf("the new deployment built (%d) before the interrupted one switched (%d)", built, switched)
		}
	})
}

// 기준 14: 종료 신호를 받은 서버는 자리가 나도 이어갈 배포를 잡지 않고, 다른 서버가 이어간다.
func TestRunnerStoppingServerLeavesContinuedDeployment(t *testing.T) {
	f := startTimedRunner(t, killableNow)
	w := f.waitForSlot(time.Minute)
	w.stop()
	w.free()
	f.eventually("the stopping server exits", func() bool {
		select {
		case <-w.done:
			return true
		default:
			return false
		}
	})
	if f.status(w.holder) != "succeeded" || !f.waitsToContinue(w.id) || f.status(w.waiting) != "queued" {
		t.Fatalf("after the shutdown the running deployment is %s, the interrupted one %s and the new one %s, want succeeded, still waiting and queued",
			f.status(w.holder), f.status(w.id), f.status(w.waiting))
	}
	stop, done := f.startServer(&Runner{Queue: queue.New(f.st, "server-3"), Log: slog.New(slog.DiscardHandler), Interval: 20 * time.Millisecond, CheckInterval: time.Hour})
	t.Cleanup(func() { stop(); <-done })
	f.eventually("the other server finishes it", func() bool { return f.status(w.id) == "succeeded" })
}

// 기준 14: 종료 유예 안에 끝난 전환은 그 서버가 기록하고, 유예를 넘긴 배포는 다른 서버가 이어서 끝낸다.
func TestRunnerShutdownDuringSwitch(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("grace exceeded=%t", late), func(t *testing.T) {
			f := startTimedRunner(t, func(r *Runner) {
				if late {
					r.Grace = 50 * time.Millisecond
				}
			})
			f.realHost()
			app := f.app("blog")
			previous := deploy.ContainerName(app.Name, f.served(app))
			reached, release := f.hold(queue.CommandSwitch, true)
			id := f.push(app)
			f.reach("the switch", reached)
			before := f.deployment(id)
			f.stop()
			if !late {
				release()
			}
			f.waitExit()
			if want := map[bool]string{false: "succeeded", true: "verifying"}[late]; f.status(id) != want {
				t.Fatalf("status = %s after the shutdown, want %s", f.status(id), want)
			}
			f.secondServer(nil)
			release()
			f.succeeds(app, before, previous)
			if starts, retries := f.granted(id, queue.CommandStart), f.retries(id); starts != 1 || retries != 0 {
				t.Errorf("started %d times with %d retries, want once", starts, retries)
			}
		})
	}
}

// 기준 20: 전환을 준비하거나 전환하는 중에 프록시가 재시작되거나 앱 VM이 재부팅되면 판정 기한을 기다리지 않고 이어가 성공한다.
// 프록시가 대상을 잃어도 다시 띄우기 전에 서비스 중이던 버전이 트래픽을 되찾고, 새 버전이 서비스할 때까지 남아 있다.
func TestRunnerContinuesAfterRestartedProxyOrMachine(t *testing.T) {
	const drain = time.Hour
	points := map[string]struct {
		kind    queue.CommandKind
		granted bool
	}{
		"start sent":        {queue.CommandStart, true},
		"before the switch": {queue.CommandSwitch, false},
		"switch sent":       {queue.CommandSwitch, true},
	}
	for how, restart := range map[string]func(*fakeAgent){
		"proxy":                        (*fakeAgent).restartProxy,
		"machine":                      func(a *fakeAgent) { a.reboot(false) },
		"machine, proxy forgets state": func(a *fakeAgent) { a.reboot(true) },
	} {
		for point, at := range points {
			t.Run(how+"/"+point, func(t *testing.T) {
				t.Parallel()
				f := startTimedRunner(t, func(*Runner) {})
				h := f.realHost()
				app := f.app("blog")
				serving := f.served(app)
				f.agent.set(func(a *fakeAgent) {
					a.drainTimeout = drain
					h.call = func(cmd queue.Command) callEnd {
						a.mu.Lock()
						defer a.mu.Unlock()
						if want := deploy.ContainerName(app.Name, serving); h.calls[cmd.ID].proxy == h.proxy() && a.targets[app.Name] != want {
							t.Errorf("traffic goes to %q while the continued switch runs, want %q", a.targets[app.Name], want)
						}
						return ""
					}
				})
				reached, release := f.hold(at.kind, at.granted)
				id := f.push(app)
				f.reach(point, reached)
				before := f.deployment(id)
				restart(f.agent)
				release()
				passed := f.pass("the deployment succeeds", app, func() bool {
					if f.status(id) != "succeeded" && !slices.Contains(f.agent.left(), deploy.ContainerName(app.Name, serving)) {
						t.Fatal("the serving container is gone before the new one serves")
					}
					return f.status(id) == "succeeded"
				})
				if passed >= time.Minute {
					t.Errorf("succeeded after %s, want it without waiting for the switch deadline", passed)
				}
				f.wantServing(app, id)
				f.wantSame(before)
			})
		}
	}
}
