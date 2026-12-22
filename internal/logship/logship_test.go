package logship

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const (
	testToken    = "log+token/value=1234"
	testUser     = "tester"
	testPassword = "hub+secret/value="
	testRegistry = "123456789012.dkr.ecr.ap-northeast-2.amazonaws.com"
)

// logServer는 POST /build/v1/logs를 서버(store.AppendBuildLog)와 같은 규칙으로 받는다: 이미 받은 번호는 버리고
// accepted:true, 건너뛴 번호가 있으면 gap이다.
type logServer struct {
	*httptest.Server
	mu       sync.Mutex
	next     int64
	stored   []protocol.LogChunk
	received [][]byte
	gap      bool
	ended    bool
	// hook이 true를 돌려주면 그 요청은 hook이 답한 것이다.
	hook func(w http.ResponseWriter, c protocol.LogChunk) bool
}

func newLogServer(t *testing.T) *logServer {
	t.Helper()
	s := &logServer{next: 1}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/build/v1/logs" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+testToken {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(r.Body)
		seq, _ := strconv.ParseInt(r.URL.Query().Get("seq"), 10, 64)
		c := protocol.LogChunk{Seq: seq, Stage: deploy.LogStage(r.URL.Query().Get("stage")), End: r.URL.Query().Get("end") == "true", Body: body}
		s.mu.Lock()
		hook := s.hook
		s.received = append(s.received, body)
		s.mu.Unlock()
		if hook != nil && hook(w, c) {
			return
		}
		s.mu.Lock()
		if c.Seq >= s.next {
			s.gap = s.gap || c.Seq > s.next
			s.next = c.Seq + 1
			s.stored = append(s.stored, c)
			s.ended = s.ended || c.End
		}
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(protocol.LogResponse{Accepted: true})
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *logServer) setHook(h func(w http.ResponseWriter, c protocol.LogChunk) bool) {
	s.mu.Lock()
	s.hook = h
	s.mu.Unlock()
}

func (s *logServer) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	for _, c := range s.stored {
		b.Write(c.Body)
	}
	return b.String()
}

func (s *logServer) allReceived() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(bytes.Join(s.received, nil))
}

// logDir는 빌드 스크립트가 만드는 로그 폴더다.
func logDir(t *testing.T, serverURL string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, value string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("url", serverURL+"/build/v1")
	write("token", testToken)
	write("secrets", "registry\x00"+testRegistry+"\x00basic\x00"+testUser+"\x00"+testPassword+"\x00")
	return dir
}

var fast = Options{Drain: 2 * time.Second, Flush: 3 * time.Second}

func runPipe(t *testing.T, dir string, stage deploy.LogStage, what, input string) Result {
	t.Helper()
	r, err := Pipe(t.Context(), dir, stage, what, strings.NewReader(input), fast)
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	return r
}

func flush(t *testing.T, dir string) {
	t.Helper()
	if err := Flush(t.Context(), dir, fast); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

// 로그인 값·로그 토큰·레지스트리와 그 파생형, 형식 규칙의 값, 색 코드가 낀 값이 보내는 조각과 요약에 없다.
func TestPipeMasksBeforeSending(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	b64 := base64.StdEncoding.EncodeToString
	secretForms := []string{
		testPassword, b64([]byte(testPassword)), b64([]byte(testUser + ":" + testPassword)), url.QueryEscape(testPassword),
		testToken, url.QueryEscape(testToken), b64([]byte(testToken)),
		testRegistry, b64([]byte(testRegistry)), "x123456789012x",
	}
	input := "step 1\n" + strings.Join(secretForms, " ") + "\n" +
		"export token=abcdef1234\n" +
		"colored hub+se\x1b[31mcret/value=\x1b[0m end\n" +
		"progress 10%\rprogress 100%\r\nERROR: failed\n"
	r := runPipe(t, dir, deploy.LogStageBuild, "docker build", input)
	flush(t, dir)
	got := srv.text()
	for _, leaked := range append(secretForms, "abcdef1234", "cret/value=", "\x1b", "\r") {
		if strings.Contains(got, leaked) || strings.Contains(r.Summary, leaked) {
			t.Fatalf("%q leaked:\nlog %q\nsummary %q", leaked, got, r.Summary)
		}
	}
	for _, want := range []string{"==> docker build\n", "step 1\n", "progress 10%\nprogress 100%\nERROR: failed\n", "[registry]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("log %q lacks %q", got, want)
		}
	}
	if strings.Contains(r.Summary, "==> ") || !strings.HasSuffix(r.Summary, "ERROR: failed") {
		t.Fatalf("summary = %q", r.Summary)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if !srv.ended || srv.gap {
		t.Fatalf("ended = %v, gap = %v", srv.ended, srv.gap)
	}
}

// 여러 줄 개인 키는 명령을 넘어 끝 표시까지 가린다. 키 시작이 든 조각을 잃어도 뒤 조각에 키 본문이 없다.
func TestPipeKeyStateAcrossCommandsAndLostChunk(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	// 시작 표시가 든 조각은 서버에 닿지 않는다(받았다고 답하고 버린다).
	srv.setHook(func(w http.ResponseWriter, c protocol.LogChunk) bool {
		if bytes.Contains(c.Body, []byte("BEGIN")) {
			_ = json.NewEncoder(w).Encode(protocol.LogResponse{Accepted: true})
			return true
		}
		return false
	})
	runPipe(t, dir, deploy.LogStageBuild, "docker build", "before\n-----BEGIN PRIVATE KEY-----\nKEYBODYONE\n")
	runPipe(t, dir, deploy.LogStageBuild, "docker push", "KEYBODYTWO\n-----END PRIVATE KEY-----\nafter\n")
	flush(t, dir)
	all := srv.allReceived()
	if strings.Contains(all, "KEYBODY") || !strings.Contains(srv.text(), "after\n") {
		t.Fatalf("received %q", all)
	}
}

// 64KiB를 넘는 줄은 나눠 보내고, 조각 경계는 줄 경계다.
func TestPipeSplitsLongLines(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	line := strings.Repeat("가", 200<<10/3)
	runPipe(t, dir, deploy.LogStageBuild, "docker build", line+"\nnext\n")
	flush(t, dir)
	srv.mu.Lock()
	defer srv.mu.Unlock()
	var lines []string
	for _, c := range srv.stored {
		if len(c.Body) > 0 && !bytes.HasSuffix(c.Body, []byte("\n")) {
			t.Fatalf("chunk %d does not end at a line: %q", c.Seq, c.Body[len(c.Body)-10:])
		}
		lines = append(lines, strings.Split(strings.TrimSuffix(string(c.Body), "\n"), "\n")...)
	}
	for _, l := range lines {
		if len(l) > deploy.MaxLogLine || !strings.HasPrefix(l, "==> ") && strings.Trim(l, "가") != "" && l != "next" && l != "" {
			t.Fatalf("line of %d bytes: %q...", len(l), l[:min(len(l), 20)])
		}
	}
	if got := strings.Join(lines, ""); strings.Count(got, "가") != len(line)/3 {
		t.Fatalf("lost text: %d of %d characters", strings.Count(got, "가"), len(line)/3)
	}
}

// 서버가 멈춰도 명령 출력은 막히지 않고, 남겨 두는 양은 MaxQueued에서 멈추며 버린 부분은 번호를 건너뛰어 서버가 안다.
func TestPipeBoundedWhileServerStalls(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	release := make(chan struct{})
	srv.setHook(func(w http.ResponseWriter, c protocol.LogChunk) bool {
		select {
		case <-release:
			return false
		case <-time.After(time.Minute):
			return true
		}
	})
	line := strings.Repeat("x", 1023) + "\n"
	input := strings.Repeat(line, 20<<10) // 20MiB
	start := time.Now()
	r, err := Pipe(t.Context(), dir, deploy.LogStageBuild, "docker build", strings.NewReader(input), Options{Drain: 100 * time.Millisecond})
	if err != nil || time.Since(start) > 10*time.Second {
		t.Fatalf("Pipe took %v: %v", time.Since(start), err)
	}
	if !strings.HasPrefix(r.Summary, "...") {
		t.Fatalf("summary = %q", r.Summary[:20])
	}
	// 보내지 못한 출력이 빌더 디스크에 남는 양도 상한 안이다.
	var used int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				used += info.Size()
			}
		}
		return nil
	})
	if used > MaxQueued+64<<10 {
		t.Fatalf("log directory holds %d bytes", used)
	}
	close(release)
	srv.setHook(nil)
	flush(t, dir)
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if !srv.gap || !srv.ended || len(srv.stored) == 0 {
		t.Fatalf("gap = %v, ended = %v, chunks = %d", srv.gap, srv.ended, len(srv.stored))
	}
}

// 분류는 가리기 전 원문으로 하고, 요약은 가린다.
func TestPipeClassifiesRawOutput(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	for _, tc := range []struct {
		output string
		code   deploy.ReasonCode
	}{
		{"token=connection refused\n", ""},
		{"connection refused\nERROR: process \"/bin/sh -c make\" did not complete successfully: exit code: 2\n", deploy.BuildFailed},
	} {
		r := runPipe(t, dir, deploy.LogStageBuild, "docker build", tc.output)
		if r.Code != tc.code || strings.Contains(r.Summary, "token=connection") {
			t.Errorf("%q: result = %+v, want code %q", tc.output, r, tc.code)
		}
	}
}

// 가릴 값을 읽지 못하면 출력을 읽지 않고 실패한다.
func TestPipeFailsWithoutSecrets(t *testing.T) {
	for name, secrets := range map[string]string{"missing": "", "truncated": "basic\x00tester\x00hub+secret", "unknown record": "other\x00value\x00"} {
		t.Run(name, func(t *testing.T) {
			srv := newLogServer(t)
			dir := logDir(t, srv.URL)
			path := filepath.Join(dir, "secrets")
			if secrets == "" {
				_ = os.Remove(path)
			} else if err := os.WriteFile(path, []byte(secrets), 0o600); err != nil {
				t.Fatal(err)
			}
			in := strings.NewReader("hub+secret/value=\n")
			if _, err := Pipe(t.Context(), dir, deploy.LogStageBuild, "docker build", in, fast); err == nil {
				t.Fatal("Pipe succeeded without the secrets to mask")
			}
			if len(srv.allReceived()) > 0 {
				t.Fatalf("sent %q", srv.allReceived())
			}
		})
	}
}

// 일시적 오류면 같은 번호·같은 내용으로 다시 보내고, 못 보낸 조각은 다음 명령이 이어 보낸다.
func TestPipeRetriesSameSeq(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	var mu sync.Mutex
	failures := 0
	srv.setHook(func(w http.ResponseWriter, c protocol.LogChunk) bool {
		mu.Lock()
		defer mu.Unlock()
		if failures < 2 {
			failures++
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	runPipe(t, dir, deploy.LogStageSource, "fetch repository", "cloned\n")
	runPipe(t, dir, deploy.LogStageBuild, "docker build", "built\n")
	flush(t, dir)
	if got := srv.text(); got != "==> fetch repository\ncloned\n==> docker build\nbuilt\n" {
		t.Fatalf("log = %q", got)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	var seqs []int64
	var stages []deploy.LogStage
	for _, c := range srv.stored {
		seqs = append(seqs, c.Seq)
		stages = append(stages, c.Stage)
	}
	if srv.gap || !srv.ended || !slices.Equal(seqs, []int64{1, 2, 3}) || !slices.Equal(stages, []deploy.LogStage{"source", "build", "build"}) {
		t.Fatalf("stored seq %v stages %v gap %v ended %v", seqs, stages, srv.gap, srv.ended)
	}
}

// 서버가 받지 않는다고 답하면(토큰 만료·무효) 그 빌드의 나머지는 보내지 않는다.
func TestPipeStopsWhenRejected(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	srv.setHook(func(w http.ResponseWriter, c protocol.LogChunk) bool {
		_ = json.NewEncoder(w).Encode(protocol.LogResponse{Accepted: false})
		return true
	})
	runPipe(t, dir, deploy.LogStageSource, "fetch repository", "one\n")
	before := len(srv.allReceived())
	runPipe(t, dir, deploy.LogStageBuild, "docker build", "two\n")
	flush(t, dir)
	if len(srv.allReceived()) != before {
		t.Fatalf("sent after rejection: %q", srv.allReceived())
	}
}

// 앞 명령의 처리기가 비정상으로 끝났으면(빌드 스크립트가 gap을 남김) 번호를 건너뛰어 서버가 빠진 부분을 안다.
func TestPipeGapAfterBrokenCommand(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	runPipe(t, dir, deploy.LogStageSource, "fetch repository", "one\n")
	if err := os.WriteFile(filepath.Join(dir, "gap"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runPipe(t, dir, deploy.LogStageBuild, "docker build", "two\n")
	flush(t, dir)
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if !srv.gap || !srv.ended {
		t.Fatalf("gap = %v, ended = %v", srv.gap, srv.ended)
	}
}

// 서버가 응답하지 않아도 flush는 정한 시간 안에 끝난다.
func TestFlushBounded(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	stalled := make(chan struct{})
	t.Cleanup(func() { close(stalled) }) // 서버를 닫기 전에 멈춘 요청을 푼다.
	srv.setHook(func(w http.ResponseWriter, c protocol.LogChunk) bool {
		<-stalled
		return true
	})
	runPipe(t, dir, deploy.LogStageBuild, "docker build", "one\n")
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_ = Flush(ctx, dir, Options{Flush: 2 * time.Second})
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("flush took %v", d)
	}
}
