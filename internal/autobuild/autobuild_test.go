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

// fakeDocker는 감지·이미지·라벨 빌드에 차례로 답하고 마지막 답을 되풀이한다.
type fakeDocker struct {
	t                    *testing.T
	detect, image, label []step
	calls                []string
	args                 map[string][]string
	log                  strings.Builder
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
	case slices.Contains(args, "BUILDKIT_SYNTAX="+Image):
		kind, steps = "image", &f.image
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
		config        string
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
		"base image of the repository not found": {detect: []step{ok}, image: []step{built(ownBase)}, config: `{"deploy":{"base":{"image":"example/base:gone"}}}`, code: deploy.BuildFailed, attempts: 1},
		"build command failed":                   {detect: []step{ok}, image: []step{built(stepFailed)}, code: deploy.BuildFailed, attempts: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeDocker{detect: tc.detect, image: tc.image}
			opts := newBuild(t, f)
			if tc.config != "" {
				if err := os.WriteFile(filepath.Join(opts.Source, "railpack.json"), []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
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
	if !slices.Contains(f.args["image"], "--no-cache") || !slices.Contains(f.args["image"], "cache-key=key") {
		t.Errorf("image arguments = %q", f.args["image"])
	}
	var plan struct{ Secrets []string }
	data, _ := os.ReadFile(filepath.Join(opts.Dir, "out", "plan.json"))
	if err := json.Unmarshal(data, &plan); err != nil || !slices.Equal(plan.Secrets, []string{"PLAN", "RAILPACK_START_CMD", "BLANK", "API_KEY", "RAILPACK_BUILD_CMD"}) {
		t.Errorf("plan secrets = %q, %v", plan.Secrets, err)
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

	f = &fakeDocker{detect: []step{detected("1", failedInfo(noVersion))}}
	opts = newBuild(t, f)
	opts.Previous = map[string]string{"node": "22.1.0"}
	var failure *deploy.Failure
	if _, err := Build(t.Context(), f, opts); !errors.As(err, &failure) || failure.Code != deploy.BuildFailed || count(f.calls, "detect") != 1 {
		t.Errorf("Build with an unknown version in the repository = %v after %q", err, f.calls)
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
