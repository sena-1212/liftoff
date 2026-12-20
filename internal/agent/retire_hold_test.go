//go:build liftoff_test

package agent

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/protocol"
)

// 허락 응답 뒤 실행 지점까지 grantWindow를 넘기면 아무것도 지우지 않고 실패로 답한다. 중단 지점(Hold)은 시험 빌드에만 있다.
func TestRetireAfterGrantWindowDoesNothing(t *testing.T) {
	payload := protocol.RetirePayload{AppID: 7, AppName: "blog", RemoveImages: true}
	synctest.Test(t, func(t *testing.T) {
		runtime, proxy := retireMachine()
		server := newFakeServer(true)
		a := retireAgent(server, runtime, proxy)
		a.Hold = func(ctx context.Context, point string) {
			if point == "granted" {
				time.Sleep(grantWindow + time.Second)
			}
		}
		a.execute(t.Context(), command(t, "retire", protocol.KindRetire, payload))
		if got := server.results["retire"]; got.Outcome != protocol.OutcomeFailed {
			t.Fatalf("late retire = %+v, want a definite failure", got)
		}
		retireUntouched(t, runtime, proxy)
	})
}
