package awsbuild

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/logship"
)

// 빌드 스크립트 시험은 실제 처리기(cmd/liftoff-buildlog)를 한 번 빌드해 가짜 레지스트리의 처리기 이미지에 넣는다.
var logHelper struct {
	once     sync.Once
	dir      string
	binary   []byte
	sha      string
	buildErr error
	buildOut []byte
}

func TestMain(m *testing.M) {
	code := m.Run()
	if logHelper.dir != "" {
		_ = os.RemoveAll(logHelper.dir)
	}
	os.Exit(code)
}

// helperBinary는 처리기와 그 SHA-256이다. 가짜 레지스트리는 이 값을 처리기 이미지의 다이제스트로 쓴다.
func helperBinary(t *testing.T) ([]byte, string) {
	t.Helper()
	logHelper.once.Do(func() {
		if logHelper.dir, logHelper.buildErr = os.MkdirTemp("", "liftoff-buildlog-"); logHelper.buildErr != nil {
			return
		}
		path := filepath.Join(logHelper.dir, "liftoff-buildlog")
		cmd := exec.Command("go", "build", "-o", path, "github.com/sena-1212/liftoff/cmd/liftoff-buildlog")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if logHelper.buildOut, logHelper.buildErr = cmd.CombinedOutput(); logHelper.buildErr != nil {
			return
		}
		if logHelper.binary, logHelper.buildErr = os.ReadFile(path); logHelper.buildErr == nil {
			sum := sha256.Sum256(logHelper.binary)
			logHelper.sha = hex.EncodeToString(sum[:])
		}
	})
	if logHelper.buildErr != nil {
		t.Fatalf("build log helper: %v\n%s", logHelper.buildErr, logHelper.buildOut)
	}
	return logHelper.binary, logHelper.sha
}

// logChunk는 시험용 로그 서버가 받은 조각 하나다.
type logChunk struct {
	stage, auth string
	seq         int
	end         bool
	body        string
}

const (
	scriptLogToken = "test-log-token-0123456789abcdef"
	scriptProof    = "k8s-aws-v1.build-identity-0123456789"
	scriptHubValue = "fake+hub/value="
	scriptRegistry = "123456789012.dkr.ecr.ap-northeast-2.amazonaws.com"
)

// scriptLogServer는 서버의 로그 API처럼 신원을 증명한 빌드에 POST /build/v1/log-token으로 토큰을 주고, POST /build/v1/logs를 store와 같은 규칙(이미 받은 번호는 버리고 accepted:true,
// 건너뛴 번호는 gap)으로 받는다.
type scriptLogServer struct {
	*httptest.Server
	mu       sync.Mutex
	next     int
	received []logChunk
	stored   []logChunk
	gap      bool
	// answers는 토큰 요청에 차례로 답할 것이고, 마지막 답을 되풀이한다. 비어 있으면 토큰을 준다. asked는 받은 증명이다.
	answers []sourceAnswer
	asked   []string
	// hook이 true를 돌려주면 그 조각은 hook이 답한 것이다.
	hook func(w http.ResponseWriter, r *http.Request, c logChunk) bool
}

func newScriptLogServer(t *testing.T) *scriptLogServer {
	t.Helper()
	s := &scriptLogServer{next: 1}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/build/v1/log-token" {
			s.mu.Lock()
			defer s.mu.Unlock()
			answer := sourceAnswer{200, `{"token":"` + scriptLogToken + `"}`}
			if len(s.answers) > 0 {
				answer = s.answers[min(len(s.asked), len(s.answers)-1)]
			}
			s.asked = append(s.asked, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			w.WriteHeader(answer.status)
			_, _ = w.Write([]byte(answer.body))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+scriptLogToken {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/build/v1/logs" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		seq, _ := strconv.Atoi(q.Get("seq"))
		c := logChunk{stage: q.Get("stage"), auth: r.Header.Get("Authorization"), seq: seq, end: q.Get("end") == "true", body: string(body)}
		s.mu.Lock()
		s.received = append(s.received, c)
		hook := s.hook
		s.mu.Unlock()
		if hook != nil && hook(w, r, c) {
			return
		}
		s.mu.Lock()
		if c.seq >= s.next {
			s.gap = s.gap || c.seq > s.next
			s.next = c.seq + 1
			s.stored = append(s.stored, c)
		}
		s.mu.Unlock()
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *scriptLogServer) set(f func(s *scriptLogServer)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// log는 저장된 조각과 이어 붙인 본문이다.
func (s *scriptLogServer) log() ([]logChunk, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var text strings.Builder
	for _, c := range s.stored {
		text.WriteString(c.body)
	}
	return append([]logChunk(nil), s.stored...), text.String()
}

func (s *scriptLogServer) posts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.received)
}

// hang은 로그 조각 요청에 답하지 않는 hook이다. 서버를 닫기 전에 풀린다.
func hang(t *testing.T) func(http.ResponseWriter, *http.Request, logChunk) bool {
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	return func(_ http.ResponseWriter, r *http.Request, _ logChunk) bool {
		select {
		case <-stuck:
		case <-r.Context().Done():
		}
		return true
	}
}

type scriptLogRun struct {
	raw                  string
	result, code, reason string
	packages             string
	head, commit         string // 저장소의 커밋과 빌드가 알린 커밋
	classified           string
	// helperFailure는 build 단계가 처리기 없이 돈 까닭으로 내보낸 값이고, exportedFailure는 post_build까지 끝난 뒤 내보낸
	// 값이다(CodeBuild는 post_build 끝까지 내보낸 값을 바꿀 수 있다).
	helperFailure, exportedFailure string
	// preElapsed는 pre_build 명령만 걸린 시간이다.
	preElapsed time.Duration
	dir        string
	// buildElapsed는 build 단계(빌드 사용량에 드는 단계) 명령만, flushElapsed는 post_build 명령만 걸린 시간이다.
	buildElapsed, flushElapsed time.Duration
}

// failure는 서버가 이 빌드의 내보낸 값을 읽어 정한 실패다.
func (r scriptLogRun) failure(t *testing.T) *deploy.Failure {
	t.Helper()
	var f *deploy.Failure
	if err := r.readError(t); !errors.As(err, &f) {
		t.Fatalf("read result = %v, want a failure", err)
	}
	return f
}

// readError는 서버가 이 빌드의 내보낸 값을 읽어 돌려주는 오류다.
func (r scriptLogRun) readError(t *testing.T) error {
	t.Helper()
	_, err := r.read(t)
	return err
}

// read는 서버가 이 빌드의 내보낸 값을 읽은 결과다.
func (r scriptLogRun) read(t *testing.T) (deploy.BuildResult, error) {
	t.Helper()
	exported := map[string]string{"LIFTOFF_RESULT": r.result, "LIFTOFF_FAILURE_CODE": r.code, "LIFTOFF_COMMIT": r.commit,
		"LIFTOFF_FAILURE_CLASSIFIED": r.classified, "LIFTOFF_FAILURE": base64.StdEncoding.EncodeToString([]byte(r.reason))}
	build := cb.Build{BuildStatus: cb.StatusTypeSucceeded}
	for name, value := range exported {
		build.ExportedEnvironmentVariables = append(build.ExportedEnvironmentVariables, cb.ExportedEnvironmentVariable{Name: aws.String(name), Value: aws.String(value)})
	}
	return testBuilder(fakeBuilds{}, fakeImages{}).readResult(build, testRequest)
}

// warning은 서버가 이 빌드의 내보낸 값을 읽고 남긴 로그 처리 경고의 메시지와 까닭이다. 없으면 빈 값이다.
func (r scriptLogRun) warning(t *testing.T) (msg, reason string) {
	t.Helper()
	exported := map[string]string{"LIFTOFF_RESULT": r.result, "LIFTOFF_FAILURE_CODE": r.code, "LIFTOFF_FAILURE_CLASSIFIED": r.classified,
		"LIFTOFF_FAILURE": base64.StdEncoding.EncodeToString([]byte(r.reason)), "LIFTOFF_LOG_HELPER_FAILURE": r.exportedFailure}
	build := cb.Build{BuildStatus: cb.StatusTypeSucceeded, Id: aws.String("build-1")}
	for name, value := range exported {
		build.ExportedEnvironmentVariables = append(build.ExportedEnvironmentVariables, cb.ExportedEnvironmentVariable{Name: aws.String(name), Value: aws.String(value)})
	}
	var log bytes.Buffer
	b := testBuilder(fakeBuilds{}, fakeImages{})
	b.log = slog.New(slog.NewJSONHandler(&log, nil))
	_, _ = b.readResult(build, testRequest)
	for line := range bytes.Lines(log.Bytes()) {
		var record struct{ Msg, Reason string }
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		if record.Msg == "build log incomplete" || record.Msg == "build helper failed" {
			return record.Msg, record.Reason
		}
	}
	return "", ""
}

// logMode는 빌드를 시작할 때의 로그 설정이다.
type logMode int

const (
	logsOff logMode = iota // 공개 주소 없음
	logsOn
)

// codeBuildPhases는 startInput이 만든 buildspec의 단계별 명령과 로그 환경 변수다. 로그 주소는 시험용 서버로 바꾼다.
func codeBuildPhases(t *testing.T, mode logMode, logURL string) (map[string]string, []string) {
	t.Helper()
	b := testBuilder(fakeBuilds{}, fakeImages{})
	_, sha := helperBinary(t)
	b.helperImage = testHelperRepository + "@sha256:" + sha
	if mode != logsOff {
		b = withOptions(t, b, WithPublicURL(testPublicURL))
	}
	in, _, err := b.startInput(testRequest, "image")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Phases map[string]struct{ Commands []string }
	}
	if err := json.Unmarshal([]byte(aws.ToString(in.BuildspecOverride)), &spec); err != nil {
		t.Fatal(err)
	}
	phases := map[string]string{}
	for name, p := range spec.Phases {
		if len(p.Commands) != 1 {
			t.Fatalf("phase %s has %d commands", name, len(p.Commands))
		}
		phases[name] = p.Commands[0]
	}
	var env []string
	for _, v := range in.EnvironmentVariablesOverride {
		name, value := aws.ToString(v.Name), aws.ToString(v.Value)
		if name == "LIFTOFF_LOG_URL" {
			value = logURL
		}
		if strings.HasPrefix(name, "LIFTOFF_LOG_") {
			env = append(env, name+"="+value)
		}
	}
	return phases, env
}

// scriptConfig는 CodeBuild처럼 돌릴 빌드의 설정이다.
type scriptConfig struct {
	mode   logMode
	logURL string
	// build는 docker build가 실행할 bash 명령이다. $dir은 시험 폴더다.
	build string
	env   []string
	// stubs는 PATH 앞에 더 두는 bash 명령의 내용이다. DIR은 시험 폴더로 바뀐다.
	stubs map[string]string
	// noDockerfile이면 저장소에 Dockerfile을 두지 않는다.
	noDockerfile bool
	links        map[string]string // 저장소에 둘 심볼릭 링크와 그 대상
	// iptables는 소스 시험이 방화벽 명령 대신 실행할 bash 명령이다.
	iptables string
	// image는 가짜 레지스트리의 처리기 이미지에 든 바이너리다. nil이면 실제 처리기, 빈 값이 아닌 함수가 nil을 돌려주면
	// 이미지가 없다.
	image func(binary []byte) []byte
	// beforeBuild는 pre_build가 끝난 뒤 build 단계 전에 불린다. serve는 전송 프로세스의 PID다(없으면 0).
	beforeBuild func(t *testing.T, serve int)
}

// runLogScript는 docker build가 build 내용을 실행하는 빌드를 CodeBuild처럼 돌린다. srv가 nil이면 로그를 끈 빌드다.
func runLogScript(t *testing.T, srv *scriptLogServer, build string, env ...string) scriptLogRun {
	t.Helper()
	cfg := scriptConfig{build: build, env: env}
	if srv != nil {
		cfg.mode, cfg.logURL = logsOn, srv.URL+"/build/v1"
	}
	return runScript(t, cfg)
}

// runScript는 startInput이 만든 buildspec의 단계(pre_build, build, post_build)를 차례로 서로 다른 셸에서 실행한다.
// 가짜 docker는 레지스트리(처리기 이미지 받기·꺼내기)와 docker build를, 가짜 aws는 ECR·SSM 로그인 값을 흉내 낸다.
// 전송 프로세스는 post_build 뒤 곧 끝나야 한다.
func runScript(t *testing.T, cfg scriptConfig) scriptLogRun {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	gitScriptTest(t, "", "init", "-q", "--initial-branch=main", repo)
	if !cfg.noDockerfile {
		writeScriptFile(t, repo, "Dockerfile", "FROM scratch\n", 0o600)
	}
	for name, target := range cfg.links {
		if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	head := commitScriptTest(t, repo)
	// 유닉스 소켓 경로 길이 제한(108바이트) 안에 들도록 짧은 폴더를 쓴다.
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "bin")
	registry := filepath.Join(dir, "registry")
	for _, d := range []string{bin, registry} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary, sha := helperBinary(t)
	if cfg.image != nil {
		binary = cfg.image(binary)
	}
	if binary != nil {
		writeScriptFile(t, registry, sha, string(binary), 0o755)
	}
	writeScriptFile(t, bin, "iptables", "#!/bin/sh\nexit 0\n", 0o700)
	writeScriptFile(t, bin, "aws", `#!/usr/bin/env bash
case $1 in
ssm)
    if [[ -n "${SCRIPT_TEST_SSM_WAIT:-}" ]]; then
        for _ in $(seq 100); do [[ -e "$SCRIPT_TEST_SSM_WAIT" ]] && break; sleep 0.1; done
        if [[ -e "$SCRIPT_TEST_SSM_WAIT" ]]; then echo ok > "`+dir+`/ssm-waited"; else echo timeout > "`+dir+`/ssm-waited"; fi
    fi
    printf '%s\n' "${SCRIPT_TEST_HUB_VALUE:-`+scriptHubValue+`}" ;;
ecr) echo ecr-value ;;
eks)
    printf '%s\n' "$*" >> "`+dir+`/proofs"
    [[ -z "${SCRIPT_TEST_NO_PROOF:-}" ]] || exit 1
    [[ -z "${SCRIPT_TEST_LATE_PROOF:-}" || $(wc -l < "`+dir+`/proofs") -gt 1 ]] || exit 1
    echo `+scriptProof+` ;;
esac
`, 0o700)
	writeScriptFile(t, bin, "docker", `#!/usr/bin/env bash
dir=`+dir+`
case "$1" in
login) cat >/dev/null; mkdir -p "$DOCKER_CONFIG" && echo auth > "$DOCKER_CONFIG/config.json" ;;
rm) echo "$*" >> "$dir/removed" ;;
"${SCRIPT_TEST_STALL:-none}") echo $$ >> "$dir/stalled"; exec sleep 600 >/dev/null 2>&1 ;;
pull)
    echo pull >> "$dir/pulls"
    (( $(wc -l < "$dir/pulls") > ${SCRIPT_TEST_PULL_FAILURES:-0} )) || exit 1
    image=${!#} && [[ "$image" == `+testHelperRepository+`@sha256:* && -f "$dir/registry/${image##*:}" ]] ;;
create) [[ "$2" == `+testHelperRepository+`@sha256:* && -f "$dir/registry/${2##*:}" ]] && echo "c${2##*:}" ;;
cp) [[ "$2" == c*:/liftoff-buildlog ]] && src=${2%%:*} && cp -- "$dir/registry/${src#c}" "$3" ;;
build)
`+cfg.build+`
;;
esac
`, 0o700)
	for name, body := range cfg.stubs {
		writeScriptFile(t, bin, name, "#!/usr/bin/env bash\n"+strings.ReplaceAll(body, "DIR", dir)+"\n", 0o700)
	}
	envs := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMPDIR=" + dir, "LIFTOFF_REPO_URL=file://" + repo,
		"LIFTOFF_BRANCH=main", "LIFTOFF_DOCKERHUB_USERNAME=tester", "LIFTOFF_BUILD_SECONDS=120s", "LIFTOFF_BUILD_DURATION=2m0s",
		"AWS_REGION=ap-northeast-2"}
	phases, logEnv := codeBuildPhases(t, cfg.mode, cfg.logURL)
	envs = append(append(envs, logEnv...), cfg.env...)
	// 단계가 끝나지 않으면(빌드가 멈춤) 기다리지 않고 실패한다.
	phase := func(script string, extra ...string) (string, time.Duration) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-c", script)
		cmd.Env = append(append([]string(nil), envs...), extra...)
		cmd.WaitDelay = 5 * time.Second
		start := time.Now()
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("script exited after %s: %v\n%s", time.Since(start), err, raw)
		}
		return string(raw), time.Since(start)
	}
	var preRaw, flushRaw string
	var flushElapsed time.Duration
	serve := 0
	var preElapsed time.Duration
	if script, ok := phases["pre_build"]; ok {
		// 전송 프로세스가 빌드 뒤에 남지 않는지 본다. pre_build가 실패했으면 그때 띄운 것을 찾는다(post_build가 로그 폴더
		// 위치를 지우므로 그 전에 찾은 값을 쓴다).
		t.Cleanup(func() {
			if pid := cmp.Or(serve, servePID(dir)); pid != 0 {
				waitExited(t, pid)
			}
		})
		preRaw, preElapsed = phase(script)
		serve = servePID(dir)
	}
	if serve != 0 {
		writeScriptFile(t, dir, "serve-pid", strconv.Itoa(serve), 0o600)
	}
	if cfg.beforeBuild != nil {
		cfg.beforeBuild(t, serve)
	}
	raw, buildElapsed := phase(phases["build"] + `
bash -c 'printf "\nPACKAGES:%s" "${LIFTOFF_PACKAGES:-}"'
bash -c 'printf "\nCOMMIT:%s" "${LIFTOFF_COMMIT:-}"'
bash -c 'printf "\nHELPER:%s" "${LIFTOFF_LOG_HELPER_FAILURE:-}"'
bash -c 'printf "\nRESULT:%s:%s:%s:%s\n" "${LIFTOFF_RESULT:-}" "${LIFTOFF_FAILURE_CODE:-}" "${LIFTOFF_FAILURE_CLASSIFIED:-}" "${LIFTOFF_FAILURE:-}"'
`)
	_, helperFailure, _ := strings.Cut(raw, "\nHELPER:")
	helperFailure, _, _ = strings.Cut(helperFailure, "\n")
	exportedFailure := helperFailure
	if script, ok := phases["post_build"]; ok {
		// CodeBuild는 모든 단계를 한 셸에서 돌리므로 build 단계가 내보낸 값이 post_build에도 있다.
		var extra []string
		if helperFailure != "" {
			extra = append(extra, "LIFTOFF_LOG_HELPER_FAILURE="+helperFailure)
		}
		flushRaw, flushElapsed = phase(script+`
bash -c 'printf "\nEXPORTED:%s\n" "${LIFTOFF_LOG_HELPER_FAILURE:-}"'
`, extra...)
		_, exportedFailure, _ = strings.Cut(flushRaw, "\nEXPORTED:")
		exportedFailure, _, _ = strings.Cut(exportedFailure, "\n")
	}
	_, packages, _ := strings.Cut(raw, "\nPACKAGES:")
	packages, _, _ = strings.Cut(packages, "\n")
	_, commit, _ := strings.Cut(raw, "\nCOMMIT:")
	commit, _, _ = strings.Cut(commit, "\n")
	_, status, found := strings.Cut(raw, "\nRESULT:")
	fields := strings.Split(strings.TrimSpace(status), ":")
	if !found || len(fields) != 4 {
		t.Fatalf("no script result:\n%s", raw)
	}
	reason, err := base64.StdEncoding.DecodeString(fields[3])
	if err != nil {
		t.Fatal(err)
	}
	return scriptLogRun{packages: packages, head: head, commit: commit, helperFailure: helperFailure, exportedFailure: exportedFailure, preElapsed: preElapsed, raw: preRaw + raw + flushRaw, result: fields[0], code: fields[1], classified: fields[2], reason: string(reason),
		dir: dir, buildElapsed: buildElapsed, flushElapsed: flushElapsed}
}

// servePID는 pre_build가 띄운 전송 프로세스(<로그 폴더>/helper serve)의 PID다. 없으면 0이다.
func servePID(dir string) int {
	logDir, err := os.ReadFile(filepath.Join(dir, "liftoff-build-log"))
	if err != nil {
		return 0
	}
	helper := []byte(filepath.Join(strings.TrimSpace(string(logDir)), "helper") + "\x00serve\x00")
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline"); err == nil && bytes.HasPrefix(cmdline, helper) {
			return pid
		}
	}
	return 0
}

// waitExited는 전송 프로세스가 끝났는지 본다. 멈춰 있었으면 다시 돌게 하고, 20초 안에 끝나지 않으면 죽이고 실패한다.
func waitExited(t *testing.T, pid int) {
	t.Helper()
	_ = syscall.Kill(pid, syscall.SIGCONT)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil || strings.Contains(string(stat), ") Z ") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("the build log server (pid %d) was still running 20 seconds after the build", pid)
}

// waitForMarker는 표식을 받은 로그 서버가 만드는 파일을 기다리는(최대 10초) 명령이다. 기다린 결과는 $dir/waited에 쓴다.
func waitForMarker(t *testing.T, srv *scriptLogServer, marker string) string {
	release := markerFile(t, srv, marker)
	return `for _ in $(seq 100); do [[ -e "` + release + `" ]] && break; sleep 0.1; done
if [[ -e "` + release + `" ]]; then echo ok > "$dir/waited"; else echo timeout > "$dir/waited"; fi
`
}

// markerFile은 로그 서버가 표식이 든 조각을 받으면 만드는 파일의 경로다.
func markerFile(t *testing.T, srv *scriptLogServer, marker string) string {
	release := filepath.Join(t.TempDir(), "released")
	var once sync.Once
	srv.set(func(s *scriptLogServer) {
		s.hook = func(_ http.ResponseWriter, _ *http.Request, c logChunk) bool {
			if strings.Contains(c.body, marker) {
				once.Do(func() { _ = os.WriteFile(release, nil, 0o600) })
			}
			return false
		}
	})
	return release
}

// 로그 토큰은 빌드가 이 서버 앞으로 신원을 증명하고 받는다. 잠깐 받지 못하면 다시 묻고, 거절됐거나 끝내 받지 못하면 로그 없이 같은
// 결과로 빌드하고 서버가 알 수 있게 까닭을 내보낸다. 토큰과 증명은 명령 인자와 docker의 환경에 없다.
func TestBuildScriptGetsLogToken(t *testing.T) {
	const build = `env > "$dir/docker-env"; echo 'last error'; exit 1`
	want := runLogScript(t, nil, build)
	for _, tc := range []struct {
		name    string
		answers []sourceAnswer
		env     []string
		asked   []string
		sent    bool
	}{
		{name: "given", asked: []string{scriptProof}, sent: true},
		{name: "recovers", answers: []sourceAnswer{refused(503, "build_not_recorded"), serverDown, serverDown, serverDown, {200, `{"token":"` + scriptLogToken + `"}`}},
			asked: slices.Repeat([]string{scriptProof}, 5), sent: true},
		// 서버가 약 1분 동안 재시작했다.
		{name: "recovers after a restart", answers: append(slices.Repeat([]sourceAnswer{serverDown}, 9), sourceAnswer{200, `{"token":"` + scriptLogToken + `"}`}),
			asked: slices.Repeat([]string{scriptProof}, 10), sent: true},
		{name: "late proof", env: []string{"SCRIPT_TEST_LATE_PROOF=1"}, asked: []string{scriptProof}, sent: true},
		{name: "unavailable", answers: []sourceAnswer{refused(503, "identity_unavailable")}, asked: slices.Repeat([]string{scriptProof}, 17)},
		{name: "refused", answers: []sourceAnswer{refused(401, "invalid_build_identity")}, asked: []string{scriptProof}},
		{name: "not running", answers: []sourceAnswer{refused(409, "build_not_running")}, asked: []string{scriptProof}},
		{name: "old server", answers: []sourceAnswer{unknownPath}, asked: []string{scriptProof}},
		{name: "no proof", answers: []sourceAnswer{refused(401, "invalid_build_identity")}, env: []string{"SCRIPT_TEST_NO_PROOF=1"}, asked: []string{"unproven"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newScriptLogServer(t)
			srv.set(func(s *scriptLogServer) { s.answers = tc.answers })
			curl, err := exec.LookPath("curl")
			if err != nil {
				t.Fatal(err)
			}
			got := runScript(t, scriptConfig{mode: logsOn, logURL: srv.URL + "/build/v1", build: build, env: tc.env, stubs: map[string]string{
				"sleep": "exit 0", "curl": `printf '%s\n' "$*" >> 'DIR/curl-args'; exec '` + curl + `' "$@"`}})
			if got.result != want.result || got.code != want.code || got.reason != want.reason {
				t.Fatalf("result = %q %q %q, want %q %q %q", got.result, got.code, got.reason, want.result, want.code, want.reason)
			}
			_, log := srv.log()
			if !slices.Equal(srv.asked, tc.asked) || strings.Contains(log, "last error") != tc.sent || (srv.posts() > 0) != tc.sent {
				t.Fatalf("asked with %q, log = %q; want %q and sending %v", srv.asked, log, tc.asked, tc.sent)
			}
			wantReason := logship.CutTokenMissing
			if tc.sent {
				wantReason = ""
			}
			if _, reason := got.warning(t); reason != wantReason {
				t.Errorf("warning reason = %q, want %q", reason, wantReason)
			}
			seen := got.raw
			for _, name := range []string{"curl-args", "docker-env"} {
				data, err := os.ReadFile(filepath.Join(got.dir, name))
				if err != nil {
					t.Fatal(err)
				}
				seen += string(data)
			}
			if strings.Contains(seen, scriptLogToken) || strings.Contains(seen, scriptProof) {
				t.Errorf("the token or proof is in the output, arguments or docker environment:\n%s", seen)
			}
			if tc.env == nil {
				proofs, err := os.ReadFile(filepath.Join(got.dir, "proofs"))
				if host := strings.TrimPrefix(srv.URL, "http://"); err != nil || !strings.HasPrefix(string(proofs), "eks get-token --cluster-name "+host+" ") {
					t.Errorf("proof commands = %q, %v; want one for %s", proofs, err, host)
				}
			}
		})
	}
}

func TestBuildScriptSendsLogs(t *testing.T) {
	srv := newScriptLogServer(t)
	hubDerived := base64.StdEncoding.EncodeToString([]byte("tester:" + scriptHubValue))
	registryForms := scriptRegistry + " " + base64.StdEncoding.EncodeToString([]byte(scriptRegistry)) + " x123456789012x"
	build := `printf '\e[32mMARKER-LINE\e[0m\n'
` + waitForMarker(t, srv, "MARKER-LINE") + `
echo "hub ` + scriptHubValue + ` derived ` + hubDerived + ` token ` + scriptLogToken + `"
echo "registry ` + registryForms + `"
printf '%0100000d` + scriptHubValue + `\n' 0
printf 'progress 10%%\rprogress 100%%\n'
echo 'last error'
exit 1`
	got := runLogScript(t, srv, build, "LIFTOFF_REGISTRY_HOST="+scriptRegistry)
	if waited, _ := os.ReadFile(filepath.Join(got.dir, "waited")); strings.TrimSpace(string(waited)) != "ok" {
		t.Fatalf("the marker line did not reach the log server within 10 seconds (waited = %q)", waited)
	}
	if got.result != "failed" || got.code != "build_failed" || !strings.HasPrefix(got.reason, "docker build failed: ...") ||
		!strings.HasSuffix(got.reason, "progress 100%\nlast error") {
		t.Fatalf("result = %q %q, reason = %q", got.result, got.code, got.reason)
	}
	for _, leaked := range []string{"MARKER-LINE", "last error", scriptLogToken, scriptHubValue} {
		if strings.Contains(got.raw, leaked) {
			t.Fatalf("script output contains %q:\n%s", leaked, got.raw)
		}
	}
	for _, leaked := range []string{scriptLogToken, scriptHubValue, hubDerived, "123456789012"} {
		if strings.Contains(got.reason, leaked) {
			t.Fatalf("failure reason contains %q: %q", leaked, got.reason)
		}
	}

	chunks, log := srv.log()
	var stages []string
	for i, c := range chunks {
		if c.auth != "Bearer "+scriptLogToken || c.seq != i+1 || c.end != (i == len(chunks)-1) {
			t.Fatalf("chunk %d = seq %d end %v auth %q; want numbers from 1 and the end mark only on the last", i, c.seq, c.end, c.auth)
		}
		if c.body != "" && !strings.HasSuffix(c.body, "\n") {
			t.Fatalf("chunk %d does not end at a line boundary: %q", i, c.body[max(0, len(c.body)-20):])
		}
		if len(stages) == 0 || stages[len(stages)-1] != c.stage {
			stages = append(stages, c.stage)
		}
	}
	if len(chunks) == 0 || strings.Join(stages, ",") != "source,build" {
		t.Fatalf("stages = %v, want source then build", stages)
	}
	for _, leaked := range []string{scriptLogToken, scriptHubValue, hubDerived, "123456789012", "\x1b", "\r", "fake+hub"} {
		if strings.Contains(log, leaked) {
			t.Fatalf("log contains %q", leaked)
		}
	}
	for _, line := range strings.Split(log, "\n") {
		if len(line) > deploy.MaxLogLine {
			t.Fatalf("log line is %d bytes; lines are split at %d", len(line), deploy.MaxLogLine)
		}
	}
	for _, want := range []string{"==> fetch repository\n", "==> docker build\nMARKER-LINE\n", "hub [redacted] derived [redacted] token [redacted]\n",
		"registry [registry] [registry] x[redacted]x\n", "progress 10%\nprogress 100%\nlast error\n"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log does not contain %q:\n%.2000s", want, log)
		}
	}
}

// 로그 서버에 문제가 있어도 빌드는 같은 시간 안에 끝나고, 토큰이 없거나 로그 전송이 막혀도 결과(코드와 실패 요약)는 로그를
// 끈 빌드와 같다.
func TestBuildScriptLogServerFailures(t *testing.T) {
	build := `echo 'step output'
echo 'last error'
exit 1`
	want := runLogScript(t, nil, build)
	for _, tc := range []struct {
		name  string
		mode  logMode
		setup func(t *testing.T, s *scriptLogServer)
		// posts는 로그 서버가 조각을 받는 경우다.
		posts bool
		stubs map[string]string
	}{
		{name: "identity refused", mode: logsOn, setup: func(t *testing.T, s *scriptLogServer) {
			s.set(func(s *scriptLogServer) { s.answers = []sourceAnswer{refused(401, "invalid_build_identity")} })
		}},
		{name: "closed", mode: logsOn, setup: func(t *testing.T, s *scriptLogServer) { s.Close() }, stubs: map[string]string{"sleep": "exit 0"}},
		{name: "logs hang", mode: logsOn, setup: func(t *testing.T, s *scriptLogServer) {
			s.set(func(s *scriptLogServer) { s.hook = hang(t) })
		}, posts: true},
		{name: "logs rejected", mode: logsOn, setup: func(t *testing.T, s *scriptLogServer) {
			s.set(func(s *scriptLogServer) {
				s.hook = func(w http.ResponseWriter, _ *http.Request, _ logChunk) bool {
					http.Error(w, "no", http.StatusServiceUnavailable)
					return true
				}
			})
		}, posts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newScriptLogServer(t)
			if tc.setup != nil {
				tc.setup(t, srv)
			}
			got := runScript(t, scriptConfig{mode: tc.mode, logURL: srv.URL + "/build/v1", build: build, stubs: tc.stubs})
			if got.result != want.result || got.code != want.code || got.reason != want.reason {
				t.Fatalf("result = %q %q %q, want %q %q %q", got.result, got.code, got.reason, want.result, want.code, want.reason)
			}
			if f, w := got.failure(t), want.failure(t); f.Code != w.Code || f.Reason != w.Reason {
				t.Fatalf("failure = %+v, want %+v as without logs", f, w)
			}
			if strings.Contains(got.raw, scriptLogToken) || strings.Contains(got.raw, "step output") {
				t.Fatalf("script output leaked the build output or token:\n%s", got.raw)
			}
			if posts := srv.posts(); tc.posts != (posts > 0) {
				t.Fatalf("%d log chunks were sent, want sending %v", posts, tc.posts)
			}
			// build 단계는 로그를 끈 빌드보다 10초 넘게 늘지 않는다(spec 16). 로그를 마저 보내는 post_build는 상한이 있다.
			if got.buildElapsed > want.buildElapsed+10*time.Second || got.flushElapsed > 15*time.Second {
				t.Fatalf("build phase took %s (%s without logs), post_build %s", got.buildElapsed, want.buildElapsed, got.flushElapsed)
			}
		})
	}
}

// 전송 프로세스가 죽거나 멈춰도 빌드는 이어지고 곧 끝나며 결과·사유 코드·요약은 같다(명령은 전송 프로세스에 묻지 않고
// 로그 폴더의 가릴 값으로 가린다). 서버는 끝 표시를 받지 못해 받지 못한 부분이 있다는 것을 안다.
func TestBuildScriptLogServerDiesOrStops(t *testing.T) {
	build := `echo 'step output'
%s
echo 'last error'
exit 1`
	want := runLogScript(t, nil, strings.Replace(build, "%s", ":", 1))
	for _, tc := range []struct {
		name   string
		signal syscall.Signal
		// during이면 docker build 도중에, 아니면 build 단계 전에 신호를 보낸다.
		during bool
	}{
		{"killed before the build", syscall.SIGKILL, false},
		{"stopped before the build", syscall.SIGSTOP, false},
		{"killed during the build", syscall.SIGKILL, true},
		{"stopped during the build", syscall.SIGSTOP, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newScriptLogServer(t)
			cfg := scriptConfig{mode: logsOn, logURL: srv.URL + "/build/v1", build: strings.Replace(build, "%s", ":", 1)}
			if tc.during {
				// 앞 단계 로그가 서버에 닿은 뒤에 신호를 보낸다. 기다리지 않으면 부하가 걸릴 때 첫 전송보다 먼저 죽는다.
				cfg.build = strings.Replace(build, "%s", waitForMarker(t, srv, "==> fetch repository\n")+
					`kill -`+strconv.Itoa(int(tc.signal))+` "$(cat "$dir/serve-pid")"`, 1)
			} else {
				cfg.beforeBuild = func(t *testing.T, serve int) {
					if serve == 0 {
						t.Fatal("no build log server after pre_build")
					}
					_ = syscall.Kill(serve, tc.signal)
				}
			}
			got := runScript(t, cfg)
			if got.result != want.result || got.code != want.code || got.reason != want.reason {
				t.Fatalf("result = %q %q %q, want %q %q %q", got.result, got.code, got.reason, want.result, want.code, want.reason)
			}
			if f := got.failure(t); string(f.Code) != want.code {
				t.Fatalf("failure = %+v, want code %q", f, want.code)
			}
			if got.buildElapsed > want.buildElapsed+10*time.Second || got.flushElapsed > 15*time.Second {
				t.Fatalf("build phase took %s (%s without logs), post_build %s", got.buildElapsed, want.buildElapsed, got.flushElapsed)
			}
			chunks, log := srv.log()
			if len(chunks) > 0 && chunks[len(chunks)-1].end || strings.Contains(log, "last error") {
				t.Fatalf("%d chunks, log %q; want no end mark and nothing after the signal", len(chunks), log)
			}
			if tc.during && tc.signal == syscall.SIGKILL && !strings.Contains(log, "==> fetch repository\n") {
				t.Fatalf("log %q; want the log sent before the signal", log)
			}
		})
	}
}

// 로그인 값을 전송 프로세스에 등록하지 못하면(값이 너무 김) 그 뒤 명령의 로그는 넘기지 않고 요약도 남기지 않는다. 값은
// 로그와 실패 이유 어디에도 나오지 않고, 서버는 끝 표시를 받지 못한다.
func TestBuildScriptStopsLogsWhenSecretNotRegistered(t *testing.T) {
	value := strings.Repeat("v", 70000) + "-hub-end"
	srv := newScriptLogServer(t)
	got := runLogScript(t, srv, "echo 'value "+value+"'\nexit 1", "SCRIPT_TEST_HUB_VALUE="+value)
	if got.result != "failed" || got.code != "build_failed" || got.reason != "docker build failed" {
		t.Fatalf("result = %q %q %.80q, want a classified failure without a summary", got.result, got.code, got.reason)
	}
	chunks, log := srv.log()
	if strings.Contains(log, "-hub-end") || strings.Contains(got.raw, "-hub-end") {
		t.Fatal("the login value reached the log or the script output")
	}
	if len(chunks) == 0 || chunks[len(chunks)-1].end || !strings.Contains(log, "==> fetch repository\n") {
		t.Fatalf("%d chunks, log %.200q; want the source log without an end mark", len(chunks), log)
	}
}

// 처리기(run)가 명령 도중 비정상으로 끝나면 결과를 알 수 없으므로 빌더 쪽 실패로 면제하고 출력을 남기지 않는다.
func TestBuildScriptRunDiesIsExempt(t *testing.T) {
	srv := newScriptLogServer(t)
	got := runLogScript(t, srv, `echo 'step output'
kill -KILL "$PPID"
echo 'last error'
exit 1`)
	if got.result != "failed" || got.code != "" || got.reason != "docker build failed" {
		t.Fatalf("result = %q %q %q, want an unclassified failure without output", got.result, got.code, got.reason)
	}
	if f := got.failure(t); f.Code != "" || !buildTiming(cb.Build{}, f).Waived {
		t.Fatalf("failure = %+v, want it exempt", f)
	}
	if strings.Contains(got.raw, "step output") {
		t.Fatalf("script output leaked the build output:\n%s", got.raw)
	}
	if chunks, _ := srv.log(); len(chunks) > 0 && chunks[len(chunks)-1].end {
		t.Fatal("the log has an end mark although a command's log did not finish")
	}
}

// 시간 초과와 메모리 부족(제한 시간 전의 KILL) 판정은 로그 처리와 상관없이 로그를 끈 빌드와 같다. 로그 서버가 멈추고
// 전송 프로세스가 멈춰 로그를 넘기는 데 시간이 걸려도, 제한 시간 직전에 죽은 명령은 시간 초과가 아니다.
func TestBuildScriptTimeoutAndKilled(t *testing.T) {
	stopServe := `[[ ! -e "$dir/serve-pid" ]] || kill -STOP "$(cat "$dir/serve-pid")"` + "\n"
	for _, tc := range []struct {
		name, build, code, reason string
	}{
		{"timeout", "echo started\n" + stopServe + "sleep 30", "build_timeout", "docker build timed out after 2m0s"},
		{"killed before the limit", "echo started\n" + stopServe + "sleep 2.2\nkill -KILL $$", "build_failed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// 2.2초에 죽는 명령이 부하가 걸려도 제한 시간 안에 들도록 여유를 둔다.
			env := []string{"LIFTOFF_BUILD_SECONDS=6s"}
			srv := newScriptLogServer(t)
			srv.set(func(s *scriptLogServer) { s.hook = hang(t) })
			without := runLogScript(t, nil, tc.build, env...)
			with := runLogScript(t, srv, tc.build, env...)
			for _, got := range []scriptLogRun{without, with} {
				if got.result != "failed" || got.code != tc.code || (tc.reason != "" && got.reason != tc.reason) {
					t.Fatalf("result = %q %q %q, want code %q", got.result, got.code, got.reason, tc.code)
				}
			}
			if with.reason != without.reason {
				t.Fatalf("reason with logs %q, without %q", with.reason, without.reason)
			}
		})
	}
}

// 일시적 오류로 받지 못한 조각은 같은 번호로 다시 보내고, 서버는 한 번만 저장한다.
func TestBuildScriptRetriesSameSeq(t *testing.T) {
	srv := newScriptLogServer(t)
	var mu sync.Mutex
	failures := 0
	srv.set(func(s *scriptLogServer) {
		s.hook = func(w http.ResponseWriter, _ *http.Request, _ logChunk) bool {
			mu.Lock()
			defer mu.Unlock()
			if failures < 3 {
				failures++
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return true
			}
			return false
		}
	})
	got := runLogScript(t, srv, "echo 'step output'\nexit 1")
	chunks, log := srv.log()
	srv.mu.Lock()
	gap, received := srv.gap, len(srv.received)
	srv.mu.Unlock()
	if got.result != "failed" || gap || len(chunks) == 0 || !chunks[len(chunks)-1].end || received <= len(chunks) {
		t.Fatalf("result %q, gap %v, stored %d of %d sent chunks", got.result, gap, len(chunks), received)
	}
	if strings.Count(log, "==> fetch repository\n") != 1 || strings.Count(log, "==> docker build\nstep output\n") != 1 {
		t.Fatalf("log = %q", log)
	}
}

// 수십 MB를 출력해도 로그 처리기가 빌드를 늦추지 않는다.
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
	srv := newScriptLogServer(t)
	buildTime := func(r scriptLogRun) time.Duration {
		raw, err := os.ReadFile(filepath.Join(r.dir, "build-time"))
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(raw))
		start, _ := strconv.ParseFloat(fields[0], 64)
		end, _ := strconv.ParseFloat(fields[1], 64)
		return time.Duration((end - start) * float64(time.Second))
	}
	without := runLogScript(t, nil, build)
	with := runLogScript(t, srv, build)
	if with.result != without.result || with.code != without.code || !strings.HasSuffix(with.reason, strings.Repeat("x", 100)) {
		t.Fatalf("result = %q %q %.40q, want %q %q", with.result, with.code, with.reason, without.result, without.code)
	}
	if a, b := buildTime(with), buildTime(without); a > 3*b+2*time.Second {
		t.Fatalf("the build command took %s with logs and %s without", a, b)
	}
	// 따라잡지 못한 앞부분은 건너뛸 수 있지만 끝부분과 끝 표시는 도착한다.
	chunks, log := srv.log()
	if len(chunks) == 0 || !chunks[len(chunks)-1].end || !strings.HasSuffix(log, strings.Repeat("x", 100)+"\n") {
		t.Fatalf("got %d chunks, %d bytes; want the end of the output and the end mark", len(chunks), len(log))
	}
}

// 줄바꿈 없는 100MB 출력도 64KiB 줄로 나눠 보내고, 실패 요약은 출력의 끝이다.
func TestBuildScriptLongLine(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a hundred megabytes")
	}
	build := `echo 'before the long line'
head -c 100000000 /dev/zero | tr '\0' x
echo
echo 'last error'
exit 1`
	srv := newScriptLogServer(t)
	got := runLogScript(t, srv, build)
	if got.result != "failed" || !strings.HasPrefix(got.reason, "docker build failed: ...") || !strings.HasSuffix(got.reason, "x\nlast error") {
		t.Fatalf("result = %q, reason %.100q...%q", got.result, got.reason, got.reason[max(0, len(got.reason)-40):])
	}
	chunks, log := srv.log()
	for _, line := range strings.Split(log, "\n") {
		if len(line) > deploy.MaxLogLine {
			t.Fatalf("log line is %d bytes", len(line))
		}
	}
	if len(chunks) == 0 || !chunks[len(chunks)-1].end || !strings.HasSuffix(log, "x\nlast error\n") {
		t.Fatalf("got %d chunks; want the end of the output and the end mark", len(chunks))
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

// 로그인 값, 로그 토큰, 레지스트리는 서버와 같은 인코딩 꼴까지 로그와 실패 이유에서 가린다.
func TestBuildScriptRedactsEncodedSecrets(t *testing.T) {
	const hub = "p@ss w;rd,$x/\u00e9+=Z9"
	var forms []string
	for _, v := range []string{hub, "tester:" + hub, scriptLogToken, scriptRegistry} {
		forms = append(forms, encodedForms(v)...)
	}
	var build strings.Builder
	for _, f := range forms {
		build.WriteString("printf 'form %s\\n' '" + f + "'\n")
	}
	build.WriteString("exit 1")
	srv := newScriptLogServer(t)
	got := runLogScript(t, srv, build.String(), "SCRIPT_TEST_HUB_VALUE="+hub, "LIFTOFF_REGISTRY_HOST="+scriptRegistry)
	_, log := srv.log()
	if got.result != "failed" || !strings.Contains(log, "form [redacted]") || !strings.Contains(log, "form [registry]") {
		t.Fatalf("result = %q, log %q", got.result, log)
	}
	for _, f := range forms {
		if strings.Contains(log, f) || strings.Contains(got.reason, f) {
			t.Fatalf("%q left in the log or the failure reason:\n%s\nreason %q", f, log, got.reason)
		}
	}
}

// 실패 분류는 빌더 안에서 원문으로 하고, CodeBuild에는 분류 코드와 가린 요약만 남긴다. 서버는 그 코드를 그대로 쓴다.
func TestBuildScriptClassifiesRawOutput(t *testing.T) {
	for _, tc := range []struct {
		output, code, reason string
	}{
		{"token=connection refused", "", "docker build failed: [redacted] refused"},
		{"token=abcdef\nERROR: process \"/bin/sh -c make\" did not complete successfully: exit code: 2", "build_failed",
			"docker build failed: [redacted]\nERROR: process \"/bin/sh -c make\" did not complete successfully: exit code: 2"},
		// 가리면 사용자 단계 실패 표시가 지워지는 출력이다.
		{"connection refused token=returned a non-zero code 1", "build_failed", "docker build failed: connection refused [redacted] a non-zero code 1"},
	} {
		srv := newScriptLogServer(t)
		got := runLogScript(t, srv, "printf '%s\\n' '"+tc.output+"'\nexit 1")
		if got.result != "failed" || got.code != tc.code || got.reason != tc.reason {
			t.Errorf("%q: result %q, code %q, reason %q; want %q %q", tc.output, got.result, got.code, got.reason, tc.code, tc.reason)
		}
		if f := got.failure(t); string(f.Code) != tc.code || f.Reason != tc.reason {
			t.Errorf("%q: server failure %+v, want code %q reason %q", tc.output, f, tc.code, tc.reason)
		}
	}
}

// 줄바꿈 없이 \r로 끝난 출력도 10초 안에 로그 서버에 도착한다.
func TestBuildScriptCarriageReturnArrives(t *testing.T) {
	srv := newScriptLogServer(t)
	got := runLogScript(t, srv, "printf 'CR-MARKER\\r'\n"+waitForMarker(t, srv, "CR-MARKER")+"exit 1")
	if waited, _ := os.ReadFile(filepath.Join(got.dir, "waited")); strings.TrimSpace(string(waited)) != "ok" {
		t.Fatalf("the line ending in \\r did not reach the log server within 10 seconds (waited = %q)", waited)
	}
}

// 로그를 마저 보내는 시간은 build 단계 밖(post_build)에서 쓰고, 명령이 끝날 때 남은 로그를 보내려고 기다리지 않는다.
func TestBuildScriptFlushesLogsAfterBuildPhase(t *testing.T) {
	build := `echo 'step output'
exit 1`
	want := runLogScript(t, nil, build)
	srv := newScriptLogServer(t)
	srv.set(func(s *scriptLogServer) { s.hook = hang(t) })
	got := runLogScript(t, srv, build)
	// 명령 셋(저장소 받기, 체크아웃, docker build)이 끝날 때마다 로그를 보내려고 기다리지 않는다.
	if got.buildElapsed > want.buildElapsed+time.Second || got.flushElapsed > 15*time.Second {
		t.Fatalf("build phase took %s with a hanging log server, %s without logs; post_build %s", got.buildElapsed,
			want.buildElapsed, got.flushElapsed)
	}
}

// 명령 사이(로그인 등)에도 전송이 이어져, 앞 명령의 로그가 다음 명령을 기다리지 않고 도착한다.
func TestBuildScriptSendsBetweenCommands(t *testing.T) {
	srv := newScriptLogServer(t)
	release := markerFile(t, srv, "==> check out commit")
	// Docker Hub 로그인(소스 단계와 docker build 사이)이 체크아웃의 머리 줄이 도착할 때까지(최대 10초) 기다린다.
	got := runLogScript(t, srv, "exit 0", "SCRIPT_TEST_SSM_WAIT="+release)
	if waited, _ := os.ReadFile(filepath.Join(got.dir, "ssm-waited")); strings.TrimSpace(string(waited)) != "ok" {
		t.Fatalf("the log of the last source command did not arrive before the next command (waited = %q)", waited)
	}
}

// build-script-image 기준 3: 처리기를 네 번 받지 못하고 다섯 번째에 받아도 빌드가 이어지고 로그가 간다.
func TestBuildScriptRetriesHelperFetch(t *testing.T) {
	srv := newScriptLogServer(t)
	got := runScript(t, scriptConfig{mode: logsOn, logURL: srv.URL + "/build/v1", build: "echo built",
		env: []string{"SCRIPT_TEST_PULL_FAILURES=4"}, stubs: map[string]string{"sleep": `echo "$1" >> 'DIR/slept'`}})
	if msg, reason := got.warning(t); got.result != "succeeded" || msg != "" {
		t.Fatalf("result = %q %q, warning %q (%s); want a successful build", got.result, got.reason, msg, reason)
	}
	if slept, _ := os.ReadFile(filepath.Join(got.dir, "slept")); !strings.HasPrefix(string(slept), "2\n4\n8\n16\n") {
		t.Errorf("waited %q between attempts, want 2, 4, 8 and 16 seconds", slept)
	}
	if chunks, log := srv.log(); len(chunks) == 0 || !chunks[len(chunks)-1].end || !strings.Contains(log, "built\n") {
		t.Errorf("log = %q, want the whole build log", log)
	}
}

// build-script-image 기준 4: 처리기를 끝내 받지 못하거나 받은 것을 실행하지 못하면 소스를 받지 않고 Liftoff 쪽 실패(면제)로 끝나고,
// 서버가 까닭을 경고로 남긴다. 공개 주소가 없는 빌드도 같다.
func TestBuildScriptFailsWithoutHelper(t *testing.T) {
	for _, tc := range []struct {
		name   string
		image  func([]byte) []byte
		env    []string
		reason string
		pulls  int
	}{
		{name: "never fetched", env: []string{"SCRIPT_TEST_PULL_FAILURES=99"}, reason: "fetch_failed", pulls: 5},
		{name: "no image", image: func([]byte) []byte { return nil }, reason: "fetch_failed", pulls: 5},
		{name: "not runnable", image: func([]byte) []byte { return []byte("broken") }, reason: "prepare_failed", pulls: 1},
	} {
		for name, mode := range map[string]logMode{"logs on": logsOn, "logs off": logsOff} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				srv := newScriptLogServer(t)
				got := runScript(t, scriptConfig{mode: mode, logURL: srv.URL + "/build/v1", build: `echo built > "$dir/built"`,
					image: tc.image, env: tc.env, stubs: map[string]string{"sleep": "exit 0", "git": "echo git >> 'DIR/fetched'"}})
				wantHelperFailure(t, got, srv, tc.reason)
				for _, name := range []string{"fetched", "built"} {
					if _, err := os.Stat(filepath.Join(got.dir, name)); err == nil {
						t.Errorf("the build went on without the helper (%s)", name)
					}
				}
				if pulls, _ := os.ReadFile(filepath.Join(got.dir, "pulls")); strings.Count(string(pulls), "pull") != tc.pulls {
					t.Errorf("pulled %d times, want %d", strings.Count(string(pulls), "pull"), tc.pulls)
				}
			})
		}
	}
}

// wantHelperFailure는 처리기를 쓰지 못한 빌드의 결과를 본다.
func wantHelperFailure(t *testing.T, got scriptLogRun, srv *scriptLogServer, reason string) {
	t.Helper()
	if f := got.failure(t); got.result != "failed" || f.Code != "" || !buildTiming(cb.Build{}, f).Waived {
		t.Errorf("result = %q, failure = %+v; want an exempt failure without a code", got.result, f)
	}
	if msg, r := got.warning(t); msg != "build helper failed" || r != reason {
		t.Errorf("warning = %q (%s), want build helper failed (%s)", msg, r, reason)
	}
	if srv.posts() != 0 {
		t.Error("logs were sent without the helper")
	}
}

// build-script-image 기준 6: 공개 주소가 없는 빌드도 처리기의 스크립트로 성공하고, 로그 경고를 남기지 않고, 폴더를 남기지 않는다.
func TestBuildScriptWithoutPublicURL(t *testing.T) {
	got := runLogScript(t, nil, "exit 0")
	if msg, reason := got.warning(t); got.result != "succeeded" || msg != "" || got.exportedFailure != "" {
		t.Fatalf("result = %q %q, warning %q (%s), exported %q; want a successful build", got.result, got.reason, msg, reason, got.exportedFailure)
	}
	if proofs, err := os.ReadFile(filepath.Join(got.dir, "proofs")); err == nil {
		t.Errorf("asked for an identity proof: %s", proofs)
	}
	if left, _ := filepath.Glob(filepath.Join(got.dir, "tmp.*")); len(left) != 0 {
		t.Errorf("folders left behind: %q", left)
	}
}

// build-script-image 기준 4: 처리기 받기가 멈추면 한 번에 60초, 모두 합쳐 120초에서 끊고(강제 종료까지 5초씩 더) 실패로 끝낸다.
// 멈춘 docker 명령과 로그인 정보, 만든 컨테이너를 남기지 않는다.
func TestBuildScriptFetchDeadline(t *testing.T) {
	for _, stall := range []string{"pull", "cp"} {
		t.Run(stall, func(t *testing.T) {
			t.Parallel()
			srv := newScriptLogServer(t)
			got := runScript(t, scriptConfig{mode: logsOn, logURL: srv.URL + "/build/v1", build: "exit 0", env: []string{"SCRIPT_TEST_STALL=" + stall}})
			if got.preElapsed > 135*time.Second {
				t.Errorf("pre_build took %s, want the fetch cut off after 120 seconds", got.preElapsed)
			}
			wantHelperFailure(t, got, srv, "fetch_timeout")
			raw, err := os.ReadFile(filepath.Join(got.dir, "stalled"))
			if err != nil {
				t.Fatal(err)
			}
			pids := strings.Fields(string(raw))
			if len(pids) < 2 {
				t.Errorf("tried %d times, want another attempt after the first was cut off", len(pids))
			}
			for _, pid := range pids {
				if stat, err := os.ReadFile("/proc/" + pid + "/stat"); err == nil && !strings.Contains(string(stat), ") Z ") {
					t.Errorf("docker %s is still running", stall)
				}
			}
			if left, _ := filepath.Glob(filepath.Join(got.dir, "tmp.*")); len(left) != 0 {
				t.Errorf("fetch files left behind: %q", left)
			}
			removed, _ := os.ReadFile(filepath.Join(got.dir, "removed"))
			if want := map[string]int{"pull": 0, "cp": len(pids)}[stall]; strings.Count(string(removed), "rm --force c") != want {
				t.Errorf("removed containers %q, want %d", removed, want)
			}
		})
	}
}

// 명령을 시작할 때 전송 프로세스가 멈춰 있어도 명령은 기다리지 않고 가려서 스풀에 쓴다. 멈춘 동안 등록한 로그인 값도 가린다.
// 전송 프로세스가 다시 돌면 멈춘 동안의 줄이 빌드 중에(10초 안) 도착하고, 끝 표시까지 빠짐없이 가며, 결과는 로그를 끈 빌드와
// 같고 경고는 없다.
func TestBuildScriptLogsWhileServeStoppedAtStart(t *testing.T) {
	srv := newScriptLogServer(t)
	build := `echo 'hub ` + scriptHubValue + `'
echo 'AFTER-STOP-MARKER'
kill -CONT "$(cat "$dir/serve-pid")"
` + waitForMarker(t, srv, "AFTER-STOP-MARKER") + `echo 'last error'
exit 1`
	got := runScript(t, scriptConfig{mode: logsOn, logURL: srv.URL + "/build/v1", build: build,
		beforeBuild: func(t *testing.T, serve int) {
			if serve == 0 {
				t.Fatal("no build log server after pre_build")
			}
			_ = syscall.Kill(serve, syscall.SIGSTOP)
		}})
	if waited, _ := os.ReadFile(filepath.Join(got.dir, "waited")); strings.TrimSpace(string(waited)) != "ok" {
		t.Fatalf("lines written while the log server was stopped did not arrive within 10 seconds of resuming (waited = %q)", waited)
	}
	if got.result != "failed" || got.code != "build_failed" || got.reason != "docker build failed: hub [redacted]\nAFTER-STOP-MARKER\nlast error" {
		t.Fatalf("result = %q %q %q", got.result, got.code, got.reason)
	}
	chunks, log := srv.log()
	if strings.Contains(log, scriptHubValue) || strings.Contains(got.raw, scriptHubValue) {
		t.Fatal("the login value reached the log or the script output")
	}
	for _, want := range []string{"==> fetch repository\n", "==> check out commit ", "==> docker build\nhub [redacted]\nAFTER-STOP-MARKER\nlast error\n"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log does not contain %q:\n%s", want, log)
		}
	}
	for i, c := range chunks {
		if c.seq != i+1 || c.end != (i == len(chunks)-1) {
			t.Fatalf("chunk %d = seq %d end %v; want numbers from 1 and the end mark only on the last", i, c.seq, c.end)
		}
	}
	if msg, reason := got.warning(t); msg != "" {
		t.Fatalf("warning %q (%s) for a complete log", msg, reason)
	}
}

// 빌드가 끝날 때 로그가 다 가지 못했으면(전송 프로세스가 뜨지 못함·죽음, 가릴 값 파일을 읽지 못해 로그를 끊음) 빌드 결과와
// 사유 코드는 로그를 끈 빌드와 같고, 분류 단어만 내보내 서버가 까닭과 함께 경고를 남긴다. 서버는 끝 표시를 받지 못한다.
func TestBuildScriptReportsIncompleteLogs(t *testing.T) {
	build := `echo 'step output'
%s
echo 'last error'
exit 1`
	want := runLogScript(t, nil, strings.Replace(build, "%s", ":", 1))
	for _, tc := range []struct {
		name string
		cfg  func(t *testing.T, srv *scriptLogServer) scriptConfig
		// summary면 실패 이유에 가린 요약이 있다(가릴 값을 읽은 명령).
		summary bool
		reason  string
	}{
		{"serve never started", func(t *testing.T, srv *scriptLogServer) scriptConfig {
			// 소켓 경로가 유닉스 소켓 길이 제한을 넘어 전송 프로세스가 뜨지 못한다.
			tmp := filepath.Join(t.TempDir(), strings.Repeat("x", 100))
			if err := os.Mkdir(tmp, 0o700); err != nil {
				t.Fatal(err)
			}
			return scriptConfig{build: strings.Replace(build, "%s", ":", 1), env: []string{"TMPDIR=" + tmp}}
		}, false, logship.CutServeMissing},
		{"serve killed during the build", func(t *testing.T, srv *scriptLogServer) scriptConfig {
			return scriptConfig{build: strings.Replace(build, "%s", waitForMarker(t, srv, "==> fetch repository\n")+
				`kill -KILL "$(cat "$dir/serve-pid")"`, 1)}
		}, true, logship.CutServeDead},
		{"secrets unreadable", func(t *testing.T, srv *scriptLogServer) scriptConfig {
			return scriptConfig{build: strings.Replace(build, "%s", ":", 1), beforeBuild: func(t *testing.T, serve int) {
				// 쓰다 끊긴 기록을 남긴다.
				f, err := os.OpenFile(filepath.Join(logFolder(t, serve), "secrets"), os.O_WRONLY|os.O_APPEND, 0) // #nosec G304 -- 시험 임시 폴더다.
				if err != nil {
					t.Fatal(err)
				}
				_, _ = f.WriteString(`{"user":"dGVzdGVy","value":"`)
				_ = f.Close()
			}}
		}, false, logship.CutHalted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newScriptLogServer(t)
			cfg := tc.cfg(t, srv)
			cfg.mode, cfg.logURL = logsOn, srv.URL+"/build/v1"
			got := runScript(t, cfg)
			wantReason := "docker build failed"
			if tc.summary {
				wantReason = want.reason
			}
			if got.result != want.result || got.code != want.code || got.reason != wantReason {
				t.Fatalf("result = %q %q %q, want %q %q %q", got.result, got.code, got.reason, want.result, want.code, wantReason)
			}
			if got.helperFailure != "" || got.exportedFailure != tc.reason {
				t.Fatalf("exported %q after the build phase and %q after post_build, want %q", got.helperFailure, got.exportedFailure, tc.reason)
			}
			if msg, reason := got.warning(t); msg != "build log incomplete" || reason != tc.reason {
				t.Fatalf("warning = %q (%s), want build log incomplete (%s)", msg, reason, tc.reason)
			}
			chunks, log := srv.log()
			if len(chunks) > 0 && chunks[len(chunks)-1].end || strings.Contains(log, "last error") || strings.Contains(got.raw, "step output") {
				t.Fatalf("%d chunks, log %q; want no end mark and nothing after the cut", len(chunks), log)
			}
			if got.buildElapsed > want.buildElapsed+10*time.Second || got.flushElapsed > 15*time.Second {
				t.Fatalf("build phase took %s (%s without logs), post_build %s", got.buildElapsed, want.buildElapsed, got.flushElapsed)
			}
		})
	}
}

// logFolder는 전송 프로세스의 로그 폴더(--socket의 폴더)다.
func logFolder(t *testing.T, serve int) string {
	t.Helper()
	cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(serve) + "/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(string(cmdline), "\x00")
	for i, a := range args {
		if a == "--socket" && i+1 < len(args) {
			return filepath.Dir(args[i+1])
		}
	}
	t.Fatalf("no --socket in %q", args)
	return ""
}
