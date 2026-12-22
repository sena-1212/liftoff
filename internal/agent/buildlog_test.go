package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const agentLogToken = "agent-token-0123456789"

// logBuilder는 빌드 로그에 출력을 쓰는 빌더다. run이 출력과 대기를 맡는다.
type logBuilder struct {
	run func(ctx context.Context, log deploy.BuildLog) error
}

func (b logBuilder) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	if req.Log == nil {
		return deploy.BuildResult{}, b.run(ctx, discardLog{})
	}
	return deploy.BuildResult{}, b.run(ctx, req.Log)
}

type discardLog struct{}

func (discardLog) Stage(deploy.LogStage)       {}
func (discardLog) Write(p []byte) (int, error) { return len(p), nil }

// logServer는 fakeServer에 빌드 로그 API를 더한다. logs가 실제 HTTP 클라이언트로 보낸다.
type logServer struct {
	*fakeServer
	logs *HTTPServer
}

func (s logServer) BuildLog(ctx context.Context, commandID string, c protocol.LogChunk) (bool, error) {
	return s.logs.BuildLog(ctx, commandID, c)
}

type receivedChunk struct {
	command, stage string
	seq            int
	end            bool
	body           string
}

type chunkRecorder struct {
	mu     sync.Mutex
	chunks []receivedChunk
	marker chan struct{}
	once   sync.Once
}

func newChunkRecorder() *chunkRecorder { return &chunkRecorder{marker: make(chan struct{})} }

func (r *chunkRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	q := req.URL.Query()
	seq, _ := strconv.Atoi(q.Get("seq"))
	c := receivedChunk{command: req.PathValue("id"), stage: q.Get("stage"), seq: seq, end: q.Get("end") == "1", body: string(body)}
	r.mu.Lock()
	r.chunks = append(r.chunks, c)
	r.mu.Unlock()
	if strings.Contains(c.body, "MARKER") {
		r.once.Do(func() { close(r.marker) })
	}
	_, _ = w.Write([]byte(`{"accepted":true}`))
}

func (r *chunkRecorder) all() []receivedChunk {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]receivedChunk(nil), r.chunks...)
}

func testAgent(server Server, builder deploy.Builder) *Agent {
	a := &Agent{Server: server, Builder: builder, InstanceID: "agent-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a.BuildSecrets.Add(agentLogToken)
	return a
}

// 표식 줄은 빌드가 끝나기 전 10초 안에 서버에 저장되고, 에이전트가 아는 값과 형식 규칙 값은 경계에 걸쳐도 가려진다.
func TestBuildLogShippedDuringBuild(t *testing.T) {
	rec := newChunkRecorder()
	mux := http.NewServeMux()
	mux.Handle("POST /agent/v1/commands/{id}/logs", rec)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	const aws = "AKIAABCDEFGHIJKLMNOP" // gitleaks:allow 가리기 시험용 가짜 값
	var waited bool
	builder := logBuilder{run: func(ctx context.Context, log deploy.BuildLog) error {
		log.Stage(deploy.LogStageSource)
		_, _ = log.Write([]byte("cloning\n"))
		log.Stage(deploy.LogStageBuild)
		_, _ = log.Write([]byte("\x1b[1mMARKER\x1b[0m\n"))
		select {
		case <-rec.marker:
			waited = true
		case <-time.After(10 * time.Second):
		}
		// 쓰기 경계에 걸친 값이다.
		for _, part := range []string{"token " + agentLogToken[:8], agentLogToken[8:] + " key " + aws[:6], aws[6:] + "\n", "last error"} {
			_, _ = log.Write([]byte(part))
		}
		return deploy.BuildError("last error")
	}}
	server := logServer{fakeServer: newFakeServer(true), logs: NewHTTPServer(srv.URL, agentLogToken)}
	a := testAgent(server, builder)
	a.execute(t.Context(), command(t, "build-1", protocol.KindBuild, deploy.BuildRequest{}))
	if !waited {
		t.Fatal("the marker line did not reach the server within 10 seconds while the build was running")
	}
	got := server.results["build-1"]
	if got.Outcome != protocol.OutcomeFailed || !strings.Contains(got.Reason, "last error") {
		t.Fatalf("report = %+v", got)
	}

	// 결과 뒤 남은 조각과 끝 표시는 따로 보낸다.
	deadline := time.Now().Add(10 * time.Second)
	var chunks []receivedChunk
	for {
		chunks = rec.all()
		if n := len(chunks); n > 0 && chunks[n-1].end || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var text strings.Builder
	var stages []string
	for i, c := range chunks {
		if c.command != "build-1" || c.seq != i+1 || c.end != (i == len(chunks)-1) {
			t.Fatalf("chunk %d = %+v; chunks = %+v", i, c, chunks)
		}
		if len(stages) == 0 || stages[len(stages)-1] != c.stage {
			stages = append(stages, c.stage)
		}
		text.WriteString(c.body)
	}
	if strings.Join(stages, ",") != "source,build" {
		t.Fatalf("stages = %v", stages)
	}
	want := "cloning\nMARKER\ntoken [redacted] key [redacted]\nlast error\n"
	if text.String() != want {
		t.Fatalf("log = %q, want %q", text.String(), want)
	}
}

// 로그 서버가 응답하지 않거나 404여도 결과, 취소, 빌드 시간은 로그 API가 없을 때와 같다.
func TestBuildLogFailuresDoNotAffectBuild(t *testing.T) {
	type outcome struct {
		result   protocol.ResultRequest
		duration time.Duration
		after    time.Duration
	}
	run := func(t *testing.T, logs LogServer, cancelAfter time.Duration) outcome {
		var out outcome
		synctest.Test(t, func(t *testing.T) {
			builder := logBuilder{run: func(ctx context.Context, log deploy.BuildLog) error {
				for i := range 20 {
					log.Stage([]deploy.LogStage{deploy.LogStageSource, deploy.LogStageBuild}[i%2])
					_, _ = log.Write([]byte("step " + strconv.Itoa(i) + "\n"))
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(time.Second):
					}
				}
				return deploy.BuildError("last error")
			}}
			fake := newFakeServer(true)
			var server Server = fake
			if logs != nil {
				server = struct {
					*fakeServer
					LogServer
				}{fake, logs}
			}
			a := testAgent(server, builder)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if cancelAfter > 0 {
				time.AfterFunc(cancelAfter, cancel)
			}
			start := time.Now()
			a.execute(ctx, command(t, "build-1", protocol.KindBuild, deploy.BuildRequest{}))
			out.after = time.Since(start)
			out.result = fake.results["build-1"]
			var built deploy.BuildResult
			if err := decodeResult(out.result, &built); err == nil && built.Timing != nil {
				out.duration = built.Timing.FinishedAt.Sub(built.Timing.StartedAt)
			}
			// 남은 로그 전송은 결과 뒤에 기한까지 따로 끝난다.
			a.logs.Wait()
		})
		return out
	}
	stuck := logFunc(func(ctx context.Context, _ string, _ protocol.LogChunk) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	})
	notFound := logFunc(func(context.Context, string, protocol.LogChunk) (bool, error) {
		return false, &responseError{status: http.StatusNotFound}
	})
	for _, cancelAfter := range []time.Duration{0, 5500 * time.Millisecond} {
		want := run(t, nil, cancelAfter)
		if want.duration == 0 || want.result.Outcome == "" {
			t.Fatalf("baseline without logs = %+v, want a reported build with its timing", want)
		}
		for name, logs := range map[string]LogServer{"stuck": stuck, "not found": notFound} {
			got := run(t, logs, cancelAfter)
			if got.result.Outcome != want.result.Outcome || got.result.Reason != want.result.Reason ||
				got.duration != want.duration || got.after != want.after {
				t.Fatalf("%s log server, cancel after %s: got %+v, want %+v", name, cancelAfter, got, want)
			}
		}
	}
}

// 404가 다섯 번 이어지면 그 빌드의 로그는 더 보내지 않는다.
func TestBuildLogStopsAfterRepeatedNotFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var attempts []int64
		logs := logFunc(func(_ context.Context, _ string, c protocol.LogChunk) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			attempts = append(attempts, c.Seq)
			return false, &responseError{status: http.StatusNotFound}
		})
		builder := logBuilder{run: func(ctx context.Context, log deploy.BuildLog) error {
			for i := range 12 {
				log.Stage([]deploy.LogStage{deploy.LogStageSource, deploy.LogStageBuild}[i%2])
				_, _ = log.Write([]byte("step\n"))
				time.Sleep(3 * time.Second)
			}
			return nil
		}}
		fake := newFakeServer(true)
		a := testAgent(struct {
			*fakeServer
			LogServer
		}{fake, logs}, builder)
		a.execute(t.Context(), command(t, "build-1", protocol.KindBuild, deploy.BuildRequest{}))
		a.logs.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(attempts) != 5 {
			t.Fatalf("sent chunks %v, want the first 5 and then nothing", attempts)
		}
	})
}

type logFunc func(context.Context, string, protocol.LogChunk) (bool, error)

func (f logFunc) BuildLog(ctx context.Context, id string, c protocol.LogChunk) (bool, error) {
	return f(ctx, id, c)
}

var errNoResult = errors.New("no build result")

func decodeResult(r protocol.ResultRequest, out *deploy.BuildResult) error {
	if len(r.Result) == 0 {
		return errNoResult
	}
	return json.Unmarshal(r.Result, out)
}
