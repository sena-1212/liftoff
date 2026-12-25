package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const envSecret = "env-secret-0123456789" // gitleaks:allow 가리기 시험용 가짜 값

// envServer는 환경 변수 요청에 answers를 차례로 답하고, 남은 것이 없으면 마지막을 되풀이한다.
type envServer struct {
	*fakeServer
	answers []envAnswer
	asked   []time.Time
	grants  []int // 물을 때마다 그때까지 받은 허락 요청 수
	during  func()
}

type envAnswer struct {
	vars []deploy.EnvVar
	err  error
}

func (s *envServer) Env(ctx context.Context, _ string, req protocol.EnvRequest) (protocol.EnvResponse, error) {
	a := s.answers[min(len(s.asked), len(s.answers)-1)]
	s.mu.Lock()
	s.asked, s.grants = append(s.asked, time.Now()), append(s.grants, len(s.fakeServer.grants))
	s.mu.Unlock()
	if s.during != nil {
		s.during()
		<-ctx.Done()
		return protocol.EnvResponse{}, ctx.Err()
	}
	if req.InstanceID == "" {
		return protocol.EnvResponse{}, errors.New("no instance ID")
	}
	return protocol.EnvResponse{Vars: a.vars}, a.err
}

var testEnv = []deploy.EnvVar{{Name: "API_KEY", Value: envSecret, Secret: true}, {Name: "PORT", Value: "9090"}}

// envFailures는 환경 변수를 받지 못하는 답과, 그때 몇 번 물어야 하는지다.
var envFailures = []struct {
	name   string
	answer envAnswer
	asked  int
}{
	{"unreachable", envAnswer{err: io.ErrUnexpectedEOF}, 5},
	{"server error", envAnswer{err: &responseError{status: 503}}, 5},
	{"server without the endpoint", envAnswer{err: &responseError{status: 404, body: "404 page not found"}}, 5},
	{"told to wait too long", envAnswer{err: &responseError{status: 503, retryAfter: time.Hour}}, 1},
	{"not this machine's command", envAnswer{err: &responseError{status: 404, body: `{"error":{"code":"command_not_found"}}`}}, 1},
	{"token refused", envAnswer{err: &responseError{status: 401, body: `{"error":{"code":"invalid_agent_token"}}`}}, 1},
	{"unreadable", envAnswer{err: &responseError{status: 409, body: `{"error":{"code":"env_unreadable"}}`}}, 1},
	{"no variables", envAnswer{}, 1},
}

// 기준 26: 값을 받지 못하면 5번, 2분까지 다시 묻고, 끝내 받지 못하면 컨테이너를 띄우지 않고 Liftoff의 문제로 실패한다.
func TestStartWithoutEnvFails(t *testing.T) {
	for _, tc := range envFailures {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &envServer{fakeServer: newFakeServer(true), answers: []envAnswer{tc.answer}}
				runtime := &deploytest.FakeRuntime{}
				a := testAgent(server, nil)
				a.Runtime = runtime
				started := time.Now()
				a.execute(t.Context(), command(t, "start-1", protocol.KindStart, deploy.ContainerSpec{Name: "blog-1", Image: "blog", HasEnv: true}))
				got := server.results["start-1"]
				var result protocol.StartResult
				if err := json.Unmarshal(got.Result, &result); err != nil || got.Outcome != protocol.OutcomeFailed ||
					result.Code != deploy.Liftoff || result.Interrupted || result.ImageMissing {
					t.Errorf("result = %+v %+v, %v; want a failure of Liftoff", got, result, err)
				}
				if len(server.asked) != tc.asked || time.Since(started) > sourceTimeout {
					t.Errorf("asked %d times in %s, want %d within %s", len(server.asked), time.Since(started), tc.asked, sourceTimeout)
				}
				if names := runtime.Containers(); len(names) != 0 {
					t.Errorf("started %v without the variables", names)
				}
			})
		})
	}
}

// 기준 26: 빌드도 같다. 새로 빌드하게 하는 문구를 쓰지 않고, 빌드 시간에 세지 않는다.
func TestBuildWithoutEnvFails(t *testing.T) {
	for _, tc := range envFailures {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := &envServer{fakeServer: newFakeServer(true), answers: []envAnswer{tc.answer}}
				a := testAgent(server, sourceBuilder(func(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
					vars, err := req.Env(ctx)
					if err == nil {
						t.Errorf("variables = %v, want an error", vars)
					}
					return deploy.BuildResult{}, err
				}))
				a.execute(t.Context(), command(t, "build-1", protocol.KindBuild, deploy.BuildRequest{HasEnv: true}))
				got := server.results["build-1"]
				var result protocol.BuildResult
				if err := json.Unmarshal(got.Result, &result); err != nil || got.Outcome != protocol.OutcomeFailed ||
					result.Code != deploy.Liftoff || !result.Timing.Waived || got.Reason == deploy.SourceCredentialUnreachable ||
					strings.HasPrefix(got.Reason, deploy.NotStarted) {
					t.Errorf("result = %+v %+v, %v; want a final, waived failure of Liftoff", got, result, err)
				}
				if len(server.asked) != tc.asked {
					t.Errorf("asked %d times, want %d", len(server.asked), tc.asked)
				}
			})
		})
	}
}

// 기준 12·26: 잠시 받지 못해도 이어서 받아 띄운다. 값은 허락을 묻기 전에 받으므로 오래 걸려도 허락 제한 시간을 넘기지 않는다.
func TestStartReceivesEnv(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &envServer{fakeServer: newFakeServer(true), answers: []envAnswer{{err: io.ErrUnexpectedEOF},
			{err: &responseError{status: 404, body: "404 page not found"}}, {err: &responseError{status: 502}}, {vars: testEnv}}}
		runtime := &deploytest.FakeRuntime{}
		a := testAgent(server, nil)
		a.Runtime = runtime
		a.execute(t.Context(), command(t, "start-1", protocol.KindStart, deploy.ContainerSpec{Name: "blog-1", Image: "blog", HasEnv: true}))
		if got := server.results["start-1"]; got.Outcome != protocol.OutcomeOK {
			t.Fatalf("result = %+v", got)
		}
		if spec := runtime.Containers()["blog-1"]; !reflect.DeepEqual(spec.Env, testEnv) {
			t.Errorf("started with %d variables, want %v", len(spec.Env), testEnv)
		}
		for i, n := range server.grants {
			if n != 0 {
				t.Errorf("request %d came after %d grant requests, want none", i, n)
			}
		}
	})
}

// 기준 12: 값을 받는 중에 에이전트가 멈추면 중단으로, 다른 서버가 이어받았으면 실행하지 않은 것으로 끝난다. 배포의 실패가 아니다.
func TestStartInterruptedWhileReceivingEnv(t *testing.T) {
	spec := deploy.ContainerSpec{Name: "blog-1", Image: "blog", HasEnv: true}
	notRunning := []envAnswer{{err: &responseError{status: 409, body: `{"error":{"code":"command_not_running"}}`}}}
	for _, tc := range []struct {
		name    string
		stop    bool
		granted bool
		result  bool // 결과를 보냈는지
	}{
		{name: "the agent stops", stop: true, granted: true, result: true},
		{name: "another server took over"},
		{name: "granted after all", granted: true, result: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			server := &envServer{fakeServer: newFakeServer(tc.granted), answers: notRunning}
			if tc.stop {
				server.during = stop
			}
			runtime := &deploytest.FakeRuntime{}
			a := testAgent(server, nil)
			a.Runtime = runtime
			a.execute(ctx, command(t, "start-1", protocol.KindStart, spec))
			got, sent := server.results["start-1"]
			var result protocol.StartResult
			_ = json.Unmarshal(got.Result, &result)
			if sent != tc.result || sent && !result.Interrupted {
				t.Errorf("result = %+v (sent %v), want sent %v and interrupted", got, sent, tc.result)
			}
			if names := runtime.Containers(); len(names) != 0 {
				t.Errorf("started %v", names)
			}
		})
	}
}

// 기준 27: 서버가 바꾼 종류 이름의 명령도 원래 종류로 실행한다. 표시가 없으면 값을 묻지 않는다.
func TestAgentRunsRenamedCommands(t *testing.T) {
	payload := func(v any) json.RawMessage { return command(t, "", "", v).Payload }
	for _, hasEnv := range []bool{true, false} {
		build := protocol.NewCommandMessage("build-1", protocol.KindBuild, payload(deploy.BuildRequest{HasEnv: hasEnv}))
		start := protocol.NewCommandMessage("start-1", protocol.KindStart, payload(deploy.ContainerSpec{Name: "blog-1", Image: "blog", HasEnv: hasEnv}))
		if renamed := build.Kind != protocol.KindBuild && start.Kind != protocol.KindStart; renamed != hasEnv {
			t.Fatalf("kinds = %q, %q with HasEnv %v", build.Kind, start.Kind, hasEnv)
		}
		server := &envServer{fakeServer: newFakeServer(true, build, start), answers: []envAnswer{{vars: testEnv}}}
		a := testAgent(server, sourceBuilder(func(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
			if (req.Env != nil) != hasEnv {
				t.Errorf("the build can ask for variables: %v, want %v", req.Env != nil, hasEnv)
			}
			return deploy.BuildResult{Image: "sha256:test"}, nil
		}))
		runtime := &deploytest.FakeRuntime{}
		a.Runtime = runtime
		runUntil(t, a, server.done, 2, 20*time.Second)
		for id, r := range server.results {
			if r.Outcome != protocol.OutcomeOK {
				t.Errorf("%s = %+v", id, r)
			}
		}
		if spec, ok := runtime.Containers()["blog-1"]; !ok || len(server.results) != 2 || len(spec.Env) != len(server.asked)*len(testEnv) || (len(server.asked) == 1) != hasEnv {
			t.Errorf("HasEnv %v: %d results, asked %d times, started with %d variables", hasEnv, len(server.results), len(server.asked), len(spec.Env))
		}
	}
}

// 기준 23: 빌드가 비밀값을 출력해도 로그에는 가린 값만 간다. 여러 줄 값은 줄마다 가리고, 일반 변수는 그대로 둔다.
func TestBuildLogHidesSecretEnv(t *testing.T) {
	vars := []deploy.EnvVar{{Name: "API_KEY", Value: envSecret, Secret: true}, {Name: "JSON", Value: "first-line-1\nsecond-line-2\n", Secret: true}, {Name: "VITE_URL", Value: "https://plain.example"}}
	rec := newChunkRecorder()
	mux := http.NewServeMux()
	mux.Handle("POST /agent/v1/commands/{id}/logs", rec)
	mux.HandleFunc("POST /agent/v1/commands/build-1/env", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.EnvResponse{Vars: vars})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	logs := NewHTTPServer(srv.URL, agentLogToken)
	server := struct {
		logServer
		EnvServer
	}{logServer{fakeServer: newFakeServer(true), logs: logs}, logs}
	a := testAgent(server, sourceBuilder(func(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
		got, err := req.Env(ctx)
		if err != nil || !reflect.DeepEqual(got, vars) {
			t.Errorf("variables = %v, %v", got, err)
		}
		req.Log.Stage(deploy.LogStageBuild)
		_, _ = io.WriteString(req.Log, "#5 0.1 key "+envSecret+"\n#5 0.2 first-line-1\n#5 0.3 second-line-2\n#5 0.4 https://plain.example\nMARKER\n")
		return deploy.BuildResult{Image: "sha256:test"}, nil
	}))
	a.execute(t.Context(), command(t, "build-1", protocol.KindBuild, deploy.BuildRequest{HasEnv: true}))
	select {
	case <-rec.marker:
	case <-time.After(20 * time.Second):
		t.Fatal("the log did not arrive")
	}
	var text strings.Builder
	for _, c := range rec.all() {
		text.WriteString(c.body)
	}
	if want := "#5 0.1 key [redacted]\n#5 0.2 [redacted]\n#5 0.3 [redacted]\n#5 0.4 https://plain.example\nMARKER\n"; text.String() != want {
		t.Errorf("log = %q, want %q", text.String(), want)
	}
}
