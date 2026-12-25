package remote

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
)

// serveAPI는 fixture의 서버가 쓰는 큐로 HTTP API를 열고, 새로 등록한 머신 name의 에이전트가 쓸 클라이언트를 돌려준다.
func (f *runnerFixture) serveAPI(name string) (client *agent.HTTPServer, machine int64) {
	f.t.Helper()
	token, err := f.st.IssueMachineToken(f.t.Context(), name)
	if err != nil {
		f.t.Fatal(err)
	}
	if machine, err = f.st.MachineByToken(f.t.Context(), token); err != nil {
		f.t.Fatal(err)
	}
	srv := httptest.NewServer(api.New(f.st, f.agent.q, []byte("hook"), "operator", slog.New(slog.DiscardHandler)).Handler())
	f.t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	client = agent.NewHTTPServer(srv.URL, token)
	client.PollTimeout = asleep
	return client, machine
}

// gatedBuilder는 앱마다 finish가 닫힐 때까지 빌드하다가 실패한다.
type gatedBuilder struct {
	mu      sync.Mutex
	started []string
	finish  map[string]chan struct{}
}

func (b *gatedBuilder) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	b.mu.Lock()
	b.started = append(b.started, req.AppName)
	finish := b.finish[req.AppName]
	b.mu.Unlock()
	select {
	case <-finish:
	case <-ctx.Done():
	}
	return deploy.BuildResult{}, deploy.Failf("the test ended the build")
}

func (b *gatedBuilder) building(app string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(b.started, app)
}

// 기준 4: 빌드 자리가 하나인 에이전트의 빌드가 끝나면, 폴링이 붙잡혀 있어도 그 자리를 기다리던 배포의 빌드를 바로 시작한다.
func TestDeploymentWaitingForAgentSlotStartsWhenFreed(t *testing.T) {
	f, log := startSleepyRunner(t, func(r *Runner) { fixtureQueue(r).CommandSilence = 4 * asleep })
	client, machine := f.serveAPI("vm-1")
	builder := &gatedBuilder{finish: map[string]chan struct{}{"a": make(chan struct{}), "b": make(chan struct{})}}
	a := &agent.Agent{Server: client, Builder: builder, MaxCommands: 4, MaxBuilds: 1, PollWait: asleep, InstanceID: "agent-1", Log: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	on := &fakeAgent{machine: machine}
	first, second := f.appOn("a", on), f.appOn("b", on)
	f.push(first)
	f.eventually("the first build runs", func() bool { return builder.building("a") })
	f.push(second)
	seen := func() (at time.Time, builds int) {
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT agent_seen_at, free_builds FROM machines WHERE id = $1`, machine).Scan(&at, &builds); err != nil {
			t.Fatal(err)
		}
		return at, builds
	}
	f.waits(log, asleep/4, 1)
	before, builds := seen()
	time.Sleep(time.Second) // 붙잡히지 않은 에이전트라면 다시 묻는다
	if after, _ := seen(); !after.Equal(before) || builds != 0 || f.turnsStarted(second.ID) > 0 {
		t.Fatalf("seen at %s then %s with %d build slots, %d turns; want a held poll without slots and a waiting deployment", before, after, builds, f.turnsStarted(second.ID))
	}
	freed := time.Now()
	close(builder.finish["a"])
	f.within("the waiting build", freed, func() bool { return builder.building("b") })
	t.Logf("started %s after the slot was freed", time.Since(freed))
}

// 기준 8: 폴링이 붙잡힌 채 에이전트가 다시 시작해 그 폴링이 가져간 명령이 사라져도 배포는 성공한다.
// 실행 허락이 필요한 명령이면 사라진 것은 허락되지 않는다.
func TestDeploymentSurvivesAgentRestartWhilePollIsHeld(t *testing.T) {
	for _, kind := range []queue.CommandKind{queue.CommandBuild, queue.CommandStart, queue.CommandSwitch, queue.CommandObserve} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			f := startRunner(t, func(*Runner) {})
			client, machine := f.serveAPI("vm-1")
			fa := newFakeAgent(f.agent.q, machine)
			ctx, cancel := context.WithCancel(context.Background())
			var mu sync.Mutex
			var lost string
			var switched bool
			fa.poll = func(ctx context.Context, instance string, running []string, capacity *queue.Capacity) ([]queue.Command, error) {
				resp, err := client.Poll(ctx, protocol.PollRequest{InstanceID: instance, Running: running, Capacity: capacity, Wait: asleep})
				var cmds []queue.Command
				for _, c := range resp.Commands {
					cmds = append(cmds, queue.Command{ID: c.ID, Kind: queue.CommandKind(c.Kind), Payload: c.Payload})
				}
				return cmds, err
			}
			fa.dropResponse = func(cmd queue.Command) bool {
				mu.Lock()
				defer mu.Unlock()
				if cmd.Kind != kind || lost != "" || kind == queue.CommandObserve && !switched {
					return false
				}
				var held bool
				if err := f.st.Pool().QueryRow(ctx, `SELECT c.created_at > m.agent_seen_at FROM commands c JOIN machines m ON m.id = c.machine_id WHERE c.id = $1`, cmd.ID).Scan(&held); err != nil || !held {
					t.Errorf("the %s command was created before the poll that brought it (%v), want it created while the poll was held", kind, err)
				}
				lost = cmd.ID
				fa.restarts.Add(1)
				fa.set(func(fa *fakeAgent) { fa.running = map[string]bool{} })
				return true
			}
			fa.host = &fakeHost{calls: map[string]*fakeCall{}, call: func(queue.Command) callEnd {
				mu.Lock()
				defer mu.Unlock()
				if switched = true; kind == queue.CommandObserve {
					return callDiedSwitched // 전환이 됐는지 조회하게 된다
				}
				return ""
			}}
			// 명령을 받은 뒤의 폴링이 붙잡힌 다음에 결과를 알려, 다음 명령이 붙잡힌 폴링으로 가게 한다.
			fa.afterGrant = func(cmd queue.Command) {
				for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) {
					var polled bool
					err := f.st.Pool().QueryRow(ctx, `SELECT m.agent_seen_at > c.delivered_at FROM commands c JOIN machines m ON m.id = c.machine_id WHERE c.id = $1`, cmd.ID).Scan(&polled)
					if polled || ctx.Err() != nil {
						return
					}
					if err != nil || time.Now().After(deadline) {
						t.Errorf("the agent did not poll again after the %s command: %v", cmd.Kind, err)
						return
					}
				}
			}
			done := make(chan struct{})
			go func() { defer close(done); fa.loop(ctx, t) }()
			t.Cleanup(func() { cancel(); <-done })

			app := f.appOn("blog", fa)
			f.eventually("the agent polls", func() bool {
				var seen bool
				err := f.st.Pool().QueryRow(t.Context(), `SELECT agent_seen_at IS NOT NULL FROM machines WHERE id = $1`, machine).Scan(&seen)
				return err == nil && seen
			})
			id := f.push(app)
			f.eventually("the deployment ends", func() bool { s := f.status(id); return s != "queued" && s != "running" && s != "verifying" })
			if s := f.status(id); s != "succeeded" {
				t.Fatalf("the deployment %s, want succeeded: %+v", s, f.deployment(id))
			}
			mu.Lock()
			defer mu.Unlock()
			if lost == "" {
				t.Fatalf("no %s command was lost", kind)
			}
			var granted bool
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT granted_at IS NOT NULL FROM commands WHERE id = $1`, lost).Scan(&granted); err != nil {
				t.Fatal(err)
			}
			if granted {
				t.Errorf("the lost %s command was granted", kind)
			}
			fa.mu.Lock()
			defer fa.mu.Unlock()
			if len(fa.host.broken) > 0 {
				t.Error(fa.host.broken)
			}
		})
	}
}
