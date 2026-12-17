package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// restartingProxy는 전환 호출을 준비하는 사이에 재시작한 프록시다.
type restartingProxy struct{ *fakeProxy }

func (p restartingProxy) Instance(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.prepared) == 0 {
		return "proxy-1", nil
	}
	return "proxy-2", nil
}

// 허락을 구할 때 알리는 프록시 인스턴스는 호출을 준비한 뒤에 읽은 것이어야 한다.
// 준비 전에 읽은 값을 알리면 서버가 새 프록시에서 도는 호출을 재시작으로 사라진 것으로 본다.
func TestSwitchReportsProxyInstanceReadAfterPrepare(t *testing.T) {
	req := SwitchPayload{AppName: "blog", Container: "liftoff-blog-2", Port: 80, HealthPath: "/up", Host: "blog.localhost"}
	server := newFakeServer(true, command(t, "c-switch", KindSwitch, req))
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{
		Server: server, Builder: &deploy.FakeBuilder{}, Runtime: &deploy.FakeRuntime{},
		Proxy:      restartingProxy{&fakeProxy{targets: []string{"liftoff-blog-1"}}},
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	finished := make(chan struct{})
	go func() { a.Run(ctx); close(finished) }()
	select {
	case <-server.done:
	case <-time.After(5 * time.Second):
		t.Fatal("no switch result arrived")
	}
	cancel()
	<-finished

	var info SwitchGrantInfo
	if err := json.Unmarshal(server.grants[0].Info, &info); err != nil {
		t.Fatal(err)
	}
	if info.ProxyInstance != "proxy-2" {
		t.Fatalf("granted proxy instance = %q, want the one read after the call was prepared", info.ProxyInstance)
	}
}

// runSwitchAgent는 proxy를 쓰는 에이전트를 돌려 결과 want건을 받은 뒤 멈춘다.
func runSwitchAgent(t *testing.T, server *fakeServer, runtime *deploy.FakeRuntime, proxy ProxyDriver, want int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{
		Server: server, Builder: &deploy.FakeBuilder{}, Runtime: runtime, Containers: runtime, Proxy: proxy,
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	finished := make(chan struct{})
	go func() { a.Run(ctx); close(finished) }()
	for i := 0; i < want; i++ {
		select {
		case <-server.done:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d results arrived", i, want)
		}
	}
	cancel()
	<-finished
}

// lostCallProxy는 호출한 쪽(CLI)이 결과를 남기지 못하고 끝난 프록시다. 호출 상태만 CallLost로 바꾼다.
type lostCallProxy struct{ *fakeProxy }

func (p lostCallProxy) Observe(ctx context.Context, callID, handle, appName string) (deploy.SwitchObservation, error) {
	obs, err := p.fakeProxy.Observe(ctx, callID, handle, appName)
	obs.Call = deploy.CallLost
	return obs, err
}

// 호출이 끝나는 것을 보지 못했으면 대상이 무엇으로 조회되든 끝난 결과로 보내지 않고 결과를 모른다고 알린다.
// 그래야 서버가 그 호출을 열린 채로 두고, 확정 절차가 끝난 것을 확인하기 전에는 그 앱의 다음 일을 시작하지 않는다.
func TestSwitchReportsUnknownWhenCallWasNotSeenToFinish(t *testing.T) {
	req := SwitchPayload{AppName: "blog", Container: "liftoff-blog-2", Port: 80, HealthPath: "/up", Host: "blog.localhost"}
	for _, kind := range []string{KindSwitch, KindRegister} {
		t.Run(kind, func(t *testing.T) {
			server := newFakeServer(true, command(t, "c-1", kind, req))
			runSwitchAgent(t, server, &deploy.FakeRuntime{}, lostCallProxy{&fakeProxy{targets: []string{"liftoff-blog-1"}}}, 1)
			got := server.results["c-1"]
			if got.Outcome != OutcomeUnknown || len(got.Result) != 0 {
				t.Fatalf("result = %+v, want an unknown outcome without an observation", got)
			}
		})
	}
}

// movingProxy는 컨테이너가 하나 지워지면 남은 후보 가운데 하나로 대상이 바뀌는 프록시다.
type movingProxy struct {
	*fakeProxy
	runtime    *deploy.FakeRuntime
	candidates []string
}

func (p movingProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	left := p.runtime.Containers()
	if len(left) == len(p.candidates)+1 {
		return p.targets, nil
	}
	for _, name := range p.candidates {
		if _, ok := left[name]; ok {
			return []string{name}, nil
		}
	}
	return nil, nil
}

// 정리는 컨테이너를 지우기 직전마다 프록시의 대상을 다시 읽는다. 지우는 사이에 대상이 된 컨테이너는 지우지 않는다.
func TestSweepRereadsTargetBeforeEachRemoval(t *testing.T) {
	runtime := &deploy.FakeRuntime{}
	for _, id := range []int64{1, 2, 3} {
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: deploy.ContainerName("blog", id), AppID: 7, AppName: "blog"})
	}
	// 처음 대상은 1이고 기록상 서비스 중이라 후보가 아니다. 2와 3 가운데 하나가 지워지면 남은 쪽이 대상이 된다.
	proxy := movingProxy{
		fakeProxy: &fakeProxy{targets: []string{"liftoff-blog-1"}}, runtime: runtime,
		candidates: []string{"liftoff-blog-2", "liftoff-blog-3"},
	}
	server := newFakeServer(true, command(t, "c-sweep", KindSweep, SweepPayload{AppID: 7, AppName: "blog", Remove: []string{"liftoff-blog-2", "liftoff-blog-3"}}))
	runSwitchAgent(t, server, runtime, proxy, 1)

	var swept SweepResult
	json.Unmarshal(server.results["c-sweep"].Result, &swept)
	left := runtime.Containers()
	if len(swept.Removed) != 1 || len(left) != 2 {
		t.Fatalf("sweep removed %v and left %d containers; the container that became the proxy target must stay", swept.Removed, len(left))
	}
}

// 정리는 허락을 구한 때부터 제한 시간이 지나면 더 지우지 않는다. 그 뒤에는 다른 서버가 차례를 넘겨받아
// 새 컨테이너를 띄웠을 수 있다.
func TestSweepStopsAfterGrantWindow(t *testing.T) {
	runtime := &deploy.FakeRuntime{}
	runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-1", AppID: 7, AppName: "blog"})
	server := newFakeServer(true, command(t, "c-sweep", KindSweep, SweepPayload{AppID: 7, AppName: "blog", Remove: []string{"liftoff-blog-1"}}))
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{
		Server: server, Builder: &deploy.FakeBuilder{}, Runtime: runtime, Containers: runtime, Proxy: &fakeProxy{targets: []string{"other"}},
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		// 컨테이너 목록을 읽은 뒤 제한 시간보다 오래 멈춘 것으로 만든다.
		Hold: func(ctx context.Context, point string) {
			if point == "sweep" {
				time.Sleep(grantWindow + 200*time.Millisecond)
			}
		},
	}
	finished := make(chan struct{})
	go func() { a.Run(ctx); close(finished) }()
	select {
	case <-server.done:
	case <-time.After(grantWindow + 5*time.Second):
		t.Fatal("no result arrived")
	}
	cancel()
	<-finished
	if _, ok := runtime.Containers()["liftoff-blog-1"]; !ok {
		t.Fatal("a container was removed after the grant window")
	}
}
