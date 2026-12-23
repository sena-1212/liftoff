package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// lossyServer는 첫 허락 요청을 받아 적고도 응답을 돌려주지 못한 서버다.
type lossyServer struct {
	*fakeServer
	lost bool
}

func (s *lossyServer) Grant(ctx context.Context, id string, req protocol.GrantRequest) (protocol.GrantResponse, error) {
	resp, err := s.fakeServer.Grant(ctx, id, req)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lost {
		s.lost = true
		return protocol.GrantResponse{}, errors.New("connection reset")
	}
	return resp, err
}

// 허락 응답이 한 번 유실돼도 같은 명령으로 다시 물어 실행한다. 실행은 한 번만 일어난다.
func TestAgentAsksAgainWhenGrantResponseIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spec := deploy.ContainerSpec{Name: "liftoff-blog-2", Image: "img"}
		server := &lossyServer{fakeServer: newFakeServer(true, command(t, "c-start", protocol.KindStart, spec))}
		runtime := &deploytest.FakeRuntime{}
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Proxy: &fakeProxy{},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		runUntil(t, a, server.done, 1, 5*time.Second)

		if got := server.results["c-start"]; got.Outcome != protocol.OutcomeOK {
			t.Fatalf("start result = %+v, want ok after asking again", got)
		}
		if _, ok := runtime.Containers()["liftoff-blog-2"]; !ok {
			t.Fatal("the container was not started")
		}
		if len(server.grants) != 2 || server.grants[0].InstanceID != server.grants[1].InstanceID {
			t.Fatalf("grant requests = %+v, want the same request twice", server.grants)
		}
	})
}

// stalledServer는 첫 허락 요청을 받아 적고도 응답을 보내지 않는 서버다. 요청한 쪽이 기다리기를 그만둘 때까지 붙잡는다.
type stalledServer struct {
	*fakeServer
	stalled bool
}

func (s *stalledServer) Grant(ctx context.Context, id string, req protocol.GrantRequest) (protocol.GrantResponse, error) {
	resp, err := s.fakeServer.Grant(ctx, id, req)
	s.mu.Lock()
	first := !s.stalled
	s.stalled = true
	s.mu.Unlock()
	if first {
		<-ctx.Done()
		return protocol.GrantResponse{}, ctx.Err()
	}
	return resp, err
}

// 허락 응답이 오지 않으면 오래 기다리지 않고 다시 묻는다. 다시 물어 받은 허락은 처음 물은 때부터 제한 시간 안이어야 쓸 수 있다.
func TestAgentAsksAgainWhenGrantResponseNeverComes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spec := deploy.ContainerSpec{Name: "liftoff-blog-2", Image: "img"}
		server := &stalledServer{fakeServer: newFakeServer(true, command(t, "c-start", protocol.KindStart, spec))}
		runtime := &deploytest.FakeRuntime{}
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Proxy: &fakeProxy{},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		runUntil(t, a, server.done, 1, grantWindow+5*time.Second)

		if got := server.results["c-start"]; got.Outcome != protocol.OutcomeOK {
			t.Fatalf("start result = %+v, want ok: the second request must fit in the grant window", got)
		}
		if _, ok := runtime.Containers()["liftoff-blog-2"]; !ok {
			t.Fatal("the container was not started")
		}
	})
}

// slowTargetProxy는 대상을 조회하는 데 허락 제한 시간보다 오래 걸리는 프록시다.
type slowTargetProxy struct{ *fakeProxy }

func (p slowTargetProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	time.Sleep(grantWindow + 200*time.Millisecond)
	return p.fakeProxy.Targets(ctx, appName)
}

// 삭제는 허락을 구한 때부터 제한 시간 안에 시작해야 한다. 대상 조회가 그보다 오래 걸렸으면 지우지 않는다.
func TestRemoveDoesNothingAfterGrantWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := &deploytest.FakeRuntime{}
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-1"})
		server := newFakeServer(true, command(t, "c-remove", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog"}))
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Proxy: slowTargetProxy{&fakeProxy{targets: []string{"other"}}},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		runUntil(t, a, server.done, 1, grantWindow+5*time.Second)

		if got := server.results["c-remove"]; got.Outcome != protocol.OutcomeFailed {
			t.Fatalf("remove result = %+v, want a definite failure", got)
		}
		if _, ok := runtime.Containers()["liftoff-blog-1"]; !ok {
			t.Fatal("the container was removed after the grant window")
		}
	})
}

// slowRereadProxy는 처음 한 번은 대상을 바로 알려 주고, 그 뒤의 조회는 허락 제한 시간보다 오래 걸리는 프록시다.
type slowRereadProxy struct {
	*fakeProxy
	reads *atomic.Int32
}

func (p slowRereadProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	if p.reads.Add(1) > 1 {
		time.Sleep(grantWindow + 200*time.Millisecond)
	}
	return p.fakeProxy.Targets(ctx, appName)
}

// 정리도 지우기 직전의 대상 조회가 허락 제한 시간보다 오래 걸렸으면 지우지 않는다.
func TestSweepDoesNotRemoveAfterSlowTargetRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := &deploytest.FakeRuntime{}
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-1", AppID: 7, AppName: "blog"})
		server := newFakeServer(true, command(t, "c-sweep", protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog", Remove: []string{"liftoff-blog-1"}}))
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Containers: runtime,
			Proxy:      slowRereadProxy{&fakeProxy{targets: []string{"other"}}, new(atomic.Int32)},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		runUntil(t, a, server.done, 1, grantWindow+5*time.Second)
		if _, ok := runtime.Containers()["liftoff-blog-1"]; !ok {
			t.Fatal("a container was removed though reading the proxy target outlasted the grant window")
		}
	})
}

// hangingTargetProxy는 대상 조회가 돌아오지 않는 프록시다(ctx가 끝날 때까지 막힌다).
type hangingTargetProxy struct{ *fakeProxy }

func (p hangingTargetProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// 삭제 직전의 대상 조회가 돌아오지 않아도 허락 제한 시간에서 멈추고, 지우지 않았다고 알린다.
func TestRemoveStopsWaitingForTargetAtGrantWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := &deploytest.FakeRuntime{}
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-1"})
		server := newFakeServer(true, command(t, "c-remove", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog"}))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Proxy: hangingTargetProxy{&fakeProxy{targets: []string{"other"}}},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		finished := make(chan struct{})
		go func() { a.Run(ctx); close(finished) }()

		time.Sleep(grantWindow + time.Second)
		synctest.Wait()
		n := len(server.done)
		cancel()
		<-finished

		if got := server.results["c-remove"]; n != 1 || got.Outcome != protocol.OutcomeFailed {
			t.Fatalf("%d results, remove result = %+v; want one definite failure by the grant window", n, got)
		}
		if _, ok := runtime.Containers()["liftoff-blog-1"]; !ok {
			t.Fatal("the container was removed without reading the proxy target")
		}
	})
}

// 정리의 처음 대상 조회가 돌아오지 않아도 허락 제한 시간에서 멈추고, 아무것도 지우지 않았다고 알린다.
func TestSweepStopsWaitingForTargetAtGrantWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := &deploytest.FakeRuntime{}
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-1", AppID: 7, AppName: "blog"})
		server := newFakeServer(true, command(t, "c-sweep", protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog", Remove: []string{"liftoff-blog-1"}}))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Containers: runtime,
			Proxy:      hangingTargetProxy{&fakeProxy{targets: []string{"other"}}},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		finished := make(chan struct{})
		go func() { a.Run(ctx); close(finished) }()

		time.Sleep(grantWindow + time.Second)
		synctest.Wait()
		n := len(server.done)
		cancel()
		<-finished

		got := server.results["c-sweep"]
		if n != 1 || got.Outcome != protocol.OutcomeFailed || !strings.Contains(got.Reason, "nothing removed") {
			t.Fatalf("%d results, sweep result = %+v; want one nothing-removed failure by the grant window", n, got)
		}
		if _, ok := runtime.Containers()["liftoff-blog-1"]; !ok {
			t.Fatal("a container was removed without reading the proxy target")
		}
	})
}

// hangingRereadProxy는 머신의 컨테이너가 하나라도 지워진 뒤에 시작한 대상 조회는 돌려주지 않는 프록시다(ctx가 끝날 때까지
// 막힌다). 그 전의 조회는 바로 알려 준다.
type hangingRereadProxy struct {
	*fakeProxy
	runtime *deploytest.FakeRuntime
	started int // 처음 띄운 컨테이너 수
}

func (p hangingRereadProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	if len(p.runtime.Containers()) < p.started {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return p.fakeProxy.Targets(ctx, appName)
}

// 정리가 하나를 지운 뒤 다음 대상 조회가 돌아오지 않아도 허락 제한 시간에서 멈추고, 그때까지 지운 것만 알린다.
func TestSweepStopsWaitingForRereadAtGrantWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := &deploytest.FakeRuntime{}
		for _, name := range []string{"liftoff-blog-1", "liftoff-blog-2"} {
			runtime.Start(context.Background(), deploy.ContainerSpec{Name: name, AppID: 7, AppName: "blog"})
		}
		server := newFakeServer(true, command(t, "c-sweep", protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog", Remove: []string{"liftoff-blog-1", "liftoff-blog-2"}}))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Containers: runtime,
			Proxy:      hangingRereadProxy{fakeProxy: &fakeProxy{targets: []string{"other"}}, runtime: runtime, started: 2},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		finished := make(chan struct{})
		go func() { a.Run(ctx); close(finished) }()

		time.Sleep(grantWindow + time.Second)
		synctest.Wait()
		n := len(server.done)
		cancel()
		<-finished

		got := server.results["c-sweep"]
		if n != 1 || got.Outcome != protocol.OutcomeOK {
			t.Fatalf("%d results, sweep result = %+v; want one ok result by the grant window", n, got)
		}
		var swept protocol.SweepResult
		if err := json.Unmarshal(got.Result, &swept); err != nil {
			t.Fatal(err)
		}
		left := runtime.Containers()
		// 멈춘 뒤의 후보는 보지 못했으므로 어느 쪽에도 넣지 않는다.
		if len(swept.Removed) != 1 || len(swept.Absent) != 0 || len(left) != 1 {
			t.Fatalf("sweep result %+v and %d containers left; want only the one removed before the stalled read", swept, len(left))
		}
		if _, ok := left[swept.Removed[0]]; ok {
			t.Fatalf("sweep reported %s as removed but it is still there", swept.Removed[0])
		}
	})
}

// 첫 허락 응답이 유실된 사이 세대가 바뀌면 두 번째 요청은 거절된다.
// 서버가 첫 허락을 기록했을 수 있으므로 실행하지 않았다는 결과를 보낸다.
type revokedGrantServer struct{ *fakeServer }

func (s *revokedGrantServer) Grant(ctx context.Context, id string, req protocol.GrantRequest) (protocol.GrantResponse, error) {
	resp, err := s.fakeServer.Grant(ctx, id, req)
	if resp.Granted {
		s.granted = false
		return protocol.GrantResponse{}, io.ErrUnexpectedEOF
	}
	return resp, err
}

func TestLostGrantThenDeniedReportsNotStarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &revokedGrantServer{newFakeServer(true)}
		runtime, proxy := retireMachine()
		a := retireAgent(s, runtime, proxy)
		a.execute(t.Context(), command(t, "retire", protocol.KindRetire, protocol.RetirePayload{AppName: "blog", AppID: 7}))
		if got := s.results["retire"]; got.Outcome != protocol.OutcomeFailed || !strings.HasPrefix(got.Reason, deploy.BuildNotStarted) {
			t.Fatalf("result = %+v, want a failure saying it was not started", got)
		}
		retireUntouched(t, runtime, proxy)
	})
}
