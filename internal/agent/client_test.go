package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

func TestAgentRetriesPollAfterHTTPTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstCanceled := make(chan struct{})
	retried := make(chan struct{})
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/agent/v1/poll" {
			t.Errorf("unexpected request: %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch polls.Add(1) {
		case 1:
			// 헤더만 보내고 본문이 멈춘 경우도 폴링 기한 안에 끊어야 한다.
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-req.Context().Done()
			close(firstCanceled)
		case 2:
			fmt.Fprint(w, `{"commands":[]}`)
			close(retried)
		default:
			fmt.Fprint(w, `{"commands":[]}`)
		}
	}))
	defer server.Close()
	client := NewHTTPServer(server.URL, "")
	client.PollTimeout = 300 * time.Millisecond
	a := &Agent{Server: client, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stopped := make(chan struct{})
	go func() {
		a.Run(ctx)
		close(stopped)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	for _, event := range []struct {
		done <-chan struct{}
		name string
	}{{firstCanceled, "first poll cancellation"}, {retried, "next poll"}} {
		select {
		case <-event.done:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", event.name)
		}
	}
}

const stalledRequest = -1

// 결과만 실제 HTTP 클라이언트로 보내고 전송 계층에서 응답을 차례로 돌려준다.
type resultServer struct {
	*pollRecorder
	client   *HTTPServer
	statuses []int
	attempts int
}

func (s *resultServer) Result(ctx context.Context, id string, req protocol.ResultRequest) error {
	return s.client.Result(ctx, id, req)
}

func (s *resultServer) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	status := s.statuses[min(s.attempts, len(s.statuses)-1)]
	s.attempts++
	switch status {
	case stalledRequest:
		<-req.Context().Done()
		return nil, req.Context().Err()
	case 0:
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: status, Body: http.NoBody}, nil
}

func TestAgentResultRetries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses []int
		shutdown bool
		want     int // 0이면 기한까지 일시적 오류가 계속된다.
	}{
		{"bad request", []int{400}, false, 1},
		{"payload too large", []int{413}, false, 1},
		{"outage beyond 30s", []int{stalledRequest, stalledRequest, stalledRequest, 200}, false, 4},
		{"first request stalls", []int{stalledRequest, 200}, false, 2},
		{"transient failures", []int{0, 408, 429, 503, 200}, false, 5},
		{"shutdown recovers", []int{503, 200}, true, 2},
		{"shutdown times out", []int{500}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				server := &resultServer{
					pollRecorder: &pollRecorder{
						fakeServer: newFakeServer(true),
						polls:      make(chan protocol.PollRequest, 1),
						replies:    make(chan protocol.PollResponse, 1),
					},
					client:   NewHTTPServer("http://agent.test", "token"),
					statuses: tc.statuses,
				}
				server.client.Client.Transport = server
				builder := &deploytest.FakeBuilder{}
				a := &Agent{Server: server, Builder: builder, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
				stopped := make(chan struct{})
				go func() { defer close(stopped); a.Run(ctx) }()
				<-server.polls
				cmd := command(t, "build", protocol.KindBuild, deploy.BuildRequest{CommitSHA: "abc"})
				poll := func(commands ...protocol.CommandMessage) protocol.PollRequest {
					server.replies <- protocol.PollResponse{Commands: commands}
					return <-server.polls
				}
				started := time.Now()
				poll(cmd)
				synctest.Wait()
				if tc.shutdown {
					cancel()
					select {
					case <-stopped:
					case <-time.After(31 * time.Second):
						t.Fatal("shutdown blocked by result retries")
					}
				} else {
					// 다시 받은 ID는 실행하지 않는다. 종료된 보고는 다음 요청부터 사라져야 한다.
					req := poll(cmd)
					if tc.want == 1 && len(req.Running) != 0 {
						t.Fatalf("still reporting after permanent rejection: %v", req.Running)
					}
					if tc.want != 1 && !slices.Equal(req.Running, []string{cmd.ID}) {
						t.Fatalf("missing ACK while retrying: %v", req.Running)
					}
					for len(req.Running) > 0 && time.Since(started) < time.Minute {
						req = poll()
					}
					if len(req.Running) != 0 {
						t.Fatalf("still reporting %v", req.Running)
					}
					poll(cmd)
					synctest.Wait()
				}
				elapsed := time.Since(started)
				if tc.want == 0 {
					// 다시 보내 보되, 멈추는 에이전트를 붙잡지 않도록 보고 한도(30초) 안에 그만둔다.
					if server.attempts < 2 || elapsed > 31*time.Second {
						t.Fatalf("persistent error: %d attempts over %s, want retries that stop within the report limit", server.attempts, elapsed)
					}
				} else if server.attempts != tc.want {
					t.Fatalf("sent %d results, want %d", server.attempts, tc.want)
				}
				if got := len(builder.Builds()); got != 1 {
					t.Fatalf("executed %d times, want once", got)
				}
			})
		})
	}
}
