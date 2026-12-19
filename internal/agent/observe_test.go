package agent

import (
	"context"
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

// blindProxy는 전환을 시작한 뒤의 조회를 observe가 정하는 프록시다. observe는 전환을 시작한 때부터 흐른 시간을 받는다.
type blindProxy struct {
	*fakeProxy
	start   time.Time
	observe func(ctx context.Context, elapsed time.Duration) (deploy.SwitchObservation, error)
}

func (p blindProxy) Observe(ctx context.Context, callID, handle, appName string) (deploy.SwitchObservation, error) {
	return p.observe(ctx, time.Since(p.start))
}

// switchDeadlineFor는 판정 기한의 길이를 명세의 네 항으로 직접 더한다(허락 제한 시간 10초, 헬스체크 대기 시간,
// 드레인 시간, 여유 10초). 구현의 식에서 한 항이 빠지면 시험이 실패하도록 구현의 함수를 쓰지 않는다.
func switchDeadlineFor(p *fakeProxy) time.Duration {
	deployTimeout, drainTimeout := p.Timeouts()
	return 10*time.Second + deployTimeout + drainTimeout + 10*time.Second
}

var (
	failingObserve = func(ctx context.Context, _ time.Duration) (deploy.SwitchObservation, error) {
		return deploy.SwitchObservation{}, errors.New("docker unreachable")
	}
	switchedObserve = func(ctx context.Context, _ time.Duration) (deploy.SwitchObservation, error) {
		return deploy.SwitchObservation{Call: deploy.CallSucceeded, ProxyInstance: "proxy-1", TargetKnown: true, Targets: []string{"liftoff-blog-2"}}, nil
	}
)

// recoversAt은 전환을 시작한 뒤 at이 지나기 전까지는 조회가 실패하고, 그 뒤로는 전환된 결과를 돌려준다.
func recoversAt(at time.Duration) func(context.Context, time.Duration) (deploy.SwitchObservation, error) {
	return func(ctx context.Context, elapsed time.Duration) (deploy.SwitchObservation, error) {
		if elapsed < at {
			return failingObserve(ctx, elapsed)
		}
		return switchedObserve(ctx, elapsed)
	}
}

// 전환을 시작한 뒤 조회 결과를 얻지 못하면(오류든 무응답이든) 판정 기한 전에는 결과를 보내지 않고, 기한 뒤에
// 결과 불명을 한 번 보낸다. 기한 직전에 조회가 복구되면 그 결과를 한 번, 직후에 복구되면 결과 불명만 한 번 보낸다.
func TestSwitchReportsUnknownWhenNoObservationByDeadline(t *testing.T) {
	limit := switchDeadlineFor(&fakeProxy{})
	cases := []struct {
		name        string
		observe     func(context.Context, time.Duration) (deploy.SwitchObservation, error)
		wantOutcome string
	}{
		{"observe fails", failingObserve, protocol.OutcomeUnknown},
		{"target unknown", func(ctx context.Context, _ time.Duration) (deploy.SwitchObservation, error) {
			return deploy.SwitchObservation{Call: deploy.CallRunning, ProxyInstance: "proxy-1"}, nil
		}, protocol.OutcomeUnknown},
		{"observe never returns", func(ctx context.Context, _ time.Duration) (deploy.SwitchObservation, error) {
			<-ctx.Done()
			return deploy.SwitchObservation{}, ctx.Err()
		}, protocol.OutcomeUnknown},
		{"recovers just before the deadline", recoversAt(limit - time.Second), protocol.OutcomeOK},
		{"recovers just after the deadline", recoversAt(limit + 500*time.Millisecond), protocol.OutcomeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				req := protocol.SwitchPayload{AppName: "blog", Container: "liftoff-blog-2", Port: 80, HealthPath: "/up", Host: "blog.localhost"}
				server := newFakeServer(true, command(t, "c-switch", protocol.KindSwitch, req))
				proxy := blindProxy{fakeProxy: &fakeProxy{targets: []string{"liftoff-blog-1"}}, start: time.Now(), observe: tc.observe}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel() // 시험이 중간에 멈춰도 에이전트가 끝나야 synctest.Test가 돌아온다
				a := &Agent{
					Server: server, Builder: &deploytest.FakeBuilder{}, Runtime: &deploytest.FakeRuntime{}, Proxy: proxy,
					InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				}
				finished := make(chan struct{})
				go func() { a.Run(ctx); close(finished) }()

				time.Sleep(limit - 2*time.Second)
				synctest.Wait()
				if n := len(server.done); n != 0 {
					t.Fatalf("%d results well before the deadline, want none", n)
				}
				time.Sleep(5 * time.Second)
				synctest.Wait()
				// 에이전트를 멈추기 전에 본다. 멈추면 중단된 전환도 결과 불명으로 보고된다.
				n := len(server.done)
				cancel()
				<-finished

				if n != 1 {
					t.Fatalf("%d results around the deadline, want one", n)
				}
				if got := server.results["c-switch"]; got.Outcome != tc.wantOutcome {
					t.Fatalf("switch result = %+v, want outcome %s", got, tc.wantOutcome)
				}
			})
		})
	}
}
