package agent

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
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/protocol"
)

// HTTPServer는 서버 API를 HTTP로 부른다. 에이전트는 수신 포트를 열지 않는다.
type HTTPServer struct {
	BaseURL     string
	Token       string
	Client      *http.Client
	PollTimeout time.Duration
}

// NewHTTPServer는 baseURL의 서버를 부르는 클라이언트를 만든다.
func NewHTTPServer(baseURL, token string) *HTTPServer {
	return &HTTPServer{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		Token:       token,
		Client:      &http.Client{Timeout: 30 * time.Second},
		PollTimeout: defaultPollTimeout,
	}
}

// 폴링 한 번이 멈춰도 서버의 유실 판정(20초) 전에 다시 보고할 수 있어야 한다.
const defaultPollTimeout = 10 * time.Second

var _ Server = (*HTTPServer)(nil)

func (s *HTTPServer) Poll(ctx context.Context, req protocol.PollRequest) (protocol.PollResponse, error) {
	timeout := s.PollTimeout
	if timeout <= 0 {
		timeout = defaultPollTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var resp protocol.PollResponse
	err := s.post(ctx, "/agent/v1/poll", req, &resp)
	return resp, err
}

// Report는 상태 보고를 보낸다. 서버가 받는 크기를 넘으면 보내지 않고 ErrReportTooLarge다.
func (s *HTTPServer) Report(ctx context.Context, report protocol.StateReport) error {
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if len(body) > protocol.MaxRequestBody {
		return fmt.Errorf("%w: %d bytes", ErrReportTooLarge, len(body))
	}
	err = s.post(ctx, "/agent/v1/state", json.RawMessage(body), nil)
	var response *responseError
	if errors.As(err, &response) && response.status == http.StatusNotFound {
		return nil // 이전 서버에는 이 API가 없다. 그 서버는 앱마다 점검한다.
	}
	return err
}

func (s *HTTPServer) Grant(ctx context.Context, commandID string, req protocol.GrantRequest) (protocol.GrantResponse, error) {
	var resp protocol.GrantResponse
	err := s.post(ctx, "/agent/v1/commands/"+url.PathEscape(commandID)+"/grant", req, &resp)
	return resp, err
}

func (s *HTTPServer) Result(ctx context.Context, commandID string, req protocol.ResultRequest) error {
	return s.post(ctx, "/agent/v1/commands/"+url.PathEscape(commandID)+"/result", req, nil)
}

// SourceCredential은 빌드 명령의 저장소 자격 증명을 요청한다.
func (s *HTTPServer) SourceCredential(ctx context.Context, commandID string, req protocol.SourceCredentialRequest) (protocol.SourceCredentialResponse, error) {
	var resp protocol.SourceCredentialResponse
	err := s.post(ctx, "/agent/v1/commands/"+url.PathEscape(commandID)+"/source-credential", req, &resp)
	return resp, err
}

// Env는 명령의 배포가 고정한 환경 변수를 요청한다.
func (s *HTTPServer) Env(ctx context.Context, commandID string, req protocol.EnvRequest) (protocol.EnvResponse, error) {
	var resp protocol.EnvResponse
	err := s.post(ctx, "/agent/v1/commands/"+url.PathEscape(commandID)+"/env", req, &resp)
	return resp, err
}

// BuildLog는 빌드 로그 조각 하나를 텍스트 본문으로 보낸다.
func (s *HTTPServer) BuildLog(ctx context.Context, commandID string, c protocol.LogChunk) (bool, error) {
	query := url.Values{"stage": {string(c.Stage)}, "seq": {strconv.FormatInt(c.Seq, 10)}}
	if c.End {
		query.Set("end", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.BaseURL+"/agent/v1/commands/"+url.PathEscape(commandID)+"/logs?"+query.Encode(), bytes.NewReader(c.Body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	var resp protocol.LogResponse
	err = s.do(req, &resp)
	return resp.Accepted, err
}

type responseError struct {
	status     int
	body       string
	retryAfter time.Duration // 서버가 정한 다시 요청할 때까지의 시간. 없으면 0
}

func (e *responseError) Error() string {
	return fmt.Sprintf("server answered %d: %s", e.status, e.body)
}

func retryable(err error) bool {
	var response *responseError
	if errors.As(err, &response) {
		return response.status == http.StatusRequestTimeout || response.status == http.StatusTooManyRequests || response.status/100 == 5
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (s *HTTPServer) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return s.do(req, out)
}

func (s *HTTPServer) do(req *http.Request, out any) error {
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		seconds, _ := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 32)
		return &responseError{status: resp.StatusCode, body: strings.TrimSpace(string(data)), retryAfter: time.Duration(max(seconds, 0)) * time.Second}
	}
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
