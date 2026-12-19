package remote

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/protocol"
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

// 작업이 실은 헬스체크 대기는 전환 명령에, 이전 컨테이너의 종료 대기는 삭제 명령에 실려 에이전트에 간다.
// 값을 시작할 때 고정하는 것과 정하지 않은 앱의 0은 queue 시험이, 이전 컨테이너에 어느 값을 쓰는지는 deploy 시험이 확인한다.
func TestRunnerSendsAppTimeoutsToTheAgent(t *testing.T) {
	f := startRunner(t, func(r *Runner) {})
	app := f.app("tuned")
	deploySeconds := 45
	for _, stopSeconds := range []int{20, 3} { // 두 번째 배포가 첫 컨테이너를 지울 때는 20초를 쓴다.
		if _, err := f.st.UpdateApp(context.Background(), app.Name,
			store.AppUpdate{DeployTimeoutSeconds: &deploySeconds, StopTimeoutSeconds: &stopSeconds}); err != nil {
			t.Fatal(err)
		}
		id := f.push(app)
		f.eventually("deployment succeeds", func() bool { return f.status(id) == "succeeded" })
	}
	f.eventually("previous container is removed", func() bool {
		return len(f.agent.commandsOf(queue.CommandRemove, app.Name)) > 0
	})

	switches := f.agent.commandsOf(queue.CommandSwitch, app.Name)
	if len(switches) != 2 {
		t.Fatalf("%d switch commands, want 2", len(switches))
	}
	for _, cmd := range switches {
		if got := payloadOf[protocol.SwitchPayload](t, cmd).DeployTimeout; got != 45*time.Second {
			t.Errorf("switch DeployTimeout = %s, want 45s", got)
		}
	}
	for _, cmd := range f.agent.commandsOf(queue.CommandRemove, app.Name) {
		if got := payloadOf[protocol.RemovePayload](t, cmd).StopTimeout; got != 20*time.Second {
			t.Errorf("remove StopTimeout = %s, want 20s", got)
		}
	}
}
