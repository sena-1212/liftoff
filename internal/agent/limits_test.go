package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

type pollRecorder struct {
	*fakeServer
	polls   chan protocol.PollRequest
	replies chan protocol.PollResponse
}

func (s *pollRecorder) Poll(ctx context.Context, req protocol.PollRequest) (protocol.PollResponse, error) {
	s.polls <- req
	select {
	case resp := <-s.replies:
		return resp, nil
	case <-ctx.Done():
		return protocol.PollResponse{}, ctx.Err()
	}
}

func TestPollCapacityAndCommandLimits(t *testing.T) {
	for _, mode := range []string{"release", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				server := &pollRecorder{
					fakeServer: newFakeServer(true),
					polls:      make(chan protocol.PollRequest, 8),
					replies:    make(chan protocol.PollResponse, 2),
				}
				release := make(chan struct{})
				builds := 0
				a := &Agent{
					Server: server, Builder: &deploy.FakeBuilder{}, Runtime: &deploy.FakeRuntime{},
					MaxCommands: 2, MaxBuilds: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
					Hold: func(ctx context.Context, point string) {
						switch point {
						case "build":
							builds++
						case "granted":
						default:
							return
						}
						select {
						case <-release:
						case <-ctx.Done():
						}
					},
				}
				finished := make(chan struct{})
				go func() { a.Run(ctx); close(finished) }()
				assertPoll := func(want protocol.Capacity, ids ...string) {
					t.Helper()
					synctest.Wait()
					select {
					case poll := <-server.polls:
						slices.Sort(poll.Running)
						if poll.Capacity == nil || *poll.Capacity != want || !slices.Equal(poll.Running, ids) {
							t.Fatalf("poll = %+v, capacity %v, want %v and running %v", poll, poll.Capacity, want, ids)
						}
					default:
						t.Fatal("missing poll")
					}
				}

				assertPoll(protocol.Capacity{Commands: 2, Builds: 1})
				server.replies <- protocol.PollResponse{Commands: []protocol.CommandMessage{
					command(t, "build-1", protocol.KindBuild, deploy.BuildRequest{}),
				}}
				assertPoll(protocol.Capacity{Commands: 1, Builds: 0}, "build-1")
				server.replies <- protocol.PollResponse{Commands: []protocol.CommandMessage{
					command(t, "build-2", protocol.KindBuild, deploy.BuildRequest{}),
					command(t, "start-1", protocol.KindStart, deploy.ContainerSpec{}),
				}}
				assertPoll(protocol.Capacity{}, "build-1", "build-2", "start-1")
				// build-1과 start-1만 허락을 받는다. 빌드 대기가 전체 자리를 잡았다면 start-1은 허락을 받지 못한다.
				if builds != 1 || len(server.grants) != 2 {
					t.Fatalf("started %d builds and asked for %d grants, want 1 and 2", builds, len(server.grants))
				}
				server.replies <- protocol.PollResponse{Commands: []protocol.CommandMessage{
					command(t, "start-2", protocol.KindStart, deploy.ContainerSpec{}),
				}}
				assertPoll(protocol.Capacity{}, "build-1", "build-2", "start-1", "start-2")
				if builds != 1 || len(server.grants) != 2 {
					t.Fatalf("queued commands executed: %d builds, %d grants", builds, len(server.grants))
				}

				if mode == "release" {
					close(release)
					synctest.Wait()
					if len(server.results) != 4 || builds != 2 || len(server.grants) != 4 {
						t.Fatalf("after releasing seats: results = %v, builds = %d, grants = %d", server.results, builds, len(server.grants))
					}
				}
				cancel()
				synctest.Wait()
				select {
				case <-finished:
				default:
					t.Fatal("agent did not stop after cancellation")
				}
				if mode == "cancel" && (builds != 1 || len(server.grants) != 2) {
					t.Fatalf("waiting commands ran after cancellation: %d builds, %d grants", builds, len(server.grants))
				}
			})
		})
	}
}

func TestDeniedBuildReleasesSlotsWithoutBuildingOrReporting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		server := &pollRecorder{
			fakeServer: newFakeServer(false),
			polls:      make(chan protocol.PollRequest, 4),
			replies:    make(chan protocol.PollResponse, 1),
		}
		builder := &deploy.FakeBuilder{}
		a := &Agent{Server: server, Builder: builder, MaxCommands: 1, MaxBuilds: 1,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		go a.Run(ctx)
		<-server.polls
		for _, id := range []string{"denied", "next"} {
			server.replies <- protocol.PollResponse{Commands: []protocol.CommandMessage{
				command(t, id, protocol.KindBuild, deploy.BuildRequest{}),
			}}
			<-server.polls
			synctest.Wait()
			if req := a.pollRequest(1, 1); *req.Capacity != (protocol.Capacity{Commands: 1, Builds: 1}) || len(req.Running) != 0 {
				t.Fatalf("command %s still holds slots: capacity = %+v, running = %v", id, req.Capacity, req.Running)
			}
		}
		if len(server.grants) != 2 || len(builder.Builds()) != 0 || len(server.results) != 0 {
			t.Fatalf("grants = %d, builds = %v, results = %v", len(server.grants), builder.Builds(), server.results)
		}
	})
}

func TestBuildCanFinishAfterGrantIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newFakeServer(true)
		builder := &deploy.FakeBuilder{}
		var points []string
		a := &Agent{Server: server, Builder: builder, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Hold: func(_ context.Context, point string) {
				points = append(points, point)
				if point == "build" {
					if len(server.grants) != 1 || len(builder.Builds()) != 0 {
						t.Fatal("build hold must run after the grant and before the builder")
					}
					// 작업 차례가 넘어가 새 요청을 거절하고 허락 제한 시간이 지나도 허락받은 빌드는 마쳐야 한다.
					server.granted = false
					time.Sleep(grantWindow + time.Second)
				}
			},
		}
		a.execute(t.Context(), command(t, "cmd", protocol.KindBuild, deploy.BuildRequest{}))
		if !slices.Equal(points, []string{"build"}) {
			t.Errorf("hold points = %v", points)
		}
		if len(server.grants) != 1 || len(builder.Builds()) != 1 || server.results["cmd"].Outcome != protocol.OutcomeOK {
			t.Fatalf("grants = %d, builds = %v, results = %v", len(server.grants), builder.Builds(), server.results)
		}
	})
}

// 허락받은 빌드를 붙잡은 채 에이전트가 멈추면 빌드하지 않고 확실한 실패로 보고한다(서버가 유실 판정까지 기다리지 않게).
func TestStoppedAfterBuildGrantReportsFailure(t *testing.T) {
	server := newFakeServer(true)
	builder := &deploy.FakeBuilder{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := &Agent{Server: server, Builder: builder, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Hold: func(_ context.Context, point string) {
			if point == "build" {
				cancel()
			}
		},
	}
	a.execute(ctx, command(t, "cmd", protocol.KindBuild, deploy.BuildRequest{}))
	if len(builder.Builds()) != 0 || server.results["cmd"].Outcome != protocol.OutcomeFailed {
		t.Fatalf("builds = %v, results = %v", builder.Builds(), server.results)
	}
}

type imagePrunerFunc func(context.Context, int64, string, []string) (func(context.Context) (protocol.PruneResult, error), error)

func (f imagePrunerFunc) PlanImagePrune(ctx context.Context, appID int64, name string, keep []string) (func(context.Context) (protocol.PruneResult, error), error) {
	return f(ctx, appID, name, keep)
}

func TestPruneGrant(t *testing.T) {
	for _, granted := range []bool{false, true} {
		server := newFakeServer(granted)
		app := protocol.PrunePayload{AppID: 42, AppName: "blog", Keep: []string{"sha256:keep"}}
		calls := 0
		a := &Agent{Server: server, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			ImagePruner: imagePrunerFunc(func(_ context.Context, id int64, name string, keep []string) (func(context.Context) (protocol.PruneResult, error), error) {
				if len(server.grants) != 0 {
					t.Error("prune candidates were planned after asking for permission")
				}
				if id != app.AppID || name != app.AppName || !slices.Equal(keep, app.Keep) {
					t.Errorf("wrong prune arguments: %d %s %v", id, name, keep)
				}
				return func(ctx context.Context) (protocol.PruneResult, error) {
					calls++
					if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > grantWindow {
						t.Error("prune context is missing the grant deadline")
					}
					return protocol.PruneResult{Removed: []string{"sha256:old"}}, nil
				}, nil
			}),
		}
		a.execute(t.Context(), command(t, "prune", protocol.KindPrune, app))
		if len(server.grants) != 1 {
			t.Fatalf("grants = %d, want 1", len(server.grants))
		}
		if !granted && (calls != 0 || len(server.results) != 0) {
			t.Fatalf("prune ran without grant: calls = %d, results = %v", calls, server.results)
		}
		if granted {
			if result := server.results["prune"]; calls != 1 || result.Outcome != protocol.OutcomeOK || !strings.Contains(string(result.Result), "sha256:old") {
				t.Fatalf("prune calls = %d, result = %+v", calls, result)
			}
		}
	}
}

func TestUnknownCommandAndUnavailablePrunerFail(t *testing.T) {
	for _, kind := range []string{"unrecognized", protocol.KindPrune} {
		server := newFakeServer(true)
		a := &Agent{Server: server, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		a.execute(t.Context(), command(t, "cmd", kind, protocol.PrunePayload{}))
		if result := server.results["cmd"]; result.Outcome != protocol.OutcomeFailed || len(server.grants) != 0 {
			t.Fatalf("%s: result = %+v, grants = %d", kind, result, len(server.grants))
		}
	}
}

type proxyNetworksFunc func(context.Context, string) error

func (f proxyNetworksFunc) EnsureProxyAttached(ctx context.Context, name string) error {
	return f(ctx, name)
}

func TestProxyNetworkFailureBeforeSwitchAndDuringObserve(t *testing.T) {
	var containers []string
	server := newFakeServer(true)
	proxy := &fakeProxy{targets: []string{"current"}}
	a := &Agent{Server: server, Proxy: proxy, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ProxyNetworks: proxyNetworksFunc(func(_ context.Context, name string) error {
			containers = append(containers, name)
			return errors.New("could not connect")
		}),
	}
	a.execute(t.Context(), command(t, "switch", protocol.KindSwitch, protocol.SwitchPayload{Container: "new"}))
	if result := server.results["switch"]; result.Outcome != protocol.OutcomeFailed || len(proxy.prepared) != 0 || len(server.grants) != 0 {
		t.Fatalf("switch result = %+v, prepares = %v, grants = %v", result, proxy.prepared, server.grants)
	}
	a.execute(t.Context(), command(t, "check", protocol.KindObserve, protocol.ObservePayload{EnsureNetworkFor: "current"}))
	a.execute(t.Context(), command(t, "settle", protocol.KindObserve, protocol.ObservePayload{}))
	if !slices.Equal(containers, []string{"new", "current"}) {
		t.Errorf("network calls = %v, want [new current]", containers)
	}
	check, settle := server.results["check"], server.results["settle"]
	if check.Outcome != protocol.OutcomeOK || !slices.Equal(check.Result, settle.Result) {
		t.Errorf("observe results differ: check = %+v, settle = %+v", check, settle)
	}
}
