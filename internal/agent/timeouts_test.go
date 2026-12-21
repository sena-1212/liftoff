package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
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

// stopRuntime은 Remove가 컨테이너마다 받은 종료 대기를 적는다. slow면 실제 Docker처럼 종료 신호를 무시하는 컨테이너를
// 종료 대기를 다 쓴 뒤 강제로 끝내고 1초 뒤에 지운다. 그 전에 호출이 끊기면 지우지 못하고 끊긴 컨테이너로 적는다.
type stopRuntime struct {
	*deploytest.FakeRuntime
	slow bool

	mu    sync.Mutex
	stops map[string]time.Duration
	cut   []string
}

func (r *stopRuntime) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	stop := deploy.ResolveRemoveOptions(opts).StopTimeout
	r.mu.Lock()
	if r.stops == nil {
		r.stops = map[string]time.Duration{}
	}
	r.stops[name] = stop
	r.mu.Unlock()
	if r.slow {
		select {
		case <-time.After(stop + time.Second):
		case <-ctx.Done():
			r.mu.Lock()
			r.cut = append(r.cut, name)
			r.mu.Unlock()
			return ctx.Err()
		}
	}
	return r.FakeRuntime.Remove(ctx, name, opts...)
}

func (r *stopRuntime) stopTimeouts() map[string]time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.stops)
}

// 컨테이너를 지우는 명령(remove, sweep)의 종료 대기는 그 컨테이너를 지우는 Runtime 호출에 그대로 간다. sweep은 컨테이너마다
// 다른 값을 받고, 값이 없는 컨테이너는 0(기본값)이다.
func TestRemoveAndSweepPassTheStopTimeout(t *testing.T) {
	runtime := &stopRuntime{FakeRuntime: &deploytest.FakeRuntime{}}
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
	a := &Agent{
		Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Containers: runtime, Proxy: &fakeProxy{targets: []string{"liftoff-blog-5"}},
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	runUntil(t, a, server.done, 3, 5*time.Second)

	for _, id := range []string{"c-remove", "c-remove-default", "c-sweep"} {
		if got := server.results[id]; got.Outcome != protocol.OutcomeOK {
			t.Fatalf("%s: result = %+v", id, got)
		}
	}
	want := map[string]time.Duration{"liftoff-blog-1": 45 * time.Second, "liftoff-blog-2": 0, "liftoff-blog-3": 20 * time.Second, "liftoff-blog-4": 3 * time.Second}
	if got := runtime.stopTimeouts(); !maps.Equal(got, want) {
		t.Fatalf("stop timeouts by container = %v, want %v", got, want)
	}
}

// 컨테이너를 지우는 호출은 종료 대기가 끝나기 전에 끊기지 않는다. 종료 대기가 다른 Docker 호출의 한도보다 길어도
// 컨테이너는 종료 대기를 다 쓴 뒤에 지워진다.
func TestRemoveTimeoutCoversTheStopTimeout(t *testing.T) {
	const stopTimeout = 120 * time.Second
	synctest.Test(t, func(t *testing.T) {
		runtime := &stopRuntime{FakeRuntime: &deploytest.FakeRuntime{}, slow: true}
		for _, id := range []int64{1, 2} {
			runtime.Start(context.Background(), deploy.ContainerSpec{Name: deploy.ContainerName("blog", id), AppID: 7, AppName: "blog"})
		}
		server := newFakeServer(true,
			command(t, "c-remove", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog", StopTimeout: stopTimeout}),
			command(t, "c-sweep", protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog",
				Remove: []string{"liftoff-blog-2"}, StopTimeouts: map[string]time.Duration{"liftoff-blog-2": stopTimeout}}),
		)
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Containers: runtime, Proxy: &fakeProxy{targets: []string{"other"}},
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		// 시계는 가짜다. 이 한도는 멈춤 방지용이고 종료 대기보다 넉넉하다.
		runUntil(t, a, server.done, 2, 10*time.Minute)

		runtime.mu.Lock()
		cut := slices.Clone(runtime.cut)
		runtime.mu.Unlock()
		if len(cut) != 0 {
			t.Fatalf("removing %v was cut off before the stop timeout of %s ended", cut, stopTimeout)
		}
		if got := server.results["c-remove"]; got.Outcome != protocol.OutcomeOK {
			t.Fatalf("remove result = %+v, want ok", got)
		}
		var swept protocol.SweepResult
		if err := json.Unmarshal(server.results["c-sweep"].Result, &swept); err != nil || !slices.Equal(swept.Removed, []string{"liftoff-blog-2"}) {
			t.Fatalf("sweep result = %s (%v), want liftoff-blog-2 removed", server.results["c-sweep"].Result, err)
		}
		if left := runtime.Containers(); len(left) != 0 {
			t.Fatalf("containers left: %v", left)
		}
	})
}
