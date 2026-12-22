package awsbuild

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// logChunk는 시험용 로그 서버가 받은 조각 하나다.
type logChunk struct {
	stage, auth string
	seq         int
	end         bool
	body        string
}

type logRecorder struct {
	mu     sync.Mutex
	chunks []logChunk
}

func (r *logRecorder) handler(onChunk func(logChunk)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		q := req.URL.Query()
		seq, _ := strconv.Atoi(q.Get("seq"))
		c := logChunk{stage: q.Get("stage"), auth: req.Header.Get("Authorization"), seq: seq, end: q.Get("end") == "1", body: string(body)}
		r.mu.Lock()
		r.chunks = append(r.chunks, c)
		r.mu.Unlock()
		if onChunk != nil {
			onChunk(c)
		}
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}
}

func (r *logRecorder) all() []logChunk {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]logChunk(nil), r.chunks...)
}

const (
	scriptLogToken = "test-log-token-0123456789abcdef"
	scriptHubValue = "fake+hub/value="
)

type scriptLogRun struct {
	raw            string
	result, reason string
	dir            string
	elapsed        time.Duration
}

// runLogScript는 docker build가 build 내용을 실행하는 빌드 스크립트를 돌린다. logURL이 비어 있으면 로그를 보내지 않는다.
func runLogScript(t *testing.T, logURL, build string, env ...string) scriptLogRun {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	gitScriptTest(t, "", "init", "-q", "--initial-branch=main", repo)
	writeScriptFile(t, repo, "Dockerfile", "FROM scratch\n", 0o600)
	commitScriptTest(t, repo)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeScriptFile(t, bin, "iptables", "#!/bin/sh\nexit 0\n", 0o700)
	writeScriptFile(t, bin, "aws", "#!/bin/sh\ncase $1 in ssm) echo '"+scriptHubValue+"';; ecr) echo ecr-value;; esac\n", 0o700)
	writeScriptFile(t, bin, "docker", `#!/usr/bin/env bash
dir=`+dir+`
case "$1" in
login) cat >/dev/null ;;
build)
`+build+`
;;
esac
`, 0o700)
	cmd := exec.CommandContext(t.Context(), "bash", "-c", buildScript+`
bash -c 'printf "\nRESULT:%s:%s\n" "${LIFTOFF_RESULT:-}" "${LIFTOFF_FAILURE:-}"'
`)
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMPDIR=" + dir, "LIFTOFF_REPO_URL=file://" + repo,
		"LIFTOFF_BRANCH=main", "LIFTOFF_DOCKERHUB_USERNAME=tester", "LIFTOFF_BUILD_SECONDS=120s", "LIFTOFF_BUILD_DURATION=2m0s"}
	if logURL != "" {
		cmd.Env = append(cmd.Env, "LIFTOFF_LOG_URL="+logURL, "LIFTOFF_LOG_TOKEN="+scriptLogToken)
	}
	cmd.Env = append(cmd.Env, env...)
	start := time.Now()
	raw, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("script exited: %v\n%s", err, raw)
	}
	_, status, found := strings.Cut(string(raw), "\nRESULT:")
	fields := strings.Split(strings.TrimSpace(status), ":")
	if !found || len(fields) != 2 {
		t.Fatalf("no script result:\n%s", raw)
	}
	reason, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	return scriptLogRun{raw: string(raw), result: fields[0], reason: string(reason), dir: dir, elapsed: elapsed}
}

func TestBuildScriptSendsLogs(t *testing.T) {
	hubDerived := base64.StdEncoding.EncodeToString([]byte("tester:" + scriptHubValue))
	release := filepath.Join(t.TempDir(), "released")
	// 표식을 내고 로그 서버가 받을 때까지(최대 20초) 기다린 뒤, 비밀값을 출력하고 실패한다.
	build := `printf '\e[32mMARKER-LINE\e[0m\n'
for _ in $(seq 200); do [[ -e "` + release + `" ]] && break; sleep 0.1; done
if [[ -e "` + release + `" ]]; then echo ok > "$dir/waited"; else echo timeout > "$dir/waited"; fi
echo "hub ` + scriptHubValue + ` derived ` + hubDerived + ` token ` + scriptLogToken + `"
printf '%065530d` + scriptHubValue + `\n' 0
printf 'progress 10%%\rprogress 100%%\n'
echo 'last error'
exit 1`
	var rec logRecorder
	var once sync.Once
	srv := httptest.NewServer(rec.handler(func(c logChunk) {
		if strings.Contains(c.body, "MARKER-LINE") {
			once.Do(func() { _ = os.WriteFile(release, nil, 0o600) })
		}
	}))
	defer srv.Close()

	got := runLogScript(t, srv.URL+"/build/v1/logs", build)
	if waited, _ := os.ReadFile(filepath.Join(got.dir, "waited")); strings.TrimSpace(string(waited)) != "ok" {
		t.Fatalf("the marker line did not reach the log server before the build finished (waited = %q)", waited)
	}
	if got.result != "failed" || !strings.HasPrefix(got.reason, "docker build failed: ") || !strings.HasSuffix(got.reason, "progress 100%\nlast error") {
		t.Fatalf("result = %q, reason = %q", got.result, got.reason)
	}
	for _, leaked := range []string{"MARKER-LINE", "last error", scriptLogToken, scriptHubValue} {
		if strings.Contains(got.raw, leaked) {
			t.Fatalf("script output contains %q:\n%s", leaked, got.raw)
		}
	}
	for _, leaked := range []string{scriptLogToken, scriptHubValue, hubDerived} {
		if strings.Contains(got.reason, leaked) {
			t.Fatalf("failure reason contains %q: %q", leaked, got.reason)
		}
	}

	chunks := rec.all()
	var text strings.Builder
	var stages []string
	for i, c := range chunks {
		if c.auth != "Bearer "+scriptLogToken {
			t.Fatalf("chunk %d authorization = %q", i, c.auth)
		}
		if c.seq != i+1 {
			t.Fatalf("chunk %d seq = %d; chunks = %+v", i, c.seq, chunks)
		}
		if c.end != (i == len(chunks)-1) {
			t.Fatalf("chunk %d end = %v, want only the last chunk to end the log", i, c.end)
		}
		if c.body != "" && !strings.HasSuffix(c.body, "\n") {
			t.Fatalf("chunk %d does not end at a line boundary: %q", i, c.body)
		}
		if len(stages) == 0 || stages[len(stages)-1] != c.stage {
			stages = append(stages, c.stage)
		}
		text.WriteString(c.body)
	}
	if strings.Join(stages, ",") != "source,build" {
		t.Fatalf("stages = %v, want source then build", stages)
	}
	log := text.String()
	for _, leaked := range []string{scriptLogToken, scriptHubValue, hubDerived, "\x1b", "\r", "fake+hub"} {
		if strings.Contains(log, leaked) {
			t.Fatalf("log contains %q", leaked)
		}
	}
	for _, line := range strings.Split(log, "\n") {
		if len(line) > 65536 {
			t.Fatalf("log line is %d bytes; lines are split at 64 KiB", len(line))
		}
	}
	for _, want := range []string{"==> fetch repository\n", "==> docker build\nMARKER-LINE\n", "hub [redacted] derived [redacted] token [redacted]\n", "progress 10%\nprogress 100%\nlast error\n"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log does not contain %q:\n%.2000s", want, log)
		}
	}
}

// 로그 서버가 없거나 응답하지 않아도 빌드 결과는 로그를 보내지 않을 때와 같다.
func TestBuildScriptLogServerFailures(t *testing.T) {
	build := `echo 'step output'
echo 'last error'
exit 1`
	want := runLogScript(t, "", build)

	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	stuck := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stuck:
		case <-r.Context().Done():
		}
	}))
	defer hanging.Close()
	defer close(stuck)
	rejecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer rejecting.Close()

	for name, url := range map[string]string{"closed": closedURL, "hanging": hanging.URL, "rejecting": rejecting.URL} {
		t.Run(name, func(t *testing.T) {
			got := runLogScript(t, url+"/build/v1/logs", build)
			if got.result != want.result || got.reason != want.reason {
				t.Fatalf("result = %q %q, want %q %q", got.result, got.reason, want.result, want.reason)
			}
			if strings.Contains(got.raw, scriptLogToken) || strings.Contains(got.raw, "step output") {
				t.Fatalf("script output leaked the build output or token:\n%s", got.raw)
			}
			// 끝 표시를 보내는 데 쓰는 시간은 상한이 있다.
			if got.elapsed > want.elapsed+30*time.Second {
				t.Fatalf("build took %s with a %s log server, %s without logs", got.elapsed, name, want.elapsed)
			}
		})
	}
}

// 수십 MB를 출력해도 로그 가지가 빌드를 늦추지 않는다.
func TestBuildScriptLargeOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("writes tens of megabytes")
	}
	// 줄바꿈 있는 출력 20MB와 줄바꿈 없는 출력 10MB다.
	build := `start=$EPOCHREALTIME
yes 'build output line with some padding to look like a real docker build log' | head -c 20000000
head -c 10000000 /dev/zero | tr '\0' x
echo
printf '%s %s\n' "$start" "$EPOCHREALTIME" > "$dir/build-time"
exit 1`
	var rec logRecorder
	srv := httptest.NewServer(rec.handler(nil))
	defer srv.Close()
	buildTime := func(r scriptLogRun) time.Duration {
		raw, err := os.ReadFile(filepath.Join(r.dir, "build-time"))
		if err != nil {
			t.Fatal(err)
		}
		var start, end float64
		fields := strings.Fields(string(raw))
		start, _ = strconv.ParseFloat(fields[0], 64)
		end, _ = strconv.ParseFloat(fields[1], 64)
		return time.Duration((end - start) * float64(time.Second))
	}
	without := runLogScript(t, "", build)
	with := runLogScript(t, srv.URL+"/build/v1/logs", build)
	if with.result != without.result || with.reason != without.reason {
		t.Fatalf("result = %q %q, want %q %q", with.result, with.reason, without.result, without.reason)
	}
	if a, b := buildTime(with), buildTime(without); a > 3*b+2*time.Second {
		t.Fatalf("the build command took %s with logs and %s without", a, b)
	}
	// 따라잡지 못한 앞부분은 건너뛸 수 있지만 끝부분과 끝 표시는 도착한다.
	chunks := rec.all()
	var text strings.Builder
	for _, c := range chunks {
		text.WriteString(c.body)
	}
	if len(chunks) == 0 || !chunks[len(chunks)-1].end || !strings.HasSuffix(text.String(), strings.Repeat("x", 100)+"\n") {
		t.Fatalf("got %d chunks, %d bytes; want the end of the output and the end mark", len(chunks), text.Len())
	}
}

// 줄바꿈 없는 출력이 메모리 상한을 넘으면 로그 가지만 멈추고, 빌드 결과는 같으며 받지 못한 부분이 있다고 알린다.
func TestBuildScriptUnboundedLine(t *testing.T) {
	build := `echo 'before the long line'
head -c 100000000 /dev/zero | tr '\0' x
echo
echo 'last error'
exit 1`
	var rec logRecorder
	srv := httptest.NewServer(rec.handler(nil))
	defer srv.Close()
	got := runLogScript(t, srv.URL+"/build/v1/logs", build, "LIFTOFF_LOG_MEMORY_KB=65536")
	if got.result != "failed" || !strings.HasPrefix(got.reason, "docker build failed: ...") || !strings.HasSuffix(got.reason, "x\nlast error") {
		t.Fatalf("result = %q, reason %.100q...%q", got.result, got.reason, got.reason[max(0, len(got.reason)-40):])
	}
	chunks := rec.all()
	var text strings.Builder
	gap := false
	for i, c := range chunks {
		if i > 0 && c.seq != chunks[i-1].seq+1 {
			gap = true
		}
		text.WriteString(c.body)
	}
	// 상한(64MiB)을 넘는 한 줄은 로그 가지가 들고 있지 못하고 버려진다.
	if strings.Contains(text.String(), strings.Repeat("x", 65536)) {
		t.Fatal("the log branch kept a line over its memory limit")
	}
	if !gap || len(chunks) == 0 || !chunks[len(chunks)-1].end || !strings.Contains(text.String(), "before the long line\n") {
		t.Fatalf("got %d chunks (gap %v); want the output before the long line, a skipped number and the end mark", len(chunks), gap)
	}
}
