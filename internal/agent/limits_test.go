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
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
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

// next는 앞서 온 폴링을 버리고 resp로 답한 뒤, 그다음에 온 폴링을 돌려준다. 자리가 나면 답을 받기 전에도 다시 물어서 폴링이 더 있을 수 있다.
func (s *pollRecorder) next(resp protocol.PollResponse) protocol.PollRequest {
	synctest.Wait()
	for len(s.polls) > 0 {
		<-s.polls
	}
	s.replies <- resp
	return <-s.polls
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
		builder := &deploytest.FakeBuilder{}
		a := &Agent{Server: server, Builder: builder, MaxCommands: 1, MaxBuilds: 1,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		go a.Run(ctx)
		<-server.polls
		for _, id := range []string{"denied", "next"} {
			server.next(protocol.PollResponse{Commands: []protocol.CommandMessage{
				command(t, id, protocol.KindBuild, deploy.BuildRequest{}),
			}})
			// 처리가 끝난 뒤에 보낸 다음 폴링이 알리는 자리를 본다.
			if req := server.next(protocol.PollResponse{}); req.Capacity == nil || *req.Capacity != (protocol.Capacity{Commands: 1, Builds: 1}) || len(req.Running) != 0 {
				t.Fatalf("command %s still holds slots: capacity = %+v, running = %v", id, req.Capacity, req.Running)
			}
		}
		if len(server.grants) != 2 || len(builder.Builds()) != 0 || len(server.results) != 0 {
			t.Fatalf("grants = %d, builds = %v, results = %v", len(server.grants), builder.Builds(), server.results)
		}
	})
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
