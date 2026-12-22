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
	"syscall"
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

// fast는 시험의 처리기 설정이다. flush는 실제와 같은 시간(재시도 간격 포함)을 쓴다. 다 보내면 바로 끝난다.
var fast = Options{}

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

// 여러 줄 개인 키는 명령을 넘어 끝 표시까지 가린다. 키 시작이 든 첫 조각을 잃어도 뒤 조각에 키 본문이 없다.
func TestPipeKeyStateAcrossCommandsAndLostChunk(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	// 첫 명령의 조각(1번)은 서버에 닿지 않는다(받았다고 답하고 버린다).
	var mu sync.Mutex
	var dropped []byte
	srv.setHook(func(w http.ResponseWriter, c protocol.LogChunk) bool {
		if c.Seq != 1 {
			return false
		}
		mu.Lock()
		dropped = c.Body
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(protocol.LogResponse{Accepted: true})
		return true
	})
	runPipe(t, dir, deploy.LogStageBuild, "docker build", "before\n-----BEGIN PRIVATE KEY-----\nKEYBODYONE\n")
	runPipe(t, dir, deploy.LogStageBuild, "docker push", "KEYBODYTWO\n-----END PRIVATE KEY-----\nafter\n")
	flush(t, dir)
	mu.Lock()
	defer mu.Unlock()
	if !bytes.Contains(dropped, []byte("before\n")) {
		t.Fatalf("the first chunk = %q, want the one with the key start", dropped)
	}
	stored := srv.text()
	if all := srv.allReceived(); strings.Contains(all, "KEYBODY") || strings.Contains(stored, "before") ||
		!strings.Contains(stored, "==> docker push\n") || !strings.HasSuffix(stored, "after\n") {
		t.Fatalf("received %q, stored %q", all, stored)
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
	r, err := Pipe(t.Context(), dir, deploy.LogStageBuild, "docker build", strings.NewReader(input), Options{})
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
		// 로컬 빌더처럼 원문의 마지막 2000바이트로만 분류한다.
		{"connection refused\n" + strings.Repeat("y", 1981), ""},
		{"connection refused\n" + strings.Repeat("y", 1982), deploy.BuildFailed},
		{"connection refused\n" + strings.Repeat("y", 3000), deploy.BuildFailed},
	} {
		r := runPipe(t, dir, deploy.LogStageBuild, "docker build", tc.output)
		if r.Code != tc.code || strings.Contains(r.Summary, "token=connection") {
			t.Errorf("%.40q (%d bytes): result code %q, want %q", tc.output, len(tc.output), r.Code, tc.code)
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
	runPipe(t, dir, deploy.LogStageBuild, "docker build", "two\n")
	flush(t, dir)
	// 첫 조각이 거절된 뒤의 조각은 보내지 않는다.
	if got := srv.allReceived(); !strings.Contains(got, "one\n") || strings.Contains(got, "two") {
		t.Fatalf("received %q, want only the rejected first chunk", got)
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

// waitReceived는 서버가 seq 번 조각을 받을 때까지(최대 10초) 기다린다.
func (s *logServer) waitReceived(t *testing.T, seq int64) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		got := s.next > seq
		s.mu.Unlock()
		if got {
			return
		}
	}
	t.Fatalf("chunk %d did not arrive", seq)
}

// 상태를 적지 못하면(디스크 가득 참 등) 그 뒤 조각은 보내지 않고, 다음 명령은 번호를 다시 쓰지 않아 서버가 빠진 부분을
// 알고 다음 명령의 로그를 저장한다.
func TestPipeStateWriteFailure(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	in, out := io.Pipe()
	done := make(chan Result, 1)
	go func() {
		r, _ := Pipe(t.Context(), dir, deploy.LogStageBuild, "docker build", in, fast)
		done <- r
	}()
	_, _ = out.Write([]byte("one\n"))
	srv.waitReceived(t, 1)
	// 상태 파일을 새로 쓰지 못하게 한다(새 내용을 쓰는 임시 파일 자리를 폴더로 막는다).
	blocked := filepath.Join(dir, "state.new")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _ = out.Write([]byte("two\nERROR: process \"/bin/sh -c make\" did not complete successfully: exit code: 2\n"))
	_ = out.Close()
	r := <-done
	if r.Code != deploy.BuildFailed || !strings.HasSuffix(r.Summary, "exit code: 2") {
		t.Fatalf("result = %+v, want the failure classified and summarized as usual", r)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	runPipe(t, dir, deploy.LogStageBuild, "docker push", "three\n")
	flush(t, dir)
	got := srv.text()
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if !srv.gap || !srv.ended || !strings.Contains(got, "one\n") || !strings.Contains(got, "==> docker push\nthree\n") {
		t.Fatalf("gap = %v, ended = %v, log %q", srv.gap, srv.ended, got)
	}
}

// 가리는 쪽이 멈추면(디스크 쓰기가 멈춤 등) 명령 출력은 막히지 않고, 입력이 끝나면 기다리지 않고 원문으로 분류한 결과를
// 돌려준다. 요약은 남기지 않고, 다음 명령은 번호를 건너뛰어 서버가 빠진 부분을 안다.
func TestPipeDoesNotBlockWhenStalled(t *testing.T) {
	srv := newLogServer(t)
	dir := logDir(t, srv.URL)
	opts := Options{Stall: 300 * time.Millisecond}
	in, out := io.Pipe()
	done := make(chan Result, 1)
	go func() {
		r, _ := Pipe(t.Context(), dir, deploy.LogStageBuild, "docker build", in, opts)
		done <- r
	}()
	_, _ = out.Write([]byte("one\n"))
	srv.waitReceived(t, 1)
	// 상태 파일 쓰기가 끝나지 않게 한다(새 내용을 쓰는 임시 파일 자리를 읽는 쪽이 없는 FIFO로 바꾼다).
	fifo := filepath.Join(dir, "state.new")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // 멈춘 쓰기를 푼다.
		if f, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_, _ = io.Copy(io.Discard, f)
			_ = f.Close()
		}
	})
	start := time.Now()
	line := strings.Repeat("x", 1023) + "\n"
	for range 8 << 10 { // 8MiB, 받아 둘 수 있는 양보다 크다
		if _, err := out.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = out.Write([]byte("ERROR: process \"/bin/sh -c make\" did not complete successfully: exit code: 2\n"))
	_ = out.Close()
	var r Result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Pipe did not return while the masking side was stalled")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("writing the output and finishing took %v", d)
	}
	if r.Code != deploy.BuildFailed || r.Summary != "" {
		t.Fatalf("result = %+v, want the raw classification and no summary", r)
	}
	if strings.Contains(srv.allReceived(), "exit code: 2") {
		t.Fatal("output after the stall was sent")
	}
}
