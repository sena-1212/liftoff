package remote

import (
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// heldBuild는 서비스 중인 앱과, 에이전트가 하고 있는 다음 배포의 빌드를 만든다. finish는 그 빌드를 끝낸다.
func (f *runnerFixture) heldBuild() (app store.App, first, second int64, finish func()) {
	f.t.Helper()
	app = f.app("blog")
	first = f.push(app)
	f.eventually("the first deployment serves", func() bool { return f.status(first) == "succeeded" })
	f.waitReleased(app)
	gate := make(chan struct{})
	f.agent.set(func(a *fakeAgent) { a.hold[app.Name] = gate })
	second = f.push(app)
	f.eventually("the agent builds", func() bool { return f.agent.building(second) })
	return app, first, second, func() {
		f.agent.set(func(a *fakeAgent) { delete(a.hold, app.Name) })
		close(gate)
	}
}

// generation은 그 배포를 마지막으로 잡은 차례의 세대다.
func (f *runnerFixture) generation(id int64) (n int64) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT generation FROM deployments WHERE id = $1`, id).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// 기준 4·5: 에이전트가 빌드하는 중에 서버만 꺼지거나 둘의 연결이 끊겼다 이어지면 그 빌드의 결과로 배포한다.
func TestRunnerResumesAgentBuild(t *testing.T) {
	for name, interrupt := range map[string]func(f *runnerFixture, id int64){
		"server killed": func(f *runnerFixture, _ int64) {
			f.kill()
			f.secondServer(nil)
			f.expireLease()
		},
		"server stopped": func(f *runnerFixture, _ int64) {
			f.stop()
			f.waitExit()
			f.secondServer(nil)
		},
		"connection lost": func(f *runnerFixture, id int64) {
			if err := f.agent.starveNow(f.t.Context(), starveUnknown); err != nil {
				f.t.Fatal(err)
			}
			f.clock.Advance(f.agent.q.CommandSilence + time.Second)
			f.eventually("the server gives up waiting", func() bool { return f.idle(f.apps[0]) })
			if got := f.status(id); got != "running" {
				f.t.Fatalf("status = %s while the agent is disconnected, want running", got)
			}
			f.agent.set(func(a *fakeAgent) { a.starve = starveNone })
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := startTimedRunner(t, func(r *Runner) {
				if name == "server killed" {
					killable(r)
				}
			})
			app, first, id, finish := f.heldBuild()
			before, generation := f.deployment(id), f.generation(id)
			interrupt(f, id)
			f.eventually("the build is resumed", func() bool { return f.generation(id) > generation })
			if got := f.status(id); got != "running" {
				t.Fatalf("status = %s while the build is resumed, want running", got)
			}
			f.wantServing(app, first)
			finish()
			f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
			f.wantServing(app, id)
			f.wantSame(before)
			if builds, retries := len(f.builds(app, id)), f.retries(id); builds != 1 || retries != 0 {
				t.Fatalf("%d builds and %d retries, want one build", builds, retries)
			}
		})
	}
}

// 기준 3·16: 에이전트와 함께 사라졌거나 서버에 닿지 못해 실패한 빌드는 새로 한다. 문구는 운영 중인 에이전트가 보내는 그대로다.
func TestRunnerRebuildsLostAgentBuild(t *testing.T) {
	fail := func(reason string) func(*runnerFixture, func()) {
		return func(f *runnerFixture, finish func()) {
			failed := false
			f.agent.set(func(a *fakeAgent) {
				a.buildFailure = func(deploy.BuildRequest) *deploy.Failure {
					if failed {
						return nil
					}
					failed = true
					return &deploy.Failure{Reason: reason}
				}
			})
			finish()
		}
	}
	for name, lose := range map[string]func(f *runnerFixture, finish func()){
		"agent killed":   func(f *runnerFixture, _ func()) { f.agent.restartNow() },
		"agent stopping": fail("not started: agent is stopping"),
		"not granted":    fail("not started: could not ask the server for permission: connection refused"),
		"no credential":  fail("could not get the repository credential from the server"),
		"unknown result": func(f *runnerFixture, finish func()) {
			f.agent.set(func(a *fakeAgent) { a.loseBuild = true })
			finish()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := startTimedRunner(t, func(*Runner) {})
			app, _, id, finish := f.heldBuild()
			before := f.deployment(id)
			lose(f, finish)
			f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
			f.wantServing(app, id)
			f.wantSame(before)
			builds := f.builds(app, id)
			if len(builds) != 2 || builds[1].CommitSHA != before.CommitSHA || f.retries(id) != 1 {
				t.Fatalf("builds = %+v after %d retries, want the same commit built again once", builds, f.retries(id))
			}
		})
	}
}
