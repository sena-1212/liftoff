package autobuild

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 실제 Railpack v0.46.2와 BuildKit이 낸 출력이다.
const (
	infoOK      = `{"resolvedPackages":{"node":{"name":"node","requestedVersion":"lts","resolvedVersion":"26.15.0","source":"railpack default"},"caddy":{"name":"caddy","resolvedVersion":"2.10.0"}},"logs":[{"Level":"info","Msg":"Detected Node"}],"success":true}`
	noLanguage  = "Railpack could not determine how to build the app.\n\nThe following languages are supported:\n- Php\n"
	noStart     = "No start command detected. Specify a start command: https://railpack.com/config/file#deploy"
	noVersion   = "failed to resolve version 999.1.1 of node"
	versionsOut = "failed to get latest version for package `node` after trying versions: lts: failed to run mise command '/tmp/railpack/mise/mise-2026.12.12 latest node@lts': exit status 1\n\n\nmise WARN  HTTP GET https://nodejs.org/dist/index.json attempt 5 failed after 776µs (transient): error sending request; retrying in 10.1s\nmise ERROR error sending request\nmise ERROR client error (Connect)\n"
	badMise     = "failed to run mise command '/tmp/railpack/mise/mise-2026.12.12 --cd /app list --current --json': exit status 1\n\n\nmise ERROR error parsing config file: /app/mise.toml\nmise ERROR TOML parse error at line 1\n"
	noPHP       = "no version available for php 8.0.1"
	refused     = `ERROR: failed to build: failed to solve: failed to load cache key: failed to do request: Head "https://ghcr.io/v2/railwayapp/railpack-builder/manifests/mise-2026.12.12": dial tcp 127.0.0.1:1: connect: connection refused`
	syntaxLost  = "#1 resolve image config for docker-image://ghcr.io/railwayapp/railpack-frontend:v0.46.2\nERROR: failed to build: failed to solve: failed to resolve source metadata for ghcr.io/railwayapp/railpack-frontend:v0.46.2: ghcr.io/railwayapp/railpack-frontend:v0.46.2: not found"
	ownBase     = "ERROR: failed to build: failed to solve: example/base:gone: failed to resolve source metadata for docker.io/example/base:gone: docker.io/example/base:gone: not found"
	ownUntagged = "#1 resolve image config for docker-image://ghcr.io/railwayapp/railpack-frontend:v0.46.2\n#1 DONE 0.8s\nERROR: failed to build: failed to solve: failed to fetch anonymous token: unexpected status from GET request to https://ghcr.io/token?scope=repository%3Aexample%2Fnone%3Apull&service=ghcr.io: 403 Forbidden"
	ownDenied   = "ERROR: failed to build: failed to solve: example/none: failed to resolve source metadata for docker.io/example/none:latest: pull access denied, repository does not exist or may require authorization: server message: insufficient_scope: authorization failed"
	phpRefused  = `ERROR: failed to build: failed to solve: failed to do request: Head "https://registry-1.docker.io/v2/dunglas/frankenphp/manifests/php8.4.3-trixie": dial tcp 127.0.0.1:1: connect: connection refused`
	noJAR       = "#20 0.311 No executable JAR found: no JAR in target or build/libs has a Main-Class.\nERROR: failed to build: failed to solve: process \"sh /liftoff/start-jar.sh\" did not complete successfully: exit code: 1"
	stepFailed  = "#9 npm error network connection refused\nERROR: failed to build: failed to solve: process \"sh -c npm run build\" did not complete successfully: exit code: 1"
)

func failedInfo(message string) string {
	data, _ := json.Marshal(map[string]any{"success": false, "logs": []map[string]string{{"Level": "error", "Msg": message}}})
	return string(data)
}

// step은 docker build 한 번이 할 일이다. files는 감지가 내보내는 파일이다.
type step struct {
	files  map[string]string
	result Result
}

func detected(code, info string) step {
	files := map[string]string{"code": code + "\n", "output": "railpack output " + code + "\n", "plan.json": `{"secrets":["PLAN"],"steps":[]}`}
	if info != "" {
		files["info.json"] = info
	}
	return step{files: files}
}

func built(output string) step {
	return step{result: Result{Failed: true, Raw: output, Summary: output}}
}

// silent는 로그를 보낼 수 없어 가린 출력이 빈 실패다.
func silent(output string) step { return step{result: Result{Failed: true, Raw: output}} }

// fakeDocker는 감지·이미지·라벨 빌드에 차례로 답하고 마지막 답을 되풀이한다.
type fakeDocker struct {
	t                    *testing.T
	detect, image, label []step
	jdk                  []step
	calls                []string
	args                 map[string][]string
	log                  strings.Builder
	onImage              func()
}

func (f *fakeDocker) Log(text string) string { f.log.WriteString(text + "\n"); return text }

func (f *fakeDocker) Docker(ctx context.Context, logged bool, _ time.Duration, args ...string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	kind, steps := "label", &f.label
	switch {
	case args[0] == "image":
		f.calls = append(f.calls, "remove "+args[len(args)-1])
		return Result{}, nil
	case slices.Contains(args, "RAILPACK_IMAGE="+Image):
		kind, steps = "detect", &f.detect
	case filepath.Base(args[len(args)-1]) == "jdk":
		kind, steps = "jdk", &f.jdk
	case slices.Contains(args, "BUILDKIT_SYNTAX="+Image):
		kind, steps = "image", &f.image
		if f.onImage != nil {
			f.onImage()
		}
	}
	if logged != (kind == "image") {
		f.t.Errorf("%s: logged = %v", kind, logged)
	}
	f.calls = append(f.calls, kind)
	f.args[kind] = args
	if len(*steps) == 0 {
		return Result{}, nil
	}
	s := (*steps)[0]
	if len(*steps) > 1 {
		*steps = (*steps)[1:]
	}
	for i, a := range args {
		if a != "--output" {
			continue
		}
		dest := strings.TrimPrefix(args[i+1], "type=local,dest=")
		if err := os.MkdirAll(dest, 0o700); err != nil {
			f.t.Fatal(err)
		}
		for name, content := range s.files {
			if err := os.WriteFile(filepath.Join(dest, name), []byte(content), 0o600); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	return s.result, nil
}

func newBuild(t *testing.T, f *fakeDocker) Options {
	t.Helper()
	previous := firstDelay
	firstDelay = time.Millisecond
	t.Cleanup(func() { firstDelay = previous })
	f.t, f.args = t, map[string][]string{}
	return Options{Source: t.TempDir(), Dir: filepath.Join(t.TempDir(), "auto"), Timeout: time.Minute, Intermediate: "auto:1",
		ImageArgs: []string{"--tag", "app:1", "--label", "dev.liftoff.app=blog"}, CacheKey: "key"}
}

// 기준 7~9: 감지와 이미지 만들기의 실패를 사용자 코드의 실패와 Liftoff 쪽 문제로 가른다. Liftoff가 정해 받아 오는 것은
// 다섯 번까지 다시 시도하고, 그사이 풀리면 성공한다.
func TestBuildOutcomes(t *testing.T) {
	ok := detected("0", infoOK)
	for name, tc := range map[string]struct {
		detect, image []step
		code          deploy.ReasonCode
		attempts      int
	}{
		"success":                                {detect: []step{ok}},
		"language not found":                     {detect: []step{detected("1", failedInfo(noLanguage))}, code: deploy.BuildMethodMissing, attempts: 1},
		"start command not found":                {detect: []step{detected("1", failedInfo(noStart))}, code: deploy.StartCommandMissing, attempts: 1},
		"broken railpack.json":                   {detect: []step{detected("1", failedInfo("invalid character '}' looking for beginning of value"))}, code: deploy.BuildFailed, attempts: 1},
		"unknown language version":               {detect: []step{detected("1", failedInfo(noVersion))}, code: deploy.BuildFailed, attempts: 1},
		"broken mise.toml":                       {detect: []step{detected("1", failedInfo(badMise))}, code: deploy.BuildFailed, attempts: 1},
		"unknown PHP version":                    {detect: []step{detected("1", failedInfo(noPHP))}, code: deploy.BuildFailed, attempts: 1},
		"PHP list unreachable":                   {detect: []step{phpUnreachable()}, code: deploy.Liftoff, attempts: 5},
		"version list unreachable":               {detect: []step{detected("1", failedInfo(versionsOut))}, code: deploy.Liftoff, attempts: 5},
		"version list comes back":                {detect: []step{detected("1", failedInfo(versionsOut)), ok}},
		"mise unreachable":                       {detect: []step{detected("75", "")}, code: deploy.Liftoff, attempts: 5},
		"mise comes back":                        {detect: []step{detected("75", ""), detected("75", ""), ok}},
		"mise rejected":                          {detect: []step{detected("1", "")}, code: deploy.Liftoff, attempts: 5},
		"version server never answers":           {detect: []step{detected("137", "")}, code: deploy.Liftoff, attempts: 5},
		"detection image unreachable":            {detect: []step{built(refused)}, code: deploy.Liftoff, attempts: 5},
		"detection image comes back":             {detect: []step{built(refused), ok}},
		"build tool unreachable":                 {detect: []step{ok}, image: []step{built(syntaxLost)}, code: deploy.Liftoff, attempts: 5},
		"build tool comes back":                  {detect: []step{ok}, image: []step{built(syntaxLost), {}}},
		"base image unreachable":                 {detect: []step{ok}, image: []step{built(refused)}, code: deploy.Liftoff, attempts: 5},
		"base image comes back":                  {detect: []step{ok}, image: []step{built(refused), built(refused), built(refused), built(refused), {}}},
		"base image of the repository not found": {detect: []step{ok}, image: []step{built(ownBase)}, code: deploy.BuildFailed, attempts: 1},
		"base image without a tag not found":     {detect: []step{ok}, image: []step{built(ownUntagged)}, code: deploy.BuildFailed, attempts: 1},
		"private base image of the repository":   {detect: []step{ok}, image: []step{built(ownDenied)}, code: deploy.BuildFailed, attempts: 1},
		"PHP image unreachable":                  {detect: []step{ok}, image: []step{built(phpRefused)}, code: deploy.Liftoff, attempts: 5},
		"no executable JAR":                      {detect: []step{ok}, image: []step{built(noJAR)}, code: deploy.StartCommandMissing, attempts: 1},
		"unreachable without logs":               {detect: []step{silent(refused), ok}, image: []step{silent(refused), {}}},
		"never reachable without logs":           {detect: []step{silent(refused)}, code: deploy.Liftoff, attempts: 5},
		"build command failed":                   {detect: []step{ok}, image: []step{built(stepFailed)}, code: deploy.BuildFailed, attempts: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeDocker{detect: tc.detect, image: tc.image}
			opts := newBuild(t, f)
			packages, err := Build(t.Context(), f, opts)
			if tc.code == "" {
				if want := map[string]string{"node": "26.15.0"}; err != nil || !maps.Equal(packages, want) {
					t.Fatalf("Build = %v, %v; want %v", packages, err, want)
				}
				if !slices.Contains(f.calls, "label") {
					t.Errorf("calls = %q, want a labelled image", f.calls)
				}
			} else {
				var failure *deploy.Failure
				if !errors.As(err, &failure) || failure.Code != tc.code {
					t.Fatalf("Build = %+v, want code %s", err, tc.code)
				}
				last := "detect"
				if tc.image != nil {
					last = "image"
				}
				if n := count(f.calls, last); n != tc.attempts {
					t.Errorf("%s ran %d times, want %d", last, n, tc.attempts)
				}
			}
			if tc.image != nil && f.calls[len(f.calls)-1] != "remove auto:1" {
				t.Errorf("calls = %q, want the intermediate image removed last", f.calls)
			}
			if tc.detect[0].files != nil && !strings.Contains(f.log.String(), "railpack output") {
				t.Errorf("log = %q, want the output of Railpack", f.log.String())
			}
		})
	}
}

func phpUnreachable() step {
	s := detected("1", failedInfo(noPHP))
	s.files["php-unavailable"] = "\n"
	return s
}

func count(calls []string, name string) (n int) {
	for _, c := range calls {
		if c == name {
			n++
		}
	}
	return n
}

// 기준 6·10·14: 일반 변수는 값과 함께 감지에 주고, 비밀값은 감지에 이름도 주지 않는다. 이미지 만들기에는 모두 비밀값으로 준다.
// 저장된 버전은 언어만 넘긴다.
func TestBuildPassesVariables(t *testing.T) {
	f := &fakeDocker{detect: []step{detected("0", infoOK)}}
	opts := newBuild(t, f)
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("hidden-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts.Vars = []Var{{Name: "RAILPACK_START_CMD", Value: "node a.js, b\n`id`"}, {Name: "BLANK"},
		{Name: "API_KEY", File: secret, Secret: true}, {Name: "RAILPACK_BUILD_CMD", File: secret, Secret: true}}
	opts.Previous = map[string]string{"node": "22.1.0", "caddy": "2.0.0", "python": "3.13.1 --env X=1"}
	if _, err := Build(t.Context(), f, opts); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(filepath.Join(opts.Dir, "args", "args"))
	if want := "--env\x00RAILPACK_START_CMD=node a.js, b\n`id`\x00--previous\x00node@22.1.0\x00"; err != nil || string(args) != want {
		t.Errorf("railpack arguments = %q, %v; want %q", args, err, want)
	}
	for kind, given := range f.args {
		line := strings.Join(given, "\x00")
		if strings.Contains(line, "hidden-value") || strings.Contains(line, "node a.js") {
			t.Errorf("the %s command has a value: %q", kind, given)
		}
	}
	values := map[string]string{}
	for i, a := range f.args["image"] {
		if a == "--secret" {
			name, file, _ := strings.Cut(strings.TrimPrefix(f.args["image"][i+1], "id="), ",src=")
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			values[name] = string(data)
		}
	}
	if want := map[string]string{"RAILPACK_START_CMD": opts.Vars[0].Value, "BLANK": "", "API_KEY": "hidden-value", "RAILPACK_BUILD_CMD": "hidden-value"}; !maps.Equal(values, want) {
		t.Errorf("build secrets = %q, want %q", values, want)
	}
	if !slices.Contains(f.args["image"], "cache-key=key") {
		t.Errorf("image arguments = %q", f.args["image"])
	}
	var plan struct{ Secrets []string }
	data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
	if err := json.Unmarshal(data, &plan); err != nil || !slices.Equal(plan.Secrets, []string{"PLAN", "RAILPACK_START_CMD", "BLANK", "API_KEY", "RAILPACK_BUILD_CMD"}) {
		t.Errorf("plan secrets = %q, %v", plan.Secrets, err)
	}
}

// 자동 빌드는 이미지를 만들기 전에 저장소의 .git을 지운다. 앱이 자기 폴더를 웹에 내보내도 이력이 공개되지 않는다.
func TestBuildLeavesOutRepositoryHistory(t *testing.T) {
	f := &fakeDocker{detect: []step{detected("0", infoOK)}}
	opts := newBuild(t, f)
	writeFiles(t, opts.Source, map[string]string{".git/HEAD": "ref", "index.php": ""})
	f.onImage = func() {
		entries, err := os.ReadDir(opts.Source)
		if err != nil || len(entries) != 1 || entries[0].Name() != "index.php" {
			t.Errorf("the image is built from %v, %v; want index.php only", entries, err)
		}
	}
	if _, err := Build(t.Context(), f, opts); err != nil || count(f.calls, "image") != 1 {
		t.Fatalf("Build = %v after %q", err, f.calls)
	}
}

// 기준 10·15: 소스가 같아도 빌드마다 모든 단계의 명령을 다시 실행한다. 다른 앱의 층이나 바뀌기 전 비밀값의 결과가 들어오지 않는다.
func TestBuildRunsEveryStep(t *testing.T) {
	seen := map[string]bool{}
	for range 2 {
		f := &fakeDocker{detect: []step{detected("0", infoOK)}}
		f.detect[0].files["plan.json"] = `{"steps":[{"name":"packages","commands":[{"cmd":"install"}]},{"name":"build","assets":{"a":"b"},"commands":[{"cmd":"build"}]}]}`
		opts := newBuild(t, f)
		if _, err := Build(t.Context(), f, opts); err != nil {
			t.Fatal(err)
		}
		var plan struct {
			Steps []struct {
				Assets   map[string]string
				Commands []struct{ Cmd, Name string }
			}
		}
		data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
		if err := json.Unmarshal(data, &plan); err != nil || len(plan.Steps) != 2 {
			t.Fatalf("plan = %s, %v", data, err)
		}
		id := plan.Steps[0].Assets[plan.Steps[0].Commands[0].Name]
		if id == "" || seen[id] || plan.Steps[1].Assets[plan.Steps[1].Commands[0].Name] != id || plan.Steps[1].Commands[1].Cmd != "build" {
			t.Errorf("steps = %+v, want each to begin with a file that differs in every build", plan.Steps)
		}
		seen[id] = true
	}
}

// 기준 14: 이어 쓰던 버전을 더는 받을 수 없으면 그것만 빼고 다시 골라 빌드한다. 저장소가 정한 없는 버전은 그대로 실패한다.
func TestBuildReplacesMissingPreviousVersion(t *testing.T) {
	f := &fakeDocker{detect: []step{detected("1", failedInfo("failed to resolve version 22.1.0 of node")), detected("0", infoOK)}}
	opts := newBuild(t, f)
	opts.Previous = map[string]string{"node": "22.1.0", "python": "3.13.1"}
	packages, err := Build(t.Context(), f, opts)
	if err != nil || packages["node"] != "26.15.0" {
		t.Fatalf("Build = %v, %v; want a new version of node", packages, err)
	}
	args, _ := os.ReadFile(filepath.Join(opts.Dir, "args", "args"))
	if string(args) != "--previous\x00python@3.13.1\x00" || opts.Previous["node"] == "" {
		t.Errorf("railpack arguments = %q, given versions = %v", args, opts.Previous)
	}

	f = &fakeDocker{detect: []step{phpUnreachable(), detected("1", failedInfo(noPHP)), detected("0", infoOK)}}
	opts = newBuild(t, f)
	opts.Previous = map[string]string{"php": "8.0.1"}
	if _, err := Build(t.Context(), f, opts); err != nil || count(f.calls, "detect") != 3 {
		t.Errorf("Build after PHP 8.0.1 disappeared = %v after %q", err, f.calls)
	}

	f = &fakeDocker{detect: []step{detected("1", failedInfo(noVersion))}}
	opts = newBuild(t, f)
	opts.Previous = map[string]string{"node": "22.1.0"}
	var failure *deploy.Failure
	if _, err := Build(t.Context(), f, opts); !errors.As(err, &failure) || failure.Code != deploy.BuildFailed || count(f.calls, "detect") != 1 {
		t.Errorf("Build with an unknown version in the repository = %v after %q", err, f.calls)
	}
}

// 요구 8: 이어 쓰던 버전의 설치 파일이 없어졌으면 그 언어만 다시 골라 한 번 더 빌드한다. 네트워크 오류와 저장소가 적은 버전은 빌드 실패다.
// 출력은 mise와 mise가 부르는 설치 도구의 실제 문구다.
func TestBuildReplacesUninstallableVersion(t *testing.T) {
	const failed = "\nERROR: failed to build: failed to solve: process \"mise install\" did not complete successfully: exit code: 1"
	for name, tc := range map[string]struct {
		language, version, source, output string
		vars                              []Var
		kept                              bool
	}{
		"node":              {language: "node", version: "22.99.99", output: "1.7 core:node@22.99.99: HTTP status client error (404 Not Found) for url (https://nodejs.org/dist/v22.99.99/node-v22.99.99.tar.gz)" + failed},
		"java":              {language: "java", version: "corretto-17.0.99+9", output: "1.2 mise ✗ java@corretto-17.0.99+9  118ms · failed: no metadata found for version corretto-17.0.99+9 on linux-x64" + failed},
		"python":            {language: "python", version: "3.13.99", output: "core:python@3.13.99: python-build: definition not found: 3.13.99" + failed},
		"dotnet":            {language: "dotnet", version: "9.0.999", output: "mise dotnet@9.0.999 dotnet_install: Error: Could not find `.NET Core SDK` with version = 9.0.999" + failed},
		"rust":              {language: "rust", version: "1.80.99", source: rustVersion, output: "mise rust@1.80.99 error: could not download nonexistent rust version `1.80.99`" + failed},
		"gleam":             {language: "gleam", version: "1.5.99", output: "aqua:gleam-lang/gleam@1.5.99: GitHub release v1.5.99 not found (404 from mise-versions.jdx.dev)" + failed},
		"php":               {language: "php", version: "8.4.99", output: "ERROR: failed to build: failed to solve: failed to resolve source metadata for docker.io/dunglas/frankenphp:php8.4.99-trixie: docker.io/dunglas/frankenphp:php8.4.99-trixie: not found"},
		"network":           {kept: true, language: "node", version: "22.99.99", output: "core:node@22.99.99: HTTP status server error (503 Service Unavailable) for url (https://nodejs.org/)" + failed},
		"another language":  {kept: true, language: "node", version: "22.99.99", output: "core:node@22.99.99: error sending request\ncore:go@1.24.99: HTTP status client error (404 Not Found) for url (https://dl.google.com/go)" + failed},
		"longer version":    {kept: true, language: "node", version: "22.9", output: "core:node@22.99.99: HTTP status client error (404 Not Found)" + failed},
		"repository's own":  {kept: true, language: "node", version: "22.99.99", source: "package.json > engines > node", output: "core:node@22.99.99: HTTP status client error (404 Not Found)" + failed},
		"app variable":      {kept: true, language: "rust", version: "1.80.99", source: rustVersion, vars: []Var{{Name: rustVersion, Value: "1.80.99"}}, output: "mise rust@1.80.99 error: could not download nonexistent rust version" + failed},
		"package of an app": {kept: true, language: "node", version: "22.1.0", output: "npm error 404 Not Found - GET https://registry.npmjs.org/@types%2fnode\nnpm error 404  '@types/node@22.1.0' is not in this registry.\nnpm error @types/node@22.1.0: 404 Not Found\nERROR: failed to build: failed to solve: process \"npm install\" did not complete successfully: exit code: 1"},
		"command of an app": {kept: true, language: "node", version: "22.99.99", output: "npm error 404 Not Found - GET https://registry.npmjs.org/none" + failed},
	} {
		t.Run(name, func(t *testing.T) {
			source := tc.source
			if source == "" {
				source = previousVersion
			}
			info, err := json.Marshal(map[string]any{"success": true, "resolvedPackages": map[string]any{tc.language: map[string]string{"resolvedVersion": tc.version, "source": source}}})
			if err != nil {
				t.Fatal(err)
			}
			f := &fakeDocker{detect: []step{detected("0", string(info)), detected("0", infoOK)}, image: []step{built(tc.output), {}}}
			opts := newBuild(t, f)
			opts.Vars, opts.Previous = tc.vars, map[string]string{tc.language: tc.version, "ruby": "3.4.1"}
			packages, err := Build(t.Context(), f, opts)
			if tc.kept {
				var failure *deploy.Failure
				if !errors.As(err, &failure) || failure.Code != deploy.BuildFailed || count(f.calls, "detect") != 1 {
					t.Fatalf("Build = %v, %v after %q; want one attempt that fails", packages, err, f.calls)
				}
				return
			}
			args, _ := os.ReadFile(filepath.Join(opts.Dir, "args", "args"))
			if err != nil || packages["node"] != "26.15.0" || count(f.calls, "detect") != 2 || count(f.calls, "image") != 2 ||
				strings.Contains(string(args), tc.version) || !strings.Contains(string(args), "ruby@3.4.1") {
				t.Fatalf("Build = %v, %v after %q with %q; want a second build without %s only", packages, err, f.calls, args, tc.language)
			}
		})
	}
}

// 요구 7·8: 이어 쓰던 PHP의 이미지를 볼 수 없다는 답은 버전이 없어진 것이 아니므로, 버전을 바꾸지 않고 다시 받는다.
func TestBuildKeepsVersionWhenImageIsDenied(t *testing.T) {
	const denied = "ERROR: failed to build: failed to solve: failed to resolve source metadata for docker.io/dunglas/frankenphp:php8.4.29-trixie: pull access denied, repository does not exist or may require authorization"
	const info = `{"success":true,"resolvedPackages":{"php":{"resolvedVersion":"8.4.29","source":"previous installed version"}}}`
	f := &fakeDocker{detect: []step{detected("0", info)}, image: []step{built(denied), {}}}
	opts := newBuild(t, f)
	opts.Previous = map[string]string{"php": "8.4.29"}
	packages, err := Build(t.Context(), f, opts)
	if err != nil || packages["php"] != "8.4.29" || count(f.calls, "detect") != 1 || count(f.calls, "image") != 2 {
		t.Errorf("Build = %v, %v after %q; want the same version after a second try", packages, err, f.calls)
	}
}

// 기준 9: 저장소의 Railpack 설정에 적은 이미지는 이름이 Railpack의 것과 같아도 사용자가 정한 이미지다.
func TestImagesOfRepositoryConfig(t *testing.T) {
	const missing = "ERROR: failed to build: failed to solve: failed to resolve source metadata for docker.io/dunglas/frankenphp:gone: docker.io/dunglas/frankenphp:gone: not found"
	const config = `{"deploy":{"base":{"image":"dunglas/frankenphp:gone"}}}`
	for name, tc := range map[string]struct {
		files, links map[string]string
		vars         []Var
		code         deploy.ReasonCode
	}{
		"linked file":            {files: map[string]string{"ops/build.json": config}, links: map[string]string{"railpack.json": "ops/build.json"}, code: deploy.BuildFailed},
		"outside the repository": {links: map[string]string{"ops": "../outside"}, vars: []Var{{Name: "RAILPACK_CONFIG_FILE", Value: "ops/build.json"}}, code: deploy.Liftoff},
		"escaped name":           {files: map[string]string{"railpack.json": `{"deploy":{"base":{"image":"docker.io\/dunglas\/frankenphp:gone"}}}`}, code: deploy.BuildFailed},
		"longer name":            {files: map[string]string{"railpack.json": `{"deploy":{"base":{"image":"dunglas/frankenphp-dev:v1"}}}`}, code: deploy.Liftoff},
		"name in a command":      {files: map[string]string{"railpack.json": `{"deploy":{"startCommand":"echo dunglas/frankenphp"}}`}, code: deploy.Liftoff},
		"railpack.json":          {files: map[string]string{"railpack.json": config}, code: deploy.BuildFailed},
		"file of the app":        {files: map[string]string{"ops/build.json": config}, vars: []Var{{Name: "RAILPACK_CONFIG_FILE", Value: "ops/build.json"}}, code: deploy.BuildFailed},
		"another image":          {files: map[string]string{"railpack.json": `{"deploy":{"base":{"image":"debian:12"}}}`}, code: deploy.Liftoff},
		"no configuration":       {code: deploy.Liftoff},
	} {
		f := &fakeDocker{detect: []step{detected("0", infoOK)}, image: []step{built(missing)}}
		opts := newBuild(t, f)
		opts.Vars = tc.vars
		writeFiles(t, opts.Source, tc.files)
		writeFiles(t, filepath.Join(opts.Source, "..", "outside"), map[string]string{"build.json": config})
		for link, target := range tc.links {
			if err := os.Symlink(target, filepath.Join(opts.Source, link)); err != nil {
				t.Fatal(err)
			}
		}
		var failure *deploy.Failure
		if _, err := Build(t.Context(), f, opts); !errors.As(err, &failure) || failure.Code != tc.code {
			t.Errorf("%s: Build = %+v, want %s", name, err, tc.code)
		}
	}
}

// 기준 8·16: 감지, 재시도, 이미지 만들기는 제한 시간 하나를 나눠 쓴다. 취소된 빌드도 중간 이미지를 지운다.
func TestBuildTimeoutAndCancel(t *testing.T) {
	for name, f := range map[string]*fakeDocker{
		"detection": {detect: []step{{result: Result{TimedOut: true}}}},
		"image":     {detect: []step{detected("0", infoOK)}, image: []step{{result: Result{TimedOut: true}}}},
	} {
		_, err := Build(t.Context(), f, newBuild(t, f))
		var failure *deploy.Failure
		if !errors.As(err, &failure) || failure.Code != deploy.BuildTimeout || failure.Detail == nil || failure.Detail.TimeoutSeconds != 60 {
			t.Errorf("Build past the limit in %s = %+v, want %s after 60 seconds", name, err, deploy.BuildTimeout)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	stopped := &cancelOnImage{fakeDocker: &fakeDocker{detect: []step{detected("0", infoOK)}}, cancel: cancel}
	opts := newBuild(t, stopped.fakeDocker)
	if _, err := Build(ctx, stopped, opts); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled Build = %v", err)
	}
	if calls := stopped.calls; calls[len(calls)-1] != "remove auto:1" {
		t.Errorf("calls = %q, want the intermediate image removed", calls)
	}
}

type cancelOnImage struct {
	*fakeDocker
	cancel func()
}

func (c *cancelOnImage) Docker(ctx context.Context, logged bool, timeout time.Duration, args ...string) (Result, error) {
	if logged {
		c.cancel()
	}
	return c.fakeDocker.Docker(ctx, logged, timeout, args...)
}
