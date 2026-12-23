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
	fields := runResult(t, p, stage, what, script)
	return fields[0], fields[2]
}

// runResult는 runCommand와 같고 결과 파일의 네 칸(결과, 사유 코드, 넘김 여부, 요약)을 돌려준다.
func runResult(t *testing.T, p *serveProc, stage, what, script string) [4]string {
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
	var fields [4]string
	copy(fields[:], strings.SplitN(string(b), "\n", 4))
	return fields
}

// addSecret은 처리기 secret으로 가릴 값을 더한다.
func addSecret(t *testing.T, p *serveProc, user, value string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "secret", "--socket", p.socket, "--user", user) // #nosec G204 G702 -- 시험 바이너리다.
	cmd.Env = append(os.Environ(), asHelper+"=1")
	cmd.Stdin = strings.NewReader(value)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("secret: %v %s", err, out)
	}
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
	if outcome, shipped := runCommand(t, p, "source", "fetch repository", "echo '-----BEGIN PRIVATE KEY-----'"); outcome != "ok" || shipped != "1" { // gitleaks:allow 가리기 시험용 가짜 값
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
		"--result", result, "--", "sh", "-c", "echo '-----BEGIN PRIVATE KEY-----'; kill -KILL $PPID"); err == nil { // gitleaks:allow 가리기 시험용 가짜 값
		t.Fatal("run survived")
	}
	p.flush(t)
	text, chunks := api.text()
	if len(chunks) > 0 && chunks[len(chunks)-1].End {
		t.Fatalf("log %q ends with an end mark", text)
	}
}

// 명령을 시작할 때 serve가 멈췄거나 죽었어도 명령은 serve를 기다리지 않고, 로그 폴더의 가릴 값(serve가 멈춘 뒤 등록한 값
// 포함)으로 가려 요약을 내고 줄을 끝까지 넘긴다. 앞 명령의 개인 키 상태도 이어진다. 멈춘 serve가 다시 돌면 그 줄을 빠짐없이
// 끝 표시와 함께 보내고, 죽은 serve는 flush가 serve_dead로 알린다.
func TestRunDoesNotWaitForServeAtCommandStart(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL} {
		t.Run(sig.String(), func(t *testing.T) {
			api := &logAPI{}
			p := startServe(t, api)
			p.signal(t, sig)
			if sig == syscall.SIGKILL {
				<-p.exited
			}
			addSecret(t, p, "tester", "hunter2-secret")
			if outcome, shipped := runCommand(t, p, "source", "fetch repository", "echo '-----BEGIN PRIVATE KEY-----'"); outcome != "ok" || shipped != "1" { // gitleaks:allow 가리기 시험용 가짜 값
				t.Fatalf("first command = %s shipped %s", outcome, shipped)
			}
			r := runResult(t, p, "build", "docker build",
				"echo KEYBODY; echo '-----END PRIVATE KEY-----'; echo 'pw hunter2-secret token "+testToken+"'; echo 'ERROR: exit code: 2'; exit 1")
			if r[0] != "failed" || r[1] != "build_failed" || r[2] != "1" {
				t.Fatalf("second command = %q, want a classified failure handed over", r)
			}
			for _, leaked := range []string{"KEYBODY", "hunter2-secret", testToken} {
				if strings.Contains(r[3], leaked) {
					t.Fatalf("summary %q contains %q", r[3], leaked)
				}
			}
			if !strings.Contains(r[3], "pw [redacted] token [redacted]") {
				t.Fatalf("summary = %q", r[3])
			}

			if sig == syscall.SIGKILL {
				if out, err := helper(t, nil, "flush", "--socket", p.socket); err != nil || string(out) != logship.CutServeDead {
					t.Fatalf("flush = %q, %v; want %q", out, err, logship.CutServeDead)
				}
				return
			}
			p.signal(t, syscall.SIGCONT)
			p.flush(t)
			text, chunks := api.text()
			for _, leaked := range []string{"KEYBODY", "hunter2-secret", testToken} {
				if strings.Contains(text, leaked) {
					t.Fatalf("log contains %q:\n%s", leaked, text)
				}
			}
			if text != "==> fetch repository\n[redacted]\n==> docker build\n[redacted]\n[redacted]\npw [redacted] token [redacted]\nERROR: exit code: 2\n" {
				t.Fatalf("log = %q", text)
			}
			for i, c := range chunks {
				if c.Seq != int64(i+1) || c.End != (i == len(chunks)-1) {
					t.Fatalf("chunk %d = seq %d end %v, want contiguous numbers and one end mark", i, c.Seq, c.End)
				}
			}
		})
	}
}

// 로그 폴더의 가릴 값 파일을 읽지 못하면(쓰다 끊긴 기록) 그 명령의 로그는 넘기지 않고 요약도 남기지 않는다. 결과와 분류는
// 그대로다.
func TestRunWithoutLogsWhenSecretsUnreadable(t *testing.T) {
	api := &logAPI{}
	p := startServe(t, api)
	f, err := os.OpenFile(filepath.Join(filepath.Dir(p.socket), "secrets"), os.O_WRONLY|os.O_APPEND, 0) // #nosec G304 -- 시험 임시 폴더다.
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"value":"aHVudGVy`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	r := runResult(t, p, "build", "docker build", "echo 'UNMASKED hunter2-secret'; echo 'ERROR: exit code: 2'; exit 1")
	if r[0] != "failed" || r[1] != "build_failed" || r[2] != "0" || r[3] != "" {
		t.Fatalf("result = %q, want a classified failure without logs or a summary", r)
	}
	p.flush(t)
	if text, _ := api.text(); strings.Contains(text, "docker build") || strings.Contains(text, "UNMASKED") {
		t.Fatalf("log = %q, want nothing from the command", text)
	}
}

// script는 단계마다 실행할 셸 스크립트를 쓰고, 모르는 단계면 아무것도 쓰지 않고 실패한다.
func TestScript(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"script", "start"}, true},
		{[]string{"script", "build"}, true},
		{[]string{"script", "finish"}, true},
		{[]string{"script", "other"}, false},
		{[]string{"script"}, false},
	} {
		cmd := exec.CommandContext(t.Context(), exe, tc.args...) // #nosec G204 -- 시험 바이너리를 다시 실행한다.
		cmd.Env = append(os.Environ(), asHelper+"=1")
		out, err := cmd.Output()
		if (err == nil) != tc.ok || (len(out) > 0) != tc.ok {
			t.Errorf("%q = %d bytes, %v; want a script %v", tc.args, len(out), err, tc.ok)
			continue
		}
		check := exec.CommandContext(t.Context(), "bash", "-n")
		check.Stdin = strings.NewReader(string(out))
		if msg, err := check.CombinedOutput(); err != nil {
			t.Errorf("%q is not a valid script: %v\n%s", tc.args, err, msg)
		}
	}
}
