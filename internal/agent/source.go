package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// SourceServer는 빌드의 소스를 받을 저장소 자격 증명을 주는 서버다.
type SourceServer interface {
	SourceCredential(ctx context.Context, commandID string, req protocol.SourceCredentialRequest) (protocol.SourceCredentialResponse, error)
}

// 자격 증명 요청의 시도 횟수와 합친 시간이다. build.sh의 get_source_credential과 같다. 서버가 GitHub를 기다리는 시간보다 한 번의
// 요청을 길게 둔다.
const (
	sourceAttempts = 5
	sourceTimeout  = 2 * time.Minute
)

// sourceCredential은 명령의 저장소 자격 증명을 받는다. 일시 오류는 다시 시도하고, 끝내 받지 못한 까닭을 실패 사유로 돌려준다.
// 이 경로를 모르는 서버(이전 버전으로 되돌린 서버)면 빈 값이라 인증 없이 받는다.
func (a *Agent) sourceCredential(ctx context.Context, server SourceServer, commandID string) (string, error) {
	limit, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	var last error
	for attempt := range sourceAttempts {
		resp, err := server.SourceCredential(limit, commandID, protocol.SourceCredentialRequest{InstanceID: a.InstanceID})
		if err == nil {
			if resp.Token == "" {
				return "", deploy.Failf("the server returned no repository credential")
			}
			return resp.Token, nil
		}
		if ctx.Err() != nil {
			return "", fmt.Errorf("repository credential interrupted: %w", ctx.Err())
		}
		code := errorCode(err)
		switch {
		case code == protocol.CodeAccessLost:
			return "", deploy.Failf("repository access lost").WithCode(deploy.AccessLost)
		case statusOf(err) == http.StatusNotFound && code == "":
			return "", nil
		case !retryable(err) && limit.Err() == nil:
			// 응답 본문은 사유에 넣지 않는다.
			return "", deploy.Failf("the server refused the repository credential (status %d)", statusOf(err))
		}
		if limit.Err() == nil || last == nil {
			last = err
		}
		a.Log.Warn("could not get the repository credential", "command", commandID, "attempt", attempt+1, "error", err)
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
			return "", fmt.Errorf("repository credential interrupted: %w", ctx.Err())
		case <-time.After(delay):
		}
	}
	if errorCode(last) == protocol.CodeGitHubUnavailable {
		return "", deploy.Failf("could not get the repository credential from GitHub").WithCode(deploy.GitHubUnavailable)
	}
	return "", deploy.Failf("could not get the repository credential from the server")
}

// errorCode는 서버의 오류 응답에 든 error.code다. JSON 오류가 아니면 ""다.
func errorCode(err error) string {
	var response *responseError
	if !errors.As(err, &response) {
		return ""
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(response.body), &body) != nil {
		return ""
	}
	return body.Error.Code
}
