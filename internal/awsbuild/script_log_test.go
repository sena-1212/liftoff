package awsbuild

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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

	"github.com/aws/aws-sdk-go-v2/aws"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 빌드 스크립트 시험은 실제 로그 처리기(cmd/liftoff-buildlog)를 한 번 빌드해 시험용 로그 서버가 내준다.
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

// helperBinary는 로그 처리기와 그 SHA-256이다.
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
	scriptHubValue = "fake+hub/value="
	scriptRegistry = "123456789012.dkr.ecr.ap-northeast-2.amazonaws.com"
)

// scriptLogServer는 서버의 로그 API처럼 GET /build/v1/helper로 처리기를 내주고, POST /build/v1/logs를 store와 같은
// 규칙(이미 받은 번호는 버리고 accepted:true, 건너뛴 번호는 gap)으로 받는다.
type scriptLogServer struct {
	*httptest.Server
	mu     sync.Mutex
	helper []byte // nil이면 404
	stall  bool   // 처리기 요청에 답하지 않는다
	// helperHook이 true를 돌려주면 처리기 요청은 helperHook이 답한 것이다.
	helperHook func(w http.ResponseWriter) bool
	next       int
	received   []logChunk
	stored     []logChunk
	gap        bool
	// hook이 true를 돌려주면 그 조각은 hook이 답한 것이다.
	hook func(w http.ResponseWriter, r *http.Request, c logChunk) bool
}

func newScriptLogServer(t *testing.T) *scriptLogServer {
	t.Helper()
	binary, _ := helperBinary(t)
	s := &scriptLogServer{helper: binary, next: 1}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+scriptLogToken {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		helper, stall, hook, helperHook := s.helper, s.stall, s.hook, s.helperHook
		s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/build/v1/helper":
			if helperHook != nil && helperHook(w) {
				return
			}
			if stall {
				<-r.Context().Done()
				return
			}
			if helper == nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(helper)
			return
		case r.Method != http.MethodPost || r.URL.Path != "/build/v1/logs":
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		seq, _ := strconv.Atoi(q.Get("seq"))
		c := logChunk{stage: q.Get("stage"), auth: r.Header.Get("Authorization"), seq: seq, end: q.Get("end") == "true", body: string(body)}
		s.mu.Lock()
		s.received = append(s.received, c)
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
	classified           string
	dir                  string
	// buildElapsed는 build 단계(빌드 사용량에 드는 단계) 명령만, flushElapsed는 post_build 명령만 걸린 시간이다.
	buildElapsed, flushElapsed time.Duration
}

// failure는 서버가 이 빌드의 내보낸 값을 읽어 정한 실패다.
func (r scriptLogRun) failure(t *testing.T) *deploy.Failure {
	t.Helper()
	exported := map[string]string{"LIFTOFF_RESULT": r.result, "LIFTOFF_FAILURE_CODE": r.code,
		"LIFTOFF_FAILURE_CLASSIFIED": r.classified, "LIFTOFF_FAILURE": base64.StdEncoding.EncodeToString([]byte(r.reason))}
	build := cb.Build{BuildStatus: cb.StatusTypeSucceeded}
	for name, value := range exported {
		build.ExportedEnvironmentVariables = append(build.ExportedEnvironmentVariables, cb.ExportedEnvironmentVariable{Name: aws.String(name), Value: aws.String(value)})
	}
	_, err := testBuilder(fakeBuilds{}, fakeImages{}).readResult(build, testRequest)
	var f *deploy.Failure
	if !errors.As(err, &f) {
		t.Fatalf("read result = %v, want a failure", err)
	}
	return f
}

// logMode는 빌드를 시작할 때의 로그 설정이다.
type logMode int

const (
	logsOff     logMode = iota // 공개 주소 없음
	logsOn                     // 토큰을 받음
	logsNoToken                // 공개 주소는 있지만 토큰을 받지 못함
)

// codeBuildPhases는 startInput이 만든 buildspec의 단계별 명령과 로그 환경 변수다. 로그 주소는 시험용 서버로 바꾼다.
func codeBuildPhases(t *testing.T, mode logMode, logURL string) (map[string]string, []string) {
	t.Helper()
	b := testBuilder(fakeBuilds{}, fakeImages{})
	token := ""
	if mode != logsOff {
		binary, _ := helperBinary(t)
		b = withOptions(t, b, WithPublicURL(testPublicURL), WithLogHelper(binary))
	}
	if mode == logsOn {
		token = scriptLogToken
	}
	in, _, err := b.startInput(testRequest, "image", token)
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

// runLogScript는 docker build가 build 내용을 실행하는 빌드를 CodeBuild처럼 돌린다. startInput이 만든 buildspec의 단계
// (pre_build, build, post_build)를 차례로 서로 다른 셸에서 실행한다. srv가 nil이면 로그를 끈 빌드다.
func runLogScript(t *testing.T, srv *scriptLogServer, build string, env ...string) scriptLogRun {
	t.Helper()
	mode, logURL := logsOff, ""
	if srv != nil {
		mode, logURL = logsOn, srv.URL+"/build/v1"
	}
	return runLogScriptMode(t, mode, logURL, build, env...)
}

func runLogScriptMode(t *testing.T, mode logMode, logURL, build string, env ...string) scriptLogRun {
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
	envs := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMPDIR=" + dir, "LIFTOFF_REPO_URL=file://" + repo,
		"LIFTOFF_BRANCH=main", "LIFTOFF_DOCKERHUB_USERNAME=tester", "LIFTOFF_BUILD_SECONDS=120s", "LIFTOFF_BUILD_DURATION=2m0s"}
	phases, logEnv := codeBuildPhases(t, mode, logURL)
	envs = append(append(envs, logEnv...), env...)
	// 단계가 끝나지 않으면(빌드가 멈춤) 기다리지 않고 실패한다.
	phase := func(script string) (string, time.Duration) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-c", script)
		cmd.Env = envs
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
	if script, ok := phases["pre_build"]; ok {
		preRaw, _ = phase(script)
	}
	raw, buildElapsed := phase(phases["build"] + `
bash -c 'printf "\nRESULT:%s:%s:%s:%s\n" "${LIFTOFF_RESULT:-}" "${LIFTOFF_FAILURE_CODE:-}" "${LIFTOFF_FAILURE_CLASSIFIED:-}" "${LIFTOFF_FAILURE:-}"'
`)
	if script, ok := phases["post_build"]; ok {
		flushRaw, flushElapsed = phase(script)
	}
	_, status, found := strings.Cut(raw, "\nRESULT:")
	fields := strings.Split(strings.TrimSpace(status), ":")
	if !found || len(fields) != 4 {
		t.Fatalf("no script result:\n%s", raw)
	}
	reason, err := base64.StdEncoding.DecodeString(fields[3])
	if err != nil {
		t.Fatal(err)
	}
	return scriptLogRun{raw: preRaw + raw + flushRaw, result: fields[0], code: fields[1], classified: fields[2], reason: string(reason),
		dir: dir, buildElapsed: buildElapsed, flushElapsed: flushElapsed}
}

// marker는 표식을 낸 뒤 로그 서버가 그 표식을 받을 때까지(최대 10초) 기다리는 빌드 명령과, 기다린 결과 파일 이름이다.
func waitForMarker(t *testing.T, srv *scriptLogServer, marker string) string {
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
	return `for _ in $(seq 100); do [[ -e "` + release + `" ]] && break; sleep 0.1; done
if [[ -e "` + release + `" ]]; then echo ok > "$dir/waited"; else echo timeout > "$dir/waited"; fi
`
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

// 로그 서버에 문제가 있어도 빌드는 같은 시간 안에 끝난다. 로그 처리기를 받지 못하면(토큰 없음, 서버 닫힘·멈춤, 처리기
// 없음, 해시 불일치) 받은 파일을 실행하지 않고 로그 없이 빌드하며, 실패 이유에 출력을 남기지 않고 분류하지 못한 실패로
// 면제한다. 처리기를 받은 뒤 로그 전송만 막히면 결과(코드와 실패 요약)는 로그를 끈 빌드와 같다. 처리기를 받는 시간은
// pre_build라 빌드 사용량에 들지 않는다.
func TestBuildScriptLogServerFailures(t *testing.T) {
	build := `echo 'step output'
echo 'last error'
exit 1`
	want := runLogScript(t, nil, build)
	rejectOnce := func(t *testing.T, s *scriptLogServer) {
		var once sync.Once
		s.set(func(s *scriptLogServer) {
			binary := s.helper
			s.helper = nil
			s.helperHook = func(w http.ResponseWriter) bool {
				first := false
				once.Do(func() { first = true })
				if first {
					http.Error(w, "busy", http.StatusServiceUnavailable)
					return true
				}
				_, _ = w.Write(binary)
				return true
			}
		})
	}
	for _, tc := range []struct {
		name  string
		mode  logMode
		setup func(t *testing.T, s *scriptLogServer)
		// logs는 처리기를 받아 로그를 보내는 경우다. 아니면 출력 없는 실패 이유와 전송 없음을 본다.
		logs bool
	}{
		{"token unavailable", logsNoToken, func(*testing.T, *scriptLogServer) {}, false},
		{"closed", logsOn, func(t *testing.T, s *scriptLogServer) { s.Close() }, false},
		{"helper missing", logsOn, func(t *testing.T, s *scriptLogServer) { s.set(func(s *scriptLogServer) { s.helper = nil }) }, false},
		{"hash mismatch", logsOn, func(t *testing.T, s *scriptLogServer) {
			s.set(func(s *scriptLogServer) { s.helper = append(append([]byte(nil), s.helper...), 0) })
		}, false},
		{"helper download stalls", logsOn, func(t *testing.T, s *scriptLogServer) { s.set(func(s *scriptLogServer) { s.stall = true }) }, false},
		{"helper unavailable once", logsOn, rejectOnce, true},
		{"logs hang", logsOn, func(t *testing.T, s *scriptLogServer) { s.set(func(s *scriptLogServer) { s.hook = hang(t) }) }, true},
		{"logs rejected", logsOn, func(t *testing.T, s *scriptLogServer) {
			s.set(func(s *scriptLogServer) {
				s.hook = func(w http.ResponseWriter, _ *http.Request, _ logChunk) bool {
					http.Error(w, "no", http.StatusServiceUnavailable)
					return true
				}
			})
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newScriptLogServer(t)
			tc.setup(t, srv)
			got := runLogScriptMode(t, tc.mode, srv.URL+"/build/v1", build)
			wantCode, wantReason := "", "docker build failed"
			if tc.logs {
				wantCode, wantReason = want.code, want.reason
			}
			if got.result != want.result || got.code != wantCode || got.reason != wantReason {
				t.Fatalf("result = %q %q %q, want %q %q %q", got.result, got.code, got.reason, want.result, wantCode, wantReason)
			}
			if f, w := got.failure(t), want.failure(t); tc.logs && (f.Code != w.Code || f.Reason != w.Reason) {
				t.Fatalf("failure = %+v, want %+v as without logs", f, w)
			} else if !tc.logs && (f.Code != "" || f.Reason != "docker build failed") {
				t.Fatalf("failure = %+v, want an unclassified failure without output", f)
			}
			if strings.Contains(got.raw, scriptLogToken) || strings.Contains(got.raw, "step output") {
				t.Fatalf("script output leaked the build output or token:\n%s", got.raw)
			}
			srv.mu.Lock()
			posts := len(srv.received)
			srv.mu.Unlock()
			if !tc.logs && posts > 0 {
				t.Fatalf("%d log chunks were sent without a verified helper", posts)
			}
			if _, log := srv.log(); tc.name == "helper unavailable once" && !strings.Contains(log, "step output\n") {
				t.Fatalf("log after a retried download = %q", log)
			}
			// build 단계는 로그를 끈 빌드와 거의 같은 시간이다. 로그를 마저 보내는 post_build는 상한이 있다.
			if got.buildElapsed > want.buildElapsed+3*time.Second || got.flushElapsed > 17*time.Second {
				t.Fatalf("build phase took %s (%s without logs), post_build %s", got.buildElapsed, want.buildElapsed, got.flushElapsed)
			}
		})
	}
}

// 로그 처리기가 빌드 도중 죽거나 멈춰도 빌드는 이어지고 곧 끝난다. 분류하지 못한 실패로 면제하고 출력을 남기지 않으며,
// 서버는 받지 못한 부분이 있다는 것을 안다.
func TestBuildScriptHelperDiesOrStops(t *testing.T) {
	build := `echo 'step output'
sleep 0.5
pkill -%s -f "^$dir/tmp[^ ]*/helper pipe .*--what docker build"
sleep 0.2
echo 'last error'
exit 1`
	want := runLogScript(t, nil, strings.ReplaceAll(build, "pkill -%s", ": "))
	for _, tc := range []struct {
		signal string
		bound  time.Duration
	}{
		{"KILL", 3 * time.Second},
		{"STOP", 13 * time.Second},
	} {
		t.Run(tc.signal, func(t *testing.T) {
			t.Parallel()
			srv := newScriptLogServer(t)
			got := runLogScript(t, srv, strings.Replace(build, "%s", tc.signal, 1))
			if got.result != "failed" || got.code != "" || got.reason != "docker build failed" {
				t.Fatalf("result = %q %q %q, want an unclassified failure without output", got.result, got.code, got.reason)
			}
			if f := got.failure(t); f.Code != "" {
				t.Fatalf("failure = %+v, want it exempt", f)
			}
			if got.buildElapsed > want.buildElapsed+tc.bound {
				t.Fatalf("build phase took %s (%s without logs)", got.buildElapsed, want.buildElapsed)
			}
			chunks, log := srv.log()
			srv.mu.Lock()
			gap := srv.gap
			srv.mu.Unlock()
			if !gap || len(chunks) == 0 || !chunks[len(chunks)-1].end || !strings.Contains(log, "==> fetch repository\n") ||
				strings.Contains(log, "last error") {
				t.Fatalf("gap %v, %d chunks, log %q; want the earlier log, a gap and the end mark", gap, len(chunks), log)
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

// 로그 서버가 응답하지 않아 전송이 멈춰도 대량 출력이 빌더의 디스크를 계속 차지하지 않는다.
func TestBuildScriptSpoolStaysBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("writes tens of megabytes")
	}
	// 40MB를 출력하는 동안과 명령이 끝난 뒤 작업·로그 폴더(받은 처리기 파일 제외)의 디스크 사용량을 재어 가장 큰 값을 남긴다.
	build := `(peak=0
while [[ ! -e "$dir/done" ]]; do
    used=$(du -sk --exclude=helper "$dir"/tmp.* 2>/dev/null | awk '{ s += $1 } END { print s + 0 }')
    (( used <= peak )) || peak=$used
    echo "$peak" > "$dir/peak"
    sleep 0.05
done) > /dev/null 2>&1 &
yes 'build output line with some padding to look like a real docker build log' | head -c 40000000
exit 1`
	srv := newScriptLogServer(t)
	srv.set(func(s *scriptLogServer) { s.hook = hang(t) })
	got := runLogScript(t, srv, build)
	// post_build 전(build 단계 끝)의 스풀도 잰다.
	used, err := exec.Command("bash", "-c", `du -sk --exclude=helper "$0"/tmp.* 2>/dev/null | awk '{ s += $1 } END { print s + 0 }'`, got.dir).Output()
	_ = os.WriteFile(filepath.Join(got.dir, "done"), nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	peak, _ := os.ReadFile(filepath.Join(got.dir, "peak"))
	for _, v := range []string{string(peak), string(used)} {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || n >= 8192 {
			t.Fatalf("work and log directories used %q KiB at most, %q KiB after the build", peak, used)
		}
	}
	if got.result != "failed" || !strings.HasPrefix(got.reason, "docker build failed: ...") {
		t.Fatalf("result = %q, reason %.80q", got.result, got.reason)
	}
}

// 로그를 마저 보내는 시간은 build 단계 밖(post_build)에서 쓰고, 명령이 끝날 때 남은 로그를 보내려고 기다리지 않는다.
// 처리기를 받는 pre_build와 post_build는 빌드 사용량에 넣지 않는다.
func TestBuildScriptFlushesLogsAfterBuildPhase(t *testing.T) {
	build := `echo 'step output'
exit 1`
	want := runLogScript(t, nil, build)
	srv := newScriptLogServer(t)
	srv.set(func(s *scriptLogServer) { s.hook = hang(t) })
	got := runLogScript(t, srv, build)
	// 명령 셋(저장소 받기, 체크아웃, docker build)이 끝날 때마다 로그를 보내려고 기다리지 않는다.
	if got.buildElapsed > want.buildElapsed+time.Second {
		t.Fatalf("build phase took %s with a hanging log server, %s without logs", got.buildElapsed, want.buildElapsed)
	}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) *time.Time { v := start.Add(time.Duration(s) * time.Second); return &v }
	timing := buildTiming(cb.Build{StartTime: at(0), EndTime: at(130), Phases: []cb.BuildPhase{
		{PhaseType: cb.BuildPhaseTypePreBuild, StartTime: at(2), EndTime: at(62)},
		{PhaseType: cb.BuildPhaseTypeBuild, StartTime: at(62), EndTime: at(115)},
		{PhaseType: cb.BuildPhaseTypePostBuild, StartTime: at(115), EndTime: at(130)},
	}}, nil)
	if timing.Minutes() != 1 || !timing.FinishedAt.Equal(*at(55)) {
		t.Fatalf("timing = %+v (%d minutes), want the helper download and the log flush left out", timing, timing.Minutes())
	}
}
