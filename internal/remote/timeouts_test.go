package remote

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

func payloadOf[T any](t *testing.T, cmd queue.Command) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(cmd.Payload, &v); err != nil {
		t.Fatalf("%s command payload %s: %v", cmd.Kind, cmd.Payload, err)
	}
	return v
}

// 앱에 정한 헬스체크 대기는 전환 명령의 내용으로 에이전트에 간다. 컨테이너는 그것을 만든 배포가 정한 종료 대기로 멈추므로,
// 이전 컨테이너를 지우는 명령에는 이전 배포의 값이 실린다(그 사이에 앱의 값을 바꿔도 그대로다).
// 정하지 않은 앱은 값을 싣지 않아 에이전트가 자기 설정을 쓴다.
func TestRunnerSendsAppTimeoutsToTheAgent(t *testing.T) {
	f := startRunner(t, func(r *Runner) {})
	tuned, plain := f.app("tuned"), f.app("plain")
	deploySeconds, stopSeconds := 45, 20
	if _, err := f.st.UpdateApp(context.Background(), tuned.Name,
		store.AppUpdate{DeployTimeoutSeconds: &deploySeconds, StopTimeoutSeconds: &stopSeconds}); err != nil {
		t.Fatal(err)
	}

	for _, app := range []store.App{tuned, plain} {
		first := f.push(app)
		f.eventually(app.Name+" first deployment succeeds", func() bool { return f.status(first) == "succeeded" })
		if app.Name == "tuned" {
			// 첫 배포가 만든 컨테이너를 두 번째 배포가 교체한다. 그 전에 앱의 값을 바꿔도 첫 컨테이너는 자기 값으로 멈춘다.
			changed := 3
			if _, err := f.st.UpdateApp(context.Background(), app.Name, store.AppUpdate{StopTimeoutSeconds: &changed}); err != nil {
				t.Fatal(err)
			}
		}
		second := f.push(app)
		f.eventually(app.Name+" second deployment succeeds", func() bool { return f.status(second) == "succeeded" })
		f.eventually(app.Name+" previous container is removed", func() bool {
			return len(f.agent.commandsOf(queue.CommandRemove, app.Name)) > 0
		})
	}

	wantDeploy, wantStop := 45*time.Second, 20*time.Second
	for _, cmd := range f.agent.commandsOf(queue.CommandSwitch, "tuned") {
		if got := payloadOf[deploy.SwitchRequest](t, cmd).DeployTimeout; got != wantDeploy {
			t.Errorf("tuned switch DeployTimeout = %s, want %s", got, wantDeploy)
		}
	}
	removes := f.agent.commandsOf(queue.CommandRemove, "tuned")
	if len(removes) == 0 {
		t.Fatal("tuned: no remove command")
	}
	for _, cmd := range removes {
		if got := payloadOf[agent.RemovePayload](t, cmd).StopTimeout; got != wantStop {
			t.Errorf("tuned remove StopTimeout = %s, want %s (the value of the deployment that made the container)", got, wantStop)
		}
	}
	for _, cmd := range f.agent.commandsOf(queue.CommandSwitch, "plain") {
		if got := payloadOf[deploy.SwitchRequest](t, cmd).DeployTimeout; got != 0 {
			t.Errorf("plain switch DeployTimeout = %s, want 0 (the agent's own setting)", got)
		}
	}
	for _, cmd := range f.agent.commandsOf(queue.CommandRemove, "plain") {
		if got := payloadOf[agent.RemovePayload](t, cmd).StopTimeout; got != 0 {
			t.Errorf("plain remove StopTimeout = %s, want 0 (the agent's own setting)", got)
		}
	}
}
