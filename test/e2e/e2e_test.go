//go:build e2e

// Package e2e는 실제 Docker Engine과 kamal-proxy로 Liftoff를 시험한다.
// 실행마다 PostgreSQL과 kamal-proxy를 띄우고 시험끼리 공유한다.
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
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	dockernet "github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sena-1212/liftoff/internal/store/storetest"
)

const (
	proxyImage    = "basecamp/kamal-proxy:v0.10.4@sha256:8548fb21b6bd7297f64f8d4d618e0c138f00f61cd705acb2a59e2df74519889f"
	appPort       = 8080
	appHealthPath = "/healthz"
)

// sampleConfig는 sampleapp의 app.json이다.
type sampleConfig struct {
	Redirect      bool   `json:"redirect,omitempty"`
	Port          int    `json:"port"`
	HealthPath    string `json:"health_path"`
	HealthDelayMS int    `json:"health_delay_ms,omitempty"`
	HealthFail    bool   `json:"health_fail,omitempty"`
	HealthHeld    bool   `json:"health_held,omitempty"`
	// ShutdownDelayMS가 0보다 크면 앱이 종료 신호를 받은 뒤 이 시간이 지나서야 끝난다.
	ShutdownDelayMS int `json:"shutdown_delay_ms,omitempty"`
}

var (
	proxyContainer = uniqueName("liftoff-e2e-proxy")
	proxyNetwork   string
	proxyURL       string

	imageMu     sync.Mutex
	builtImages = map[string]bool{}
	// imageRun은 이 실행이 만든 이미지 태그에 넣는다. 다른 작업 폴더에서 동시에 도는 실행과 태그가 같으면
	// 서로의 이미지를 덮어쓰고, 먼저 끝난 쪽의 TestMain이 남은 쪽의 이미지를 지운다.
	imageRun = uniqueName("run")
)

func TestMain(m *testing.M) {
	// TestRegistry가 에이전트로 실행한 시험 바이너리에는 별도 환경이 필요 없다.
	if os.Getenv("LIFTOFF_TEST_REGISTRY_AGENT") == "1" {
		os.Exit(m.Run())
	}
	if os.Getenv("LIFTOFF_E2E_CHILD") == "1" {
		os.Exit(runTests(m))
	}
	os.Exit(supervise())
}

// 시험 제한 시간의 panic은 Cleanup을 건너뛴다. 시험과 자식 프로세스를 한 그룹으로 실행하고
// 중단 시 그룹을 종료한다. Docker 자원은 시험과의 연결이 끊긴 Ryuk이 회수한다.
func supervise() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	child := exec.Command(os.Args[0], os.Args[1:]...)
	child.Env = append(os.Environ(), "LIFTOFF_E2E_CHILD=1")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		panic(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0
		}
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		fmt.Fprintln(os.Stderr, err)
	case <-ctx.Done():
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		<-done
	}
	return 1
}

// 개발 환경처럼 호스트의 루프백에만 공개하고 포트 번호는 Docker가 고른다.
func localPort(port string) testcontainers.CustomizeRequestOption {
	return testcontainers.WithHostConfigModifier(func(cfg *container.HostConfig) {
		cfg.PortBindings = dockernet.PortMap{
			dockernet.MustParsePort(port): {{HostIP: netip.MustParseAddr("127.0.0.1")}},
		}
	})
}

func runTests(m *testing.M) int {
	ctx := context.Background()
	labels, err := json.Marshal(testcontainers.GenericLabels())
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("LIFTOFF_TEST_DOCKER_LABELS", string(labels)); err != nil {
		panic(err)
	}
	db, err := postgres.Run(ctx, "postgres:17", localPort("5432/tcp"), postgres.BasicWaitStrategies())
	defer testcontainers.TerminateContainer(db)
	if err != nil {
		panic(err)
	}
	dsn, err := db.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv(storetest.EnvDatabaseURL, dsn); err != nil {
		panic(err)
	}

	nw, err := network.New(ctx)
	if err != nil {
		panic(err)
	}
	defer nw.Remove(ctx)
	proxyNetwork = nw.Name
	proxy, err := testcontainers.Run(ctx, proxyImage,
		testcontainers.WithName(proxyContainer), network.WithNetwork(nil, nw),
		testcontainers.WithExposedPorts("80/tcp"), localPort("80/tcp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("80/tcp")),
	)
	defer testcontainers.TerminateContainer(proxy)
	if err != nil {
		panic(err)
	}
	proxyURL, err = proxy.PortEndpoint(ctx, "80/tcp", "http")
	if err != nil {
		panic(err)
	}

	code := storetest.Run(m)
	for tag := range builtImages {
		exec.Command("docker", "rmi", "-f", tag).Run()
	}
	return code
}

// docker는 docker CLI를 실행하고 출력을 돌려준다. 실패하면 시험을 멈춘다.
func docker(t *testing.T, args ...string) string {
	t.Helper()
	// 직접 만든 컨테이너, 이미지, 볼륨도 Testcontainers와 같은 세션에 넣는다.
	index := 0
	switch {
	case args[0] == "run" || args[0] == "build":
		index = 1
	case args[0] == "volume" && args[1] == "create":
		index = 2
	}
	if index > 0 {
		labeled := append([]string(nil), args[:index]...)
		for key, value := range testcontainers.GenericLabels() {
			labeled = append(labeled, "--label", key+"="+value)
		}
		args = append(labeled, args[index:]...)
	}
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
	tag := fmt.Sprintf("liftoff-e2e-sample:%s-%s-d%d-f%t-h%t", imageRun, sha, cfg.HealthDelayMS, cfg.HealthFail, cfg.HealthHeld)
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

// appClient는 시험의 요청에 쓰는 클라이언트다. 프록시가 응답하지 않아도 시험이 전체 제한 시간까지 멈추지 않게 제한 시간을 둔다.
// 제한 시간은 본문을 다 읽을 때까지의 전체 시간이므로, 일부러 오래 걸리는 요청에는 쓰지 않는다.
var appClient = &http.Client{Timeout: 30 * time.Second}

func requestApp(t *testing.T, host, path string) appResponse {
	t.Helper()
	return requestAppAt(t, proxyURL, host, path)
}

// requestAppAt은 requestApp과 같되 요청을 보낼 프록시 주소를 고른다.
func requestAppAt(t *testing.T, base, host, path string) appResponse {
	t.Helper()
	got, err := fetchApp(base, host, path)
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return appResponse{}, fmt.Errorf("read body (status %d): %w", resp.StatusCode, err)
	}
	// 200이 아닌 응답의 본문은 JSON이 아닐 수 있다.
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

// sampleControl은 scratch 이미지 안의 probe로 해당 컨테이너 한 대만 제어한다.
func sampleControl(t *testing.T, name string, port int, action string) {
	t.Helper()
	eventually(t, deployWait, name+" "+action, func() bool {
		_, err := tryDocker("exec", name, "/sampleapp", "probe", "http", fmt.Sprintf("http://127.0.0.1:%d/%s", port, action))
		return err == nil
	})
}
