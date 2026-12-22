package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/logship"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// 시험 바이너리를 처리기로 다시 실행한다(os/exec 시험과 같은 방식).
const asHelper = "LIFTOFF_BUILDLOG_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(asHelper) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const testToken = "token-0123456789"

// logAPI는 로그 API처럼 조각을 받는 시험 서버다.
type logAPI struct {
	mu     sync.Mutex
	chunks []protocol.LogChunk
}

func (a *logAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	seq, _ := strconv.ParseInt(r.URL.Query().Get("seq"), 10, 64)
	a.mu.Lock()
	a.chunks = append(a.chunks, protocol.LogChunk{Seq: seq, End: r.URL.Query().Get("end") == "true", Body: body})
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

type serveProc struct {
	socket string
	cmd    *exec.Cmd
	exited chan struct{}
}

// startServe는 처리기 serve를 띄우고 ready를 기다린다.
func startServe(t *testing.T, api *logAPI) *serveProc {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	dir, err := os.MkdirTemp("", "lb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := &serveProc{socket: filepath.Join(dir, "s"), exited: make(chan struct{})}
	p.cmd = exec.Command(os.Args[0], "serve", "--socket", p.socket, "--url", srv.URL+"/build/v1") // #nosec G204 G702 -- 시험 바이너리다.
	p.cmd.Env = append(os.Environ(), asHelper+"=1")
	p.cmd.Stdin = strings.NewReader(testToken)
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(out).ReadString('\n')
		ready <- line
		_, _ = io.Copy(io.Discard, out)
		_ = p.cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		<-p.exited
	})
	select {
	case line := <-ready:
		if line != "ready\n" {
			t.Fatalf("serve said %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve was not ready")
	}
	return p
}

func (p *serveProc) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

// flush는 남은 조각과 끝 표시를 보내게 하고 serve가 끝나기를 기다린다.
func (p *serveProc) flush(t *testing.T) {
	t.Helper()
	if out, err := helper(t, nil, "flush", "--socket", p.socket); err != nil {
		t.Fatalf("flush: %v %s", err, out)
	}
	select {
	case <-p.exited:
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not end")
	}
}

func helper(t *testing.T, env []string, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...) // #nosec G204 G702 -- 시험 바이너리다.
	cmd.Env = append(append(os.Environ(), asHelper+"=1"), env...)
	return cmd.CombinedOutput()
}

// runCommand는 처리기 run으로 셸 명령을 실행하고 결과 파일의 결과와 넘김 여부를 돌려준다. 셸은 SERVE_PID로 serve를 안다.
func runCommand(t *testing.T, p *serveProc, stage, what, script string) (outcome, shipped string) {
	t.Helper()
	result := filepath.Join(t.TempDir(), "result")
	out, err := helper(t, []string{"SERVE_PID=" + strconv.Itoa(p.cmd.Process.Pid)}, "run", "--socket", p.socket,
		"--stage", stage, "--what", what, "--timeout", "60s", "--result", result, "--", "sh", "-c", script)
	if err != nil {
		t.Fatalf("run %q: %v %s", what, err, out)
	}
	b, err := os.ReadFile(result) // #nosec G304 -- 시험 임시 폴더다.
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.SplitN(string(b), "\n", 4)
	return fields[0], fields[2]
}

// folderBytes는 로그 폴더(소켓이 있는 폴더)의 파일 크기 합이다.
func folderBytes(t *testing.T, socket string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(filepath.Dir(socket), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func numbered(from, to int, suffix string) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&b, "line %d %s\n", i, suffix)
	}
	return b.String()
}

// serve가 멈춰 있어도 명령은 기다리지 않고 끝나며, 멈춘 동안 낸 줄은 serve가 다시 돌면 빠짐없이 가려서 보낸다. 앞 명령에서
// 이어진 개인 키 상태도 그대로다.
func TestRunDoesNotLoseLinesWhileServeStalls(t *testing.T) {
	api := &logAPI{}
	p := startServe(t, api)
	if outcome, shipped := runCommand(t, p, "source", "fetch repository", "echo '-----BEGIN PRIVATE KEY-----'"); outcome != "ok" || shipped != "1" {
		t.Fatalf("first command = %s shipped %s", outcome, shipped)
	}
	// 명령이 serve를 멈춘 뒤 소켓 버퍼(수백 KB)보다 많은 줄을 낸다. 끝날 때까지 serve는 멈춰 있다.
	const lines = 30000
	script := "kill -STOP $SERVE_PID; echo KEYBODY; echo '-----END PRIVATE KEY-----'; seq 1 " + strconv.Itoa(lines) +
		" | sed 's/.*/line & " + testToken + "/'; exit 1"
	if outcome, shipped := runCommand(t, p, "build", "docker build", script); outcome != "failed" || shipped != "1" {
		t.Fatalf("stalled command = %s shipped %s, want failed and handed over", outcome, shipped)
	}
	if size := folderBytes(t, p.socket); size > logship.MaxQueued+1<<20 {
		t.Fatalf("log folder holds %d bytes while serve is stopped", size)
	}
	p.signal(t, syscall.SIGCONT)
	if outcome, shipped := runCommand(t, p, "build", "docker push", "echo pushed"); outcome != "ok" || shipped != "1" {
		t.Fatalf("command after resume = %s shipped %s", outcome, shipped)
	}
	p.flush(t)

	text, chunks := api.text()
	for _, leaked := range []string{"KEYBODY", testToken} {
		if strings.Contains(text, leaked) {
			t.Fatalf("log contains %q", leaked)
		}
	}
	if !strings.Contains(text, "==> docker build\n") {
		t.Fatalf("log has no header for the stalled command:\n%.300s", text)
	}
	if want := numbered(1, lines, "[redacted]") + "==> docker push\npushed\n"; !strings.HasSuffix(text, want) {
		t.Fatalf("log does not end with every line of the stalled command and the next one; tail:\n%s", text[max(0, len(text)-300):])
	}
	for i, c := range chunks {
		if c.Seq != int64(i+1) || c.End != (i == len(chunks)-1) {
			t.Fatalf("chunk %d = seq %d end %v, want contiguous numbers and one end mark", i, c.Seq, c.End)
		}
	}
}

// serve가 오래 멈춰 출력이 상한을 넘어도 명령은 기다리지 않고, 로그 폴더는 상한 안이다. 다시 돌면 오래된 줄을 버린 자리는
// 번호를 건너뛰고(받지 못한 부분) 끝부분과 끝 표시를 보낸다.
func TestRunSpoolStaysBoundedWhileServeStalls(t *testing.T) {
	api := &logAPI{}
	p := startServe(t, api)
	// 약 6MB의 진행 표시(숫자가 없어 가리기 정규식을 돌리지 않는다) 뒤에 번호 붙은 마지막 줄들을 낸다.
	const progress = "progress progress progress progress progress progress progress progress progress progress"
	script := "kill -STOP $SERVE_PID; yes '" + progress + "' | head -n 70000; seq 1 1000 | sed 's/.*/line & end/'"
	if outcome, shipped := runCommand(t, p, "build", "docker build", script); outcome != "ok" || shipped != "1" {
		t.Fatalf("stalled command = %s shipped %s, want ok and handed over", outcome, shipped)
	}
	if size := folderBytes(t, p.socket); size > logship.MaxQueued+1<<20 {
		t.Fatalf("log folder holds %d bytes while serve is stopped, want at most about %d", size, logship.MaxQueued)
	}
	p.signal(t, syscall.SIGCONT)
	p.flush(t)

	text, chunks := api.text()
	if !strings.HasSuffix(text, progress+"\n"+numbered(1, 1000, "end")) {
		t.Fatalf("log does not end with the last lines; tail:\n%s", text[max(0, len(text)-300):])
	}
	// 서버는 번호 1부터 받으므로 빠진 번호가 맨 앞이어도 받지 못한 부분이다.
	gap, prev := false, int64(0)
	for _, c := range chunks {
		gap = gap || c.Seq > prev+1
		prev = c.Seq
	}
	if !gap || !chunks[len(chunks)-1].End || len(text) > logship.MaxQueued+1<<20 {
		t.Fatalf("got %d bytes in %d chunks (gap %v, end %v); want a skipped number, the end mark and a bounded log",
			len(text), len(chunks), gap, chunks[len(chunks)-1].End)
	}
}

// run이 명령 도중에 죽으면 끝 기록이 없어 개인 키 상태를 모르므로 serve는 끝 표시를 보내지 않는다(받지 못한 부분으로 보인다).
func TestServeWithoutEndMarkWhenRunDies(t *testing.T) {
	api := &logAPI{}
	p := startServe(t, api)
	result := filepath.Join(t.TempDir(), "result")
	// 셸의 부모가 run이다.
	if _, err := helper(t, nil, "run", "--socket", p.socket, "--stage", "build", "--what", "docker build", "--timeout", "60s",
		"--result", result, "--", "sh", "-c", "echo '-----BEGIN PRIVATE KEY-----'; kill -KILL $PPID"); err == nil {
		t.Fatal("run survived")
	}
	p.flush(t)
	text, chunks := api.text()
	if len(chunks) > 0 && chunks[len(chunks)-1].End {
		t.Fatalf("log %q ends with an end mark", text)
	}
}
