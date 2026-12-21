package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// fakeFreezer는 컨테이너마다 일시 정지 상태를 두고, 불린 순서를 적는다(대상 읽기가 정지 전인지 뒤인지 abortProxy가 본다).
type fakeFreezer struct {
	mu         sync.Mutex
	ops        []string
	paused     map[string]bool
	pauseErr   error
	unpauseErr error
}

// note는 불린 것만 적고 상태는 바꾸지 않는다(끝나지 않은 호출).
func (f *fakeFreezer) note(op string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, op)
}

func (f *fakeFreezer) record(op, name string, paused bool, err error) error {
	f.note(op + " " + name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		if f.paused == nil {
			f.paused = map[string]bool{}
		}
		f.paused[name] = paused
	}
	return err
}

func (f *fakeFreezer) Pause(ctx context.Context, name string) error {
	return f.record("pause", name, true, f.pauseErr)
}
func (f *fakeFreezer) Unpause(ctx context.Context, name string) error {
	return f.record("unpause", name, false, f.unpauseErr)
}

func (f *fakeFreezer) isPaused(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paused[name]
}

// pausedAgain은 abort가 name을 일시 정지하려 했는지다.
func (f *fakeFreezer) pausedAgain(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.ops, "pause "+name)
}

// abortProxy는 대상을 읽을 때마다 freezer에 순서를 적고, 일시 정지 뒤의 대상과 오류를 따로 정할 수 있다.
type abortProxy struct {
	*fakeProxy
	freezer     *fakeFreezer
	afterPause  string // 비어 있지 않으면 일시 정지 뒤에 읽히는 대상
	failOnPause bool   // 일시 정지 뒤의 대상 읽기가 실패한다
}

func (p abortProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	p.freezer.mu.Lock()
	paused := slices.ContainsFunc(p.freezer.ops, func(op string) bool { return op == "pause liftoff-blog-2" })
	p.freezer.ops = append(p.freezer.ops, "target")
	p.freezer.mu.Unlock()
	switch {
	case paused && p.failOnPause:
		return nil, errors.New("proxy is not answering")
	case paused && p.afterPause != "":
		return []string{p.afterPause}, nil
	}
	return p.fakeProxy.Targets(ctx, appName)
}

// runAbort는 synctest 안에서 abort 명령 하나를 폴링으로 전달하고, 결과나 허락 거절을 받은 뒤 에이전트가 할 일을
// 모두 마칠 때까지 기다렸다가 멈춘다. 서버가 받은 결과와 허락 요청을 돌려준다.
func runAbort(t *testing.T, granted bool, proxy abortProxy, freezer ContainerFreezer) (protocol.ResultRequest, []protocol.GrantRequest) {
	t.Helper()

	server := newFakeServer(granted, command(t, "c-abort", protocol.KindAbort, protocol.AbortPayload{Container: "liftoff-blog-2", AppName: "blog"}))
	a := &Agent{
		Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: &deploytest.FakeRuntime{}, Proxy: proxy,
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if freezer != nil {
		a.Freezer = freezer
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { a.Run(ctx); close(finished) }()
	defer func() { cancel(); <-finished }()
	// 허락받지 못하면 결과 대신 거절이 신호다. 그 뒤에도 에이전트가 무언가 하는지 보려고 모두 멈출 때까지 기다린다.
	select {
	case <-server.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the abort command was neither answered nor refused")
	}
	synctest.Wait()
	server.mu.Lock()
	defer server.mu.Unlock()
	return server.results["c-abort"], slices.Clone(server.grants)
}

func TestAbort(t *testing.T) {
	const container = "liftoff-blog-2"
	tests := []struct {
		name        string
		target      string // 처음 읽히는 대상
		afterPause  string
		failOnPause bool
		// wasPaused면 앞선 abort가 정지한 채 중단돼 처음부터 정지돼 있다.
		wasPaused    bool
		pauseErr     error
		unpauseErr   error
		wantOutcome  string
		wantSwitched bool
		wantPaused   bool // abort가 끝난 뒤 컨테이너가 정지해 있는지
		wantNoPause  bool // 서비스 중인 컨테이너라 정지하려 하지도 않는다
	}{
		{
			// 지우는 것은 서버가 결과를 기록한 뒤의 일이다. 그때까지 정지한 채로 둔다.
			name: "not the target after pausing: left paused", target: "liftoff-blog-1",
			wantOutcome: protocol.OutcomeOK, wantSwitched: false, wantPaused: true,
		},
		{
			// 정지한 뒤에 다시 읽은 대상으로 정한다. 이 대상은 정지한 뒤에만 보인다.
			name: "became the target just before the pause: unpaused and kept", target: "liftoff-blog-1", afterPause: container,
			wantOutcome: protocol.OutcomeOK, wantSwitched: true,
		},
		{
			// 앞선 abort가 정지한 채 중단됐을 수 있으므로, 이미 대상이어도 푼다.
			name: "already the target: unpaused, not paused again", target: container, wasPaused: true,
			wantOutcome: protocol.OutcomeOK, wantSwitched: true, wantNoPause: true,
		},
		{
			name: "pause failed: unpaused, nothing changed", target: "liftoff-blog-1", pauseErr: errors.New("container is not running"),
			wantOutcome: protocol.OutcomeFailed,
		},
		{
			name: "target unreadable after pausing: unpaused, nothing changed", target: "liftoff-blog-1", failOnPause: true,
			wantOutcome: protocol.OutcomeFailed,
		},
		{
			// 서비스 중인 컨테이너가 멈춰 있을 수 있으므로 끝난 결과로 보내지 않는다.
			name: "the target could not be unpaused: outcome unknown", target: container, wasPaused: true, unpauseErr: errors.New("docker is not answering"),
			wantOutcome: protocol.OutcomeUnknown, wantPaused: true, wantNoPause: true,
		},
		{
			name: "target unreadable after pausing and unpause failed: outcome unknown", target: "liftoff-blog-1", failOnPause: true,
			unpauseErr:  errors.New("docker is not answering"),
			wantOutcome: protocol.OutcomeUnknown, wantPaused: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				freezer := &fakeFreezer{pauseErr: tt.pauseErr, unpauseErr: tt.unpauseErr, paused: map[string]bool{container: tt.wasPaused}}
				proxy := abortProxy{fakeProxy: &fakeProxy{targets: targetList(tt.target)}, freezer: freezer, afterPause: tt.afterPause, failOnPause: tt.failOnPause}
				res, _ := runAbort(t, true, proxy, freezer)
				if res.Outcome != tt.wantOutcome {
					t.Fatalf("outcome = %q (%s), want %q", res.Outcome, res.Reason, tt.wantOutcome)
				}
				if got := freezer.isPaused(container); got != tt.wantPaused {
					t.Fatalf("paused after the abort = %t, want %t (steps %v)", got, tt.wantPaused, freezer.ops)
				}
				if tt.wantNoPause && freezer.pausedAgain(container) {
					t.Fatalf("the serving container was paused: steps %v", freezer.ops)
				}
				if tt.wantOutcome != protocol.OutcomeOK {
					return
				}
				var got protocol.AbortResult
				if err := json.Unmarshal(res.Result, &got); err != nil || got.Switched != tt.wantSwitched {
					t.Fatalf("result = %s (%v), want switched %v", res.Result, err, tt.wantSwitched)
				}
			})
		})
	}
}

// 허락받지 못한 abort는 아무것도 하지 않고 결과도 보내지 않는다. 일시 정지할 수 없는 에이전트는 실패로 답한다.
func TestAbortDoesNothingWithoutGrantOrFreezer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		freezer := &fakeFreezer{}
		proxy := abortProxy{fakeProxy: &fakeProxy{targets: []string{"liftoff-blog-1"}}, freezer: freezer}
		res, grants := runAbort(t, false, proxy, freezer)
		if len(grants) != 1 {
			t.Fatalf("without a grant: %d grant requests, want the one that was refused", len(grants))
		}
		if res.Outcome != "" || len(freezer.ops) != 0 {
			t.Fatalf("without a grant: result %+v, steps %v; want neither", res, freezer.ops)
		}
		if res, _ := runAbort(t, true, proxy, nil); res.Outcome != protocol.OutcomeFailed || len(freezer.ops) != 0 {
			t.Fatalf("without a freezer: result %+v, steps %v; want a definite failure and no steps", res, freezer.ops)
		}
	})
}

// 지우라는 컨테이너가 프록시의 대상이면 지우지 않고, 정지돼 있을 수 있으므로 풀어 둔다.
// 끝났는지 모르는 전환을 막으려고 정지한 컨테이너가 그 뒤에 대상이 된 경우다.
func TestRemoveUnpausesContainerThatIsTheTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const container = "liftoff-blog-2"

		runtime := &deploytest.FakeRuntime{}
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: container, AppID: 7, AppName: "blog"})
		freezer := &fakeFreezer{paused: map[string]bool{container: true}}
		server := newFakeServer(true, command(t, "c-remove", protocol.KindRemove, protocol.RemovePayload{Container: container, AppName: "blog"}))
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Freezer: freezer,
			Proxy:      abortProxy{fakeProxy: &fakeProxy{targets: []string{container}}, freezer: freezer},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		runUntil(t, a, server.done, 1, 5*time.Second)

		if got := server.results["c-remove"]; got.Outcome != protocol.OutcomeFailed {
			t.Fatalf("remove result = %+v, want a definite failure for the current target", got)
		}
		if _, ok := runtime.Containers()[container]; !ok {
			t.Fatal("the current proxy target was removed")
		}
		if freezer.isPaused(container) {
			t.Fatalf("the current proxy target is left paused: steps %v", freezer.ops)
		}
	})
}
