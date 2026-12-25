package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// EnvServer는 명령의 배포가 고정한 환경 변수를 주는 서버다.
type EnvServer interface {
	Env(ctx context.Context, commandID string, req protocol.EnvRequest) (protocol.EnvResponse, error)
}

// errWorkNotRunning은 서버가 그 명령을 진행 중으로 보지 않는다는 뜻이다. 다른 서버가 배포를 이어받았을 수 있다.
var errWorkNotRunning = deploy.Failf("the server no longer runs this deployment work").WithCode(deploy.Liftoff)

// env는 명령의 환경 변수를 받는다. 시도 횟수와 시간은 sourceCredential과 같다.
// 끝내 받지 못하면 변수가 없는 것으로 보지 않고 Liftoff의 문제로 실패한다. ctx가 끝나 멈췄으면 일반 오류다.
func (a *Agent) env(ctx context.Context, commandID string) ([]deploy.EnvVar, error) {
	fail := func(format string, args ...any) ([]deploy.EnvVar, error) {
		return nil, deploy.Failf(format, args...).WithCode(deploy.Liftoff)
	}
	server, ok := a.Server.(EnvServer)
	if !ok {
		return fail("this agent cannot receive the environment variables")
	}
	limit, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	for attempt := range sourceAttempts {
		resp, err := server.Env(limit, commandID, protocol.EnvRequest{InstanceID: a.InstanceID})
		if err == nil {
			if len(resp.Vars) == 0 {
				return fail("the server returned no environment variables")
			}
			return resp.Vars, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("environment variables interrupted: %w", ctx.Err())
		}
		if errorCode(err) == protocol.CodeCommandNotRunning {
			return nil, errWorkNotRunning
		}
		// 서버를 되돌리는 중이면 이 경로를 모르는 이전 서버가 답할 수 있다.
		unknownPath := statusOf(err) == http.StatusNotFound && errorCode(err) == ""
		if !unknownPath && !retryable(err) && limit.Err() == nil {
			return fail("the server refused the environment variables (status %d)", statusOf(err))
		}
		a.Log.Warn("could not get the environment variables", "command", commandID, "attempt", attempt+1, "error", err)
		delay := 2 * time.Second << attempt
		var response *responseError
		if errors.As(err, &response) {
			delay = max(delay, response.retryAfter)
		}
		if deadline, _ := limit.Deadline(); attempt == sourceAttempts-1 || time.Until(deadline) <= delay {
			break
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("environment variables interrupted: %w", ctx.Err())
		case <-time.After(delay):
		}
	}
	return fail("could not get the environment variables from the server")
}
