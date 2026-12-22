package logship

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// startServe는 짧은 경로의 소켓으로 전송 프로세스를 띄우고 준비될 때까지 기다린다. 끝나면 그 오류를 돌려주는 채널이다.
func startServe(t *testing.T, opts ServeOptions) (string, <-chan error) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ls")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	opts.Socket = filepath.Join(dir, "s")
	ready := make(chan struct{})
	opts.Ready = func() { close(ready) }
	done := make(chan error, 1)
	go func() { done <- Serve(t.Context(), opts) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("serve ended before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("serve was not ready")
	}
	return opts.Socket, done
}

func waitDone(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not end")
	}
}

// 가릴 값과 개인 키 상태는 명령 사이에 이어진다. 앞 명령에서 시작한 개인 키의 본문과 등록한 값은 다음 명령의 요약에서도
// 가린다.
func TestServeCarriesSecretsAndKeyState(t *testing.T) {
	socket, done := startServe(t, ServeOptions{Registry: "123456789012.dkr.ecr.ap-northeast-2.amazonaws.com"})
	if err := AddSecret(socket, []byte("tester"), []byte("hunter2-\xffsecret")); err != nil {
		t.Fatal(err)
	}
	first := runShell(t, RunOptions{Socket: socket, Stage: deploy.LogStageSource, What: "fetch repository"},
		"echo '-----BEGIN PRIVATE KEY-----'") // gitleaks:allow 가리기 시험용 가짜 값
	second := runShell(t, RunOptions{Socket: socket, What: "docker build"},
		"echo 'KEYBODY'; echo '-----END PRIVATE KEY-----'; printf 'pw hunter2-\\377secret at 123456789012.dkr.ecr.ap-northeast-2.amazonaws.com\\n'; exit 1")
	if !first.Shipped || !second.Shipped || second.Outcome != OutcomeFailed {
		t.Fatalf("results = %+v %+v", first, second)
	}
	for _, leaked := range []string{"KEYBODY", "hunter2-secret", "123456789012"} {
		if strings.Contains(second.Summary, leaked) {
			t.Fatalf("summary %q contains %q", second.Summary, leaked)
		}
	}
	if !strings.Contains(second.Summary, "pw [redacted] at [registry]") {
		t.Fatalf("summary = %q", second.Summary)
	}
	if err := Flush(socket, time.Second); err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
}

// logAPI는 로그 API처럼 조각을 받는 시험 서버다.
type logAPI struct {
	mu     sync.Mutex
	chunks []protocol.LogChunk
}

func (a *logAPI) handler(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer token-0123456789" {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	seq, _ := strconv.ParseInt(r.URL.Query().Get("seq"), 10, 64)
	a.mu.Lock()
	a.chunks = append(a.chunks, protocol.LogChunk{Seq: seq, Stage: deploy.LogStage(r.URL.Query().Get("stage")),
		End: r.URL.Query().Get("end") == "true", Body: body})
	a.mu.Unlock()
	_ = json.NewEncoder(w).Encode(protocol.LogResponse{Accepted: true})
}

func (a *logAPI) text() (string, []protocol.LogChunk) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var b strings.Builder
	for _, c := range a.chunks {
		b.Write(c.Body)
	}
	return b.String(), append([]protocol.LogChunk(nil), a.chunks...)
}

// 명령들의 가린 줄은 머리 줄과 함께 단계별로 보내고, flush는 끝 표시를 붙인다. 토큰은 로그에서도 가린다.
func TestServeShipsCommandsAndEndMark(t *testing.T) {
	api := &logAPI{}
	srv := httptest.NewServer(http.HandlerFunc(api.handler))
	defer srv.Close()
	socket, done := startServe(t, ServeOptions{URL: srv.URL + "/build/v1", Token: "token-0123456789"})
	runShell(t, RunOptions{Socket: socket, Stage: deploy.LogStageSource, What: "fetch repository"}, "echo cloned")
	runShell(t, RunOptions{Socket: socket, What: "docker build"}, "echo 'step token-0123456789'; exit 1")
	if err := Flush(socket, FlushTimeout); err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	text, chunks := api.text()
	if text != "==> fetch repository\ncloned\n==> docker build\nstep [redacted]\n" {
		t.Fatalf("log = %q", text)
	}
	for i, c := range chunks {
		if c.Seq != int64(i+1) || c.End != (i == len(chunks)-1) {
			t.Fatalf("chunk %d = seq %d end %v", i, c.Seq, c.End)
		}
	}
	if chunks[0].Stage != deploy.LogStageSource || chunks[len(chunks)-1].Stage != deploy.LogStageBuild {
		t.Fatalf("stages = %v .. %v", chunks[0].Stage, chunks[len(chunks)-1].Stage)
	}
}

// 소켓이 지워지거나 이름이 바뀌면(빌드 스크립트가 가림을 이어 갈 수 없다고 봄) 끝 표시 없이 남은 조각을 보내고 끝난다.
// 바뀐 이름으로 flush하면 다 보낸 뒤 답한다.
func TestServeEndsWithoutEndMarkWhenSocketRemoved(t *testing.T) {
	for _, renamed := range []bool{false, true} {
		t.Run("renamed="+strconv.FormatBool(renamed), func(t *testing.T) {
			api := &logAPI{}
			srv := httptest.NewServer(http.HandlerFunc(api.handler))
			defer srv.Close()
			socket, done := startServe(t, ServeOptions{URL: srv.URL + "/build/v1", Token: "token-0123456789"})
			runShell(t, RunOptions{Socket: socket, Stage: deploy.LogStageSource, What: "fetch repository"}, "echo cloned")
			if renamed {
				if err := os.Rename(socket, socket+".halted"); err != nil {
					t.Fatal(err)
				}
				if err := Flush(socket+".halted", FlushTimeout); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(socket); err != nil {
				t.Fatal(err)
			}
			waitDone(t, done)
			text, chunks := api.text()
			if text != "==> fetch repository\ncloned\n" || chunks[len(chunks)-1].End {
				t.Fatalf("log = %q, chunks %+v; want the lines without an end mark", text, chunks)
			}
		})
	}
}
