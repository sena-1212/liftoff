package remote

import (
	"bytes"
	"testing"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
)

func envBox(t *testing.T) *secretbox.Box {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{1}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

// saveEnv는 주인이 변수 하나를 저장한 것으로 만든다.
func (f *runnerFixture) saveEnv(app store.App, owner int64, name, value string, secret bool) {
	f.t.Helper()
	change := appenv.Change{Set: []appenv.Set{{Name: name, Value: &value, Secret: &secret}}}
	if _, err := f.st.SaveAppEnv(f.t.Context(), envBox(f.t), owner, app.ID, app.Name, change); err != nil {
		f.t.Fatal(err)
	}
}

// 기준 7: PORT를 저장만 한 동안 프록시를 다시 연결하면 서비스 중인 버전의 포트로 연결하고, 배포하면 새 포트로 띄우고 전환한다.
func TestRunnerRegistersServingPort(t *testing.T) {
	f := startRunner(t, func(*Runner) {})
	app, owner, first := f.ownerApp()
	f.eventually("the first deployment to succeed", func() bool { return f.status(first) == "succeeded" })
	f.saveEnv(app, owner, "PORT", "9090", false)
	f.agent.set(func(fa *fakeAgent) { delete(fa.targets, app.Name) })
	f.eventually("the serving version to be registered again", func() bool {
		return len(f.agent.commandsOf(queue.CommandRegister, app.Name)) > 0
	})
	if got := payloadOf[protocol.SwitchPayload](t, f.agent.commandsOf(queue.CommandRegister, app.Name)[0]).Port; got != 8080 {
		t.Errorf("registered port %d, want the port 8080 of the serving version", got)
	}
	created, err := f.st.CreateAutoDeployments(t.Context(), store.Push{RepoID: 1, Branch: "main", DeliveryID: "d-env", CommitSHA: "second"})
	if err != nil || len(created) != 1 {
		t.Fatalf("push = %v, %v", created, err)
	}
	f.eventually("the second deployment to succeed", func() bool { return f.status(created[0].ID) == "succeeded" })
	starts, switches := f.agent.commandsOf(queue.CommandStart, app.Name), f.agent.commandsOf(queue.CommandSwitch, app.Name)
	start, sw := payloadOf[deploy.ContainerSpec](t, starts[len(starts)-1]), payloadOf[protocol.SwitchPayload](t, switches[len(switches)-1])
	if start.Port != 9090 || sw.Port != 9090 {
		t.Errorf("started on port %d and switched to port %d, want 9090", start.Port, sw.Port)
	}
}

// fixedEnv는 배포가 고정한 환경 변수의 버전과 포트다.
func (f *runnerFixture) fixedEnv(id int64) (env string) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT concat(env_version_id, ':', port) FROM deployments WHERE id = $1`, id).Scan(&env); err != nil {
		f.t.Fatal(err)
	}
	return env
}

// 기준 26·27: 값을 받지 못했거나(새 에이전트) 바뀐 종류를 모른다고 답하면(옛 에이전트) 그 배포는 Liftoff의 문제로 실패하고,
// 다시 빌드하거나 띄우지 않으며, 서비스 중인 버전은 그대로다.
func TestDeploymentWithoutEnvFails(t *testing.T) {
	unreachable := deploy.Failf("could not get the environment variables from the server").WithCode(deploy.Liftoff)
	for name, setup := range map[string]func(fa *fakeAgent){
		"build, old agent": func(fa *fakeAgent) {
			fa.buildFailure = func(deploy.BuildRequest) *deploy.Failure { return deploy.Failf(`unknown command kind "build_env"`) }
		},
		"build, unreachable": func(fa *fakeAgent) {
			fa.buildFailure = func(deploy.BuildRequest) *deploy.Failure { return unreachable }
		},
		"start, old agent":   func(fa *fakeAgent) { fa.startFailure = deploy.Failf(`unknown command kind "start_env"`) },
		"start, unreachable": func(fa *fakeAgent) { fa.startFailure = unreachable },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := startRunner(t, func(*Runner) {})
			app, owner, first := f.ownerApp()
			f.eventually("the first deployment to succeed", func() bool { return f.status(first) == "succeeded" })
			f.saveEnv(app, owner, "API_KEY", "env-secret-0123", true)
			f.agent.set(setup)
			created, err := f.st.CreateAutoDeployments(t.Context(), store.Push{RepoID: 1, Branch: "main", DeliveryID: "d-env", CommitSHA: "second"})
			if err != nil || len(created) != 1 {
				t.Fatalf("push = %v, %v", created, err)
			}
			second := created[0].ID
			f.eventually("the second deployment to fail", func() bool { return f.status(second) == "failed" })
			var code string
			var serving int64
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT d.reason_code, a.serving_deployment_id FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.id = $1`,
				second).Scan(&code, &serving); err != nil {
				t.Fatal(err)
			}
			if code != string(deploy.Liftoff) || serving != first {
				t.Errorf("failed with %q while deployment %d serves, want %q and %d", code, serving, deploy.Liftoff, first)
			}
			builds, starts := f.agent.commandsOf(queue.CommandBuild, app.Name), f.agent.commandsOf(queue.CommandStart, app.Name)
			if len(builds) != 2 || !payloadOf[deploy.BuildRequest](t, builds[1]).HasEnv || payloadOf[deploy.BuildRequest](t, builds[0]).HasEnv {
				t.Errorf("%d builds, want one for each deployment and only the second with variables", len(builds))
			}
			if len(starts) > 2 || len(starts) == 2 && !payloadOf[deploy.ContainerSpec](t, starts[1]).HasEnv {
				t.Errorf("%d starts, want at most one for each deployment and the second with variables", len(starts))
			}
		})
	}
}
