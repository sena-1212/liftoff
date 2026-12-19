//go:build liftoff_test

package agent

import (
	"context"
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

// 허락받은 빌드를 붙잡은 채 에이전트가 멈추면 빌드하지 않고 확실한 실패로 보고한다(서버가 유실 판정까지 기다리지 않게).
func TestStoppedAfterBuildGrantReportsFailure(t *testing.T) {
	server := newFakeServer(true)
	builder := &deploytest.FakeBuilder{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := &Agent{Server: server, Builder: builder, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		testHooks: testHooks{Hold: func(_ context.Context, point string) {
			if point == "build" {
				cancel()
			}
		}},
	}
	a.execute(ctx, command(t, "cmd", protocol.KindBuild, deploy.BuildRequest{}))
	if len(builder.Builds()) != 0 || server.results["cmd"].Outcome != protocol.OutcomeFailed {
		t.Fatalf("builds = %v, results = %v", builder.Builds(), server.results)
	}
}

func TestBuildCanFinishAfterGrantIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newFakeServer(true)
		builder := &deploytest.FakeBuilder{}
		var points []string
		a := &Agent{Server: server, Builder: builder, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			testHooks: testHooks{Hold: func(_ context.Context, point string) {
				points = append(points, point)
				if point == "build" {
					if len(server.grants) != 1 || len(builder.Builds()) != 0 {
						t.Fatal("build hold must run after the grant and before the builder")
					}
					// 작업 차례가 넘어가 새 요청을 거절하고 허락 제한 시간이 지나도 허락받은 빌드는 마쳐야 한다.
					server.granted = false
					time.Sleep(grantWindow + time.Second)
				}
			}},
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
					Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: &deploytest.FakeRuntime{},
					MaxCommands: 2, MaxBuilds: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
					testHooks: testHooks{Hold: func(ctx context.Context, point string) {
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
					}},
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

// 요구 16: 허락을 받았더라도 물은 때부터 제한 시간이 지났으면 실행하지 않는다.
func TestAgentDoesNotStartAfterGrantWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newFakeServer(true, command(t, "c-start", protocol.KindStart, deploy.ContainerSpec{Name: "liftoff-blog-2", Image: "img"}))
		runtime, proxy := &deploytest.FakeRuntime{}, &fakeProxy{}
		a := &Agent{
			Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Proxy: proxy,
			InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			// 허락을 받은 직후에 제한 시간보다 오래 멈춘 것으로 만든다.
			testHooks: testHooks{Hold: func(ctx context.Context, point string) {
				if point == "granted" {
					time.Sleep(grantWindow + 200*time.Millisecond)
				}
			}},
		}
		runUntil(t, a, server.done, 1, grantWindow+5*time.Second)
		if got := server.results["c-start"]; got.Outcome != protocol.OutcomeFailed || !strings.Contains(got.Reason, "not started") {
			t.Fatalf("result = %+v, want a failure saying it was not started", got)
		}
		if len(runtime.Containers()) != 0 {
			t.Fatalf("a container was started after the grant window: %v", runtime.Containers())
		}
	})
}
