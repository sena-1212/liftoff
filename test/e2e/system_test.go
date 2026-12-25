//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

const (
	webhookSecret = "e2e-secret"
	// defaultOperatorToken은 시험 서버의 운영 토큰이다.
	defaultOperatorToken = "e2e-operator-token"
)

// binaries는 빌드된 서버와 에이전트가 있는 폴더를 돌려준다.
func binaries(t *testing.T) string {
	t.Helper()
	binDir := os.Getenv("LIFTOFF_E2E_BIN_DIR")
	if binDir == "" {
		binDir = filepath.Join("bin", "e2e")
	}
	if !filepath.IsAbs(binDir) {
		binDir = filepath.Join(repoRoot(t), binDir)
	}
	for _, name := range []string{"liftoff-server", "liftoff-agent"} {
		path := filepath.Join(binDir, name)
		if _, err := exec.LookPath(path); err != nil {
			t.Fatalf("cannot use e2e binary %s: %v; run make e2e", path, err)
		}
	}
	return binDir
}

// process는 시험이 띄운 서버나 에이전트다.
type process struct {
	name string
	cmd  *exec.Cmd
	log  string
	done chan struct{} // 프로세스가 끝나면 닫힌다
}

func startProcess(t *testing.T, name, bin string, env ...string) *process {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), name+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(binaries(t), bin))
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	p := &process{name: name, cmd: cmd, log: logPath, done: make(chan struct{})}
	go func() { cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		p.kill()
		logFile.Close()
		if t.Failed() {
			t.Logf("---- %s log (tail) ----\n%s", name, tailFile(logPath, 60))
		}
	})
	return p
}

// kill은 프로세스를 강제로 끝낸다.
func (p *process) kill() {
	p.cmd.Process.Kill()
	<-p.done
}

// signal은 프로세스에 신호를 보낸다.
func (p *process) signal(sig syscall.Signal) {
	p.cmd.Process.Signal(sig)
}

// waitExit는 프로세스가 스스로 정상 종료했는지 확인한다.
func (p *process) waitExit(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(timeout):
		t.Fatalf("%s did not exit within %s", p.name, timeout)
	}
	if !p.cmd.ProcessState.Success() {
		t.Fatalf("%s exited with %v, want exit code 0", p.name, p.cmd.ProcessState)
	}
}

func tailFile(path string, lines int) string {
	data, _ := os.ReadFile(path)
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}

// system은 시험 한 건이 쓰는 Liftoff다: 전용 DB 스키마, 서버 한 대 이상, 기본 머신의 에이전트 하나.
type system struct {
	t         *testing.T
	st        *store.Store
	dsn       string
	opts      systemOptions
	serverURL string // 시험이 요청을 보내는 서버. 처음에는 첫 서버다
	servers   []*server
	agent     *process // 기본 머신의 에이전트
	agentURL  string   // 에이전트가 연결하는 주소. 중계기의 주소다
	relay     *relay   // 서버와 에이전트 사이의 중계기. 서버를 다시 띄워도 에이전트는 이 주소로 다시 연결한다
	relays    []*relay // relay와 시험이 다른 에이전트 앞에 더 둔 중계기
	agents    int      // 에이전트를 띄운 횟수. 로그 이름에 쓴다
	token     string   // 기본 머신의 에이전트 토큰
	holdDir   string
	starts    int // 서버를 띄운 횟수. 로그 이름에 쓴다
	apps      []string
	deliverN  int
	serverLog string // removalSystem이 시험 안에서 띄운 서버의 로그 파일

	// operatorToken은 서버를 띄울 때 LIFTOFF_OPERATOR_TOKEN으로 주고, api()·history()가 보내는 운영 토큰이다.
	operatorToken string
}

type server struct {
	proc *process
	id   string // 작업 차례를 잡을 때 쓰는 서버 ID
	url  string
	dsn  string
	db   *storetest.Proxy // cutDB면 이 서버의 DB 연결만 끊을 수 있는 프록시
}

type systemOptions struct {
	deployTimeout string
	drainTimeout  string
	servers       int    // 서버 수. 기본 1
	lease         string // 작업 차례의 임대 시간. 비우면 서버 기본값
	checkInterval string // 프록시 점검 주기. 비우면 서버 기본값
	silence       string // 에이전트가 명령을 실행 중이라고 알리지 않아도 기다리는 시간. 비우면 서버 기본값
	grace         string // 종료 신호 뒤 진행 중인 작업을 기다리는 한도. 비우면 서버 기본값
	drain         string // 종료 신호 뒤 새 요청을 계속 받는 시간. 비우면 0초
	cutDB         bool   // 서버마다 DB 앞에 프록시를 둔다
	appDomain     string // 앱 주소의 도메인. 비우면 localhost

	// 아래는 에이전트의 한도 환경 변수다. 비우면 에이전트 기본값을 쓴다.
	maxCommands string // LIFTOFF_MAX_COMMANDS
	maxBuilds   string // LIFTOFF_MAX_BUILDS
	appMemory   string // LIFTOFF_APP_MEMORY
	appCPUs     string // LIFTOFF_APP_CPUS
	appPIDs     string // LIFTOFF_APP_PIDS

	// 아래는 서버의 상한·이미지 보관 환경 변수다. 비우면 서버 기본값을 쓴다.
	maxMaintenance     string // LIFTOFF_MAX_MAINTENANCE
	imageRetain        string // LIFTOFF_IMAGE_RETAIN
	imagePruneInterval string // LIFTOFF_IMAGE_PRUNE_INTERVAL

	// proxy가 있으면 공용 프록시 대신 그 프록시를 쓴다. 프록시를 다시 만드는 시험이 공용 프록시를 건드리지 않게 한다.
	proxy *ownProxy
}

// ownProxy는 한 시험만 쓰는 프록시다. 공용 프록시와 이미지·네트워크가 같고 주소와 상태 볼륨이 다르다.
// 프록시를 재시작·정지·재생성하는 시험은 반드시 이것을 쓴다. Docker Desktop(macOS)에서는 여러 네트워크에 붙은 채 (재)시작된
// 컨테이너에서 네트워크 하나를 떼면 호스트 공개 포트가 죽는데, 공용 프록시가 그렇게 되면 이후 모든 시험의 요청이 실패한다.
type ownProxy struct {
	t       *testing.T
	name    string
	url     string // 호스트에 열린 주소. 재시작·재생성 때마다 바뀐다
	volumes []string
}

func newOwnProxy(t *testing.T) *ownProxy {
	t.Helper()
	p := &ownProxy{t: t, name: uniqueName("liftoff-e2e-proxy")}
	// 볼륨은 다시 만들 때마다 늘어난다. 컨테이너를 먼저 지워야 볼륨이 지워진다.
	t.Cleanup(func() {
		tryDocker("rm", "-f", p.name)
		for _, v := range p.volumes {
			tryDocker("volume", "rm", "-f", v)
		}
	})
	p.start()
	return p
}

// start는 새 상태 볼륨으로 프록시를 띄운다.
func (p *ownProxy) start() {
	p.t.Helper()
	volume := fmt.Sprintf("%s-%d", p.name, len(p.volumes))
	docker(p.t, "volume", "create", volume)
	p.volumes = append(p.volumes, volume)
	p.url = "http://" + startOwnProxy(p.t, p.name, volume)
}

// recreate는 프록시 컨테이너를 지우고 새 볼륨으로 다시 만든다. 앱 네트워크 연결과 대상 등록이 모두 사라진다.
func (p *ownProxy) recreate() {
	p.t.Helper()
	docker(p.t, "rm", "-f", p.name)
	p.start()
}

// proxyBase는 이 시스템이 쓰는 프록시의 HTTP 주소다.
func (s *system) proxyBase() string {
	if s.opts.proxy != nil {
		return s.opts.proxy.url
	}
	return proxyURL
}

func (s *system) appHost(app string) string {
	domain := s.opts.appDomain
	if domain == "" {
		domain = "localhost"
	}
	return app + "." + domain
}

// restartProxy는 이 시스템의 시험 전용 프록시를 재시작한다. 공용 프록시는 재시작하지 않는다.
func (s *system) restartProxy() {
	s.t.Helper()
	if s.opts.proxy == nil {
		s.t.Fatal("restartProxy needs a test-only proxy (systemOptions.proxy)")
	}
	s.opts.proxy.url = "http://" + restartProxyContainer(s.t, s.opts.proxy.name)
}

// startStoppedProxy는 멈춰 둔 시험 전용 프록시를 다시 시작하고 요청을 새 주소로 보낸다.
func (s *system) startStoppedProxy() {
	s.t.Helper()
	s.opts.proxy.url = "http://" + proxyLifecycle(s.t, s.opts.proxy.name, "start")
}

// proxyName은 이 시스템이 쓰는 프록시 컨테이너의 이름이다.
func (s *system) proxyName() string {
	if s.opts.proxy != nil {
		return s.opts.proxy.name
	}
	return proxyContainer
}

func newSystem(t *testing.T, opts systemOptions) *system {
	t.Helper()
	if opts.deployTimeout == "" {
		opts.deployTimeout = "15s"
	}
	if opts.drainTimeout == "" {
		opts.drainTimeout = "5s"
	}
	if opts.servers == 0 {
		opts.servers = 1
	}
	if opts.drain == "" {
		opts.drain = "0s"
	}
	st, dsn := storetest.New(t)
	s := &system{t: t, st: st, dsn: dsn, opts: opts, holdDir: t.TempDir(), operatorToken: defaultOperatorToken}
	// 정리는 거꾸로 실행되므로 서버와 에이전트를 띄우기 전에 등록해야 그것들이 멈춘 뒤에 앱 자원을 지운다.
	// DB(위의 storetest.New)와 시험 전용 프록시(newSystem을 부르기 전에 만든다)는 이 정리가 끝난 뒤에 닫힌다.
	t.Cleanup(s.cleanupApps)
	s.startServers()
	s.token = s.machineToken("default")
	// 운영에서 에이전트가 서버 앞의 고정 주소로 연결하듯, 에이전트는 시험이 가진 중계기 주소로 연결한다.
	// 서버는 띄울 때마다 새 포트를 받고, 중계기는 그 서버로 넘긴다.
	s.relay = s.newRelay(s.serverURL)
	s.agentURL = s.relay.url
	s.agent = s.startAgent("agent", s.agentURL, s.token)
	return s
}

// newRelay는 upstream의 서버로 넘기는 중계기를 하나 더 둔다. 정리 때 이 중계기를 지난 전환 호출의 결과 파일도 지운다.
func (s *system) newRelay(upstream string) *relay {
	s.t.Helper()
	r := newRelay(s.t, upstream)
	s.relays = append(s.relays, r)
	return r
}

// startServers는 서버를 opts.servers대 띄운다. 이미 띄운 서버가 있었으면 그 목록을 바꾼다.
func (s *system) startServers() {
	s.t.Helper()
	s.starts++
	s.servers = nil
	for i := 0; i < s.opts.servers; i++ {
		s.servers = append(s.servers, s.startServer(i))
	}
	s.useServer(s.servers[0])
}

// useServer는 시험의 요청과 에이전트의 연결을 srv로 보낸다.
func (s *system) useServer(srv *server) {
	s.serverURL = srv.url
	if s.relay != nil {
		s.relay.setUpstream(srv.url)
	}
}

// startServer는 서버 한 대를 OS가 고른 빈 포트에 띄운다.
func (s *system) startServer(i int) *server {
	s.t.Helper()
	srv := &server{id: fmt.Sprintf("server-%d-%d", s.starts, i+1), dsn: s.dsn}
	if s.opts.cutDB {
		srv.dsn, srv.db = storetest.NewProxy(s.t, s.dsn)
	}
	srv.proc, srv.url = s.startServerProcess(srv.id, srv.dsn)
	return srv
}

// failOver는 서버를 한 대 더 띄운 뒤 그때까지의 서버를 강제로 멈추고, 요청과 에이전트 연결을 새 서버로 돌린다.
// 그때까지 서버가 한 대뿐이었으므로 진행 중인 작업 차례는 멈춘 서버가 쥐고 있고, 새 서버가 넘겨받는다.
func (s *system) failOver() {
	s.t.Helper()
	if len(s.servers) != 1 {
		s.t.Fatalf("failOver needs exactly one running server, have %d", len(s.servers))
	}
	old, next := s.servers[0], s.startServer(1)
	s.servers = append(s.servers, next)
	old.proc.kill()
	s.useServer(next)
}

// restartAgent는 에이전트를 강제로 멈추고 새로 띄운다(인스턴스 ID가 바뀐다).
func (s *system) restartAgent() {
	s.t.Helper()
	s.agent.kill()
	s.agents++
	s.agent = s.startAgent(fmt.Sprintf("agent-restarted-%d", s.agents), s.agentURL, s.token)
}

// storedStatus는 서버를 거치지 않고 store로 읽은 배포 기록의 상태다. 서버가 모두 멈춘 동안에 쓴다.
func (s *system) storedStatus(app string, deploymentID int64) string {
	s.t.Helper()
	ctx := context.Background()
	stored, err := s.st.AppByName(ctx, app)
	if err != nil {
		s.t.Fatal(err)
	}
	deployments, err := s.st.ListDeployments(ctx, stored.ID, deploymentID+1, 1)
	if err != nil || len(deployments) != 1 || deployments[0].ID != deploymentID {
		s.t.Fatalf("read deployment %d: %v, %v", deploymentID, deployments, err)
	}
	return string(deployments[0].Status)
}

// sent는 서버가 에이전트에 보낸 그 배포 기록의 kind 명령이다(중계기 기록). kind가 비면 종류를 가리지 않는다.
// 내용에 배포 ID가 있는 build, start, switch만 배포 기록으로 찾을 수 있다.
func (s *system) sent(deploymentID int64, kind string) []relayed {
	return s.relay.sent(func(c relayed) bool {
		return c.Deployment == deploymentID && (kind == "" || c.Kind == kind)
	})
}

// appSent는 서버가 에이전트에 보낸 그 앱의 kind 명령이다(배포 기록에 속하지 않는 것 포함).
func (s *system) appSent(app, kind string) []relayed {
	return s.relay.sent(func(c relayed) bool { return c.App == app && c.Kind == kind })
}

// commandTotal은 에이전트가 받은 그 배포 기록의 build, start, switch 명령 수다.
func (s *system) commandTotal(deploymentID int64) int {
	return len(s.sent(deploymentID, ""))
}

// appCommands는 에이전트가 받은 그 앱의 kind 명령 수다(배포 기록에 속하지 않는 것 포함).
func (s *system) appCommands(app, kind string) int {
	return len(s.appSent(app, kind))
}

// waitChecks는 지금부터 그 앱의 주기 점검 조회가 n번 더 에이전트에 갈 때까지 기다린다.
func (s *system) waitChecks(app string, n int) {
	s.t.Helper()
	before := s.appCommands(app, "observe")
	eventually(s.t, deployWait, fmt.Sprintf("%d more checks of %s", n, app), func() bool {
		return s.appCommands(app, "observe") >= before+n
	})
}

// proxyMismatch는 이력 API가 그 앱의 프록시 불일치를 표시하는지다.
func (s *system) proxyMismatch(app string) bool {
	s.t.Helper()
	status, body := s.api(http.MethodGet, "/apps/"+app+"/deployments", nil)
	mismatch, ok := body["proxy_mismatch"].(bool)
	if status != http.StatusOK || !ok {
		s.t.Fatalf("history: %d %v", status, body)
	}
	return mismatch
}

// restartServers는 서버를 모두 강제로 멈춘 뒤 다시 띄운다. 에이전트는 그대로 중계기를 거쳐 다시 연결한다.
func (s *system) restartServers() {
	s.t.Helper()
	s.starts++
	for _, srv := range s.servers {
		srv.proc.kill()
	}
	for i, srv := range s.servers {
		s.restartServer(srv, fmt.Sprintf("server-%d-%d", s.starts, i+1))
	}
}

// restartServer는 멈춘 서버 srv를 id로 새 포트에 다시 띄운다. 시험이 그 서버를 쓰고 있었으면 요청과
// 에이전트의 연결도 새 포트로 보낸다.
func (s *system) restartServer(srv *server, id string) {
	s.t.Helper()
	current := s.serverURL == srv.url
	srv.id = id
	srv.proc, srv.url = s.startServerProcess(id, srv.dsn)
	if current {
		s.useServer(srv)
	}
}

// machineToken은 서버의 하위 명령으로 머신을 만들고(있으면 토큰만 바꾸고) 에이전트 토큰을 돌려준다.
// 하위 명령은 운영 토큰 없이 동작해야 하므로 LIFTOFF_OPERATOR_TOKEN을 뺀 환경으로 실행한다.
func (s *system) machineToken(name string) string {
	s.t.Helper()
	cmd := exec.Command(filepath.Join(binaries(s.t), "liftoff-server"), "machine", "add", name)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LIFTOFF_OPERATOR_TOKEN=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "LIFTOFF_DATABASE_URL="+s.dsn)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		s.t.Fatalf("machine add %s: %v\n%s", name, err, stderr.String())
	}
	token := strings.TrimSpace(string(out))
	if token == "" {
		s.t.Fatalf("machine add %s printed no token", name)
	}
	return token
}

// startAgent는 serverURL의 서버에 연결하는 에이전트를 띄운다.
func (s *system) startAgent(name, serverURL, token string) *process {
	s.t.Helper()
	// 앱 컨테이너는 에이전트가 앱마다 만드는 네트워크에 붙으므로 공용 네트워크를 알려 주지 않는다.
	env := []string{
		"LIFTOFF_SERVER_URL=" + serverURL,
		"LIFTOFF_AGENT_TOKEN=" + token,
		"LIFTOFF_PROXY_CONTAINER=" + s.proxyName(),
		"LIFTOFF_DEPLOY_TIMEOUT=" + s.opts.deployTimeout,
		"LIFTOFF_DRAIN_TIMEOUT=" + s.opts.drainTimeout,
		"LIFTOFF_TEST_HOLD_DIR=" + s.holdDir,
		"DOCKER_HOST=" + dockerHost(s.t),
	}
	for key, value := range map[string]string{
		"LIFTOFF_MAX_COMMANDS": s.opts.maxCommands,
		"LIFTOFF_MAX_BUILDS":   s.opts.maxBuilds,
		"LIFTOFF_APP_MEMORY":   s.opts.appMemory,
		"LIFTOFF_APP_CPUS":     s.opts.appCPUs,
		"LIFTOFF_APP_PIDS":     s.opts.appPIDs,
	} {
		if value != "" {
			env = append(env, key+"="+value)
		}
	}
	return startProcess(s.t, name, "liftoff-agent", env...)
}

// hold는 에이전트를 중단 지점에서 붙잡는다. release를 부를 때까지 그 지점에 온 명령이 멈춘다.
func (s *system) hold(point string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.holdDir, point), nil, 0o644); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { os.Remove(filepath.Join(s.holdDir, point)) })
}

func (s *system) release(point string) {
	s.t.Helper()
	if err := os.Remove(filepath.Join(s.holdDir, point)); err != nil {
		s.t.Fatal(err)
	}
}

// releaseAll은 걸어 둔 중단 지점을 모두 푼다.
func (s *system) releaseAll() {
	s.t.Helper()
	entries, err := os.ReadDir(s.holdDir)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, e := range entries {
		os.Remove(filepath.Join(s.holdDir, e.Name()))
	}
}

func dockerHost(t *testing.T) string {
	t.Helper()
	if host := os.Getenv("DOCKER_HOST"); host != "" {
		return host
	}
	return docker(t, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
}

// startServerProcess는 서버를 OS가 고른 빈 포트에 띄우고(httptest.NewServer와 같은 방식), 연결을 받기
// 시작하면 서버가 LIFTOFF_LISTEN_ADDR_FILE에 쓴 실제 주소의 URL과 함께 돌려준다.
func (s *system) startServerProcess(name, dsn string) (*process, string) {
	s.t.Helper()
	addrFile := filepath.Join(s.t.TempDir(), name+".addr")
	env := []string{
		"LIFTOFF_DATABASE_URL=" + dsn,
		"LIFTOFF_CONTAINER_RESTART_ENABLED=true",
		"LIFTOFF_DEPLOY_LATEST_ENABLED=true",
		"LIFTOFF_WEBHOOK_SECRET=" + webhookSecret,
		"LIFTOFF_OPERATOR_TOKEN=" + s.operatorToken,
		// 로그인은 이 시험의 대상이 아니지만 서버의 필수 설정이다.
		"LIFTOFF_WEB_URL=http://localhost:5173",
		"LIFTOFF_GITHUB_CLIENT_ID=e2e-client-id",
		"LIFTOFF_GITHUB_CLIENT_SECRET=e2e-client-secret",
		"LIFTOFF_GITHUB_APP_SLUG=e2e-app",
		"LIFTOFF_GITHUB_APP_PRIVATE_KEY=" + testKeyBase64(),
		"LIFTOFF_GITHUB_APP_WEBHOOK_SECRET=e2e-app-secret",
		"LIFTOFF_ENCRYPTION_KEY=" + base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"LIFTOFF_ADMIN_GITHUB_IDS=1",
		"LIFTOFF_LISTEN_ADDR=127.0.0.1:0",
		"LIFTOFF_LISTEN_ADDR_FILE=" + addrFile,
		"LIFTOFF_SERVER_ID=" + name,
		"LIFTOFF_APP_DOMAIN=" + s.opts.appDomain,
	}
	for key, value := range map[string]string{
		"LIFTOFF_LEASE":                s.opts.lease,
		"LIFTOFF_PROXY_CHECK_INTERVAL": s.opts.checkInterval,
		"LIFTOFF_COMMAND_SILENCE":      s.opts.silence,
		"LIFTOFF_SHUTDOWN_GRACE":       s.opts.grace,
		"LIFTOFF_SHUTDOWN_DRAIN":       s.opts.drain,

		"LIFTOFF_MAX_MAINTENANCE":      s.opts.maxMaintenance,
		"LIFTOFF_IMAGE_RETAIN":         s.opts.imageRetain,
		"LIFTOFF_IMAGE_PRUNE_INTERVAL": s.opts.imagePruneInterval,
	} {
		if value != "" {
			env = append(env, key+"="+value)
		}
	}
	p := startProcess(s.t, name, "liftoff-server", env...)
	// 서버는 연결을 받기 시작한 뒤에 주소 파일을 만든다. 그 전에 끝나면 시작에 실패한 것이다.
	var listening string
	eventually(s.t, 20*time.Second, name+" to listen", func() bool {
		select {
		case <-p.done:
			s.t.Fatalf("%s exited before listening:\n%s", name, tailFile(p.log, 20))
		default:
		}
		data, err := os.ReadFile(addrFile)
		listening = string(data)
		return err == nil
	})
	client := &http.Client{Timeout: time.Second}
	eventually(s.t, 20*time.Second, name+" to answer /healthz", func() bool {
		resp, err := client.Get("http://" + listening + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return p, "http://" + listening
}

// rollback은 target 기록으로 롤백을 요청한다.
func (s *system) rollback(app string, target int64) (int, map[string]any) {
	s.t.Helper()
	return s.api(http.MethodPost, "/apps/"+app+"/rollbacks", map[string]any{"deployment_id": target})
}

// mustRollback은 롤백이 접수되는지 보고 롤백 기록의 ID를 돌려준다.
func (s *system) mustRollback(app string, target int64) int64 {
	s.t.Helper()
	status, body := s.rollback(app, target)
	if status != http.StatusAccepted {
		s.t.Fatalf("rollback to %d: %d %v", target, status, body)
	}
	return actionID(s.t, body)
}

// resume은 자동 배포를 재개한다.
func (s *system) resume(app string, deployLatest bool) (int, map[string]any) {
	s.t.Helper()
	return s.api(http.MethodPost, "/apps/"+app+"/auto-deploy/resume", map[string]any{"deploy_latest": deployLatest})
}

// redeploy는 source 기록의 커밋을 다시 배포하라고 요청한다.
func (s *system) redeploy(app string, source int64) (int, map[string]any) {
	s.t.Helper()
	return s.api(http.MethodPost, fmt.Sprintf("/apps/%s/deployments/%d/redeploy", app, source), nil)
}

// actionID는 요청으로 만들어진 기록의 ID를 읽는다.
func actionID(t *testing.T, body map[string]any) int64 {
	t.Helper()
	id, ok := body["deployment_id"].(float64)
	if !ok {
		t.Fatalf("response has no deployment_id: %v", body)
	}
	return int64(id)
}

// errorCode는 오류 응답의 code다.
func errorCode(body map[string]any) string {
	detail, _ := body["error"].(map[string]any)
	code, _ := detail["code"].(string)
	return code
}

// paused는 앱의 자동 배포가 멈춰 있는지다.
func (s *system) paused(app string) bool {
	s.t.Helper()
	status, body := s.api(http.MethodGet, "/apps/"+app, nil)
	paused, ok := body["auto_deploy_paused"].(bool)
	if status != http.StatusOK || !ok {
		s.t.Fatalf("get app: %d %v", status, body)
	}
	return paused
}

// state는 앱의 응답 버전, 자동 배포 설정, 이력(대기 중인 작업 포함)을 한 줄로 만든다.
// 거절한 요청이 아무것도 바꾸지 않았는지 볼 때 쓴다.
func (s *system) state(app string) string {
	s.t.Helper()
	got := requestAppAt(s.t, s.proxyBase(), s.appHost(app), "/")
	out := fmt.Sprintf("answer=%d/%s/%s paused=%t", got.Status, got.SHA, got.Deployment, s.paused(app))
	for _, r := range s.history(app) {
		out += fmt.Sprintf(" %d:%s:%s:%t", r.ID, r.Kind, r.Status, r.Serving)
	}
	return out
}

// image는 그 배포 기록의 빌드가 만들었다고 에이전트가 서버에 알린 이미지 ID다. 없으면 빈 문자열이다.
func (s *system) image(deploymentID int64) string {
	s.t.Helper()
	for _, c := range s.sent(deploymentID, "build") {
		var built struct {
			Image string `json:"image"`
		}
		if json.Unmarshal(c.Result, &built) == nil && built.Image != "" {
			return built.Image
		}
	}
	return ""
}

// buildHeld는 그 기록의 빌드 명령을 에이전트가 허락받았는지다. hold("build")를 건 뒤라면 허락받은 빌드는 그 지점에 붙잡힌다.
func (s *system) buildHeld(deploymentID int64) bool {
	builds := s.sent(deploymentID, "build")
	return len(builds) == 1 && builds[0].granted()
}

// commandCount는 에이전트가 받은 그 배포 기록의 kind 명령 수다.
func (s *system) commandCount(deploymentID int64, kind string) int {
	return len(s.sent(deploymentID, kind))
}

// buildCount는 에이전트가 받은 그 배포 기록의 빌드 명령 수다. 환경 변수가 있는 빌드는 종류가 다르다.
func (s *system) buildCount(deploymentID int64) int {
	return s.commandCount(deploymentID, "build") + s.commandCount(deploymentID, "build_env")
}

// waitAgentTimeout은 에이전트를 멈춘 뒤 서버가 그 에이전트를 연결되지 않은 것으로 볼 때까지 기다린다.
// 대기 기록이 생기기 전에는 연결 상태가 API에 보이지 않아, 마지막 폴링에서 연결 기한이 지나기를 기다린다.
// 멈춘 에이전트는 다시 폴링하지 않으므로 더 늦어져도 결과는 같다. 판정은 그 뒤에 만든 기록의 대기 사유로 한다.
func (s *system) waitAgentTimeout() {
	silence := queue.DefaultCommandSilence
	if s.opts.silence != "" {
		var err error
		if silence, err = time.ParseDuration(s.opts.silence); err != nil {
			s.t.Fatal(err)
		}
	}
	time.Sleep(silence + time.Second)
}

// waitsForAgent는 그 기록이 에이전트가 연결되지 않았다는 사유로 대기 중인지다.
func (s *system) waitsForAgent(app string, id int64) bool {
	s.t.Helper()
	rec := s.record(app, id)
	return rec.Status == "queued" && rec.WaitingReason != nil && strings.Contains(*rec.WaitingReason, "is not connected")
}

// forSubtest는 같은 서버·에이전트를 쓰되 실패를 하위 시험 t에 알리는 사본이다. 사본으로 등록한 앱은 하위 시험이 끝날 때 정리한다.
func (s *system) forSubtest(t *testing.T) *system {
	c := *s
	c.t = t
	c.apps = nil
	t.Cleanup(c.cleanupApps)
	return &c
}

// cleanupApps는 시험이 만든 앱의 컨테이너, 프록시 서비스, 앱 네트워크, 이미지와 전환 호출의 결과 파일을 지운다.
func (s *system) cleanupApps() {
	proxy := s.proxyName()
	for _, app := range s.apps {
		if ids, _ := tryDocker("ps", "-aq", "--filter", "label=dev.liftoff.app="+app); ids != "" {
			tryDocker(append([]string{"rm", "-f"}, strings.Fields(ids)...)...)
		}
		tryDocker("exec", proxy, "kamal-proxy", "remove", app)
		// 앱 네트워크는 프록시가 붙어 있으면 지워지지 않는다. 컨테이너를 지운 뒤 프록시를 떼고 지운다.
		if ids, _ := tryDocker("network", "ls", "-q", "--filter", "label=dev.liftoff.app="+app); ids != "" {
			for _, id := range strings.Fields(ids) {
				tryDocker("network", "disconnect", "-f", id, proxy)
				tryDocker("network", "rm", id)
			}
		}
		// 이름으로 지운다. 같은 내용으로 빌드한 다른 앱의 이미지와 ID가 같을 수 있어, ID로 지우면
		// 그 앱의 컨테이너가 쓰는 동안에는 지워지지 않고 이름이 남는다.
		if tags, _ := tryDocker("images", "--format", "{{.Repository}}:{{.Tag}}", "liftoff-"+app); tags != "" {
			tryDocker(append([]string{"rmi", "-f"}, strings.Fields(tags)...)...)
		}
		// 이미지 정리가 태그를 먼저 떼어 이름이 없는 이미지가 남을 수 있으므로 라벨로도 지운다.
		if ids, _ := tryDocker("images", "-aq", "--filter", "label=dev.liftoff.app="+app); ids != "" {
			tryDocker(append([]string{"rmi", "-f"}, strings.Fields(ids)...)...)
		}
	}
	// 결과 파일은 이 시험의 에이전트가 받은 전환·재등록 호출 것만 지운다. 같은 프록시를 쓰는 다른 실행이 아직 읽지 않은 결과를 지우지 않는다.
	for _, r := range s.relays {
		for _, c := range r.sent(func(c relayed) bool { return c.Kind == "switch" || c.Kind == "register" }) {
			if out, err := tryDocker("exec", proxy, "sh", "-c", `rm -f "/tmp/liftoff/$1".*`, "sh", c.ID); err != nil {
				s.t.Logf("remove the result files of call %s: %v: %s", c.ID, err, out)
			}
		}
	}
}

// api는 토큰 API를 지금의 운영 토큰으로 부른다.
func (s *system) api(method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	return s.apiAs(s.operatorToken, method, path, body)
}

// apiAs는 api와 같되 보낼 운영 토큰을 고른다.
func (s *system) apiAs(operatorToken, method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, s.serverURL+path, reader)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+operatorToken)
	resp, err := appClient.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var parsed map[string]any
	json.Unmarshal(raw, &parsed)
	return resp.StatusCode, parsed
}

// registerApp은 저장소를 앱으로 등록하고 앱 이름을 돌려준다.
func (s *system) registerApp(repo *gitRepo, port int, healthPath string) string {
	s.t.Helper()
	name := uniqueName("e2e")
	status, body := s.api(http.MethodPost, "/apps", map[string]any{
		"name": name, "repo_url": repo.dir, "branch": "main", "port": port, "health_path": healthPath,
	})
	if status != http.StatusCreated {
		s.t.Fatalf("register app: %d %v", status, body)
	}
	s.apps = append(s.apps, name)
	return name
}

// hookResult는 웹훅 요청의 응답이다.
type hookResult struct {
	Status        int
	Result        string  `json:"result"`
	DeploymentIDs []int64 `json:"deployment_ids"`
	Raw           string
}

// pushTo는 저장소의 main이 sha를 가리키게 됐다는 서명된 웹훅을 serverURL의 서버에 보낸다.
func (s *system) pushTo(serverURL string, repo *gitRepo, sha, deliveryID string) (hookResult, error) {
	body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"deleted":false,"repository":{"clone_url":%q}}`, sha, repo.dir)
	req, _ := http.NewRequest(http.MethodPost, serverURL+"/webhooks/github", strings.NewReader(body))
	req.Header.Set(webhook.HeaderEvent, "push")
	req.Header.Set(webhook.HeaderDelivery, deliveryID)
	req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(webhookSecret), []byte(body)))
	resp, err := appClient.Do(req)
	if err != nil {
		return hookResult{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	res := hookResult{Status: resp.StatusCode, Raw: string(raw)}
	json.Unmarshal(raw, &res)
	return res, nil
}

// push는 새 전달 ID의 웹훅을 첫 서버에 보내고, 만들어진 배포 기록의 ID를 돌려준다.
func (s *system) push(repo *gitRepo, sha string) int64 {
	s.t.Helper()
	return s.pushVia(s.serverURL, repo, sha)
}

// pushVia는 push와 같되 받을 서버를 고른다.
func (s *system) pushVia(serverURL string, repo *gitRepo, sha string) int64 {
	s.t.Helper()
	s.deliverN++
	res, err := s.pushTo(serverURL, repo, sha, fmt.Sprintf("%s-%d", uniqueName("delivery"), s.deliverN))
	if err != nil {
		s.t.Fatal(err)
	}
	if res.Status != http.StatusAccepted || len(res.DeploymentIDs) != 1 {
		s.t.Fatalf("webhook: %d %s", res.Status, res.Raw)
	}
	return res.DeploymentIDs[0]
}

// record는 이력의 한 줄이다.
type record struct {
	ID        int64  `json:"id"`
	CommitSHA string `json:"commit_sha"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	Serving   bool   `json:"serving"`
	// WaitingReason은 대기 중이거나 확인 중인 까닭이다.
	WaitingReason *string    `json:"waiting_reason"`
	StartedAt     *time.Time `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	Failure       *struct {
		Stage  string `json:"stage"`
		Reason string `json:"reason"`
	} `json:"failure"`
}

func (s *system) history(app string) []record {
	s.t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.serverURL+"/apps/"+app+"/deployments", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.operatorToken)
	resp, err := appClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	var parsed struct {
		Deployments []record `json:"deployments"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || resp.StatusCode != http.StatusOK {
		s.t.Fatalf("history: %d %v", resp.StatusCode, err)
	}
	return parsed.Deployments
}

func (s *system) record(app string, id int64) record {
	s.t.Helper()
	for _, r := range s.history(app) {
		if r.ID == id {
			return r
		}
	}
	s.t.Fatalf("deployment %d is not in the history of %s", id, app)
	return record{}
}

// waitStatus는 기록이 want 상태가 될 때까지 기다린다. 다른 끝난 상태가 되면 바로 실패한다.
func (s *system) waitStatus(app string, id int64, want string, timeout time.Duration) record {
	s.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rec := s.record(app, id)
		if rec.Status == want {
			return rec
		}
		switch rec.Status {
		case "succeeded", "failed", "skipped", "canceled":
			s.t.Fatalf("deployment %d of %s became %s (failure %+v), want %s", id, app, rec.Status, rec.Failure, want)
		}
		if time.Now().After(deadline) {
			reason := ""
			if rec.WaitingReason != nil {
				reason = *rec.WaitingReason
			}
			s.t.Fatalf("timed out after %s waiting for deployment %d of %s to become %s; last status %q, waiting reason %q",
				timeout, id, app, want, rec.Status, reason)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// containers는 앱의 컨테이너 이름을 돌려준다(멈춘 것 포함).
func containers(t *testing.T, app string) []string {
	t.Helper()
	out := docker(t, "ps", "-a", "--filter", "label=dev.liftoff.app="+app, "--format", "{{.Names}}")
	return strings.Fields(out)
}

// gitRepo는 시험이 임시 폴더에 만든 저장소다.
type gitRepo struct {
	t   *testing.T
	dir string
	n   int
}

func newRepo(t *testing.T) *gitRepo {
	t.Helper()
	r := &gitRepo{t: t, dir: t.TempDir()}
	r.git("init", "--quiet", "--initial-branch", "main")
	return r
}

func (r *gitRepo) git(args ...string) string {
	r.t.Helper()
	full := append([]string{"-C", r.dir, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "-c", "commit.gpgsign=false"}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit은 지금의 작업 폴더를 커밋하고 SHA를 돌려준다. 내용이 같아도 새 커밋이 되도록 표식 파일을 바꾼다.
func (r *gitRepo) commit(message string) string {
	r.t.Helper()
	r.n++
	if err := os.WriteFile(filepath.Join(r.dir, "revision.txt"), []byte(fmt.Sprintf("%d\n", r.n)), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", "-A")
	r.git("commit", "--quiet", "-m", message)
	return r.git("rev-parse", "HEAD")
}

// commitApp은 sampleapp을 cfg로 넣어 커밋한다.
func (r *gitRepo) commitApp(cfg sampleConfig) string {
	r.t.Helper()
	if cfg.Port == 0 {
		cfg.Port = appPort
	}
	if cfg.HealthPath == "" {
		cfg.HealthPath = appHealthPath
	}
	writeSampleApp(r.t, r.dir, cfg)
	return r.commit("app")
}

func (r *gitRepo) write(name, content string) {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *gitRepo) remove(name string) {
	r.t.Helper()
	if err := os.Remove(filepath.Join(r.dir, name)); err != nil {
		r.t.Fatal(err)
	}
}

var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
})

func testKeyBase64() string {
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey())}))
}

// webApp은 세션 쿠키로 앱 API를 호출한다. 삭제 뒤에는 같은 이름이 새 앱을 가리킬 수 있어 ID도 읽는다.
func (s *system) webApp(session, method, path, body string, status int) (app struct {
	ID      int64          `json:"id"`
	State   store.AppState `json:"state"`
	Version int64          `json:"version"`
}) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.serverURL+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "liftoff_session", Value: session})
	req.Header.Set("Content-Type", "application/json")
	resp, err := appClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status || json.Unmarshal(raw, &app) != nil {
		s.t.Fatalf("%s %s: %d %s (%v)", method, path, resp.StatusCode, raw, err)
	}
	return app
}
