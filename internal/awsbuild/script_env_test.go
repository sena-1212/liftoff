package awsbuild

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// scriptEnv는 셸이 옮기다 바꾸기 쉬운 값들이다: 여러 줄, 줄바꿈으로 끝나는 값, 빈 값, 공백과 셸 문자, 셸이 쓰는 이름.
var scriptEnv = []deploy.EnvVar{
	{Name: "API_KEY", Value: "env-secret-0123", Secret: true},
	{Name: "EMPTY", Value: "", Secret: true},
	{Name: "HOME", Value: "/nowhere", Secret: true},
	{Name: "PEM", Value: "-----BEGIN TEST-----\nabcdefgh\nijklmnop\n-----END TEST-----\n\n", Secret: true},
	{Name: "KOREAN", Value: "비밀값입니다", Secret: true},
	{Name: "PATH", Value: "/plain/bin"},
	{Name: "VITE_BLANK", Value: ""},
	{Name: "VITE_TEXT", Value: " $HOME `id` 'q' \"d\" \\n, a=b\nsecond\n"},
}

func envGiven(t *testing.T, vars []deploy.EnvVar) sourceAnswer {
	t.Helper()
	body, err := json.Marshal(protocol.EnvResponse{Vars: vars})
	if err != nil {
		t.Fatal(err)
	}
	return sourceAnswer{200, string(body)}
}

// envScript는 환경 변수 요청에 차례로 답하는 서버다. 마지막 답을 되풀이한다.
type envScript struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func newEnvScript(t *testing.T, answers ...sourceAnswer) *envScript {
	t.Helper()
	s := &envScript{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		answer := answers[min(len(s.asked), len(answers)-1)]
		s.asked = append(s.asked, r.Method+" "+r.URL.Path+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		w.WriteHeader(answer.status)
		_, _ = fmt.Fprint(w, answer.body)
	}))
	t.Cleanup(s.Close)
	return s
}

// recordEnvBuild는 docker build의 인자(NUL로 나눔), 비밀값 파일과 그 권한, 환경을 $dir/seen에 남긴다.
const recordEnvBuild = `mkdir -p "$dir/seen"; printf '%s\0' "$@" > "$dir/seen/args"; env > "$dir/seen/env"
for a in "$@"; do
  case "$a" in id=*) name=${a#id=}; name=${name%%,*}; src=${a#*,src=}
    cp -- "$src" "$dir/seen/secret-$name"; stat -c '%a' "$src" >> "$dir/seen/modes"; echo "$src" >> "$dir/seen/paths" ;;
  esac
done
ls -A "${!#}" > "$dir/seen/context"
`

func runEnvScript(t *testing.T, logs *scriptLogServer, env *envScript, build string, extra ...string) scriptLogRun {
	t.Helper()
	return runScript(t, scriptConfig{mode: logsOn, logURL: logs.URL + "/build/v1", build: recordEnvBuild + build,
		env: append([]string{"LIFTOFF_ENV_URL=" + env.URL + "/build/v1/env"}, extra...), stubs: map[string]string{"sleep": "exit 0"}})
}

func readSeen(t *testing.T, r scriptLogRun, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "seen", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// 기준 5·17: CodeBuild도 일반 변수는 빌드 인자로, 비밀값은 파일로 값 그대로 준다. 비밀값은 명령의 인자, docker의 환경, 소스 폴더에 없고
// 빌드 뒤에는 파일도 없다.
func TestBuildScriptPassesEnv(t *testing.T) {
	logs, env := newScriptLogServer(t), newEnvScript(t, envGiven(t, scriptEnv))
	got := runEnvScript(t, logs, env, "")
	if got.result != "succeeded" {
		t.Fatalf("result = %q %q %q", got.result, got.code, got.reason)
	}
	args := strings.Split(readSeen(t, got, "args"), "\x00")
	var plain, want []string
	for i, a := range args[1:] {
		if args[i] == "--build-arg" && !strings.HasPrefix(a, "LIFTOFF_") {
			plain = append(plain, a)
		}
	}
	secrets := 0
	for _, v := range scriptEnv {
		if !v.Secret {
			want = append(want, v.Name+"="+v.Value)
			continue
		}
		secrets++
		if file := readSeen(t, got, "secret-"+v.Name); file != v.Value {
			t.Errorf("secret %s has %d bytes, want the %d bytes that were set", v.Name, len(file), len(v.Value))
		}
		for name, text := range map[string]string{"arguments": strings.Join(args, " "), "environment": readSeen(t, got, "env"), "output": got.raw} {
			if len(v.Value) > 8 && strings.Contains(text, strings.TrimSpace(v.Value)) {
				t.Errorf("the docker %s has the value of %s", name, v.Name)
			}
		}
	}
	if !slices.Equal(plain, want) {
		t.Errorf("build arguments = %q, want %q", plain, want)
	}
	if modes := readSeen(t, got, "modes"); modes != strings.Repeat("600\n", secrets) {
		t.Errorf("secret file modes = %q", modes)
	}
	if context := readSeen(t, got, "context"); context != ".git\nDockerfile\n" {
		t.Errorf("build context has %q", context)
	}
	for path := range strings.Lines(readSeen(t, got, "paths")) {
		if _, err := os.Stat(strings.TrimSpace(path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a secret file is left after the build: %v", err)
		}
	}
	if !slices.Equal(env.asked, []string{"POST /build/v1/env " + scriptProof}) {
		t.Errorf("requests = %q", env.asked)
	}
}

// 기준 23: 빌드가 비밀값을 출력하고 실패해도 로그와 실패 사유에는 가린 값만 남는다.
func TestBuildScriptHidesSecretEnv(t *testing.T) {
	logs, env := newScriptLogServer(t), newEnvScript(t, envGiven(t, scriptEnv))
	got := runEnvScript(t, logs, env, `cat "$dir/seen/secret-API_KEY"; echo; base64 -w 0 "$dir/seen/secret-API_KEY"; echo
sed 's/^/#5 0.1 /' "$dir/seen/secret-PEM"; cat "$dir/seen/secret-KOREAN"; echo; echo "plain /plain/bin"; exit 1`)
	_, log := logs.log()
	if got.result != "failed" || got.code != "build_failed" || !strings.Contains(log, "plain /plain/bin") || !strings.Contains(got.reason, "plain /plain/bin") {
		t.Fatalf("result = %q %q %q, log = %q; want a failed build with its output", got.result, got.code, got.reason, log)
	}
	for name, text := range map[string]string{"log": log, "reason": got.reason, "script output": got.raw} {
		for _, value := range []string{"env-secret-0123", "ZW52LXNlY3JldC0wMTIz", "abcdefgh", "ijklmnop", "비밀값입니다"} { // gitleaks:allow 가리기 시험용 가짜 값
			if strings.Contains(text, value) {
				t.Errorf("the %s has %q", name, value)
			}
		}
	}
}

// 기준 23: 로그를 보내지 못하는 빌드가 비밀값을 출력하고 실패해도 실패 사유, 빌더의 출력, 로그에 값이 없다. 빌드는 그대로 돈다.
func TestBuildScriptHidesSecretEnvWithoutLogs(t *testing.T) {
	// logFolder는 전송 프로세스가 쓰는 로그 폴더다.
	logFolder := func(t *testing.T, serve int) string {
		t.Helper()
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", serve))
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(string(data), "\x00")
		i := slices.Index(args, "--socket")
		if i < 0 || i+1 >= len(args) {
			t.Fatalf("no --socket in %q", args)
		}
		return filepath.Dir(args[i+1])
	}
	for _, tc := range []struct {
		name        string
		noToken     bool
		beforeBuild func(t *testing.T, serve int)
		stubs       map[string]string
	}{
		{name: "no log token", noToken: true},
		{name: "log server not ready", beforeBuild: func(t *testing.T, serve int) {
			if err := os.Remove(filepath.Join(logFolder(t, serve), "s")); err != nil {
				t.Fatal(err)
			}
			_ = syscall.Kill(serve, syscall.SIGKILL)
		}},
		{name: "secret not registered", beforeBuild: func(t *testing.T, serve int) {
			if err := os.Chmod(filepath.Join(logFolder(t, serve), "secrets"), 0o400); err != nil {
				t.Fatal(err)
			}
			// 그 뒤의 로그인 값은 등록되게 해, 환경 변수의 등록만 실패한다.
		}, stubs: map[string]string{"aws": `case $1 in
ssm) chmod 600 "$(cat DIR/liftoff-build-log)/secrets"; echo ` + scriptHubValue + ` ;;
ecr) echo ecr-value ;;
eks) echo ` + scriptProof + ` ;;
esac`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs, env := newScriptLogServer(t), newEnvScript(t, envGiven(t, scriptEnv))
			if tc.noToken {
				logs.set(func(s *scriptLogServer) { s.answers = []sourceAnswer{refused(401, "invalid_build_identity")} })
			}
			stubs := map[string]string{"sleep": "exit 0"}
			maps.Copy(stubs, tc.stubs)
			got := runScript(t, scriptConfig{mode: logsOn, logURL: logs.URL + "/build/v1", beforeBuild: tc.beforeBuild,
				build: recordEnvBuild + `cat "$dir/seen/secret-API_KEY"; echo; cat "$dir/seen/secret-PEM" "$dir/seen/secret-KOREAN"; echo; exit 1`,
				env:   []string{"LIFTOFF_ENV_URL=" + env.URL + "/build/v1/env"}, stubs: stubs})
			if got.result != "failed" || got.code != "build_failed" || readSeen(t, got, "secret-API_KEY") != "env-secret-0123" {
				t.Fatalf("result = %q %q %q, want a failed docker build that was given the secret", got.result, got.code, got.reason)
			}
			_, log := logs.log()
			for name, text := range map[string]string{"log": log, "reason": got.reason, "script output": got.raw} {
				for _, value := range []string{"env-secret-0123", "abcdefgh", "ijklmnop", "비밀값입니다"} {
					if strings.Contains(text, value) {
						t.Errorf("the %s has %q", name, value)
					}
				}
			}
		})
	}
}

// 기준 26·27: 잠시 받지 못하면 저장소 자격 증명과 같은 횟수로 다시 묻고, 끝내 받지 못하면 빌드하지 않고 Liftoff의 문제로 실패한다.
// 새 빌드를 시작하게 하지 않는다.
func TestBuildScriptEnvFailures(t *testing.T) {
	ok := envGiven(t, scriptEnv)
	for _, tc := range []struct {
		name    string
		answers []sourceAnswer
		env     []string
		asked   int
		built   bool
	}{
		{name: "recovers", answers: []sourceAnswer{refused(503, "build_not_recorded"), serverDown, unknownPath, ok}, asked: 4, built: true},
		{name: "server unavailable", answers: []sourceAnswer{serverDown}, asked: 5},
		{name: "server without the endpoint", answers: []sourceAnswer{unknownPath}, asked: 5},
		{name: "invalid identity", answers: []sourceAnswer{refused(401, "invalid_build_identity")}, asked: 1},
		{name: "no identity", answers: []sourceAnswer{refused(401, "invalid_build_identity")}, env: []string{"SCRIPT_TEST_NO_PROOF=1"}, asked: 1},
		{name: "not running", answers: []sourceAnswer{refused(409, "command_not_running")}, asked: 1},
		{name: "unreadable", answers: []sourceAnswer{refused(409, "env_unreadable")}, asked: 1},
		{name: "no variables", answers: []sourceAnswer{{200, `{"vars":[]}`}}, asked: 1},
		{name: "not JSON", answers: []sourceAnswer{{200, "<html>"}}, asked: 1},
		{name: "cut short", answers: []sourceAnswer{{200, ok.body[:len(ok.body)/2]}}, asked: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs, env := newScriptLogServer(t), newEnvScript(t, tc.answers...)
			got := runEnvScript(t, logs, env, "", tc.env...)
			if (got.result == "succeeded") != tc.built || len(env.asked) != tc.asked {
				t.Fatalf("result = %q %q after %d requests, want built %v after %d", got.result, got.reason, len(env.asked), tc.built, tc.asked)
			}
			if tc.built {
				return
			}
			if f := got.failure(t); f.Code != "" || !f.Code.WaivesBuild() {
				t.Errorf("the server read %+v, want a failure of Liftoff", f)
			}
			if _, err := os.Stat(filepath.Join(got.dir, "seen", "args")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("docker build ran: %v", err)
			}
		})
	}
}

// 기준 23·27: 빌드 요청에는 값을 받을 주소만 있다. 서버의 공개 주소가 없으면 빌드를 시작하지 않고 Liftoff의 문제로 실패한다.
func TestBuildRequestWithEnv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hasEnv  bool
		opts    []Option
		want    string
		started bool
	}{
		{name: "with variables", hasEnv: true, opts: []Option{WithPublicURL(testPublicURL)}, want: testPublicURL + "/build/v1/env", started: true},
		{name: "without variables", opts: []Option{WithPublicURL(testPublicURL)}, started: true},
		{name: "no public URL", hasEnv: true},
		{name: "no public URL, without variables", started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var input *codebuild.StartBuildInput
			builds := fakeBuilds{
				start: func(_ context.Context, in *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
					input = in
					return nil, errors.New("the test ends here")
				},
				poll: func(context.Context, string) (cb.Build, error) { return cb.Build{}, errors.New("unexpected poll") },
			}
			req := testRequest
			req.HasEnv, req.Env = tc.hasEnv, func(context.Context) ([]deploy.EnvVar, error) { return scriptEnv, nil }
			b := withOptions(t, testBuilder(builds, fakeImages{}), tc.opts...)
			if !tc.started {
				_, err := b.BuildTracked(t.Context(), req, &logTracker{})
				var f *deploy.Failure
				if !errors.As(err, &f) || !f.Code.WaivesBuild() || input != nil {
					t.Fatalf("BuildTracked = %v (started %v), want a failure of Liftoff before the build starts", err, input != nil)
				}
				return
			}
			input, _, err := b.startInput(req, "image")
			if err != nil {
				t.Fatal(err)
			}
			if got := envValue(input, "LIFTOFF_ENV_URL"); got != tc.want {
				t.Errorf("variables URL = %q, want %q", got, tc.want)
			}
			body, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range scriptEnv[:1] {
				if strings.Contains(string(body), v.Value) || strings.Contains(string(body), v.Name) {
					t.Errorf("the build request has %s: %s", v.Name, aws.ToString(input.ProjectName))
				}
			}
		})
	}
}
