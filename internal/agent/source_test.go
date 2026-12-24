package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const sourceSecret = "source-credential-0123456789"

// answer는 자격 증명 요청에 대한 서버의 응답 하나다. status가 0이면 연결이 끊긴다.
type answer struct {
	status     int
	body       string
	retryAfter string
}

// sourceTransport는 응답을 차례로 돌려주고, 남은 응답이 없으면 마지막을 되풀이한다.
type sourceTransport struct {
	t       *testing.T
	answers []answer
	asked   int
}

func (s *sourceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	body, _ := io.ReadAll(req.Body)
	if req.Method+" "+req.URL.Path != "POST /agent/v1/commands/build-1/source-credential" || string(body) != `{"instance_id":"agent-1"}` || req.Header.Get("Authorization") != "Bearer token" {
		s.t.Errorf("request = %s %s %s", req.Method, req.URL.Path, body)
	}
	a := s.answers[min(s.asked, len(s.answers)-1)]
	s.asked++
	if a.status == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	header := http.Header{}
	if a.retryAfter != "" {
		header.Set("Retry-After", a.retryAfter)
	}
	return &http.Response{StatusCode: a.status, Header: header, Body: io.NopCloser(strings.NewReader(a.body))}, nil
}

// 7단위 기준 8·9·19: 서버의 답마다 자격 증명을 받거나, 다시 시도하거나, 정해진 사유로 실패한다. 모두 2분 안에 끝난다.
func TestSourceCredential(t *testing.T) {
	ok := answer{status: 200, body: `{"token":"` + sourceSecret + `"}`}
	unavailable := answer{status: 503, body: `{"error":{"code":"github_unavailable"}}`}
	for _, tc := range []struct {
		name    string
		answers []answer
		token   string
		failed  bool
		code    deploy.ReasonCode
		asked   int
		atLeast time.Duration
	}{
		{name: "first answer", answers: []answer{ok}, token: sourceSecret, asked: 1},
		{name: "recovers", answers: []answer{unavailable, {status: 0}, {status: 502, body: "bad gateway"}, {status: 429}, ok}, token: sourceSecret, asked: 5},
		{name: "waits as told", answers: []answer{{status: 503, body: unavailable.body, retryAfter: "60"}, ok}, token: sourceSecret, asked: 2, atLeast: time.Minute},
		{name: "told to wait too long", answers: []answer{{status: 503, body: unavailable.body, retryAfter: "3600"}}, failed: true, code: deploy.GitHubUnavailable, asked: 1},
		{name: "GitHub stays unavailable", answers: []answer{unavailable}, failed: true, code: deploy.GitHubUnavailable, asked: 5},
		{name: "server stays unreachable", answers: []answer{{status: 0}}, failed: true, asked: 5},
		{name: "access lost", answers: []answer{{status: 409, body: `{"error":{"code":"access_lost"}}`}}, failed: true, code: deploy.AccessLost, asked: 1},
		{name: "build is over", answers: []answer{{status: 409, body: `{"error":{"code":"build_not_running"}}`}}, failed: true, asked: 1},
		{name: "not this machine's build", answers: []answer{{status: 404, body: `{"error":{"code":"command_not_found"}}`}}, failed: true, asked: 1},
		{name: "server without the endpoint", answers: []answer{{status: 404, body: "404 page not found\n"}}, asked: 1},
		{name: "empty answer", answers: []answer{{status: 200, body: `{}`}}, failed: true, asked: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := &sourceTransport{t: t, answers: tc.answers}
				server := NewHTTPServer("http://agent.test", "token")
				server.Client.Transport = transport
				started := time.Now()
				token, err := testAgent(newFakeServer(true), nil).sourceCredential(t.Context(), server, "build-1")
				var f *deploy.Failure
				if token != tc.token || errors.As(err, &f) != tc.failed || (err == nil) == tc.failed || transport.asked != tc.asked {
					t.Fatalf("credential = %q, %v after %d requests", token, err, transport.asked)
				}
				// 서버는 이 문구로 새로 빌드할지 정한다.
				if unreachable := f != nil && f.Reason == deploy.SourceCredentialUnreachable; unreachable != (tc.name == "server stays unreachable") {
					t.Errorf("failure = %+v", f)
				}
				if f != nil && f.Code != tc.code {
					t.Errorf("code = %q, want %q", f.Code, tc.code)
				}
				if took := time.Since(started); took < tc.atLeast || took > sourceTimeout {
					t.Errorf("took %s, want between %s and %s", took, tc.atLeast, sourceTimeout)
				}
			})
		})
	}
}

// sourceServer는 빌드 로그와 자격 증명을 실제 HTTP로 주고받는다.
type sourceServer struct{ logServer }

func (s sourceServer) SourceCredential(ctx context.Context, id string, req protocol.SourceCredentialRequest) (protocol.SourceCredentialResponse, error) {
	return s.logs.SourceCredential(ctx, id, req)
}

type sourceBuilder func(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error)

func (b sourceBuilder) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	return b(ctx, req)
}

// 7단위 기준 17·19·22: 표시가 있는 빌드만 자격 증명을 받고, 받은 값은 빌드 로그에서 가린다. GitHub를 확인하지 못한 빌드는 시간에 세지 않는다.
func TestBuildReceivesSourceCredential(t *testing.T) {
	rec := newChunkRecorder()
	mux := http.NewServeMux()
	mux.Handle("POST /agent/v1/commands/{id}/logs", rec)
	mux.HandleFunc("POST /agent/v1/commands/{id}/source-credential", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"token":"`+sourceSecret+`"}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	newServer := func() sourceServer {
		return sourceServer{logServer{fakeServer: newFakeServer(true), logs: NewHTTPServer(srv.URL, agentLogToken)}}
	}

	server := newServer()
	a := testAgent(server, sourceBuilder(func(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
		token, err := req.SourceCredential(ctx)
		if err != nil || token != sourceSecret {
			t.Errorf("credential = %q, %v", token, err)
		}
		req.Log.Stage(deploy.LogStageSource)
		_, _ = req.Log.Write([]byte("password " + token[:7]))
		_, _ = req.Log.Write([]byte(token[7:] + " " + agentLogToken + " MARKER\n"))
		return deploy.BuildResult{}, deploy.Failf("could not reach GitHub").WithCode(deploy.GitHubUnavailable)
	}))
	a.execute(t.Context(), command(t, "build-1", protocol.KindBuild, deploy.BuildRequest{NeedsSourceCredential: true}))
	select {
	case <-rec.marker:
	case <-time.After(20 * time.Second):
		t.Fatal("the log did not arrive")
	}
	var text strings.Builder
	for _, c := range rec.all() {
		text.WriteString(c.body)
	}
	if !strings.Contains(text.String(), "password [redacted] [redacted] MARKER") {
		t.Errorf("log = %q", text.String())
	}
	if result := string(server.results["build-1"].Result); !strings.Contains(result, `"waived":true`) || !strings.Contains(result, `"github_unavailable"`) {
		t.Errorf("result = %s, want a waived build", result)
	}

	server = newServer()
	testAgent(server, sourceBuilder(func(_ context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
		if req.SourceCredential != nil {
			t.Error("a build of an app without an owner can ask for a credential")
		}
		return deploy.BuildResult{Image: "sha256:test"}, nil
	})).execute(t.Context(), command(t, "build-2", protocol.KindBuild, deploy.BuildRequest{}))
}
