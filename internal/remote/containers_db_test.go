package remote

import (
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// checkTurn은 앱을 한 번 배포하고 서버를 멈춘 뒤, 새 Runner로 그 앱의 점검 차례를 잡는다. 서버가 컨테이너를 여러 개 만드는 길은
// 아직 없으므로, 시험이 차례의 서비스 중인 컨테이너를 바꿔 Runner의 처리를 바로 부른다.
func (f *runnerFixture) checkTurn(app store.App) (*Runner, queue.Turn) {
	f.t.Helper()
	f.serving(app)
	// 배포가 성공으로 적힌 뒤에 차례가 놓인다. 그 전에 멈추면 새 Runner가 차례를 잡지 못한다.
	f.waitReleased(app)
	f.stop()
	<-f.done
	f.clock.Advance(f.checkInterval)
	if err := f.agent.pollAndHandle(f.t.Context(), f.t); err != nil {
		f.t.Fatal(err)
	}
	r := &Runner{RestartEnabled: true, Queue: queue.New(f.st, "server-2"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	turn, err := r.Queue.ClaimTurn(f.t.Context(), queue.ClaimFilter{Maintenance: true})
	if err != nil || turn == nil || turn.AppID != app.ID {
		f.t.Fatalf("turn = %+v, %v", turn, err)
	}
	return r, *turn
}

// 서비스 중인 컨테이너가 여럿이면 하나씩 상태를 읽어 적고, 멈춘 것만 다시 시작한다.
func TestRunnerChecksEveryServingContainer(t *testing.T) {
	setup := func(t *testing.T) (*runnerFixture, store.App, *Runner, queue.Turn, *Executor) {
		f := startTimedRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
		app := f.app("blog")
		r, turn := f.checkTurn(app)
		turn.ServingContainers = []string{"n1", "n2", "n3"}
		for _, name := range turn.ServingContainers {
			f.setContainer(name, protocol.ContainerRunning)
		}
		f.agent.set(func(fa *fakeAgent) { fa.seen = nil })
		return f, app, r, turn, For(r.Queue, turn.Job())
	}
	inspected := func(f *runnerFixture, app store.App) (names []string) {
		for _, cmd := range f.agent.commandsOf(queue.CommandObserve, app.Name) {
			names = append(names, payloadOf[protocol.ObservePayload](t, cmd).InspectContainer)
		}
		return names
	}
	restarted := func(f *runnerFixture, app store.App) (names []string) {
		for _, cmd := range f.agent.commandsOf(queue.CommandRestart, app.Name) {
			names = append(names, payloadOf[protocol.RestartPayload](t, cmd).Container)
		}
		return names
	}

	t.Run("only the stopped one is started", func(t *testing.T) {
		f, app, r, turn, exec := setup(t)
		f.setContainer("n2", protocol.ContainerStopped)
		if open := r.checkContainers(t.Context(), r.Log, turn, exec, &protocol.ContainerStatus{State: protocol.ContainerRunning}, true); open {
			t.Fatal("a restart is reported as open")
		}
		// 첫 컨테이너의 상태는 대상과 함께 받았다. 나머지는 하나씩 읽는다.
		if got := inspected(f, app); !slices.Contains(got, "n2") || !slices.Contains(got, "n3") {
			t.Errorf("inspected %v, want n2 and n3 among them", got)
		}
		if got := restarted(f, app); !slices.Equal(got, []string{"n2"}) {
			t.Errorf("restarted %v, want only n2", got)
		}
		// 앱에는 컨테이너 상태 하나만 적힌다. 멈췄던 n2도 다시 시작했으므로 어느 컨테이너가 적혀도 돌고 있어야 한다.
		if got := f.containerState(app); !slices.Contains(turn.ServingContainers, got.Name) || got.State != protocol.ContainerRunning {
			t.Errorf("recorded state = %+v, want a serving container running", got)
		}
	})
	t.Run("not started when the proxy does not send traffic to it", func(t *testing.T) {
		f, app, r, turn, exec := setup(t)
		f.setContainer("n2", protocol.ContainerStopped)
		r.checkContainers(t.Context(), r.Log, turn, exec, &protocol.ContainerStatus{State: protocol.ContainerStopped}, false)
		if got := restarted(f, app); len(got) != 0 {
			t.Errorf("restarted %v, want none", got)
		}
	})
	t.Run("stops at a restart whose result is unknown", func(t *testing.T) {
		f, app, r, turn, exec := setup(t)
		f.setContainer("n2", protocol.ContainerStopped)
		f.agent.set(func(fa *fakeAgent) { fa.restartUnknown = true })
		if open := r.checkContainers(t.Context(), r.Log, turn, exec, &protocol.ContainerStatus{State: protocol.ContainerRunning}, true); !open {
			t.Fatal("the unknown restart is not reported")
		}
		if got := inspected(f, app); !slices.Equal(got, []string{"n2"}) {
			t.Errorf("inspected %v, want nothing after n2", got)
		}
	})
}

// 끝났는지 모르는 전환은 이 전환이 새로 넣는 컨테이너만 일시 정지한다. 함께 대상이 되는 이전 컨테이너는 서비스 중이다.
// 앞선 abort가 있었는지도 새로 넣는 컨테이너로 본다.
func TestConfirmSwitchAbortsOnlyAddedContainers(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
	app := f.app("blog")
	r, turn := f.checkTurn(app)
	turn.ServingContainers = []string{"p1", "p2"}
	exec := For(r.Queue, turn.Job())
	grant := deploy.SwitchGrant{Containers: []string{"n1", "p2"}, Added: []string{"n1"}}
	aborted := func() (names []string) {
		for _, cmd := range f.agent.commandsOf(queue.CommandAbort, app.Name) {
			names = append(names, payloadOf[protocol.AbortPayload](t, cmd).Container)
		}
		return names
	}
	succeeded := deploy.Judgement{Verdict: deploy.SwitchSucceeded, Drained: true}

	// p2를 정지한 적이 있어도 이 전환의 새 컨테이너가 아니므로 성공 판정을 다시 확인하지 않는다.
	if _, err := exec.Abort(t.Context(), "p2"); err != nil {
		t.Fatal(err)
	}
	if got, ok := r.confirmSwitch(t.Context(), r.Log, turn, exec, "c", grant, succeeded); !ok || got != succeeded {
		t.Fatalf("confirmSwitch = %+v, %v, want the observed success", got, ok)
	}
	if got := aborted(); !slices.Equal(got, []string{"p2"}) {
		t.Fatalf("aborted %v after a confirmed success, want nothing new", got)
	}

	unconfirmed := deploy.Judgement{Verdict: deploy.SwitchUndetermined, Unconfirmed: true}
	if got, ok := r.confirmSwitch(t.Context(), r.Log, turn, exec, "c", grant, unconfirmed); !ok || got.Verdict != deploy.SwitchFailed {
		t.Fatalf("confirmSwitch = %+v, %v, want a failure", got, ok)
	}
	if got := aborted(); !slices.Equal(got, []string{"p2", "n1"}) {
		t.Fatalf("aborted %v, want only n1 for this switch", got)
	}

	// 이제 n1을 정지한 적이 있으므로, 성공 판정이어도 정지가 풀렸는지 확인한다.
	if _, ok := r.confirmSwitch(t.Context(), r.Log, turn, exec, "c", grant, succeeded); !ok {
		t.Fatal("confirmSwitch did not settle")
	}
	if got := aborted(); !slices.Equal(got, []string{"p2", "n1", "n1"}) {
		t.Fatalf("aborted %v, want n1 confirmed again", got)
	}
}
