package awsbuild

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// railpackDocker는 자동 빌드의 세 단계(감지, 이미지, 라벨)를 흉내 내는 docker build다. detect와 image는 그 단계가 할 일이고,
// n은 그 단계를 부른 횟수다. 자격 증명을 막은 뒤에만 불리는지도 남긴다.
func railpackDocker(detect, image string) string {
	return `all="$*"; tail -n 1 "$dir/rules" >> "$dir/rules-at-build" 2>/dev/null
for a in "$@"; do case "$a" in type=local,dest=*) out=${a#type=local,dest=} ;; esac; done
case "$all" in
*RAILPACK_IMAGE=*) echo detect >> "$dir/builds"; n=$(grep -c detect "$dir/builds"); mkdir -p "$out"; echo 0 > "$out/code"; echo '{}' > "$out/plan.json"
  echo '{"resolvedPackages":{"node":{"resolvedVersion":"26.15.0"},"caddy":{"resolvedVersion":"2.1.0"}}}' > "$out/info.json"
  echo 'Detected Node' > "$out/output"; cp -r "$(dirname "$out")/args" "$dir/"
  ` + detect + ` ;;
*BUILDKIT_SYNTAX=*) echo image >> "$dir/builds"; n=$(grep -c image "$dir/builds")
  ` + image + ` ;;
*) echo label >> "$dir/builds"; printf '%s\n' "$@" > "$dir/label-args" ;;
esac`
}

func runAutoBuild(t *testing.T, logs *scriptLogServer, detect, image string, env ...string) scriptLogRun {
	t.Helper()
	cfg := scriptConfig{build: railpackDocker(detect, image), noDockerfile: true,
		stubs: map[string]string{"iptables": `printf '%s\n' "$*" >> "DIR/rules"`},
		env: append([]string{"LIFTOFF_APP_NAME=blog", "LIFTOFF_APP_ID=3", "LIFTOFF_DEPLOYMENT_ID=7",
			"LIFTOFF_IMAGE=registry.example.com/3-blog:7-a"}, env...)}
	if logs != nil {
		cfg.mode, cfg.logURL = logsOn, logs.URL+"/build/v1"
	}
	return runScript(t, cfg)
}

func seen(t *testing.T, r scriptLogRun, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// 기준 1·8·10·14·16: CodeBuild도 Dockerfile이 없으면 감지해 이미지를 만들고, 라벨을 붙이고, 언어 버전을 돌려준다.
// 이미지에 저장소의 .git은 들어가지 않는다. 로그에는 감지 결과와 명령이 보이고 비밀값은 가려진다. 모든 단계에서 자격 증명 주소가 막혀 있다.
func TestBuildScriptWithoutDockerfile(t *testing.T) {
	logs, env := newScriptLogServer(t), newEnvScript(t, envGiven(t, scriptEnv))
	got := runAutoBuild(t, logs, "", `ls -A "${!#}" > "$dir/context"; echo "RUN npm start env-secret-0123"`, "LIFTOFF_ENV_URL="+env.URL+"/build/v1/env",
		`LIFTOFF_PREVIOUS_PACKAGES={"node":"22.1.0"}`)
	if got.result != "succeeded" || got.packages != `{"node":"26.15.0"}` {
		t.Fatalf("result = %q %q %q, packages = %q\n%s", got.result, got.code, got.reason, got.packages, got.raw)
	}
	if builds := seen(t, got, "builds"); builds != "detect\nimage\nlabel\n" {
		t.Errorf("builds = %q", builds)
	}
	if context := seen(t, got, "context"); context != "" {
		t.Errorf("the image is built from %q, want the empty repository without .git", context)
	}
	labels := seen(t, got, "label-args")
	for _, want := range []string{"--provenance=false\n", "--tag\nregistry.example.com/3-blog:7-a\n", "dev.liftoff.app=blog\n", "dev.liftoff.app-id=3\n", "dev.liftoff.deployment-id=7\n"} {
		if !strings.Contains(labels, want) {
			t.Errorf("label arguments = %q, want %q", labels, want)
		}
	}
	args := seen(t, got, "args/args")
	if !strings.Contains(args, "--previous\x00node@22.1.0\x00") || !strings.Contains(args, "VITE_TEXT="+scriptEnv[7].Value) ||
		strings.Contains(args, "env-secret-0123") || strings.Contains(args, "API_KEY") {
		t.Errorf("railpack arguments = %q", args)
	}
	for rule := range strings.Lines(seen(t, got, "rules-at-build")) {
		if rule != "-w 5 -I OUTPUT -d 169.254.170.2 -j DROP\n" {
			t.Errorf("credentials are not blocked during a build: last rule %q", rule)
		}
	}
	var text strings.Builder
	for _, c := range logs.stored {
		text.WriteString(c.body)
	}
	if log := text.String(); !strings.Contains(log, "Detected Node") || !strings.Contains(log, "RUN npm start [redacted]") || strings.Contains(log, "env-secret-0123") {
		t.Errorf("log = %q", log)
	}
}

// 기준 4·7~9: 실패의 사유와 실제 커밋이 서버까지 그대로 온다. 끝내 받지 못한 것은 빌드 시간에 세지 않는다. 로그를 끈 빌드도 같다.
func TestBuildScriptAutomaticFailures(t *testing.T) {
	t.Parallel()
	failed := func(message string) string {
		info, _ := json.Marshal(map[string]any{"logs": []map[string]string{{"Level": "error", "Msg": message}}})
		return `echo 1 > "$out/code"; echo 'railpack said no' > "$out/output"; cat > "$out/info.json" <<'INFO'
` + string(info) + `
INFO
`
	}
	const unreachable = `echo 'ERROR: failed to solve: failed to do request: Head "https://ghcr.io/v2/": connection refused'; exit 1`
	for name, tc := range map[string]struct {
		detect, image string
		logsOff       bool
		code          deploy.ReasonCode
		output        string
	}{
		"language not found":           {detect: failed("Railpack could not determine how to build the app.\n"), code: deploy.BuildMethodMissing},
		"start command not found":      {detect: failed("No start command detected. Specify a start command"), code: deploy.StartCommandMissing},
		"unknown version":              {detect: failed("failed to resolve version 999.1.1 of node"), code: deploy.BuildFailed, output: "railpack said no"},
		"unknown version without logs": {detect: failed("failed to resolve version 999.1.1 of node"), logsOff: true, code: deploy.BuildFailed, output: "railpack said no"},
		"build command failed":         {image: `echo "npm error"; echo "did not complete successfully: exit code: 1"; exit 1`, code: deploy.BuildFailed, output: "npm error\ndid not complete successfully: exit code: 1"},
		"detection comes back":         {detect: `(( n > 1 )) || { ` + unreachable + `; }`},
		"build tool comes back":        {image: `(( n > 1 )) || { ` + unreachable + `; }`},
		"never reachable":              {detect: unreachable, code: deploy.Liftoff},
		"base image never reachable":   {image: unreachable, code: deploy.Liftoff},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs *scriptLogServer
			if !tc.logsOff {
				logs = newScriptLogServer(t)
			}
			got := runAutoBuild(t, logs, tc.detect, tc.image)
			if tc.code == "" {
				if got.result != "succeeded" {
					t.Fatalf("result = %q %q %q", got.result, got.code, got.reason)
				}
				return
			}
			f := got.failure(t)
			if f.Code != tc.code || f.Code.WaivesBuild() != (tc.code == deploy.Liftoff) {
				t.Fatalf("failure = %+v, want %s", f, tc.code)
			}
			if result, _ := got.read(t); result.CommitSHA != got.head || result.Image != "" {
				t.Errorf("failed build = %+v, want commit %s without an image", result, got.head)
			}
			if tc.output != "" && (f.Detail == nil || f.Detail.Output != tc.output) {
				t.Errorf("detail = %+v, want output %q", f.Detail, tc.output)
			}
		})
	}
}

// 요구 1, 기준 4: Dockerfile이 없으면 쓰이지 않는 Dockerfile.dockerignore는 막지 않는다. 쓰이는 .dockerignore가 저장소 밖을 가리키거나
// Dockerfile이 깨진 링크면 서버가 사용자 코드의 실패로 읽는다.
func TestBuildScriptAutomaticLinks(t *testing.T) {
	for link, tc := range map[string]struct{ target, failure string }{
		"Dockerfile.dockerignore": {"/etc/passwd", ""},
		".dockerignore":           {"/etc/passwd", ".dockerignore must not be a symbolic link to a file outside"},
		"Dockerfile":              {"absent", "Dockerfile is a symbolic link to a missing file"},
	} {
		got := runScript(t, scriptConfig{build: railpackDocker("", ""), noDockerfile: true, links: map[string]string{link: tc.target},
			env: []string{"LIFTOFF_APP_NAME=blog", "LIFTOFF_APP_ID=3", "LIFTOFF_DEPLOYMENT_ID=7", "LIFTOFF_IMAGE=registry.example.com/3-blog:7-a"}})
		err := got.readError(t)
		if tc.failure == "" {
			if err != nil {
				t.Errorf("%s linked to %s: %v, want no failure", link, tc.target, err)
			}
			continue
		}
		var f *deploy.Failure
		if !errors.As(err, &f) || f.Code != deploy.BuildFailed || !strings.Contains(f.Reason, tc.failure) {
			t.Errorf("%s linked to %s: %+v, want %s %q", link, tc.target, err, deploy.BuildFailed, tc.failure)
		}
	}
}

// 요구 9: 로그를 끈 빌드의 이유는 로그인 값의 가운데에서 잘린 줄을 빼고, 남은 줄에서 그 값을 가린다.
func TestBuildScriptAutomaticFailureHidesCutLogin(t *testing.T) {
	const last = "key " + scriptHubValue + " did not complete successfully: exit code: 1"
	const cut = len(scriptHubValue) - 4 // 끝 2000바이트가 로그인 값의 다섯째 글자부터 시작한다.
	for name, tc := range map[string]struct{ line, want string }{
		"long output": {strings.Repeat("z", 2000-cut-len("\n"+last+"\n")) + `\n` + last, "key [redacted] did not complete successfully: exit code: 1"},
		"one line":    {strings.Repeat("z", 2000-cut-len(last+"\n")) + last, ""},
	} {
		got := runAutoBuild(t, nil, "", `printf 'first\n`+scriptHubValue+tc.line+`\n'; exit 1`)
		f := got.failure(t)
		if f.Code != deploy.BuildFailed || f.Detail == nil || f.Detail.Output != tc.want || strings.Contains(got.reason, scriptHubValue[4:]) {
			t.Errorf("%s: failure = %+v with %+v, want output %q", name, f, f.Detail, tc.want)
		}
	}
}

// 기준 14·17: 서버는 빌드가 돌려준 언어 버전만 읽고, 이전 빌더처럼 값이 없으면 모르는 것으로 둔다.
func TestReadPackages(t *testing.T) {
	for raw, want := range map[string]string{"": "null", `{"node":"26.15.0","caddy":"2.1.0"}`: `{"node":"26.15.0"}`, "{}": "{}", "broken": "null"} {
		build := cb.Build{BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
			{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("succeeded")}, {Name: aws.String("LIFTOFF_COMMIT"), Value: aws.String(testSHA)},
			{Name: aws.String("LIFTOFF_PACKAGES"), Value: aws.String(raw)}}}
		got, err := testBuilder(fakeBuilds{}, fakeImages{}).readResult(build, testRequest)
		packages, _ := json.Marshal(got.Packages)
		if err != nil || string(packages) != want {
			t.Errorf("packages from %q = %s, %v; want %s", raw, packages, err, want)
		}
	}
}
