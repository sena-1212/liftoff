package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// hangingRuntime은 hang 이름의 컨테이너 실행·삭제가 ctx가 끝날 때까지 막히는 Runtime이다(응답하지 않는 Docker 데몬).
type hangingRuntime struct {
	*deploytest.FakeRuntime
	hang string
}

func (r hangingRuntime) Start(ctx context.Context, spec deploy.ContainerSpec) error {
	if spec.Name == r.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return r.FakeRuntime.Start(ctx, spec)
}

func (r hangingRuntime) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	if name == r.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return r.FakeRuntime.Remove(ctx, name, opts...)
}

// hangingProxy는 hang으로 정한 호출이 ctx가 끝날 때까지 막히는 프록시다.
type hangingProxy struct {
	*fakeProxy
	hang string // "prepare", "instance", "observe", "target"
}

func (p hangingProxy) block(ctx context.Context, call string) error {
	if p.hang != call {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (p hangingProxy) PrepareSwitch(ctx context.Context, callID string, req deploy.SwitchRequest) (string, error) {
	if err := p.block(ctx, "prepare"); err != nil {
		return "", err
	}
	return p.fakeProxy.PrepareSwitch(ctx, callID, req)
}

func (p hangingProxy) Instance(ctx context.Context) (string, error) {
	if err := p.block(ctx, "instance"); err != nil {
		return "", err
	}
	return p.fakeProxy.Instance(ctx)
}

func (p hangingProxy) Observe(ctx context.Context, callID, handle, appName string) (deploy.SwitchObservation, error) {
	if err := p.block(ctx, "observe"); err != nil {
		return deploy.SwitchObservation{}, err
	}
	return p.fakeProxy.Observe(ctx, callID, handle, appName)
}

func (p hangingProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	if err := p.block(ctx, "target"); err != nil {
		return nil, err
	}
	return p.fakeProxy.Targets(ctx, appName)
}

// hangingFreezer는 정지 해제가 ctx가 끝날 때까지 막힌다.
type hangingFreezer struct{ fakeFreezer }

func (f *hangingFreezer) Unpause(ctx context.Context, name string) error {
	f.record("unpause "+name, nil)
	<-ctx.Done()
	return ctx.Err()
}

// Docker나 프록시가 응답하지 않아도 호출마다 제한 시간에서 멈추고 결과를 한 번 알린다. 그 전에는 알리지 않는다.
// 컨테이너 실행·삭제·정지 해제는 Docker가 처리했을 수 있어 결과 모름, 확정용 조회는 조회 실패, 허락받기 전의
// 전환 준비와 인스턴스 조회는 실패다. 정리는 넘긴 후보만 빼고 나머지는 그대로 알린다.
func TestAgentStopsWaitingForHungCallAtCallTimeout(t *testing.T) {
	spec := deploy.ContainerSpec{Name: "liftoff-blog-2", Image: "img", AppID: 7, AppName: "blog"}
	switchReq := protocol.SwitchPayload{AppName: "blog", Container: "liftoff-blog-2", Port: 80, HealthPath: "/up", Host: "blog.localhost"}
	cases := []struct {
		name    string
		cmd     protocol.CommandMessage
		hang    string // 막히는 컨테이너 이름(Runtime) 또는 프록시 호출
		freezer bool
		target  string        // 프록시의 현재 대상
		wait    time.Duration // 명령을 받은 때부터 결과가 나오기까지의 시간
		outcome string
		reason  string // 실패의 사유에 들어 있어야 하는 말
		check   func(t *testing.T, got protocol.ResultRequest)
	}{
		{name: "start", cmd: command(t, "c", protocol.KindStart, spec), hang: "liftoff-blog-2", target: "other",
			wait: callTimeout, outcome: protocol.OutcomeUnknown},
		{name: "remove", cmd: command(t, "c", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog"}),
			hang: "liftoff-blog-1", target: "other", wait: callTimeout, outcome: protocol.OutcomeUnknown},
		{name: "unpause the current target before refusing to remove it",
			cmd:     command(t, "c", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog"}),
			freezer: true, target: "liftoff-blog-1", wait: unpauseTries*callTimeout + (unpauseTries-1)*unpauseDelay, outcome: protocol.OutcomeUnknown},
		{name: "observe a call", cmd: command(t, "c", protocol.KindObserve, protocol.ObservePayload{AppName: "blog", CallID: "c-switch", Handle: "h"}),
			hang: "observe", target: "other", wait: callTimeout, outcome: protocol.OutcomeFailed, reason: "proxy could not be observed"},
		{name: "observe the proxy instance", cmd: command(t, "c", protocol.KindObserve, protocol.ObservePayload{AppName: "blog"}),
			hang: "instance", target: "other", wait: callTimeout, outcome: protocol.OutcomeFailed, reason: "proxy could not be observed"},
		{name: "observe the target", cmd: command(t, "c", protocol.KindObserve, protocol.ObservePayload{AppName: "blog"}),
			hang: "target", target: "other", wait: callTimeout, outcome: protocol.OutcomeOK,
			check: func(t *testing.T, got protocol.ResultRequest) {
				var obs protocol.SwitchResult
				if err := json.Unmarshal(got.Result, &obs); err != nil || obs.TargetKnown || obs.ProxyInstance != "proxy-1" {
					t.Fatalf("observation = %+v, %v; want the instance without a known target", obs, err)
				}
			}},
		{name: "prepare a switch", cmd: command(t, "c", protocol.KindSwitch, switchReq), hang: "prepare", target: "liftoff-blog-1",
			wait: callTimeout, outcome: protocol.OutcomeFailed, reason: "switch could not be prepared"},
		{name: "read the proxy instance before a switch", cmd: command(t, "c", protocol.KindRegister, switchReq), hang: "instance", target: "",
			wait: callTimeout, outcome: protocol.OutcomeFailed, reason: "proxy is not available"},
		{name: "sweep", hang: "liftoff-blog-2", target: "other", wait: callTimeout, outcome: protocol.OutcomeOK,
			cmd: command(t, "c", protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog", Remove: []string{"liftoff-blog-1", "liftoff-blog-2", "liftoff-blog-9"}}),
			check: func(t *testing.T, got protocol.ResultRequest) {
				var swept protocol.SweepResult
				if err := json.Unmarshal(got.Result, &swept); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(swept.Removed, []string{"liftoff-blog-1"}) || !slices.Equal(swept.Absent, []string{"liftoff-blog-9"}) {
					t.Fatalf("sweep result = %+v; want only the hung candidate left out", swept)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runtime := hangingRuntime{FakeRuntime: &deploytest.FakeRuntime{}, hang: tc.hang}
				for _, name := range []string{"liftoff-blog-1", "liftoff-blog-2"} {
					runtime.FakeRuntime.Start(context.Background(), deploy.ContainerSpec{Name: name, AppID: 7, AppName: "blog"})
				}
				proxy := &fakeProxy{targets: targetList(tc.target)}
				server := newFakeServer(true, tc.cmd)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel() // 시험이 중간에 멈춰도 에이전트가 끝나야 synctest.Test가 돌아온다
				a := &Agent{
					Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Containers: runtime.FakeRuntime,
					Proxy: hangingProxy{fakeProxy: proxy, hang: tc.hang}, InstanceID: "agent-1",
					Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				}
				if tc.freezer {
					a.Freezer = &hangingFreezer{}
				}
				finished := make(chan struct{})
				go func() { a.Run(ctx); close(finished) }()

				time.Sleep(tc.wait - time.Second)
				synctest.Wait()
				if n := len(server.done); n != 0 {
					t.Fatalf("%d results before the call timeout, want none", n)
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				// 에이전트를 멈추기 전에 본다. 멈추면 막힌 호출도 끝나 결과를 보낸다.
				n := len(server.done)
				cancel()
				<-finished

				got := server.results["c"]
				if n != 1 || got.Outcome != tc.outcome || !strings.Contains(got.Reason, tc.reason) {
					t.Fatalf("%d results, result = %+v; want one with outcome %s and reason containing %q", n, got, tc.outcome, tc.reason)
				}
				if tc.check != nil {
					tc.check(t, got)
				}
				// 허락받기 전에 멈춘 전환은 허락을 구하지도 시작하지도 않는다.
				if tc.cmd.Kind == protocol.KindSwitch || tc.cmd.Kind == protocol.KindRegister {
					if len(server.grants) != 0 || len(proxy.started) != 0 {
						t.Fatalf("grants %v, started %v; want neither", server.grants, proxy.started)
					}
				}
			})
		})
	}
}
