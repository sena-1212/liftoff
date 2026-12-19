package agent

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// 전환 요청이 헬스체크 대기를 정하면 프록시 호출에 그 값이 가고, 서버에 알리는 허락 정보에도 그 값이 실린다
// (서버는 허락 정보로 전환 판정 기한을 정한다). 정하지 않았으면 프록시의 설정이다.
func TestSwitchUsesTheRequestedDeployTimeout(t *testing.T) {
	for _, tt := range []struct {
		name    string
		request time.Duration
		want    time.Duration
	}{
		{"not set", 0, 30 * time.Second},
		{"set by the app", 2 * time.Minute, 2 * time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := protocol.SwitchPayload{AppName: "blog", Container: "liftoff-blog-2", Port: 80, HealthPath: "/up", Host: "blog.localhost", DeployTimeout: tt.request}
			server := newFakeServer(true, command(t, "c-switch", protocol.KindSwitch, req))
			proxy := &fakeProxy{targets: []string{"liftoff-blog-1"}}
			runAgent(t, server, &deploytest.FakeRuntime{}, proxy, &deploytest.FakeBuilder{}, 1)

			var info protocol.SwitchGrantInfo
			if err := json.Unmarshal(server.grants[0].Info, &info); err != nil {
				t.Fatal(err)
			}
			if info.DeployTimeout != tt.want {
				t.Fatalf("granted DeployTimeout = %s, want %s", info.DeployTimeout, tt.want)
			}
			if len(proxy.prepared) != 1 || proxy.prepared[0].DeployTimeout != tt.request {
				t.Fatalf("the proxy call got %+v, want DeployTimeout %s", proxy.prepared, tt.request)
			}
			if got := server.results["c-switch"]; got.Outcome != protocol.OutcomeOK {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

// 컨테이너를 지우는 명령(remove, sweep)의 종료 대기는 Runtime에 그대로 간다. sweep은 컨테이너마다 다른 값을 받고,
// 값이 없는 컨테이너는 0(기본값)이다.
func TestRemoveAndSweepPassTheStopTimeout(t *testing.T) {
	runtime := &deploytest.FakeRuntime{}
	for _, id := range []int64{1, 2, 3, 4, 5} {
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: deploy.ContainerName("blog", id), AppID: 7, AppName: "blog"})
	}
	server := newFakeServer(true,
		command(t, "c-remove", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog", StopTimeout: 45 * time.Second}),
		command(t, "c-remove-default", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-2", AppName: "blog"}),
		command(t, "c-sweep", protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog",
			Remove:       []string{"liftoff-blog-3", "liftoff-blog-4"},
			StopTimeouts: map[string]time.Duration{"liftoff-blog-3": 20 * time.Second, "liftoff-blog-4": 3 * time.Second}}),
	)
	runAgent(t, server, runtime, &fakeProxy{targets: []string{"liftoff-blog-5"}}, &deploytest.FakeBuilder{}, 3)

	for _, id := range []string{"c-remove", "c-remove-default", "c-sweep"} {
		if got := server.results[id]; got.Outcome != protocol.OutcomeOK {
			t.Fatalf("%s: result = %+v", id, got)
		}
	}
	// 명령은 동시에 실행하므로 순서와 상관없이 비교한다.
	got := runtime.StopTimeouts()
	slices.Sort(got)
	want := []time.Duration{0, 3 * time.Second, 20 * time.Second, 45 * time.Second}
	if !slices.Equal(got, want) {
		t.Fatalf("stop timeouts = %v, want %v", got, want)
	}
}

// 컨테이너를 지우는 호출은 종료 대기가 끝나기 전에 끊기지 않는다.
func TestRemoveTimeoutCoversTheStopTimeout(t *testing.T) {
	for _, tt := range []struct{ stop, want time.Duration }{
		{0, callTimeout},
		{-time.Second, callTimeout},
		{10 * time.Second, callTimeout + 10*time.Second},
		{deploy.MaxStopTimeout, callTimeout + deploy.MaxStopTimeout},
	} {
		if got := removeTimeout(tt.stop); got != tt.want {
			t.Errorf("removeTimeout(%s) = %s, want %s", tt.stop, got, tt.want)
		}
	}
}
