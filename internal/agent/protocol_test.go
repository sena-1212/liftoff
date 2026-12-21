package agent

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// 아래 JSON은 커밋 3f38473의 서버와 에이전트가 보내던 그대로다. 옛 서버·에이전트와 섞여 돌고 DB에도 남아 있으므로 바꾸지 않는다.
const (
	oldSwitchPayload = `{"DeploymentID":7,"AppName":"blog","Host":"blog.localhost","Container":"liftoff-blog-7","Port":8080,"HealthPath":"/up","DeployTimeout":45000000000}`
	oldSwitchResult  = `{"Call":"rejected","Reason":"target failed to become healthy","ProxyInstance":"p1","CallProxy":"p1","TargetKnown":true,"Target":"liftoff-blog-6"}`
	oldNoTarget      = `{"Call":"missing","Reason":"","ProxyInstance":"p1","CallProxy":"","TargetKnown":true,"Target":""}`
	oldUnknownTarget = `{"Call":"missing","Reason":"","ProxyInstance":"p1","CallProxy":"","TargetKnown":false,"Target":""}`
	oldObserveResult = `{"Call":"missing","Reason":"","ProxyInstance":"p1","CallProxy":"","TargetKnown":true,"Target":"liftoff-blog-7","container":{"state":"running"}}`
)

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// sameJSON은 두 JSON이 같은 필드와 값을 가졌는지 본다. 옛 서버·에이전트는 JSON을 해석해 읽으므로 키 순서와 공백은 보지 않는다.
// 필드가 있는지 없는지는 본다.
func sameJSON(t *testing.T, got, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("decode %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("decode %s: %v", want, err)
	}
	return reflect.DeepEqual(g, w)
}

func TestSwitchPayloadKeepsTheOldJSON(t *testing.T) {
	req := deploy.SwitchRequest{
		DeploymentID: 7, AppName: "blog", Host: "blog.localhost",
		Containers: []string{"liftoff-blog-7"}, Added: []string{"liftoff-blog-7"},
		Port: 8080, HealthPath: "/up", DeployTimeout: 45 * time.Second,
	}
	payload, err := protocol.NewSwitchPayload(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustMarshal(t, payload); !sameJSON(t, got, oldSwitchPayload) {
		t.Fatalf("payload = %s\nwant %s", got, oldSwitchPayload)
	}
	var read protocol.SwitchPayload
	if err := json.Unmarshal([]byte(oldSwitchPayload), &read); err != nil {
		t.Fatal(err)
	}
	if got := read.Request(); !reflect.DeepEqual(got, req) {
		t.Fatalf("request = %+v, want %+v", got, req)
	}
}

// 컨테이너가 하나가 아니면 보낼 수 없다. 결과를 모르는 오류가 아니라 확실한 실패여야 그 앱이 확인 중에 걸리지 않는다.
func TestSwitchPayloadCarriesExactlyOneContainer(t *testing.T) {
	for _, containers := range [][]string{nil, {"liftoff-blog-7", "liftoff-blog-6"}} {
		_, err := protocol.NewSwitchPayload(deploy.SwitchRequest{AppName: "blog", Containers: containers})
		var failure *deploy.Failure
		if !errors.As(err, &failure) {
			t.Errorf("protocol.NewSwitchPayload(%v) error = %v, want a deploy.Failure", containers, err)
		}
	}
	// 컨테이너 이름이 빈 내용은 이름이 빈 컨테이너가 아니라 컨테이너가 없는 요청이다.
	if req := (protocol.SwitchPayload{AppName: "blog"}).Request(); len(req.Containers) != 0 || len(req.Added) != 0 {
		t.Errorf("request without a container = %+v", req)
	}
}

func TestSwitchResultKeepsTheOldJSON(t *testing.T) {
	for name, tt := range map[string]struct {
		json string
		obs  deploy.SwitchObservation
	}{
		"rejected": {oldSwitchResult, deploy.SwitchObservation{
			Call: deploy.CallRejected, Reason: "target failed to become healthy", ProxyInstance: "p1", CallProxy: "p1",
			TargetKnown: true, Targets: []string{"liftoff-blog-6"},
		}},
		"no target":      {oldNoTarget, deploy.SwitchObservation{Call: deploy.CallMissing, ProxyInstance: "p1", TargetKnown: true}},
		"unknown target": {oldUnknownTarget, deploy.SwitchObservation{Call: deploy.CallMissing, ProxyInstance: "p1"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := mustMarshal(t, protocol.NewSwitchResult(tt.obs)); !sameJSON(t, got, tt.json) {
				t.Errorf("result = %s\nwant %s", got, tt.json)
			}
			var read protocol.SwitchResult
			if err := json.Unmarshal([]byte(tt.json), &read); err != nil {
				t.Fatal(err)
			}
			if got := read.Observation(); !reflect.DeepEqual(got, tt.obs) {
				t.Errorf("observation = %+v, want %+v", got, tt.obs)
			}
		})
	}
}

// 대상이 둘 이상이면 하나만 알릴 수 있는 형식으로는 읽지 못한 것으로 알린다.
func TestSwitchResultReportsSeveralTargetsAsUnknown(t *testing.T) {
	obs := deploy.SwitchObservation{
		Call: deploy.CallMissing, ProxyInstance: "p1", TargetKnown: true, Targets: []string{"liftoff-blog-6", "liftoff-blog-7"},
	}
	if got := mustMarshal(t, protocol.NewSwitchResult(obs)); !sameJSON(t, got, oldUnknownTarget) {
		t.Fatalf("result = %s\nwant %s", got, oldUnknownTarget)
	}
}

// observe의 결과에는 조회 결과와 컨테이너 상태가 같은 단계에 놓인다.
func TestObserveResultKeepsTheOldJSON(t *testing.T) {
	obs := deploy.SwitchObservation{Call: deploy.CallMissing, ProxyInstance: "p1", TargetKnown: true, Targets: []string{"liftoff-blog-7"}}
	res := protocol.ObserveResult{SwitchResult: protocol.NewSwitchResult(obs), Container: &protocol.ContainerStatus{State: protocol.ContainerRunning}}
	if got := mustMarshal(t, res); !sameJSON(t, got, oldObserveResult) {
		t.Fatalf("result = %s\nwant %s", got, oldObserveResult)
	}
	var read protocol.ObserveResult
	if err := json.Unmarshal([]byte(oldObserveResult), &read); err != nil {
		t.Fatal(err)
	}
	if got := read.Observation(); !reflect.DeepEqual(got, obs) || read.Container == nil || read.Container.State != protocol.ContainerRunning {
		t.Fatalf("read = %+v (container %+v), want %+v", got, read.Container, obs)
	}
	// 컨테이너 상태가 없으면 필드도 없다.
	if got := mustMarshal(t, protocol.ObserveResult{SwitchResult: protocol.NewSwitchResult(deploy.SwitchObservation{Call: deploy.CallMissing, ProxyInstance: "p1"})}); !sameJSON(t, got, oldUnknownTarget) {
		t.Fatalf("result without a container = %s\nwant %s", got, oldUnknownTarget)
	}
}

// 프록시의 대상이 여럿이면 그 가운데 하나여도 서비스 중인 컨테이너다: 지우지 않고, 멈춰 있으면 다시 시작하고, 일시 정지하지 않는다.
func TestAgentTreatsEveryTargetAsServing(t *testing.T) {
	const container = "liftoff-blog-2"
	run := func(t *testing.T, a *Agent, kind string, payload any) protocol.ResultRequest {
		t.Helper()
		server := newFakeServer(true)
		a.Server = server
		a.Proxy = &fakeProxy{targets: []string{"liftoff-blog-1", container}}
		a.execute(t.Context(), command(t, kind, kind, payload))
		return server.results[kind]
	}
	runtime := &deploytest.FakeRuntime{}
	runtime.Start(t.Context(), deploy.ContainerSpec{Name: container, AppID: 7, AppName: "blog"})

	a := quietAgent(nil, nil)
	a.Runtime, a.Containers = runtime, runtime
	if got := run(t, a, protocol.KindRemove, protocol.RemovePayload{Container: container, AppName: "blog"}); got.Outcome != protocol.OutcomeFailed {
		t.Errorf("remove = %+v, want a refusal", got)
	}
	if got := run(t, a, protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog", Remove: []string{container}}); !sameJSON(t, string(got.Result), `{"removed":[],"absent":[]}`) {
		t.Errorf("sweep = %+v, want nothing removed", got)
	}
	if _, ok := runtime.Containers()[container]; !ok {
		t.Error("a proxy target was removed")
	}

	states := &fakeStates{states: map[string]string{container: protocol.ContainerStopped}}
	restarted := run(t, quietAgent(nil, states), protocol.KindRestart, protocol.RestartPayload{Container: container, AppName: "blog"})
	var res protocol.RestartResult
	if err := json.Unmarshal(restarted.Result, &res); err != nil || restarted.Outcome != protocol.OutcomeOK ||
		res != (protocol.RestartResult{Started: true, State: protocol.ContainerRunning}) {
		t.Errorf("restart = %+v (%v), want ok with the target started and running", restarted, err)
	}
	if got := states.states[container]; got != protocol.ContainerRunning {
		t.Errorf("the stopped target is %s after the restart, want running", got)
	}

	freezer := &fakeFreezer{}
	a = quietAgent(nil, nil)
	a.Freezer = freezer
	got := run(t, a, protocol.KindAbort, protocol.AbortPayload{Container: container, AppName: "blog"})
	if !sameJSON(t, string(got.Result), `{"switched":true}`) || slices.Contains(freezer.ops, "pause "+container) {
		t.Errorf("abort = %+v, steps %v; want it left running without a pause", got, freezer.ops)
	}
}
