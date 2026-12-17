package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// fakeStates는 컨테이너 상태를 이름별로 기억한다. 시작하면 running이 된다.
type fakeStates struct {
	mu       sync.Mutex
	states   map[string]string
	readErr  error
	startErr error
	// readErrAfterStart가 있으면 시작한 뒤의 읽기가 이 오류로 실패한다(앱이 곧바로 죽고 inspect도 실패하는 순서).
	readErrAfterStart error
	started           []string
}

func (f *fakeStates) State(ctx context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return "", f.readErr
	}
	if len(f.started) > 0 && f.readErrAfterStart != nil {
		return "", f.readErrAfterStart
	}
	if state, ok := f.states[name]; ok {
		return state, nil
	}
	return ContainerMissing, nil
}

func (f *fakeStates) StartStopped(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, name)
	if f.startErr != nil {
		return f.startErr
	}
	f.states[name] = ContainerRunning
	return nil
}

func quietAgent(server *fakeServer, states ContainerStates) *Agent {
	return &Agent{Server: server, Proxy: &fakeProxy{targets: []string{"liftoff-blog-1"}}, States: states, InstanceID: "agent-1",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// 주기 점검의 조회는 요청한 컨테이너의 상태를 덧붙인다. 요청하지 않았거나, 읽을 수 없거나, 읽을 방법이 없으면
// 상태 없이 대상만 알린다(옛 에이전트와 같은 모양이라 서버는 아무것도 바꾸지 않는다).
func TestObserveReportsContainerState(t *testing.T) {
	cases := []struct {
		name    string
		states  *fakeStates
		inspect string
		want    string // 빈 값이면 상태를 알리지 않는다
	}{
		{"running", &fakeStates{states: map[string]string{"liftoff-blog-1": ContainerRunning}}, "liftoff-blog-1", ContainerRunning},
		{"stopped", &fakeStates{states: map[string]string{"liftoff-blog-1": ContainerStopped}}, "liftoff-blog-1", ContainerStopped},
		{"missing", &fakeStates{states: map[string]string{}}, "liftoff-blog-1", ContainerMissing},
		{"not asked", &fakeStates{states: map[string]string{"liftoff-blog-1": ContainerRunning}}, "", ""},
		{"cannot read", &fakeStates{readErr: errors.New("docker unreachable")}, "liftoff-blog-1", ""},
		{"no state reader", nil, "liftoff-blog-1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newFakeServer(true)
			var states ContainerStates
			if tc.states != nil {
				states = tc.states
			}
			a := quietAgent(server, states)
			a.execute(t.Context(), command(t, "c", KindObserve, ObservePayload{AppName: "blog", InspectContainer: tc.inspect}))
			got := server.results["c"]
			var res ObserveResult
			if err := json.Unmarshal(got.Result, &res); err != nil || got.Outcome != OutcomeOK {
				t.Fatalf("observe result = %+v (%v)", got, err)
			}
			if !res.TargetKnown || res.Target != "liftoff-blog-1" {
				t.Fatalf("target = %+v", res.SwitchResult)
			}
			switch {
			case tc.want == "" && res.Container != nil:
				t.Fatalf("container = %+v, want none", res.Container)
			case tc.want != "" && (res.Container == nil || res.Container.State != tc.want):
				t.Fatalf("container = %+v, want %s", res.Container, tc.want)
			}
		})
	}
}

// restart는 허락받은 뒤 다시 읽은 상태가 멈춤일 때만 시작한다. 이미 돌거나, Docker가 다시 시작하는 중이거나,
// 일시 정지(abort가 건 것일 수 있다)거나, 없거나(점검 뒤 허락 직전에 지워진 순서), 지울 수만 있으면 건드리지 않고
// 읽은 상태를 알린다. 시작한 뒤 다시 읽지 못하면 상태 없이 시작했다고만 알린다(running을 지어내지 않는다).
// 허락받지 못하면 시작하지 않고 확실한 실패를 보고한다.
func TestRestartStartsOnlyStoppedContainer(t *testing.T) {
	cases := []struct {
		name        string
		state       string // "" 이면 컨테이너가 없다
		granted     bool
		startErr    error
		readAfter   error
		wantOutcome string // 빈 값이면 결과를 보내지 않는다
		want        RestartResult
		wantStarted bool
	}{
		{"stopped", ContainerStopped, true, nil, nil, OutcomeOK, RestartResult{Started: true, State: ContainerRunning}, true},
		{"started but not read", ContainerStopped, true, nil, errors.New("docker unreachable"), OutcomeOK, RestartResult{Started: true}, true},
		{"running", ContainerRunning, true, nil, nil, OutcomeOK, RestartResult{State: ContainerRunning}, false},
		{"paused", ContainerPaused, true, nil, nil, OutcomeOK, RestartResult{State: ContainerPaused}, false},
		{"restarting", ContainerRestarting, true, nil, nil, OutcomeOK, RestartResult{State: ContainerRestarting}, false},
		{"dead", ContainerDead, true, nil, nil, OutcomeOK, RestartResult{State: ContainerDead}, false},
		{"removed before the grant", "", true, nil, nil, OutcomeOK, RestartResult{State: ContainerMissing}, false},
		{"not granted", ContainerStopped, false, nil, nil, OutcomeFailed, RestartResult{}, false},
		{"start fails", ContainerStopped, true, errors.New("docker unreachable"), nil, OutcomeUnknown, RestartResult{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			states := &fakeStates{states: map[string]string{}, startErr: tc.startErr, readErrAfterStart: tc.readAfter}
			if tc.state != "" {
				states.states["liftoff-blog-1"] = tc.state
			}
			server := newFakeServer(tc.granted)
			a := quietAgent(server, states)
			a.execute(t.Context(), command(t, "c", KindRestart, RestartPayload{Container: "liftoff-blog-1", AppName: "blog"}))
			got, reported := server.results["c"]
			switch {
			case tc.wantOutcome == "" && reported:
				t.Fatalf("result = %+v, want none", got)
			case tc.wantOutcome != "" && got.Outcome != tc.wantOutcome:
				t.Fatalf("result = %+v, want %s", got, tc.wantOutcome)
			}
			if tc.wantOutcome == OutcomeOK {
				var res RestartResult
				if err := json.Unmarshal(got.Result, &res); err != nil || res != tc.want {
					t.Fatalf("result = %s (%v), want %+v", got.Result, err, tc.want)
				}
			}
			if started := len(states.started) > 0; started != tc.wantStarted {
				t.Fatalf("started = %v, want %v", states.started, tc.wantStarted)
			}
		})
	}
}

// 상태를 읽을 방법이 없는 에이전트는 restart를 실패로 답한다(아무것도 바꾸지 않았다).
func TestRestartWithoutStateReaderFails(t *testing.T) {
	server := newFakeServer(true)
	a := quietAgent(server, nil)
	a.execute(t.Context(), command(t, "c", KindRestart, RestartPayload{Container: "liftoff-blog-1", AppName: "blog"}))
	if got := server.results["c"]; got.Outcome != OutcomeFailed || len(server.grants) != 0 {
		t.Fatalf("result = %+v, grants = %v", got, server.grants)
	}
}

type restartTargetProxy struct {
	ProxyDriver
	target string
	err    error
}

func (p restartTargetProxy) Targets(context.Context, string) ([]string, error) {
	return targetList(p.target), p.err
}

func TestRestartRechecksProxyTarget(t *testing.T) {
	const container = "liftoff-blog-1"
	for _, tc := range []struct {
		name   string
		target string
		err    error
	}{
		{name: "target changed", target: "liftoff-blog-2"},
		{name: "target missing"},
		{name: "target unreadable", err: errors.New("proxy unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			states := &fakeStates{states: map[string]string{container: ContainerStopped}}
			a := quietAgent(newFakeServer(true), states)
			a.Proxy = restartTargetProxy{ProxyDriver: a.Proxy, target: tc.target, err: tc.err}
			_, skipped, err := a.restart(t.Context(), command(t, "c", KindRestart,
				RestartPayload{AppName: "blog", Container: container}))
			if skipped || (err != nil) != (tc.err != nil) || len(states.started) != 0 {
				t.Fatalf("restart = skipped %v, error %v, started %v", skipped, err, states.started)
			}
		})
	}
}

type deadlineContainerStates struct {
	ContainerStates
	startDeadline time.Time
}

func (s *deadlineContainerStates) StartStopped(ctx context.Context, _ string) error {
	s.startDeadline, _ = ctx.Deadline()
	return nil
}

func TestRestartStartUsesGrantDeadline(t *testing.T) {
	const container = "liftoff-blog-1"
	states := &deadlineContainerStates{
		ContainerStates: &fakeStates{states: map[string]string{container: ContainerStopped}},
	}
	a := quietAgent(newFakeServer(true), states)
	cmd := command(t, "c", KindRestart, RestartPayload{AppName: "blog", Container: container})
	before := time.Now()
	_, skipped, err := a.restart(t.Context(), cmd)
	after := time.Now()
	if err != nil || skipped {
		t.Fatalf("restart = skipped %v, error %v", skipped, err)
	}
	if states.startDeadline.Before(before.Add(grantWindow)) || states.startDeadline.After(after.Add(grantWindow)) {
		t.Fatalf("start deadline %s must be inside the grant window", states.startDeadline)
	}
}
