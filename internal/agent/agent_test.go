package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// fakeServer는 명령 한 묶음을 한 번 전달하고, 허락 여부를 정해 주며, 받은 결과를 적는다.
type fakeServer struct {
	mu       sync.Mutex
	commands []protocol.CommandMessage
	granted  bool
	grantErr error
	grants   []protocol.GrantRequest
	results  map[string]protocol.ResultRequest
	done     chan struct{}
}

func newFakeServer(granted bool, commands ...protocol.CommandMessage) *fakeServer {
	return &fakeServer{commands: commands, granted: granted, results: map[string]protocol.ResultRequest{}, done: make(chan struct{}, 8)}
}

func (s *fakeServer) Poll(ctx context.Context, req protocol.PollRequest) (protocol.PollResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.commands
	s.commands = nil
	return protocol.PollResponse{Commands: out}, nil
}

func (s *fakeServer) Grant(ctx context.Context, id string, req protocol.GrantRequest) (protocol.GrantResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grants = append(s.grants, req)
	if !s.granted && s.grantErr == nil {
		s.done <- struct{}{}
	}
	return protocol.GrantResponse{Granted: s.granted}, s.grantErr
}

func (s *fakeServer) Result(ctx context.Context, id string, req protocol.ResultRequest) error {
	// 실제 HTTP 보고처럼 취소된 컨텍스트로는 보내지 못한다. 멈추는 중의 결과 보고가 취소와 분리됐는지 시험이 잡게 한다.
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.results[id] = req
	s.mu.Unlock()
	s.done <- struct{}{}
	return nil
}

// fakeProxy는 전환 호출을 적고, 시작되면 대상을 바꾼다.
type fakeProxy struct {
	mu       sync.Mutex
	targets  []string
	prepared []deploy.SwitchRequest
	started  []string
	pending  map[string][]string // 핸들 → 새 대상
}

func (p *fakeProxy) Instance(ctx context.Context) (string, error) { return "proxy-1", nil }

func (p *fakeProxy) PrepareSwitch(ctx context.Context, callID string, req deploy.SwitchRequest) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prepared = append(p.prepared, req)
	if p.pending == nil {
		p.pending = map[string][]string{}
	}
	p.pending["h-"+callID] = req.Containers
	return "h-" + callID, nil
}

func (p *fakeProxy) StartSwitch(ctx context.Context, handle string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.started = append(p.started, handle)
	p.targets = p.pending[handle]
	return nil
}

func (p *fakeProxy) Observe(ctx context.Context, callID, handle, appName string) (deploy.SwitchObservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return deploy.SwitchObservation{Call: deploy.CallSucceeded, ProxyInstance: "proxy-1", TargetKnown: true, Targets: p.targets}, nil
}

func (p *fakeProxy) Targets(ctx context.Context, appName string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.targets, nil
}

// targetList는 대상 이름 하나로 대상 목록을 만든다. 빈 값이면 대상이 없는 것이다.
func targetList(name string) []string {
	if name == "" {
		return nil
	}
	return []string{name}
}

func (p *fakeProxy) Timeouts() (time.Duration, time.Duration) {
	return 30 * time.Second, 30 * time.Second
}

func command(t *testing.T, id, kind string, payload any) protocol.CommandMessage {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.CommandMessage{ID: id, Kind: kind, Payload: data}
}

// runUntil은 a를 돌려 결과 또는 허락 거절을 want건 기다린다.
func runUntil(t *testing.T, a *Agent, done <-chan struct{}, want int, wait time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { a.Run(ctx); close(finished) }()
	defer func() { cancel(); <-finished }()
	for i := 0; i < want; i++ {
		select {
		case <-done:
		case <-time.After(wait):
			t.Fatalf("only %d of %d commands completed", i, want)
		}
	}
}

// runAgent는 가짜 구현들로 된 에이전트를 돌려 결과 또는 허락 거절을 want건 받은 뒤 멈춘다.
func runAgent(t *testing.T, server *fakeServer, runtime *deploy.FakeRuntime, proxy ProxyDriver, builder deploy.Builder, want int) {
	t.Helper()
	a := &Agent{
		Server: server, Builder: builder, Runtime: runtime, Containers: runtime, Proxy: proxy,
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	runUntil(t, a, server.done, want, 5*time.Second)
}

func TestAgentExecutesGrantedCommands(t *testing.T) {
	spec := deploy.ContainerSpec{Name: "liftoff-blog-2", Image: "img"}
	req := protocol.SwitchPayload{AppName: "blog", Container: "liftoff-blog-2", Port: 80, HealthPath: "/up", Host: "blog.localhost"}
	server := newFakeServer(true,
		command(t, "c-build", protocol.KindBuild, deploy.BuildRequest{CommitSHA: "abc", DeploymentID: 2}),
		command(t, "c-start", protocol.KindStart, spec),
	)
	runtime, proxy := &deploy.FakeRuntime{}, &fakeProxy{targets: []string{"liftoff-blog-1"}}
	runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-1"})
	runAgent(t, server, runtime, proxy, &deploy.FakeBuilder{}, 2)

	var built protocol.BuildResult
	json.Unmarshal(server.results["c-build"].Result, &built)
	if server.results["c-build"].Outcome != protocol.OutcomeOK || built.Image != "fake-image:abc-2" || built.CommitSHA != "abc" {
		t.Fatalf("build result = %+v", server.results["c-build"])
	}
	if _, ok := runtime.Containers()["liftoff-blog-2"]; !ok || server.results["c-start"].Outcome != protocol.OutcomeOK {
		t.Fatalf("start result = %+v, containers = %v", server.results["c-start"], runtime.Containers())
	}

	server = newFakeServer(true, command(t, "c-switch", protocol.KindSwitch, req))
	runAgent(t, server, runtime, proxy, &deploy.FakeBuilder{}, 1)
	var obs protocol.SwitchResult
	json.Unmarshal(server.results["c-switch"].Result, &obs)
	if obs.Call != deploy.CallSucceeded || obs.Target != "liftoff-blog-2" || !obs.TargetKnown {
		t.Fatalf("switch observation = %+v", obs)
	}
	// 전환은 준비한 뒤 핸들과 프록시 인스턴스를 알려 허락을 받았다.
	var info protocol.SwitchGrantInfo
	json.Unmarshal(server.grants[0].Info, &info)
	if server.grants[0].Handle != "h-c-switch" || info.ProxyInstance != "proxy-1" || info.DeployTimeout != 30*time.Second {
		t.Fatalf("grant request = %+v, info = %+v", server.grants[0], info)
	}

	// 이전 컨테이너는 대상이 아니므로 지워지고, 현재 대상은 지우지 않는다.
	server = newFakeServer(true,
		command(t, "c-rm-old", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog"}),
		command(t, "c-rm-serving", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-2", AppName: "blog"}),
	)
	runAgent(t, server, runtime, proxy, &deploy.FakeBuilder{}, 2)
	containers := runtime.Containers()
	if _, ok := containers["liftoff-blog-1"]; ok {
		t.Fatal("the old container was not removed")
	}
	if _, ok := containers["liftoff-blog-2"]; !ok {
		t.Fatal("the container that is the proxy target was removed")
	}
	if got := server.results["c-rm-serving"]; got.Outcome != protocol.OutcomeFailed || got.Reason == "" {
		t.Fatalf("removing the serving container reported %+v, want a failure", got)
	}
}

// 요구 16: 실행 시작을 허락받지 못한 명령은 컨테이너 실행·전환·삭제를 일으키지 않는다.
func TestAgentDoesNothingWithoutGrant(t *testing.T) {
	tests := map[string]struct {
		granted  bool
		grantErr error
		results  int // 허락을 물어볼 수 없었으면 확실한 실패로 보고한다
		grants   int // 물어볼 수 없었으면 명령마다 한 번 더 묻는다
	}{
		"refused":            {granted: false, results: 0, grants: 3},
		"server unreachable": {granted: true, grantErr: errors.New("connection refused"), results: 3, grants: 6},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			server := newFakeServer(tt.granted,
				command(t, "c-start", protocol.KindStart, deploy.ContainerSpec{Name: "liftoff-blog-2", Image: "img"}),
				command(t, "c-switch", protocol.KindSwitch, protocol.SwitchPayload{AppName: "blog", Container: "liftoff-blog-2"}),
				command(t, "c-remove", protocol.KindRemove, protocol.RemovePayload{Container: "liftoff-blog-1", AppName: "blog"}),
			)
			server.grantErr = tt.grantErr
			runtime, proxy := &deploy.FakeRuntime{}, &fakeProxy{targets: []string{"other"}}
			runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-1"})
			runAgent(t, server, runtime, proxy, &deploy.FakeBuilder{}, 3)

			containers := runtime.Containers()
			if _, ok := containers["liftoff-blog-2"]; ok {
				t.Fatal("a container was started without a grant")
			}
			if _, ok := containers["liftoff-blog-1"]; !ok {
				t.Fatal("a container was removed without a grant")
			}
			if len(proxy.started) != 0 || !slices.Equal(proxy.targets, []string{"other"}) {
				t.Fatalf("a switch was started without a grant: %v, targets %s", proxy.started, proxy.targets)
			}
			if len(server.grants) != tt.grants {
				t.Fatalf("%d grant requests, want %d", len(server.grants), tt.grants)
			}
			for id, res := range server.results {
				if res.Outcome != protocol.OutcomeFailed {
					t.Fatalf("command %s reported %+v, want a definite failure", id, res)
				}
			}
			if len(server.results) != tt.results {
				t.Fatalf("%d results reported, want %d", len(server.results), tt.results)
			}
		})
	}
}

func TestAgentReportsFailureKinds(t *testing.T) {
	// 확실한 실패는 failed로, 그 밖의 오류는 unknown으로 보고한다.
	server := newFakeServer(true, command(t, "c-build", protocol.KindBuild, deploy.BuildRequest{}))
	runAgent(t, server, &deploy.FakeRuntime{}, &fakeProxy{}, &deploy.FakeBuilder{Err: deploy.Failf("Dockerfile not found")}, 1)
	if got := server.results["c-build"]; got.Outcome != protocol.OutcomeFailed || got.Reason != "Dockerfile not found" {
		t.Fatalf("definite failure reported as %+v", got)
	}

	server = newFakeServer(true, command(t, "c-build", protocol.KindBuild, deploy.BuildRequest{}))
	runAgent(t, server, &deploy.FakeRuntime{}, &fakeProxy{}, &deploy.FakeBuilder{Err: errors.New("docker daemon unreachable")}, 1)
	if got := server.results["c-build"]; got.Outcome != protocol.OutcomeUnknown {
		t.Fatalf("unknown error reported as %+v", got)
	}
}

func TestAgentReportsCommitWithDefiniteLatestBuildFailure(t *testing.T) {
	const sha = "d24f242ec0d613aa3280ba080e609e7941dba144"
	for _, tc := range []struct {
		name, requestedSHA, outcome, reportedSHA string
		err                                      error
	}{
		{"latest definite failure", "", protocol.OutcomeFailed, sha, deploy.Failf("Dockerfile not found")},
		{"latest unknown error", "", protocol.OutcomeUnknown, "", errors.New("docker daemon unreachable")},
		{"pinned definite failure", sha, protocol.OutcomeFailed, "", deploy.Failf("Dockerfile not found")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newFakeServer(true, command(t, "c-build", protocol.KindBuild, deploy.BuildRequest{CommitSHA: tc.requestedSHA}))
			builder := &deploy.FakeBuilder{Err: tc.err, ResolvedCommitSHA: sha}
			runAgent(t, server, &deploy.FakeRuntime{}, &fakeProxy{}, builder, 1)
			got := server.results["c-build"]
			if got.Outcome != tc.outcome {
				t.Fatalf("outcome = %q, want %q", got.Outcome, tc.outcome)
			}
			if tc.reportedSHA == "" {
				if len(got.Result) != 0 {
					t.Fatalf("unexpected build result: %s", got.Result)
				}
				return
			}
			var built protocol.BuildResult
			if err := json.Unmarshal(got.Result, &built); err != nil || built.CommitSHA != tc.reportedSHA {
				t.Fatalf("result = %s, want commit %s", got.Result, tc.reportedSHA)
			}
		})
	}
}

// observe는 아무것도 바꾸지 않고 프록시의 현재 대상을 돌려준다. sweep은 후보만 지우되, 프록시의 현재 대상인 후보와
// 프록시가 그 인스턴스인 동안 남길 후보는 지우지 않고, 이미 없는 후보는 없다고 답한다.
func TestAgentObserveAndSweep(t *testing.T) {
	runtime, proxy := &deploy.FakeRuntime{}, &fakeProxy{targets: []string{"liftoff-blog-3"}}
	for _, id := range []int64{1, 2, 3, 4} {
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: deploy.ContainerName("blog", id), AppID: 7, AppName: "blog"})
	}

	server := newFakeServer(true,
		command(t, "c-observe", protocol.KindObserve, protocol.ObservePayload{AppName: "blog"}),
		command(t, "c-sweep", protocol.KindSweep, protocol.SweepPayload{
			AppID: 7, AppName: "blog",
			Remove:            []string{"liftoff-blog-2", "liftoff-blog-3", "liftoff-blog-5"},
			RemoveUnlessProxy: map[string]string{"liftoff-blog-4": "proxy-1", "liftoff-blog-1": "proxy-0"},
		}),
	)
	a := &Agent{
		Server: server, Builder: &deploy.FakeBuilder{}, Runtime: runtime, Containers: runtime, Proxy: proxy,
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	runUntil(t, a, server.done, 2, 5*time.Second)

	var obs protocol.SwitchResult
	json.Unmarshal(server.results["c-observe"].Result, &obs)
	if server.results["c-observe"].Outcome != protocol.OutcomeOK || !obs.TargetKnown || obs.Target != "liftoff-blog-3" || obs.ProxyInstance != "proxy-1" {
		t.Fatalf("observe result = %+v (%+v)", obs, server.results["c-observe"])
	}
	var swept protocol.SweepResult
	json.Unmarshal(server.results["c-sweep"].Result, &swept)
	// 1: 프록시가 재시작해(proxy-0 → proxy-1) 지운다. 2: 후보라 지운다. 3: 프록시의 현재 대상이라 남긴다.
	// 4: 프록시가 그 인스턴스라 남긴다. 5: 이미 없다.
	if !slices.Equal(swept.Removed, []string{"liftoff-blog-2", "liftoff-blog-1"}) || !slices.Equal(swept.Absent, []string{"liftoff-blog-5"}) {
		t.Fatalf("sweep result = %+v", swept)
	}
	left := runtime.Containers()
	for _, name := range []string{"liftoff-blog-3", "liftoff-blog-4"} {
		if _, ok := left[name]; !ok {
			t.Fatalf("%s was removed; containers left: %v", name, left)
		}
	}
	for _, name := range []string{"liftoff-blog-1", "liftoff-blog-2"} {
		if _, ok := left[name]; ok {
			t.Fatalf("the candidate %s was not removed", name)
		}
	}
}

// sweep은 후보가 아닌 컨테이너를 앱의 것이어도 지우지 않는다. 서버가 끝난 것을 확인하지 않은 컨테이너는
// 진행 중인 작업이나 기록에 없는 것일 수 있다.
func TestSweepRemovesOnlyCandidates(t *testing.T) {
	runtime := &deploy.FakeRuntime{}
	for _, id := range []int64{1, 2, 3} {
		runtime.Start(context.Background(), deploy.ContainerSpec{Name: deploy.ContainerName("blog", id), AppID: 7, AppName: "blog"})
	}
	server := newFakeServer(true, command(t, "c-sweep", protocol.KindSweep, protocol.SweepPayload{AppID: 7, AppName: "blog", Remove: []string{"liftoff-blog-2"}}))
	runAgent(t, server, runtime, &fakeProxy{targets: []string{"other"}}, &deploy.FakeBuilder{}, 1)

	var swept protocol.SweepResult
	json.Unmarshal(server.results["c-sweep"].Result, &swept)
	left := runtime.Containers()
	if !slices.Equal(swept.Removed, []string{"liftoff-blog-2"}) || len(swept.Absent) != 0 {
		t.Fatalf("sweep result = %+v", swept)
	}
	for _, name := range []string{"liftoff-blog-1", "liftoff-blog-3"} {
		if _, ok := left[name]; !ok {
			t.Fatalf("%s was removed although it was not a candidate; containers left: %v", name, left)
		}
	}
	if _, ok := left["liftoff-blog-2"]; ok {
		t.Fatal("the candidate was not removed")
	}
}

// 요구 16: 허락을 받았더라도 물은 때부터 제한 시간이 지났으면 실행하지 않는다.
func TestAgentDoesNotStartAfterGrantWindow(t *testing.T) {
	server := newFakeServer(true, command(t, "c-start", protocol.KindStart, deploy.ContainerSpec{Name: "liftoff-blog-2", Image: "img"}))
	runtime, proxy := &deploy.FakeRuntime{}, &fakeProxy{}
	a := &Agent{
		Server: server, Builder: &deploy.FakeBuilder{}, Runtime: runtime, Proxy: proxy,
		InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		// 허락을 받은 직후에 제한 시간보다 오래 멈춘 것으로 만든다.
		Hold: func(ctx context.Context, point string) {
			if point == "granted" {
				time.Sleep(grantWindow + 200*time.Millisecond)
			}
		},
	}
	runUntil(t, a, server.done, 1, grantWindow+5*time.Second)
	if got := server.results["c-start"]; got.Outcome != protocol.OutcomeFailed || !strings.Contains(got.Reason, "not started") {
		t.Fatalf("result = %+v, want a failure saying it was not started", got)
	}
	if len(runtime.Containers()) != 0 {
		t.Fatalf("a container was started after the grant window: %v", runtime.Containers())
	}
}
