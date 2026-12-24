package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// unreadyProxy는 재시작 중이라 전환을 준비하지 못하거나 자신을 알리지 못하는 프록시다.
type unreadyProxy struct {
	*fakeProxy
	prepare, instance error
}

func (p unreadyProxy) PrepareSwitch(ctx context.Context, callID string, req deploy.SwitchRequest) (string, error) {
	if p.prepare != nil {
		return "", p.prepare
	}
	return p.fakeProxy.PrepareSwitch(ctx, callID, req)
}

func (p unreadyProxy) Instance(ctx context.Context) (string, error) {
	return "proxy-1", p.instance
}

// slowGrantServer는 허락 제한 시간이 지난 뒤에야 허락한다.
type slowGrantServer struct{ *fakeServer }

func (s slowGrantServer) Grant(ctx context.Context, id string, req protocol.GrantRequest) (protocol.GrantResponse, error) {
	time.Sleep(grantWindow + 200*time.Millisecond)
	return s.fakeServer.Grant(context.WithoutCancel(ctx), id, req)
}

// 기준 7: 중단 때문에 실행·전환을 시작하지 못했으면 그렇게 알리고, 그 밖의 실패에는 붙이지 않는다.
func TestAgentReportsInterruptedWork(t *testing.T) {
	const image = "registry.example/blog@sha256:abc"
	start := func(t *testing.T) protocol.CommandMessage {
		return command(t, "cmd", protocol.KindStart, deploy.ContainerSpec{Name: "blog", Image: image})
	}
	traffic := func(t *testing.T) protocol.CommandMessage {
		return command(t, "cmd", protocol.KindSwitch, protocol.SwitchPayload{Container: "blog"})
	}
	unreachable := func(a *Agent, _ context.CancelFunc) {
		s := newFakeServer(true)
		s.grantErr = errors.New("connection refused")
		a.Server = s
	}
	late := func(a *Agent, _ context.CancelFunc) { a.Server = slowGrantServer{a.Server.(*fakeServer)} }
	for _, tt := range []struct {
		name  string
		cmd   func(*testing.T) protocol.CommandMessage
		setup func(a *Agent, stop context.CancelFunc)
		want  bool
	}{
		{"stopped while pulling the image", start, func(a *Agent, stop context.CancelFunc) {
			a.ImagePuller = imagePullFunc(func(ctx context.Context, _ string) error {
				stop()
				<-ctx.Done()
				return ctx.Err()
			})
		}, true},
		{"start: the server cannot be asked", start, unreachable, true},
		{"start: granted too late", start, late, true},
		{"switch: the server cannot be asked", traffic, unreachable, true},
		{"switch: granted too late", traffic, late, true},
		{"switch: the proxy cannot join the app network", traffic, func(a *Agent, _ context.CancelFunc) {
			a.ProxyNetworks = proxyNetworksFunc(func(context.Context, string) error { return errors.New("no such container: proxy") })
		}, true},
		{"switch: the proxy is restarting", traffic, func(a *Agent, _ context.CancelFunc) {
			a.Proxy = unreadyProxy{fakeProxy: &fakeProxy{}, prepare: errors.New("container is restarting")}
		}, true},
		{"switch: the proxy does not answer", traffic, func(a *Agent, _ context.CancelFunc) {
			a.Proxy = unreadyProxy{fakeProxy: &fakeProxy{}, instance: errors.New("container is not running")}
		}, true},
		{"the image cannot be pulled", start, func(a *Agent, _ context.CancelFunc) {
			a.ImagePuller = imagePullFunc(func(context.Context, string) error { return errors.New("registry unavailable") })
		}, false},
		{"the image does not exist", start, func(a *Agent, _ context.CancelFunc) {
			a.ImagePuller = imagePullFunc(func(context.Context, string) error { return ErrImageMissing })
		}, false},
		{"the container cannot start", start, func(a *Agent, _ context.CancelFunc) {
			a.Runtime = &deploytest.FakeRuntime{StartErr: deploy.Failf("no start command specified").WithCode(deploy.StartFailed)}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				a := &Agent{Server: newFakeServer(true), Runtime: &deploytest.FakeRuntime{}, Proxy: &fakeProxy{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
				tt.setup(a, stop)
				a.execute(ctx, tt.cmd(t))
				server, ok := a.Server.(*fakeServer)
				if !ok {
					server = a.Server.(slowGrantServer).fakeServer
				}
				got := server.results["cmd"]
				var result protocol.Interruption
				if len(got.Result) > 0 {
					if err := json.Unmarshal(got.Result, &result); err != nil {
						t.Fatal(err)
					}
				}
				if got.Outcome != protocol.OutcomeFailed || result.Interrupted != tt.want {
					t.Fatalf("result = %+v (%s), want a failure with interrupted %v", got, got.Result, tt.want)
				}
			})
		})
	}
}
