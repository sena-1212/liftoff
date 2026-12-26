// Package autobuild는 Dockerfile이 없는 저장소의 언어를 감지해 이미지를 만든다(Railpack).
// 에이전트의 빌더와 외부 빌더의 처리기(liftoff-buildlog)가 같은 절차를 쓰고, docker를 실행하는 방법만 Runner로 넘긴다.
package autobuild

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// Image는 감지와 이미지 만들기에 쓰는 Railpack이다. 올리는 방법은 docs/operations.md에 있다.
const Image = "ghcr.io/railwayapp/railpack-frontend:v0.46.2@sha256:89ecf01c32063c9b554e775e6dd47e35bc27f8645edb00350d6ed1caf0585a0a"

//go:embed detect.Dockerfile
var detectDockerfile string

const (
	// Liftoff가 정해 받아 오는 것을 받지 못했을 때 다시 시도하는 횟수와, 첫 실패부터의 시간.
	maxAttempts = 5
	retryWindow = 2 * time.Minute
	// 취소된 뒤에도 중간 이미지를 지우는 시간.
	cleanupTimeout = time.Minute
	// 다시 만들지 않아도 되는 감지 파일 하나의 상한.
	maxDetectFile = 8 << 20
)

// firstDelay는 첫 재시도까지의 시간이다. 그 뒤로 두 배씩 는다.
var firstDelay = 2 * time.Second

// Runner는 빌더가 docker를 실행하고 빌드 로그를 쓰는 방법이다.
type Runner interface {
	// Docker는 docker에 args를 주어 timeout 안에서 실행한다. logged면 출력을 빌드 로그에도 쓴다.
	// 명령이 실패하거나 시간을 넘긴 것은 결과로, 실행하지 못했거나 취소된 것은 오류로 돌려준다.
	Docker(ctx context.Context, logged bool, timeout time.Duration, args ...string) (Result, error)
	// Log는 글을 가려 빌드 로그에 쓰고 가린 글의 끝부분을 돌려준다.
	Log(text string) string
}

// Result는 docker 명령의 결과다. Raw는 분류에 쓰는 원문의 끝부분, Summary는 가린 끝부분이다.
type Result struct {
	Failed, TimedOut bool
	Raw, Summary     string
}

// Var는 앱의 환경 변수다. 비밀값은 값 대신 값을 담은 파일(File)을 준다.
type Var struct {
	Name, Value, File string
	Secret            bool
}

// Options는 빌드 하나의 설정이다.
type Options struct {
	// 저장소를 받은 폴더(.git을 지운다)와, 이 빌드만 쓰는 아직 없는 폴더.
	Source, Dir string
	// 감지부터 라벨 붙이기까지 모두 합친 제한 시간.
	Timeout time.Duration
	Vars    []Var
	// 이미지에 줄 docker build의 인자(--tag, --label, --iidfile 등).
	ImageArgs []string
	// 라벨을 붙이기 전 이미지의 이름. 끝나면 지운다.
	Intermediate string
	// 앱마다 다른 캐시 폴더의 이름. 다른 앱이 알아낼 수 없어야 한다.
	CacheKey string
	// 이 앱의 마지막 자동 빌드가 쓴 언어 버전.
	Previous map[string]string
}

type build struct {
	Options
	runner   Runner
	deadline time.Time
	secrets  []string // 모든 변수를 주는 --secret 인자
	settings []string // 일반 변수를 주는 railpack의 인자
	jdk      string   // Java 프로젝트의 빌드를 시작한 JDK
}

// Build는 이미지를 만들고, 쓴 언어 버전을 돌려준다. 실패와 시간 초과는 deploy.Failure다.
func Build(ctx context.Context, runner Runner, opts Options) (map[string]string, error) {
	b := &build{Options: opts, runner: runner, deadline: time.Now().Add(opts.Timeout)}
	b.Previous = Languages(opts.Previous)
	if err := b.prepare(); err != nil {
		return nil, fmt.Errorf("prepare the automatic build: %w", err)
	}
	defer func() {
		_, _ = runner.Docker(context.WithoutCancel(ctx), false, cleanupTimeout, "image", "rm", "--force", b.Intermediate)
	}()
	d, err := b.detectAndBuild(ctx)
	if err != nil {
		return nil, err
	}
	languages := d.info.languages()
	if d.info.isJava() {
		if err := b.readRuntimeJDK(ctx, d, languages); err != nil {
			return nil, err
		}
	}
	if err := b.label(ctx); err != nil {
		return nil, err
	}
	return languages, nil
}

// detectAndBuild는 감지하고 이미지를 만든다. 이어 쓰던 버전의 설치 파일이 없어졌으면 그 언어의 버전을 다시 골라 만든다.
func (b *build) detectAndBuild(ctx context.Context) (*detection, error) {
	for {
		d, err := b.detect(ctx)
		if err != nil {
			return nil, err
		}
		if err := os.RemoveAll(filepath.Join(b.Source, ".git")); err != nil {
			return nil, fmt.Errorf("remove the repository history: %w", err)
		}
		gone, err := b.image(ctx, d)
		if gone == "" {
			return d, err
		}
		if err := b.forget(gone); err != nil {
			return nil, err
		}
	}
}

// forget은 더는 받을 수 없는 이어 쓰던 버전을 감지의 인자에서 뺀다.
func (b *build) forget(name string) error {
	b.runner.Log(fmt.Sprintf("%s %s is no longer available. Choosing another version.", name, b.Previous[name]))
	delete(b.Previous, name)
	return b.writeArgs()
}

func (b *build) path(names ...string) string {
	return filepath.Join(append([]string{b.Dir}, names...)...)
}

// prepare는 감지용 Dockerfile과 Railpack의 인자, 변수의 값을 소스 밖에 쓴다.
func (b *build) prepare() error {
	for _, dir := range []string{"", "detect", "args", "label", "vars", "jdk"} {
		if err := os.Mkdir(b.path(dir), 0o700); err != nil {
			return err
		}
	}
	for i, v := range b.Vars {
		file := v.File
		if !v.Secret {
			file = b.path("vars", strconv.Itoa(i))
			if err := os.WriteFile(file, []byte(v.Value), 0o600); err != nil {
				return err
			}
			if v.Value != "" {
				b.settings = append(b.settings, "--env", v.Name+"="+v.Value)
			}
		}
		b.secrets = append(b.secrets, "--secret", "id="+v.Name+",src="+file)
	}
	files := map[string]string{
		"detect/Dockerfile":              detectDockerfile,
		"detect/Dockerfile.dockerignore": ".git\n",
		"label/Dockerfile":               "FROM " + b.Intermediate + "\n",
		"jdk/Dockerfile":                 "FROM scratch\nCOPY --from=" + b.Intermediate + " /app/" + runtimeJDKFile + " /\n",
	}
	for name, content := range files {
		if err := os.WriteFile(b.path(name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	return b.writeArgs()
}

// writeArgs는 railpack prepare의 인자를 쓴다.
func (b *build) writeArgs() error {
	args := slices.Clone(b.settings)
	settings := projectSettings(b.Source, b.Previous)
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		if b.setting(name) == "" {
			args = append(args, "--env", name+"="+settings[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b.Previous)) {
		args = append(args, "--previous", name+"@"+b.Previous[name])
	}
	return os.WriteFile(b.path("args", "args"), []byte(strings.Join(append(args, ""), "\x00")), 0o600)
}

// setting은 앱의 일반 변수로 정한 설정이다. 없으면 비어 있다.
func (b *build) setting(name string) string {
	for _, v := range b.Vars {
		if v.Name == name && !v.Secret {
			return v.Value
		}
	}
	return ""
}

// detect는 docker build 안에서 railpack prepare를 실행해 이미지 계획을 만든다.
func (b *build) detect(ctx context.Context) (*detection, error) {
	b.runner.Log("==> railpack prepare")
	var d *detection
	err := b.retry(ctx, func() (missed *unavailable, err error) {
		d, missed, err = b.detectOnce(ctx)
		return missed, err
	})
	if err != nil {
		return nil, err
	}
	return d, b.editPlan(d)
}

// detectOnce는 한 번 감지한다. 받지 못한 것이 있으면 unavailable을 돌려준다.
func (b *build) detectOnce(ctx context.Context) (*detection, *unavailable, error) {
	out := b.path("out")
	if err := os.RemoveAll(out); err != nil {
		return nil, nil, err
	}
	r, err := b.docker(ctx, false, "build", "--progress=plain", "--no-cache", "--build-arg", "RAILPACK_IMAGE="+Image,
		"--file", b.path("detect", "Dockerfile"), "--build-context", "liftoff="+b.path("args"),
		"--output", "type=local,dest="+out, b.Source)
	if err != nil {
		return nil, nil, err
	}
	if r.Failed {
		return nil, &unavailable{r.Summary}, nil
	}
	d, err := readDetection(out)
	if err != nil {
		return nil, nil, err
	}
	if name := d.missingVersion(b.Previous); name != "" {
		if err := b.forget(name); err != nil {
			return nil, nil, err
		}
		return b.detectOnce(ctx)
	}
	summary := b.runner.Log(d.output)
	missed, failure := d.verdict()
	switch {
	case missed:
		return nil, &unavailable{summary}, nil
	case failure == nil:
		return &d, nil, nil
	case failure.Code == deploy.BuildFailed:
		failure = deploy.BuildFailure("", summary)
	}
	return nil, nil, failure
}

// editPlan은 모든 변수가 빌드 명령에 보이게 이미지 계획에 이름을 더하고, Railpack이 빌드하지 못하는 Java 프로젝트를 보완한다.
func (b *build) editPlan(d *detection) error {
	path := b.path("out", "plan.json")
	data, err := readFile(path)
	if err != nil {
		return err
	}
	var known struct {
		Secrets []string
	}
	var plan map[string]any
	if err := errors.Join(json.Unmarshal(data, &known), json.Unmarshal(data, &plan)); err != nil {
		return fmt.Errorf("read the build plan: %w", err)
	}
	names := withoutSettings(known.Secrets, b.Vars)
	for _, v := range b.Vars {
		if !slices.Contains(names, v.Name) {
			names = append(names, v.Name)
		}
	}
	plan["secrets"] = names
	b.fixJavaPlan(plan, d)
	dropDotnetSDK(plan)
	separateLayers(plan)
	if data, err = json.Marshal(plan); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// separateLayers는 모든 단계를 빌드마다 다른 파일로 시작하게 해 다른 빌드의 층을 다시 쓰지 않게 한다. 앱의 캐시 폴더는 그대로 쓴다.
func separateLayers(plan map[string]any) {
	id := rand.Text()
	steps, _ := plan["steps"].([]any)
	for _, s := range steps {
		if step, ok := s.(map[string]any); ok {
			commands, _ := step["commands"].([]any)
			step["commands"] = slices.Concat([]any{addFile(step, "/liftoff/build-id", id)}, commands)
		}
	}
}

// addFile은 단계에 파일의 내용을 더하고 그것을 만드는 명령을 돌려준다.
func addFile(step map[string]any, path, content string) map[string]any {
	assets, _ := step["assets"].(map[string]any)
	if assets == nil {
		assets = map[string]any{}
		step["assets"] = assets
	}
	assets[path] = content
	return map[string]any{"path": path, "name": path, "customName": "create " + path}
}

// image는 이미지 계획대로 이미지를 만든다. gone은 설치 파일이 없어져 실패하게 한, 이어 쓰던 버전의 언어다.
func (b *build) image(ctx context.Context, d *detection) (gone string, err error) {
	args := []string{"build", "--progress=plain", "--provenance=false", "--tag", b.Intermediate,
		"--build-arg", "BUILDKIT_SYNTAX=" + Image, "--build-arg", "cache-key=" + b.CacheKey,
		"--file", b.path("out", "plan.json")}
	args = append(args, b.secrets...)
	b.runner.Log("==> docker build")
	config := b.railpackConfig()
	err = b.retry(ctx, func() (*unavailable, error) {
		r, err := b.docker(ctx, true, append(args, b.Source)...)
		if err != nil || !r.Failed {
			return nil, err
		}
		if gone = b.goneVersion(d, r.Raw); gone != "" {
			return nil, nil
		}
		missed, denied := imageFailure(r.Raw, config)
		if missed {
			return &unavailable{r.Summary}, nil
		}
		if denied {
			return nil, deploy.BuildFailure("", r.Summary)
		}
		if strings.Contains(r.Raw, noExecutableJAR) {
			return nil, deploy.Failf("could not find an executable JAR").WithCode(deploy.StartCommandMissing)
		}
		return nil, deploy.BuildFailure(r.Raw, r.Summary)
	})
	return gone, err
}

// label은 Railpack이 무시하는 라벨을 이미지에 붙인다.
func (b *build) label(ctx context.Context) error {
	args := append([]string{"build", "--progress=plain"}, b.ImageArgs...)
	r, err := b.docker(ctx, false, append(args, b.path("label"))...)
	if err != nil {
		return err
	}
	if r.Failed {
		return deploy.Failf("could not label the image: %s", r.Summary).WithCode(deploy.Liftoff)
	}
	return nil
}

// docker는 남은 제한 시간 안에서 명령을 실행한다. 시간을 넘기면 빌드 시간 초과다.
func (b *build) docker(ctx context.Context, logged bool, args ...string) (Result, error) {
	remaining := time.Until(b.deadline)
	if remaining <= 0 {
		return Result{}, b.timeout()
	}
	r, err := b.runner.Docker(ctx, logged, remaining, args...)
	if err == nil && r.TimedOut {
		err = b.timeout()
	}
	return r, err
}

func (b *build) timeout() error {
	f := deploy.Failf("docker build timed out after %s", b.Timeout).WithCode(deploy.BuildTimeout)
	f.Detail = &deploy.ReasonDetail{TimeoutSeconds: int(b.Timeout.Seconds())}
	return f
}

// unavailable은 Liftoff가 정해 받아 오는 것을 받지 못했다는 결과다. 로그를 보낼 수 없으면 가린 출력(reason)이 비어 있을 수 있다.
type unavailable struct{ reason string }

// retry는 attempt가 unavailable을 돌려주는 동안 다시 부른다. 끝내 안 되면 Liftoff의 실패다.
func (b *build) retry(ctx context.Context, attempt func() (*unavailable, error)) error {
	var failedAt time.Time
	delay := firstDelay
	for n := 1; ; n++ {
		missed, err := attempt()
		if err != nil || missed == nil {
			return err
		}
		if failedAt.IsZero() {
			failedAt = time.Now()
		}
		wait := time.Now().Add(delay)
		if n == maxAttempts || wait.Sub(failedAt) >= retryWindow || wait.After(b.deadline) {
			b.runner.Log(missed.reason)
			return deploy.Failf("could not download what the build needs: %s", missed.reason).WithCode(deploy.Liftoff)
		}
		b.runner.Log(fmt.Sprintf("Could not download what the build needs. Trying again in %s.", delay))
		select {
		case <-ctx.Done():
			return fmt.Errorf("automatic build interrupted: %w", ctx.Err())
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// readFile은 감지 결과를 읽는다. 링크는 따라가지 않는다.
func readFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxDetectFile {
		return nil, errors.New(filepath.Base(path) + " is not a readable file")
	}
	return os.ReadFile(path) // #nosec G304 -- 이 빌드의 폴더 안에 있는 일반 파일이다.
}

// readSource는 저장소의 파일을 읽는다. 링크는 저장소 안을 가리킬 때만 따라간다.
func readSource(source, name string) ([]byte, error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxDetectFile {
		return nil, errors.New(name + " is not a readable file")
	}
	return root.ReadFile(name)
}
