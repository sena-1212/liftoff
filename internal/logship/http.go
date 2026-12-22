package logship

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sena-1212/liftoff/internal/protocol"
)

// httpSender는 외부 빌더의 로그 API(POST <url>/logs?stage&seq&end, 빌드 시도의 토큰)로 조각을 보낸다.
type httpSender struct {
	url, token string
	client     *http.Client
}

// statusError는 로그 API가 200이 아닌 상태로 답한 것이다.
type statusError struct{ status int }

func (e *statusError) Error() string { return fmt.Sprintf("build log API answered %d", e.status) }

func (h httpSender) Send(ctx context.Context, c protocol.LogChunk) (bool, error) {
	q := url.Values{"stage": {string(c.Stage)}, "seq": {strconv.FormatInt(c.Seq, 10)}, "end": {strconv.FormatBool(c.End)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url+"/logs?"+q.Encode(), bytes.NewReader(c.Body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := h.client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		// 토큰이 만료됐거나 무효다. 뒤의 조각도 받지 않는다.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return false, nil
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return false, &statusError{resp.StatusCode}
	}
	var out protocol.LogResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out); err != nil {
		return false, err
	}
	return out.Accepted, nil
}

// httpRetryable은 에이전트와 같은 기준이다: 네트워크 오류와 408·429·5xx.
func httpRetryable(err error) bool {
	var status *statusError
	if errors.As(err, &status) {
		return status.status == http.StatusRequestTimeout || status.status == http.StatusTooManyRequests || status.status/100 == 5
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func httpNotFound(err error) bool {
	var status *statusError
	return errors.As(err, &status) && status.status == http.StatusNotFound
}
