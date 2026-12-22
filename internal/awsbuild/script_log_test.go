package awsbuild

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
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
	// buildElapsed는 build 단계 명령(빌드 스크립트)만 걸린 시간이다. elapsed는 post_build 명령까지다.
	buildElapsed time.Duration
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
	writeScriptFile(t, bin, "aws", "#!/bin/sh\ncase $1 in ssm) printf '%s\\n' \"${SCRIPT_TEST_HUB_VALUE:-"+scriptHubValue+"}\";; ecr) echo ecr-value;; esac\n", 0o700)
	writeScriptFile(t, bin, "docker", `#!/usr/bin/env bash
dir=`+dir+`
case "$1" in
login) cat >/dev/null ;;
build)
`+build+`
;;
esac
`, 0o700)
	// CodeBuild처럼 build 단계 명령 뒤에 post_build 명령을 돌린다.
	cmd := exec.CommandContext(t.Context(), "bash", "-c", buildScript+`
bash -c 'printf "\nRESULT:%s:%s\n" "${LIFTOFF_RESULT:-}" "${LIFTOFF_FAILURE:-}"'
printf '\nBUILD-END:%s\n' "$EPOCHREALTIME"
`+finishScript)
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
	status, after, _ := strings.Cut(status, "\n")
	var buildElapsed time.Duration
	if _, end, ok := strings.Cut(after, "BUILD-END:"); ok {
		sec, _ := strconv.ParseFloat(strings.TrimSpace(strings.SplitN(end, "\n", 2)[0]), 64)
		buildElapsed = time.Unix(0, int64(sec*float64(time.Second))).Sub(start)
	}
	fields := strings.Split(strings.TrimSpace(status), ":")
	if !found || len(fields) != 2 {
		t.Fatalf("no script result:\n%s", raw)
	}
	reason, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	return scriptLogRun{raw: string(raw), result: fields[0], reason: string(reason), dir: dir, elapsed: elapsed, buildElapsed: buildElapsed}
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

// encodedForms는 deploy.Secrets가 가리는 값의 꼴(원문, URL 인코딩, base64)이다.
func encodedForms(value string) []string {
	query := url.QueryEscape(value)
	forms := []string{value, query, strings.ReplaceAll(query, "+", "%20"), url.PathEscape(value)}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		forms = append(forms, enc.EncodeToString([]byte(value)))
	}
	return forms
}

// 로그인 값과 로그 토큰은 서버와 같은 인코딩 꼴까지 로그와 실패 이유에서 가린다.
func TestBuildScriptRedactsEncodedSecrets(t *testing.T) {
	const hub = "p@ss w;rd,$x/\u00e9+=Z9"
	var forms []string
	for _, v := range []string{hub, "tester:" + hub, scriptLogToken} {
		forms = append(forms, encodedForms(v)...)
	}
	var build strings.Builder
	for _, f := range forms {
		build.WriteString("printf 'form %s\\n' '" + f + "'\n")
	}
	build.WriteString("exit 1")
	var rec logRecorder
	srv := httptest.NewServer(rec.handler(nil))
	defer srv.Close()
	got := runLogScript(t, srv.URL+"/build/v1/logs", build.String(), "SCRIPT_TEST_HUB_VALUE="+hub)
	var log strings.Builder
	for _, c := range rec.all() {
		log.WriteString(c.body)
	}
	if got.result != "failed" || !strings.Contains(log.String(), "form [redacted]") {
		t.Fatalf("result = %q, log %q", got.result, log.String())
	}
	for _, f := range forms {
		if strings.Contains(log.String(), f) || strings.Contains(got.reason, f) {
			t.Fatalf("%q left in the log or the failure reason:\n%s\nreason %q", f, log.String(), got.reason)
		}
	}
}

// 형식 규칙과 개인 키는 64KiB 나누기와 실패 요약보다 먼저 가린다. 로그 가지가 멈춰도 실패 이유에 키 본문이 없다.
func TestBuildScriptRedactsFormatsBeforeSplitting(t *testing.T) {
	const key = `printf -- '-----BEGIN PRIVATE KEY-----\n'
for _ in $(seq 60); do echo MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7; done
`
	build := `head -c 65530 /dev/zero | tr '\0' a
printf 'token=QZXQZXQZX visible\n'
echo 'key AKIAABCDEFGHIJKLMNOP'
` + key + `printf -- '-----END PRIVATE KEY-----\n'
echo 'last error'
exit 1`
	var rec logRecorder
	srv := httptest.NewServer(rec.handler(nil))
	defer srv.Close()
	got := runLogScript(t, srv.URL+"/build/v1/logs", build)
	var log strings.Builder
	for _, c := range rec.all() {
		log.WriteString(c.body)
	}
	for _, leaked := range []string{"QZX", "AKIAABCDEFGHIJKLMNOP", "MIIEvQ"} {
		if strings.Contains(log.String(), leaked) || strings.Contains(got.reason, leaked) {
			t.Fatalf("%q left; reason %q", leaked, got.reason)
		}
	}
	if !strings.Contains(log.String(), " visible\n") || !strings.HasSuffix(got.reason, "last error") {
		t.Fatalf("log or reason lost the text around the values; reason %q", got.reason)
	}

	// 로그 가지가 메모리 상한으로 멈춘 뒤에는 원문 끝부분을 쓰지만, 앞이 잘린 키 본문은 끝 표시 앞까지 가린다.
	stopped := `head -c 100000000 /dev/zero | tr '\0' x
echo
` + key + `printf -- '-----END PRIVATE KEY-----\n'
echo 'last error'
exit 1`
	got = runLogScript(t, srv.URL+"/build/v1/logs", stopped, "LIFTOFF_LOG_MEMORY_KB=65536")
	if strings.Contains(got.reason, "MIIEvQ") || !strings.HasSuffix(got.reason, "last error") {
		t.Fatalf("reason after the log branch stopped = %q", got.reason)
	}
}

// 줄바꿈 없이 \r로 끝난 출력도 10초 안에 로그 서버에 도착한다.
func TestBuildScriptCarriageReturnArrives(t *testing.T) {
	release := filepath.Join(t.TempDir(), "released")
	build := `start=$EPOCHREALTIME
printf 'CR-MARKER\r'
for _ in $(seq 200); do [[ -e "` + release + `" ]] && break; sleep 0.1; done
printf '%s %s\n' "$start" "$EPOCHREALTIME" > "$dir/waited"
exit 1`
	var rec logRecorder
	var once sync.Once
	srv := httptest.NewServer(rec.handler(func(c logChunk) {
		if strings.Contains(c.body, "CR-MARKER") {
			once.Do(func() { _ = os.WriteFile(release, nil, 0o600) })
		}
	}))
	defer srv.Close()
	got := runLogScript(t, srv.URL+"/build/v1/logs", build)
	raw, err := os.ReadFile(filepath.Join(got.dir, "waited"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(raw))
	start, _ := strconv.ParseFloat(fields[0], 64)
	end, _ := strconv.ParseFloat(fields[1], 64)
	if waited := time.Duration((end - start) * float64(time.Second)); waited >= 10*time.Second {
		t.Fatalf("the line ending in \\r reached the log server after %s", waited)
	}
}

// 로그를 보내든 안 보내든 대량 출력이 빌더의 디스크를 계속 차지하지 않는다.
func TestBuildScriptSpoolStaysBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("writes tens of megabytes")
	}
	// 40MB를 출력한 뒤 작업 폴더의 디스크 사용량이 8MiB 아래로 내려오는지 20초까지 본다.
	build := `yes 'build output line with some padding to look like a real docker build log' | head -c 40000000
used=
for _ in $(seq 200); do
    used=$(du -sk "$dir"/tmp.* | awk '{ s += $1 } END { print s }')
    (( used < 8192 )) && break
    sleep 0.1
done
echo "$used" > "$dir/used"
exit 1`
	var rec logRecorder
	srv := httptest.NewServer(rec.handler(nil))
	defer srv.Close()
	for name, logURL := range map[string]string{"without logs": "", "with logs": srv.URL + "/build/v1/logs"} {
		t.Run(name, func(t *testing.T) {
			got := runLogScript(t, logURL, build)
			used, _ := os.ReadFile(filepath.Join(got.dir, "used"))
			if n, err := strconv.Atoi(strings.TrimSpace(string(used))); err != nil || n >= 8192 {
				t.Fatalf("work directory uses %q KiB after the output", used)
			}
			if got.result != "failed" || !strings.HasPrefix(got.reason, "docker build failed: ...") {
				t.Fatalf("result = %q, reason %.80q", got.result, got.reason)
			}
		})
	}
}

// 로그를 마저 보내는 시간은 build 단계 밖(post_build)에서 쓰고 빌드 사용량에 넣지 않는다.
func TestBuildScriptFlushesLogsAfterBuildPhase(t *testing.T) {
	build := `echo 'step output'
exit 1`
	want := runLogScript(t, "", build)
	stuck := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stuck:
		case <-r.Context().Done():
		}
	}))
	defer hanging.Close()
	defer close(stuck)
	got := runLogScript(t, hanging.URL+"/build/v1/logs", build)
	if got.buildElapsed > want.buildElapsed+3*time.Second {
		t.Fatalf("build phase took %s with a hanging log server, %s without logs", got.buildElapsed, want.buildElapsed)
	}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) *time.Time { v := start.Add(time.Duration(s) * time.Second); return &v }
	timing := buildTiming(cb.Build{StartTime: at(0), EndTime: at(70), Phases: []cb.BuildPhase{
		{PhaseType: cb.BuildPhaseTypeBuild, StartTime: at(2), EndTime: at(55)},
		{PhaseType: cb.BuildPhaseTypePostBuild, StartTime: at(55), EndTime: at(70)},
	}}, nil)
	if timing.Minutes() != 1 || !timing.FinishedAt.Equal(*at(55)) {
		t.Fatalf("timing = %+v (%d minutes), want the log flush left out", timing, timing.Minutes())
	}
}
