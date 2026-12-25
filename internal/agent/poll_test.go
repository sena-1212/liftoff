package agent

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// pollServer는 n번째 폴링에 answer(n)으로 답하고, 폴링이 온 시각과 내용을 적는다.
type pollServer struct {
	*fakeServer
	answer func(ctx context.Context, n int) (protocol.PollResponse, error)
	mu     sync.Mutex
	sent   []time.Time
	reqs   []protocol.PollRequest
}

func (s *pollServer) Poll(ctx context.Context, req protocol.PollRequest) (protocol.PollResponse, error) {
	s.mu.Lock()
	n := len(s.sent)
	s.sent, s.reqs = append(s.sent, time.Now()), append(s.reqs, req)
	s.mu.Unlock()
	return s.answer(ctx, n)
}

func (s *pollServer) polls() ([]time.Time, []protocol.PollRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent), slices.Clone(s.reqs)
}

// held는 줄 것이 없는 서버처럼 5초 동안 붙잡았다가 빈 답을 준다.
func held(ctx context.Context) (protocol.PollResponse, error) {
	select {
	case <-ctx.Done():
		return protocol.PollResponse{}, ctx.Err()
	case <-time.After(5 * time.Second):
		return protocol.PollResponse{}, nil
	}
}

// slowBuilder는 finish가 닫힐 때까지 빌드한다. 취소해도 바로 멈추지 않는다.
type slowBuilder struct{ finish chan struct{} }

func (b *slowBuilder) Build(context.Context, deploy.BuildRequest) (deploy.BuildResult, error) {
	<-b.finish
	return deploy.BuildResult{}, nil
}

func startAgent(t *testing.T, a *Agent) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	a.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	done := make(chan struct{})
	go func() { defer close(done); a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

// 요구 4: 다시 묻는 간격은 앞 요청을 보낸 때부터 잰다.
func TestPollPace(t *testing.T) {
	for name, tc := range map[string]struct {
		answerAfter time.Duration
		resp        protocol.PollResponse
		err         error
		want        time.Duration
	}{
		"empty at once":       {0, protocol.PollResponse{}, nil, 500 * time.Millisecond},
		"empty after 200ms":   {200 * time.Millisecond, protocol.PollResponse{}, nil, 500 * time.Millisecond},
		"empty after 5s":      {5 * time.Second, protocol.PollResponse{}, nil, 5 * time.Second},
		"only a cancel":       {0, protocol.PollResponse{Cancel: []string{"gone"}}, nil, 500 * time.Millisecond},
		"command at once":     {0, protocol.PollResponse{Commands: []protocol.CommandMessage{{ID: "c", Kind: "unknown"}}}, nil, 0},
		"command after 200ms": {200 * time.Millisecond, protocol.PollResponse{Commands: []protocol.CommandMessage{{ID: "c", Kind: "unknown"}}}, nil, 200 * time.Millisecond},
		"failure at once":     {0, protocol.PollResponse{}, io.ErrUnexpectedEOF, time.Second},
		"failure after 10s":   {10 * time.Second, protocol.PollResponse{}, context.DeadlineExceeded, 11 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &pollServer{fakeServer: newFakeServer(true), answer: func(ctx context.Context, n int) (protocol.PollResponse, error) {
					if n > 0 {
						return held(ctx)
					}
					time.Sleep(tc.answerAfter)
					return tc.resp, tc.err
				}}
				startAgent(t, &Agent{Server: server})
				time.Sleep(tc.want + time.Second)
				sent, reqs := server.polls()
				if len(sent) != 2 || sent[1].Sub(sent[0]) != tc.want {
					t.Errorf("polled at %v, want the second poll %s after the first", sent, tc.want)
				}
				if reqs[0].Wait != 5*time.Second {
					t.Errorf("asked the server to wait %s, want 5s", reqs[0].Wait)
				}
			})
		})
	}
}

// 기준 12: 취소한 빌드가 멈추는 동안 서버가 취소를 바로 알려도 1초에 3번 넘게 묻지 않는다.
func TestPollRateWhileCanceledBuildStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		builder := &slowBuilder{finish: make(chan struct{})}
		build := command(t, "build", protocol.KindBuild, deploy.BuildRequest{})
		server := &pollServer{fakeServer: newFakeServer(true), answer: func(_ context.Context, n int) (protocol.PollResponse, error) {
			if n == 0 {
				return protocol.PollResponse{Commands: []protocol.CommandMessage{build}}, nil
			}
			return protocol.PollResponse{Cancel: []string{"build"}}, nil
		}}
		startAgent(t, &Agent{Server: server, Builder: builder})
		time.Sleep(10 * time.Second)
		close(builder.finish)
		sent, _ := server.polls()
		if len(sent) < 10 {
			t.Fatalf("polled %d times in 10s, want it to keep polling", len(sent))
		}
		for i := range sent[3:] {
			if d := sent[i+3].Sub(sent[i]); d < time.Second {
				t.Errorf("4 polls within %s", d)
			}
		}
	})
}

// 기준 4: 알린 자리가 0이던 종류에 자리가 나면 붙잡힌 요청이나 쉬는 것을 끊고 새 자리로 바로 다시 묻는다.
// 자리가 남아 있던 때는 끊지 않는다.
func TestFreedSlotAsksAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		commands, builds int
		denied           bool // 허락받지 못한 명령도 자리를 비운다
		answered         bool // 서버가 붙잡지 않아 쉬는 중이다
		again            bool
	}{
		"no command slot":              {commands: 1, builds: 1, again: true},
		"no build slot":                {commands: 8, builds: 1, again: true},
		"no build slot, denied":        {commands: 8, builds: 1, denied: true, again: true},
		"no build slot, between polls": {commands: 8, builds: 1, answered: true, again: true},
		"slots left":                   {commands: 8, builds: 2},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const running = 300 * time.Millisecond
				build := command(t, "build", protocol.KindBuild, deploy.BuildRequest{})
				builder := &slowBuilder{finish: make(chan struct{})}
				server := &pollServer{fakeServer: newFakeServer(!tc.denied), answer: func(ctx context.Context, n int) (protocol.PollResponse, error) {
					switch {
					case n == 0:
						return protocol.PollResponse{Commands: []protocol.CommandMessage{build}}, nil
					case n == 1 && tc.answered:
						return protocol.PollResponse{}, nil
					default:
						return held(ctx)
					}
				}}
				a := &Agent{Server: &slowGrant{pollServer: server, wait: builder.finish}, Builder: builder, MaxCommands: tc.commands, MaxBuilds: tc.builds}
				startAgent(t, a)
				time.Sleep(running)
				sent, reqs := server.polls()
				if len(sent) != 2 || *reqs[1].Capacity != (protocol.Capacity{Commands: tc.commands - 1, Builds: tc.builds - 1}) {
					t.Fatalf("polls while building: %+v, want a second one without the slots of the build", reqs)
				}
				finished := time.Now()
				close(builder.finish)
				synctest.Wait()
				sent, reqs = server.polls()
				if !tc.again {
					if len(sent) != 2 {
						t.Fatalf("polled %d times, want the held poll to continue", len(sent))
					}
					return
				}
				if len(sent) != 3 || !sent[2].Equal(finished) || *reqs[2].Capacity != (protocol.Capacity{Commands: tc.commands, Builds: tc.builds}) {
					t.Fatalf("polled at %v with %+v, want a third poll with every slot at %v", sent, reqs, finished)
				}
				time.Sleep(4 * time.Second)
				if sent, _ = server.polls(); len(sent) != 3 {
					t.Errorf("polled %d times, want the third poll to be held", len(sent))
				}
			})
		})
	}
}

// slowGrant는 허락하지 않는 답을 wait가 닫힌 뒤에 준다.
type slowGrant struct {
	*pollServer
	wait chan struct{}
}

func (s *slowGrant) Grant(ctx context.Context, id string, req protocol.GrantRequest) (protocol.GrantResponse, error) {
	if !s.granted {
		<-s.wait
	}
	return s.pollServer.Grant(ctx, id, req)
}

// 요구 4: 자리가 나서 요청을 끊는 순간에 온 답의 명령도 실행한다.
func TestCommandAnsweredWhileInterruptedRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		builder := &slowBuilder{finish: make(chan struct{})}
		build := command(t, "build", protocol.KindBuild, deploy.BuildRequest{})
		server := &pollServer{fakeServer: newFakeServer(true)}
		server.answer = func(ctx context.Context, n int) (protocol.PollResponse, error) {
			switch n {
			case 0:
				return protocol.PollResponse{Commands: []protocol.CommandMessage{build}}, nil
			case 1:
				<-ctx.Done()
				return protocol.PollResponse{Commands: []protocol.CommandMessage{{ID: "late", Kind: "unknown"}}}, nil
			default:
				return held(ctx)
			}
		}
		startAgent(t, &Agent{Server: server, Builder: builder, MaxBuilds: 1})
		synctest.Wait()
		close(builder.finish)
		synctest.Wait()
		server.fakeServer.mu.Lock()
		defer server.fakeServer.mu.Unlock()
		if _, ok := server.results["late"]; !ok {
			t.Fatalf("results %v, want one for the command in the interrupted poll", server.results)
		}
	})
}

// lockedBuffer는 에이전트가 쓰는 동안 시험이 읽는 로그다.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// auto-release 요구 5: 서버의 응답을 받은 뒤에만 연결을 로그로 남기고, 이어진 동안에는 되풀이하지 않는다.
func TestLogsConnectionOnceServerAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const line = `msg="connected to server"`
		server := &pollServer{fakeServer: newFakeServer(true), answer: func(ctx context.Context, n int) (protocol.PollResponse, error) {
			if n < 3 {
				return protocol.PollResponse{}, io.ErrUnexpectedEOF
			}
			return held(ctx)
		}}
		var logs lockedBuffer
		a := &Agent{Server: server, Log: slog.New(slog.NewTextHandler(&logs, nil))}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); a.Run(ctx) }()

		time.Sleep(2500 * time.Millisecond)
		synctest.Wait()
		if strings.Contains(logs.String(), line) {
			t.Errorf("logged a connection before the server answered:\n%s", &logs)
		}
		time.Sleep(time.Minute)
		cancel()
		<-done
		if n := strings.Count(logs.String(), line); n != 1 {
			t.Errorf("logged the connection %d times, want once:\n%s", n, &logs)
		}
	})
}
