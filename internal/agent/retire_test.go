package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// Remove는 대상을 비운다. fakeProxy는 앱 하나의 대상만 적는다.
func (p *fakeProxy) PrepareRemove(_ context.Context, appName string) (string, func(context.Context) error, error) {
	return "remove-" + appName, func(ctx context.Context) error { return p.Remove(ctx, appName) }, nil
}

func (p *fakeProxy) Remove(ctx context.Context, appName string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.targets = nil
	return nil
}

// routeProxy는 앱 이름마다 대상을 적는 프록시다. 경로를 지운 앱 이름을 차례로 적고, removeErr가 있으면 지우지 못한다.
type routeProxy struct {
	*fakeProxy
	mu        sync.Mutex
	routes    map[string][]string
	removed   []string
	removeErr error
}

func (p *routeProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.routes[appName]), nil
}

func (p *routeProxy) PrepareRemove(_ context.Context, appName string) (string, func(context.Context) error, error) {
	return "remove-" + appName, func(ctx context.Context) error { return p.Remove(ctx, appName) }, nil
}

func (p *routeProxy) Remove(ctx context.Context, appName string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removed = append(p.removed, appName)
	if p.removeErr != nil {
		return p.removeErr
	}
	delete(p.routes, appName)
	return nil
}

// retireMachine은 같은 이름의 앱 둘(ID 7과 8)이 컨테이너·이미지·네트워크를 가진 머신이다. 8은 같은 이름으로 다시 만든 앱이다.
func retireMachine() (*deploytest.FakeRuntime, *routeProxy) {
	runtime := &deploytest.FakeRuntime{}
	for _, spec := range []deploy.ContainerSpec{
		{Name: "liftoff-blog-1", AppID: 7, AppName: "blog"},
		{Name: "liftoff-blog-2", AppID: 7, AppName: "blog"},
		{Name: "liftoff-blog-9", AppID: 8, AppName: "blog"},
		{Name: "liftoff-shop-3", AppID: 9, AppName: "shop"},
	} {
		runtime.Start(context.Background(), spec)
	}
	runtime.AddImage(7, "blog", "sha256:old")
	runtime.AddImage(8, "blog", "sha256:new")
	runtime.AddNetwork(7, "blog", "liftoff-app-7-blog")
	runtime.AddNetwork(8, "blog", "liftoff-app-8-blog")
	proxy := &routeProxy{fakeProxy: &fakeProxy{}, routes: map[string][]string{"blog": {"liftoff-blog-2"}, "shop": {"liftoff-shop-3"}}}
	return runtime, proxy
}

func retireAgent(server Server, runtime *deploytest.FakeRuntime, proxy ProxyDriver) *Agent {
	return &Agent{
		Server: server, Runtime: runtime, Containers: runtime, Resources: runtime, Proxy: proxy,
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func retireResult(t *testing.T, server *fakeServer, id string) protocol.RetireResult {
	t.Helper()
	got := server.results[id]
	if got.Outcome != protocol.OutcomeOK {
		t.Fatalf("retire result = %+v, want ok", got)
	}
	var res protocol.RetireResult
	if err := json.Unmarshal(got.Result, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// 일시 중지한 앱의 retire는 경로와 그 앱의 컨테이너만 지우고 이미지와 네트워크는 남긴다. 삭제하는 앱의 retire는 이미지와
// 네트워크도 지운다. 이름이 같고 ID가 다른 앱과 다른 앱의 것은 어느 쪽에서도 남는다.
func TestRetireRemovesTheAppByLabels(t *testing.T) {
	for _, removeImages := range []bool{false, true} {
		runtime, proxy := retireMachine()
		payload := protocol.RetirePayload{AppID: 7, AppName: "blog", RemoveImages: removeImages,
			StopTimeouts: map[string]time.Duration{"liftoff-blog-2": 45 * time.Second}}
		server := newFakeServer(true)
		a := retireAgent(server, runtime, proxy)
		stops := &stopRuntime{FakeRuntime: runtime}
		a.Runtime = stops
		a.execute(t.Context(), command(t, "retire", protocol.KindRetire, payload))

		res := retireResult(t, server, "retire")
		if !res.Offline() || (removeImages && !res.Clean()) {
			t.Fatalf("remove images %t: result = %+v", removeImages, res)
		}
		if got := slices.Sorted(maps.Keys(runtime.Containers())); !slices.Equal(got, []string{"liftoff-blog-9", "liftoff-shop-3"}) {
			t.Fatalf("remove images %t: containers = %v, want only those of the other apps", removeImages, got)
		}
		if !slices.Equal(proxy.removed, []string{"blog"}) || len(proxy.routes["shop"]) != 1 {
			t.Fatalf("remove images %t: removed routes %v, routes %v", removeImages, proxy.removed, proxy.routes)
		}
		// 컨테이너는 그 컨테이너에 정한 종료 대기로 멈춘다. 정하지 않은 것은 기본값(0으로 넘김)이다.
		if got, want := stops.stopTimeouts(), map[string]time.Duration{"liftoff-blog-1": 0, "liftoff-blog-2": 45 * time.Second}; !maps.Equal(got, want) {
			t.Fatalf("remove images %t: stop timeouts by container = %v, want %v", removeImages, got, want)
		}
		images, _ := runtime.AppImages(t.Context(), 7, "blog")
		networks, _ := runtime.AppNetworks(t.Context(), 7, "blog")
		if (len(images) == 0) != removeImages || (len(networks) == 0) != removeImages {
			t.Fatalf("remove images %t: images %v, networks %v", removeImages, images, networks)
		}
		if !removeImages && (len(res.Images) != 0 || len(res.Networks) != 0) {
			t.Fatalf("result of a taken-down app = %+v, unexpected inventory for takedown", res)
		}
		otherImages, _ := runtime.AppImages(t.Context(), 8, "blog")
		otherNetworks, _ := runtime.AppNetworks(t.Context(), 8, "blog")
		if len(otherImages) != 1 || len(otherNetworks) != 1 {
			t.Fatalf("remove images %t: the recreated app lost images %v or networks %v", removeImages, otherImages, otherNetworks)
		}
		if len(server.grants) != 1 || server.grants[0].Handle == "" {
			t.Fatalf("expected one grant with a removal handle, got %+v", server.grants)
		}
	}
}

// machineState는 retire가 지울 수 있는 것 전부다: 프록시의 경로, 컨테이너, retireMachine의 앱 7·8의 이미지와 네트워크.
type machineState struct {
	Routes     map[string][]string
	Containers []string
	Images     map[int64][]string
	Networks   map[int64][]string
}

func machineSnapshot(t *testing.T, runtime *deploytest.FakeRuntime, proxy *routeProxy) machineState {
	t.Helper()
	proxy.mu.Lock()
	routes := maps.Clone(proxy.routes)
	proxy.mu.Unlock()
	state := machineState{Routes: routes, Containers: slices.Sorted(maps.Keys(runtime.Containers())),
		Images: map[int64][]string{}, Networks: map[int64][]string{}}
	for _, id := range []int64{7, 8} {
		images, err := runtime.AppImages(t.Context(), id, "blog")
		if err != nil {
			t.Fatal(err)
		}
		networks, err := runtime.AppNetworks(t.Context(), id, "blog")
		if err != nil {
			t.Fatal(err)
		}
		state.Images[id], state.Networks[id] = images, networks
	}
	return state
}

// DryRun은 아무것도 지우지 않고 남은 것만 알린다.
func TestRetireDryRunOnlyReads(t *testing.T) {
	runtime, proxy := retireMachine()
	before := machineSnapshot(t, runtime, proxy)
	dry := protocol.RetirePayload{AppID: 7, AppName: "blog", RemoveImages: true, DryRun: true}
	server := newFakeServer(true)
	retireAgent(server, runtime, proxy).execute(t.Context(), command(t, "dry", protocol.KindRetire, dry))
	res := retireResult(t, server, "dry")
	if !slices.Equal(res.Targets, []string{"liftoff-blog-2"}) || len(res.Containers) != 2 || len(res.Images) != 1 || len(res.Networks) != 1 {
		t.Fatalf("dry run result = %+v, want everything listed", res)
	}
	if after := machineSnapshot(t, runtime, proxy); len(proxy.removed) != 0 || !reflect.DeepEqual(after, before) {
		t.Fatalf("dry run changed the machine: removed routes %v\nbefore %+v\nafter  %+v", proxy.removed, before, after)
	}
}

// 경로가 이미 없거나 일부만 지워진 상태에서 다시 실행해도 성공한다.
func TestRetireIsRepeatable(t *testing.T) {
	runtime, proxy := retireMachine()
	payload := protocol.RetirePayload{AppID: 7, AppName: "blog", RemoveImages: true}

	// 경로를 지우지 못하면 거기서 멈추고 결과를 모른다고 알린다. 컨테이너는 그대로다.
	proxy.removeErr = errors.New("proxy is restarting")
	server := newFakeServer(true)
	retireAgent(server, runtime, proxy).execute(t.Context(), command(t, "first", protocol.KindRetire, payload))
	if got := server.results["first"]; got.Outcome != protocol.OutcomeUnknown || !strings.Contains(got.Reason, "proxy is restarting") || len(runtime.Containers()) != 4 {
		t.Fatalf("retire with a failing proxy = %+v, containers %v; want unknown and nothing removed", got, runtime.Containers())
	}

	// 다음 실행은 이어서 끝낸다. 그 뒤에 또 실행해도(경로, 컨테이너, 이미지, 네트워크가 모두 없음) 성공한다.
	proxy.removeErr = nil
	for _, id := range []string{"second", "third"} {
		server = newFakeServer(true)
		retireAgent(server, runtime, proxy).execute(t.Context(), command(t, id, protocol.KindRetire, payload))
		if res := retireResult(t, server, id); !res.Clean() {
			t.Fatalf("%s retire = %+v, want nothing left", id, res)
		}
	}
	if got := slices.Sorted(maps.Keys(runtime.Containers())); !slices.Equal(got, []string{"liftoff-blog-9", "liftoff-shop-3"}) {
		t.Fatalf("containers = %v", got)
	}
}

// 허락받지 못한 retire와 허락 기한이 지난 retire는 아무것도 지우지 않는다. 이미지를 지울 수 없는 에이전트는 삭제하는 앱의
// retire를 허락을 묻기 전에 실패로 답한다.
// retireUntouched는 retireMachine에서 아무것도 지워지지 않았는지(경로, 컨테이너, 이미지, 네트워크) 본다.
func retireUntouched(t *testing.T, runtime *deploytest.FakeRuntime, proxy *routeProxy) {
	t.Helper()
	freshRuntime, freshProxy := retireMachine()
	want := machineSnapshot(t, freshRuntime, freshProxy)
	if got := machineSnapshot(t, runtime, proxy); len(proxy.removed) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("removed routes %v\nmachine %+v\nwant    %+v (nothing removed)", proxy.removed, got, want)
	}
}

func TestRetireDoesNothingWithoutAValidGrant(t *testing.T) {
	payload := protocol.RetirePayload{AppID: 7, AppName: "blog", RemoveImages: true}
	untouched := retireUntouched
	t.Run("not granted", func(t *testing.T) {
		runtime, proxy := retireMachine()
		server := newFakeServer(false)
		retireAgent(server, runtime, proxy).execute(t.Context(), command(t, "retire", protocol.KindRetire, payload))
		if len(server.grants) != 1 || len(server.results) != 0 {
			t.Fatalf("grants = %d, results = %v; want one refused grant and no result", len(server.grants), server.results)
		}
		untouched(t, runtime, proxy)
	})
	t.Run("agent cannot remove images", func(t *testing.T) {
		runtime, proxy := retireMachine()
		server := newFakeServer(true)
		a := retireAgent(server, runtime, proxy)
		a.Resources = nil
		a.execute(t.Context(), command(t, "retire", protocol.KindRetire, payload))
		if got := server.results["retire"]; got.Outcome != protocol.OutcomeFailed || len(server.grants) != 0 {
			t.Fatalf("result = %+v, grants = %d; want a failure before asking", got, len(server.grants))
		}
		untouched(t, runtime, proxy)
	})
}

// 같은 앱의 컨테이너 실행 명령이 허락 전에 이미지를 받는 중이거나 실행 자리를 기다리는 중에 삭제하는 앱의 retire를 받으면,
// 그 명령들을 먼저 멈추고 끝난 뒤에 지운다. 그래서 늦게 끝난 pull이 이미지를 남기지 않는다. 다른 앱의 명령은 멈추지 않는다.
func TestRetireStopsOtherCommandsOfTheAppFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		runtime, proxy := retireMachine()
		server := &pollRecorder{fakeServer: newFakeServer(true), polls: make(chan protocol.PollRequest, 8), replies: make(chan protocol.PollResponse, 1)}
		a := retireAgent(server, runtime, proxy)
		a.MaxCommands = 2 // 자리 둘: blog의 pull 하나와 shop의 pull 하나가 차지하고, blog의 둘째 실행 명령은 자리를 기다린다
		var mu sync.Mutex
		pulling := map[string]bool{}
		a.ImagePuller = imagePullFunc(func(ctx context.Context, ref string) error {
			mu.Lock()
			pulling[ref] = true
			mu.Unlock()
			if strings.Contains(ref, "shop") {
				<-ctx.Done() // 다른 앱의 pull은 retire가 멈추지 않는다. 시험이 끝날 때 멈춘다
				return ctx.Err()
			}
			<-ctx.Done()
			// 취소를 무시하고 끝까지 받았다면 이미지가 남는다. 실제 Docker는 요청이 끊기면 받기를 멈춘다.
			time.Sleep(time.Second)
			mu.Lock()
			delete(pulling, ref)
			mu.Unlock()
			return ctx.Err()
		})
		go a.Run(ctx)
		<-server.polls
		// 한 폴링에 받은 명령끼리는 자리를 잡는 순서가 정해져 있지 않다. 두 pull이 자리를 잡은 뒤에 기다릴 명령을 보낸다.
		server.replies <- protocol.PollResponse{Commands: []protocol.CommandMessage{
			command(t, "pull-blog", protocol.KindStart, deploy.ContainerSpec{Name: "liftoff-blog-10", Image: "reg/blog@sha256:aaa", AppID: 7, AppName: "blog"}),
			command(t, "pull-shop", protocol.KindStart, deploy.ContainerSpec{Name: "liftoff-shop-11", Image: "reg/shop@sha256:bbb", AppID: 9, AppName: "shop"}),
		}}
		<-server.polls
		synctest.Wait()
		server.replies <- protocol.PollResponse{Commands: []protocol.CommandMessage{
			command(t, "waiting-blog", protocol.KindStart, deploy.ContainerSpec{Name: "liftoff-blog-12", Image: "reg/blog@sha256:ccc", AppID: 7, AppName: "blog"}),
		}}
		<-server.polls
		synctest.Wait()
		mu.Lock()
		started := maps.Clone(pulling)
		mu.Unlock()
		if len(started) != 2 || !started["reg/blog@sha256:aaa"] || !started["reg/shop@sha256:bbb"] {
			t.Fatalf("pulls started: %v, want blog and shop with one command waiting for a slot", started)
		}

		// retire를 실행 자리를 거치지 않고 바로 실행한다. 자리가 나는 순서는 정해져 있지 않아서, 자리를 기다리는 명령이
		// 남은 채 retire가 먼저 자리를 잡을 수 있다. 그 경우를 여기서 직접 만든다.
		cmd := command(t, "retire", protocol.KindRetire, protocol.RetirePayload{AppID: 7, AppName: "blog", RemoveImages: true})
		result, skipped, err := a.retire(a.work.begin(ctx, cmd), cmd)
		a.work.end(cmd.ID)
		res, ok := result.(protocol.RetireResult)
		if err != nil || skipped || !ok || !res.Clean() {
			t.Fatalf("retire = %+v, skipped %t, %v; want nothing left", result, skipped, err)
		}
		mu.Lock()
		running := maps.Clone(pulling)
		mu.Unlock()
		if running["reg/blog@sha256:aaa"] || running["reg/blog@sha256:ccc"] || !running["reg/shop@sha256:bbb"] {
			t.Fatalf("pulls still running when the retire finished: %v; want only the other app's", running)
		}
		// 자리를 기다리던 blog의 명령은 받기를 시작하지 않고 끝났고, 컨테이너도 만들지 않았다.
		synctest.Wait()
		containers := runtime.Containers()
		if _, ok := containers["liftoff-blog-10"]; ok {
			t.Fatal("the canceled start created its container")
		}
		if _, ok := containers["liftoff-blog-12"]; ok {
			t.Fatal("the start that waited for a slot created its container")
		}
		mu.Lock()
		defer mu.Unlock()
		if pulling["reg/blog@sha256:ccc"] {
			t.Fatal("the start that waited for a slot began pulling after the retire")
		}
	})
}
