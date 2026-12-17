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
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// fakeFreezer는 불린 순서를 적는다.
type fakeFreezer struct {
	mu         sync.Mutex
	ops        []string
	pauseErr   error
	unpauseErr error
}

func (f *fakeFreezer) record(op string, err error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, op)
	return err
}

func (f *fakeFreezer) Pause(ctx context.Context, name string) error {
	return f.record("pause "+name, f.pauseErr)
}
func (f *fakeFreezer) Unpause(ctx context.Context, name string) error {
	return f.record("unpause "+name, f.unpauseErr)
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

func runAbort(t *testing.T, granted bool, proxy abortProxy, freezer ContainerFreezer) ResultRequest {
	t.Helper()
	oldSettle, oldUnpause := abortSettleDelay, unpauseDelay
	abortSettleDelay, unpauseDelay = 10*time.Millisecond, time.Millisecond
	t.Cleanup(func() { abortSettleDelay, unpauseDelay = oldSettle, oldUnpause })

	server := newFakeServer(granted, command(t, "c-abort", KindAbort, AbortPayload{Container: "liftoff-blog-2", AppName: "blog"}))
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{
		Server: server, Builder: &deploy.FakeBuilder{}, Runtime: &deploy.FakeRuntime{}, Proxy: proxy,
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if freezer != nil {
		a.Freezer = freezer
	}
	finished := make(chan struct{})
	go func() { a.Run(ctx); close(finished) }()
	if granted {
		select {
		case <-server.done:
		case <-time.After(5 * time.Second):
			t.Fatal("no result arrived")
		}
	} else {
		time.Sleep(300 * time.Millisecond)
	}
	cancel()
	<-finished
	return server.results["c-abort"]
}

func TestAbort(t *testing.T) {
	const container = "liftoff-blog-2"
	unpause := "unpause " + container
	tests := []struct {
		name         string
		target       string // 처음 읽히는 대상
		afterPause   string
		failOnPause  bool
		pauseErr     error
		unpauseErr   error
		wantOutcome  string
		wantSwitched bool
		wantOps      []string
	}{
		{
			// 지우는 것은 서버가 결과를 기록한 뒤의 일이다. 그때까지 정지한 채로 둔다.
			name: "not the target after pausing: left paused", target: "liftoff-blog-1",
			wantOutcome: OutcomeOK, wantSwitched: false,
			wantOps: []string{"target", "pause " + container, "target"},
		},
		{
			name: "became the target just before the pause: unpaused and kept", target: "liftoff-blog-1", afterPause: container,
			wantOutcome: OutcomeOK, wantSwitched: true,
			wantOps: []string{"target", "pause " + container, "target", unpause},
		},
		{
			// 앞선 abort가 정지한 채 중단됐을 수 있으므로, 이미 대상이어도 푼다.
			name: "already the target: unpaused, not paused again", target: container,
			wantOutcome: OutcomeOK, wantSwitched: true,
			wantOps: []string{"target", unpause},
		},
		{
			name: "pause failed: unpaused, nothing changed", target: "liftoff-blog-1", pauseErr: errors.New("container is not running"),
			wantOutcome: OutcomeFailed,
			wantOps:     []string{"target", "pause " + container, unpause},
		},
		{
			name: "target unreadable after pausing: unpaused, nothing changed", target: "liftoff-blog-1", failOnPause: true,
			wantOutcome: OutcomeFailed,
			wantOps:     []string{"target", "pause " + container, "target", unpause},
		},
		{
			// 서비스 중인 컨테이너가 멈춰 있을 수 있으므로 끝난 결과로 보내지 않는다.
			name: "the target could not be unpaused: outcome unknown", target: container, unpauseErr: errors.New("docker is not answering"),
			wantOutcome: OutcomeUnknown,
			wantOps:     []string{"target", unpause, unpause, unpause},
		},
		{
			name: "target unreadable after pausing and unpause failed: outcome unknown", target: "liftoff-blog-1", failOnPause: true,
			unpauseErr:  errors.New("docker is not answering"),
			wantOutcome: OutcomeUnknown,
			wantOps:     []string{"target", "pause " + container, "target", unpause, unpause, unpause},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			freezer := &fakeFreezer{pauseErr: tt.pauseErr, unpauseErr: tt.unpauseErr}
			proxy := abortProxy{fakeProxy: &fakeProxy{targets: targetList(tt.target)}, freezer: freezer, afterPause: tt.afterPause, failOnPause: tt.failOnPause}
			res := runAbort(t, true, proxy, freezer)
			if res.Outcome != tt.wantOutcome {
				t.Fatalf("outcome = %q (%s), want %q", res.Outcome, res.Reason, tt.wantOutcome)
			}
			if !slices.Equal(freezer.ops, tt.wantOps) {
				t.Fatalf("steps = %v, want %v", freezer.ops, tt.wantOps)
			}
			if tt.wantOutcome != OutcomeOK {
				return
			}
			var got AbortResult
			if err := json.Unmarshal(res.Result, &got); err != nil || got.Switched != tt.wantSwitched {
				t.Fatalf("result = %s (%v), want switched %v", res.Result, err, tt.wantSwitched)
			}
		})
	}
}

// 허락받지 못한 abort는 아무것도 하지 않고 결과도 보내지 않는다. 일시 정지할 수 없는 에이전트는 실패로 답한다.
func TestAbortDoesNothingWithoutGrantOrFreezer(t *testing.T) {
	freezer := &fakeFreezer{}
	proxy := abortProxy{fakeProxy: &fakeProxy{targets: []string{"liftoff-blog-1"}}, freezer: freezer}
	if res := runAbort(t, false, proxy, freezer); res.Outcome != "" || len(freezer.ops) != 0 {
		t.Fatalf("without a grant: result %+v, steps %v; want neither", res, freezer.ops)
	}
	if res := runAbort(t, true, proxy, nil); res.Outcome != OutcomeFailed || len(freezer.ops) != 0 {
		t.Fatalf("without a freezer: result %+v, steps %v; want a definite failure and no steps", res, freezer.ops)
	}
}

// 지우라는 컨테이너가 프록시의 대상이면 지우지 않고, 정지돼 있을 수 있으므로 풀어 둔다.
// 끝났는지 모르는 전환을 막으려고 정지한 컨테이너가 그 뒤에 대상이 된 경우다.
func TestRemoveUnpausesContainerThatIsTheTarget(t *testing.T) {
	const container = "liftoff-blog-2"
	oldDelay := unpauseDelay
	unpauseDelay = time.Millisecond
	t.Cleanup(func() { unpauseDelay = oldDelay })

	runtime := &deploy.FakeRuntime{}
	runtime.Start(context.Background(), deploy.ContainerSpec{Name: container, AppID: 7, AppName: "blog"})
	freezer := &fakeFreezer{}
	server := newFakeServer(true, command(t, "c-remove", KindRemove, RemovePayload{Container: container, AppName: "blog"}))
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{
		Server: server, Builder: &deploy.FakeBuilder{}, Runtime: runtime, Freezer: freezer,
		Proxy:      abortProxy{fakeProxy: &fakeProxy{targets: []string{container}}, freezer: freezer},
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	finished := make(chan struct{})
	go func() { a.Run(ctx); close(finished) }()
	select {
	case <-server.done:
	case <-time.After(5 * time.Second):
		t.Fatal("no result arrived")
	}
	cancel()
	<-finished

	if got := server.results["c-remove"]; got.Outcome != OutcomeFailed {
		t.Fatalf("remove result = %+v, want a definite failure for the current target", got)
	}
	if _, ok := runtime.Containers()[container]; !ok {
		t.Fatal("the current proxy target was removed")
	}
	if want := []string{"target", "unpause " + container}; !slices.Equal(freezer.ops, want) {
		t.Fatalf("steps = %v, want %v", freezer.ops, want)
	}
}
