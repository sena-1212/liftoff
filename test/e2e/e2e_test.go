//go:build e2e

// Package e2e는 실제 Docker Engine과 kamal-proxy로 Liftoff를 시험한다.
// dev/compose.yaml의 PostgreSQL과 kamal-proxy가 떠 있어야 한다(make dev-up).
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

const (
	proxyContainer = "liftoff-dev-proxy"
	proxyNetwork   = "liftoff-dev"
	proxyURL       = "http://127.0.0.1:18080"
	appPort        = 8080
	appHealthPath  = "/healthz"
)

// sampleConfig는 sampleapp의 app.json이다.
type sampleConfig struct {
	Port          int    `json:"port"`
	HealthPath    string `json:"health_path"`
	HealthDelayMS int    `json:"health_delay_ms,omitempty"`
	HealthFail    bool   `json:"health_fail,omitempty"`
	// HealthFailAfterUnix가 0이 아니면 이 시각 뒤로는 헬스체크가 실패한다.
	HealthFailAfterUnix int64 `json:"health_fail_after_unix,omitempty"`
}

var (
	imageMu     sync.Mutex
	builtImages = map[string]bool{}
	// imageRun은 이 실행이 만든 이미지 태그에 넣는다. 다른 작업 폴더에서 동시에 도는 실행과 태그가 같으면
	// 서로의 이미지를 덮어쓰고, 먼저 끝난 쪽의 TestMain이 남은 쪽의 이미지를 지운다.
	imageRun = uniqueName("run")
)

func TestMain(m *testing.M) {
	// 앞선 실행이 비정상으로 끝나 남긴 시험 앱의 컨테이너·앱 네트워크·이미지를 치운다.
	sweepLeakedApps()
	code := m.Run()
	for tag := range builtImages {
		exec.Command("docker", "rmi", "-f", tag).Run()
	}
	os.Exit(code)
}

// sweepLeakedApps는 liftoff 라벨이 붙은 시험 앱(이름이 e2e-로 시작)의 컨테이너, 앱 네트워크, 이미지를 지운다.
// 앱 ID는 시험마다 DB가 새로 만들어져 1부터 다시 시작하므로, 라벨이 남은 네트워크와 이미지가 다른 시험의 것으로 오해되지는
// 않지만 Docker의 주소 대역과 디스크를 계속 쓴다. 컨테이너를 먼저 지워야 네트워크가 지워진다.
func sweepLeakedApps() {
	const prefix = "e2e-"
	leaked := func(out string) []string {
		var ids []string
		for _, line := range strings.Split(out, "\n") {
			if id, app, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.HasPrefix(app, prefix) {
				ids = append(ids, id)
			}
		}
		return ids
	}
	byLabel := `{{.ID}} {{.Label "dev.liftoff.app"}}`
	out, _ := tryDocker("ps", "-a", "--filter", "label=dev.liftoff.app-id", "--format", byLabel)
	if ids := leaked(out); len(ids) > 0 {
		tryDocker(append([]string{"rm", "-f"}, ids...)...)
	}
	out, _ = tryDocker("network", "ls", "--filter", "label=dev.liftoff.app-id", "--format", byLabel)
	for _, id := range leaked(out) {
		tryDocker("network", "disconnect", "-f", id, proxyContainer)
		tryDocker("network", "rm", id)
	}
	// 이미지는 ls 형식으로 라벨을 읽을 수 없어 하나씩 확인한다.
	out, _ = tryDocker("images", "-aq", "--no-trunc", "--filter", "label=dev.liftoff.app-id")
	for _, id := range strings.Fields(out) {
		app, _ := tryDocker("image", "inspect", "--format", `{{index .Config.Labels "dev.liftoff.app"}}`, id)
		if strings.HasPrefix(app, prefix) {
			tryDocker("rmi", "-f", id)
		}
	}
}

// docker는 docker CLI를 실행하고 출력을 돌려준다. 실패하면 시험을 멈춘다.
func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := tryDocker(args...)
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func tryDocker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// dockerClient는 docker CLI가 쓰는 것과 같은 엔진에 붙는 API 클라이언트를 만든다.
func dockerClient(t *testing.T) *client.Client {
	t.Helper()
	opts := []client.Opt{client.FromEnv}
	if os.Getenv("DOCKER_HOST") == "" {
		host := docker(t, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		opts = append(opts, client.WithHost(host))
	}
	cli, err := client.New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return cli
}

// uniqueName은 시험끼리 겹치지 않는 이름을 만든다.
func uniqueName(prefix string) string {
	b := make([]byte, 4)
	rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

// repoRoot는 저장소 최상위 폴더다.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeSampleApp은 dir에 sampleapp의 빌드 컨텍스트(정적 바이너리, Dockerfile, app.json)를 만든다.
func writeSampleApp(t *testing.T, dir string, cfg sampleConfig) {
	t.Helper()
	arch := docker(t, "version", "--format", "{{.Server.Arch}}")
	src := filepath.Join(repoRoot(t), "test", "e2e", "testdata", "sampleapp")
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "sampleapp"), src)
	build.Dir = repoRoot(t)
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build sampleapp: %v\n%s", err, out)
	}
	dockerfile, err := os.ReadFile(filepath.Join(src, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), dockerfile, 0o644); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dir, "app.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// sampleImage는 주어진 설정의 sampleapp 이미지를 만들고 태그를 돌려준다.
// sha는 앱이 응답에 넣는 값이다.
func sampleImage(t *testing.T, sha string, cfg sampleConfig) string {
	t.Helper()
	if cfg.Port == 0 {
		cfg.Port = appPort
	}
	if cfg.HealthPath == "" {
		cfg.HealthPath = appHealthPath
	}
	tag := fmt.Sprintf("liftoff-e2e-sample:%s-%s-d%d-f%t", imageRun, sha, cfg.HealthDelayMS, cfg.HealthFail)
	imageMu.Lock()
	defer imageMu.Unlock()
	if builtImages[tag] {
		return tag
	}
	dir := t.TempDir()
	writeSampleApp(t, dir, cfg)
	docker(t, "build", "-q", "-t", tag, "--build-arg", "LIFTOFF_COMMIT_SHA="+sha, dir)
	builtImages[tag] = true
	return tag
}

// runContainer는 프록시와 같은 네트워크에 컨테이너를 띄우고 시험이 끝나면 지운다.
func runContainer(t *testing.T, name, image string) {
	t.Helper()
	docker(t, "run", "-d", "--name", name, "--network", proxyNetwork, "--restart", "unless-stopped", image)
	t.Cleanup(func() { tryDocker("rm", "-f", name) })
}

// appResponse는 프록시를 거쳐 앱 주소로 요청한 결과다.
type appResponse struct {
	Status     int
	SHA        string
	Deployment string // 이미지를 빌드한 배포 기록의 ID(빌드 표식)
}

// appClient는 시험의 요청에 쓰는 클라이언트다. 프록시가 응답하지 않아도 시험이 30분 제한까지 멈추지 않게 제한 시간을 둔다.
// 제한 시간은 본문을 다 읽을 때까지의 전체 시간이므로, 일부러 오래 걸리는 요청에는 쓰지 않는다.
var appClient = &http.Client{Timeout: 30 * time.Second}

func requestApp(t *testing.T, host, path string) appResponse {
	t.Helper()
	got, err := fetchApp(proxyURL, host, path)
	if err != nil {
		t.Fatalf("request %s%s: %v", host, path, err)
	}
	return got
}

// fetchApp은 base 주소의 프록시를 거쳐 host의 앱에 요청한다. 오류를 돌려주므로 goroutine에서도 쓸 수 있다.
func fetchApp(base, host, path string) (appResponse, error) {
	req, err := http.NewRequest(http.MethodGet, base+path, nil)
	if err != nil {
		return appResponse{}, err
	}
	req.Host = host
	resp, err := appClient.Do(req)
	if err != nil {
		return appResponse{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var parsed struct {
		SHA        string `json:"sha"`
		Deployment string `json:"deployment"`
	}
	json.Unmarshal(bytes.TrimSpace(body), &parsed)
	return appResponse{Status: resp.StatusCode, SHA: parsed.SHA, Deployment: parsed.Deployment}, nil
}

// eventually는 cond가 true가 될 때까지 기다린다. 제한 시간을 넘기면 시험을 멈춘다.
func eventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}
