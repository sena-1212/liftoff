// liftoff-server는 Liftoff의 API 서버다.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/appaccess"
	"github.com/sena-1212/liftoff/internal/awsbuild"
	"github.com/sena-1212/liftoff/internal/logging"
	"github.com/sena-1212/liftoff/internal/logship"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/remote"
	"github.com/sena-1212/liftoff/internal/store"
)

func main() {
	if len(os.Args) > 1 {
		if err := runCommand(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "liftoff-server:", err)
			os.Exit(1)
		}
		return
	}
	logger, err := logging.New(os.Stderr, os.Getenv("LIFTOFF_LOG_LEVEL"), os.Getenv("LIFTOFF_LOG_FORMAT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "liftoff-server:", err)
		os.Exit(1)
	}
	// 라이브러리가 표준 log로 남기는 줄도 같은 형식으로 낸다.
	slog.SetDefault(logger)
	if err := run(logger); err != nil {
		logger.Error("liftoff-server stopped", "error", err)
		os.Exit(1)
	}
}

// runCommand는 관리용 하위 명령을 실행한다.
// liftoff-server machine add <이름>: 머신을 만들거나 토큰을 바꾸고 에이전트 토큰을 출력한다.
func runCommand(args []string) error {
	if len(args) != 3 || args[0] != "machine" || args[1] != "add" || args[2] == "" {
		return errors.New("usage: liftoff-server machine add <name>")
	}
	databaseURL := os.Getenv("LIFTOFF_DATABASE_URL")
	if databaseURL == "" {
		return errors.New("LIFTOFF_DATABASE_URL is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	token, err := st.IssueMachineToken(ctx, args[2])
	if err != nil {
		return err
	}
	// 토큰은 해시만 저장되므로 지금만 볼 수 있다.
	fmt.Println(token)
	return nil
}

func run(logger *slog.Logger) error {
	databaseURL := os.Getenv("LIFTOFF_DATABASE_URL")
	if databaseURL == "" {
		return errors.New("LIFTOFF_DATABASE_URL is required")
	}
	webhookSecret := os.Getenv("LIFTOFF_WEBHOOK_SECRET")
	if webhookSecret == "" {
		return errors.New("LIFTOFF_WEBHOOK_SECRET is required")
	}
	opToken, err := operatorToken(os.Getenv)
	if err != nil {
		return err
	}
	previousWebhookSecret, err := optionalToken(os.Getenv, "LIFTOFF_WEBHOOK_SECRET_PREVIOUS")
	if err != nil {
		return err
	}
	ipHeader, err := clientIPHeader(os.Getenv)
	if err != nil {
		return err
	}
	domain, err := appDomain(os.Getenv)
	if err != nil {
		return err
	}
	listenAddr := os.Getenv("LIFTOFF_LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8080"
	}
	limits, err := readLimits()
	if err != nil {
		return err
	}
	timing, err := readTimings()
	if err != nil {
		return err
	}
	drain, err := envDuration("LIFTOFF_SHUTDOWN_DRAIN", defaultDrain, 0)
	if err != nil {
		return err
	}
	login, err := readLoginConfig(os.Getenv)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	builder, err := awsBuilder(ctx, logger.With("component", "awsbuild"))
	if err != nil {
		return err
	}

	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}

	// 종료 신호 뒤에도 진행 중인 배포가 결과의 알림을 기다리므로, 작업이 모두 끝난 뒤에 닫는다.
	listenCtx, stopListening := context.WithCancel(context.WithoutCancel(ctx))
	var listening sync.WaitGroup
	listening.Go(func() { st.Listen(listenCtx, logger.With("component", "store")) })
	defer func() { stopListening(); listening.Wait() }()

	// 앱의 작업 차례를 누가 잡았는지 구별하도록 서버 프로세스마다 다른 ID를 쓴다.
	serverID := os.Getenv("LIFTOFF_SERVER_ID")
	if serverID == "" {
		random := make([]byte, 8)
		if _, err := rand.Read(random); err != nil {
			return err
		}
		serverID = hex.EncodeToString(random)
	}
	q := queue.New(st, serverID)
	q.Limits = login.limits
	q.Log = logger.With("component", "queue")
	q.Lease, q.CommandSilence = timing.lease, timing.commandSilence
	q.PruneInterval = limits.pruneInterval
	apiLog := logger.With("component", "api")
	apiServer := api.New(st, q, []byte(webhookSecret), opToken, apiLog)
	apiServer.AppRemovalEnabled = os.Getenv("LIFTOFF_APP_REMOVAL_ENABLED") == "true"
	apiServer.DeployLatestEnabled = os.Getenv("LIFTOFF_DEPLOY_LATEST_ENABLED") == "true"
	apiServer.ClientIPHeader = ipHeader
	apiServer.AppDomain = domain
	apiServer.WebURL = login.webURL
	apiServer.GitHubLogin = login.github
	apiServer.GitHubApp = login.app
	apiServer.AppWebhookSecret = []byte(login.webhookSecret)
	apiServer.PreviousWebhookSecret = []byte(previousWebhookSecret)
	apiServer.PreviousAppWebhookSecret = []byte(login.previousWebhookSecret)
	apiServer.Limits = login.limits
	apiServer.Secrets = login.secrets
	apiServer.AdminGitHubIDs = login.adminGitHubIDs
	access := appaccess.Worker{Log: logger.With("component", "appaccess"), Store: st, App: apiServer.GitHubApp, AdminIDs: login.adminGitHubIDs}
	runner := newRunner(q, access, logger, domain, limits, timing)
	if builder != nil {
		runner.Builder = builder
		runner.Images = builder
		apiServer.Builds = builder
	}
	srv := newHTTPServer(listenAddr, apiServer.Handler(), slog.NewLogLogger(apiLog.Handler(), slog.LevelError))
	ln, err := listen(listenAddr, os.Getenv("LIFTOFF_LISTEN_ADDR_FILE"))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	errc := make(chan error, 2)
	go func() { errc <- fmt.Errorf("listen: %w", srv.Serve(ln)) }()
	logger.Info("liftoff-server listening", "addr", ln.Addr().String())

	logger.Info("liftoff-server runner started", "server", serverID, "lease", q.Lease, "check_interval", runner.CheckInterval,
		"max_deployments", runner.MaxDeployments, "max_maintenance", runner.MaxMaintenance,
		"image_retain", runner.ImageRetain, "image_prune_interval", q.PruneInterval)
	var workers sync.WaitGroup
	workers.Go(func() { pruneDaily(ctx, logger.With("component", "prune"), st) })
	workers.Go(func() { pruneLogsHourly(ctx, logger.With("component", "prune"), st) })
	workers.Go(func() { access.Run(ctx) })
	workers.Go(func() {
		if err := runner.Run(ctx); err != nil {
			errc <- fmt.Errorf("runner: %w", err)
		}
	})
	defer func() { stop(); workers.Wait() }()

	select {
	case err := <-errc:
		_ = srv.Close()
		return err
	case <-ctx.Done():
	}
	apiServer.Stopping()
	logger.Info("shutting down; still answering requests", "drain", drain, "work_limit", runner.Grace)
	return closeAfter(srv, drain, workers.Wait)
}

// closeAfter는 drain이 지나고 wait도 끝날 때까지 요청을 계속 받은 뒤, 새 연결을 닫고 이미 받은 요청을 끝낸다.
// 그동안 로드 밸런서가 이 서버를 빼고, 진행 중인 작업은 에이전트의 결과를 받는다.
func closeAfter(srv *http.Server, drain time.Duration, wait func()) error {
	drained := time.After(drain)
	wait()
	<-drained
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	return srv.Shutdown(ctx)
}

func awsBuilder(ctx context.Context, log *slog.Logger) (*awsbuild.Builder, error) {
	switch os.Getenv("LIFTOFF_BUILDER") {
	case "":
		return nil, nil
	case "aws":
		timeout, err := envDuration("LIFTOFF_BUILD_TIMEOUT", awsbuild.DefaultBuildTimeout, time.Second)
		if err != nil {
			return nil, err
		}
		// 다이제스트는 서버 이미지를 만들 때 들어간다(Dockerfile).
		helper, err := logship.HelperImage(os.Getenv("LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY"), os.Getenv("LIFTOFF_BUILD_LOG_HELPER_DIGEST"))
		if err != nil {
			return nil, fmt.Errorf("LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY, LIFTOFF_BUILD_LOG_HELPER_DIGEST: %w", err)
		}
		if os.Getenv("LIFTOFF_PUBLIC_URL") == "" {
			log.Warn("LIFTOFF_PUBLIC_URL is not set; CodeBuild builds run without logs and cannot fetch private repositories")
		}
		return awsbuild.New(ctx, os.Getenv("AWS_REGION"), os.Getenv("LIFTOFF_AWS_BUILD_PROJECT"),
			os.Getenv("LIFTOFF_AWS_APP_REGISTRY"), helper, timeout, log, awsbuild.WithPublicURL(os.Getenv("LIFTOFF_PUBLIC_URL")))
	default:
		return nil, errors.New("LIFTOFF_BUILDER must be empty or aws")
	}
}

const (
	// defaultDrain은 종료 신호 뒤 새 요청을 계속 받는 시간이다. 로드 밸런서가 /readyz의 503을 보고 이 서버를 빼는 시간보다 길다.
	defaultDrain = 30 * time.Second
	// closeTimeout은 새 연결을 닫은 뒤 이미 받은 요청을 기다리는 한도다. 제한 시간을 다 쓴 요청이 응답을 보낼 시간을 더한다.
	// 종료 유예와 합쳐 VM의 강제 종료 한도(180초)보다 짧아야 한다.
	closeTimeout = api.RequestTimeout + 5*time.Second
	// idleTimeout은 쉬는 연결을 닫기까지의 시간이다. GCP 로드 밸런서(600초)가 먼저 닫아야, 서버가 닫는 순간에 보낸 요청이 실패하지 않는다.
	idleTimeout = 620 * time.Second
)

// readTimeout은 헤더와 본문을 합친 시간이다. 웹훅은 서명 검사 전에 본문을 최대 25 MiB까지 읽는다.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 20 * time.Second
)

// newHTTPServer는 handler를 listenAddr에서 받는 서버를 만든다. errorLog는 net/http의 오류를 받는다.
func newHTTPServer(listenAddr string, handler http.Handler, errorLog *log.Logger) *http.Server {
	return &http.Server{
		Addr:              listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      time.Minute,
		IdleTimeout:       idleTimeout,
		ErrorLog:          errorLog,
	}
}

// listen은 addr에서 연결을 받기 시작한다. 포트가 0이면 OS가 고른다.
// addrFile이 있으면 연결을 받기 시작한 뒤 실제 주소를 그 파일에 쓴다.
func listen(addr, addrFile string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if addrFile == "" {
		return ln, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(addrFile), filepath.Base(addrFile)+".*")
	if err == nil {
		_, err = tmp.WriteString(ln.Addr().String())
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), addrFile) // #nosec G703 -- 경로는 서버를 띄우는 쪽이 설정으로 정한다.
		}
		if err != nil {
			_ = os.Remove(tmp.Name()) // #nosec G703 -- 위에서 만든 임시 파일이다.
		}
	}
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("write LIFTOFF_LISTEN_ADDR_FILE: %w", err)
	}
	return ln, nil
}

func operatorToken(getenv func(string) string) (string, error) {
	return requiredToken(getenv, "LIFTOFF_OPERATOR_TOKEN")
}

// requiredToken은 필수인 토큰을 읽는다. 없거나, 앞뒤 공백이나 제어 문자가 있어 헤더로 보낼 수 없으면 오류다.
// 오류에는 값을 넣지 않는다.
func requiredToken(getenv func(string) string, key string) (string, error) {
	v := getenv(key)
	if v == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	if strings.TrimSpace(v) != v {
		return "", fmt.Errorf("%s must not have leading or trailing whitespace", key)
	}
	if strings.IndexFunc(v, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%s must not contain control characters", key)
	}
	return v, nil
}

// optionalToken은 비어 있어도 되는 값을 requiredToken과 같은 규칙으로 확인한다.
func optionalToken(getenv func(string) string, key string) (string, error) {
	if getenv(key) == "" {
		return "", nil
	}
	return requiredToken(getenv, key)
}

// clientIPHeader는 요청 로그의 IP를 읽을 헤더 이름(LIFTOFF_CLIENT_IP_HEADER)을 읽는다. 비어 있으면 쓰지 않는다.
func clientIPHeader(getenv func(string) string) (string, error) {
	v := getenv("LIFTOFF_CLIENT_IP_HEADER")
	for i := 0; i < len(v); i++ {
		if !isTokenChar(v[i]) {
			return "", errors.New("LIFTOFF_CLIENT_IP_HEADER must be an HTTP header name")
		}
	}
	return v, nil
}

// isTokenChar는 HTTP 헤더 이름(RFC 9110 token)에 쓸 수 있는 문자인지 본다.
func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// appDomain은 앱 호스트에 붙일 도메인(LIFTOFF_APP_DOMAIN)을 읽는다. 비어 있으면 기본값을 쓴다.
func appDomain(getenv func(string) string) (string, error) {
	v := getenv("LIFTOFF_APP_DOMAIN")
	if v == "" {
		return "", nil
	}
	const maxDomainLen = 253 - api.MaxAppNameLen - 1
	if len(v) > maxDomainLen {
		return "", fmt.Errorf("LIFTOFF_APP_DOMAIN %q must be at most %d characters", v, maxDomainLen)
	}
	labels := strings.Split(v, ".")
	for i, label := range labels {
		if len(label) > 63 || !dnsLabel.MatchString(label) ||
			(i == len(labels)-1 && strings.Trim(label, "0123456789") == "") {
			return "", fmt.Errorf("LIFTOFF_APP_DOMAIN %q must be a lowercase DNS name without a trailing dot", v)
		}
	}
	return v, nil
}

// limits는 동시 작업 상한과 이미지 보관 설정이다.
type limits struct {
	maxDeployments int
	maxMaintenance int
	imageRetain    int
	pruneInterval  time.Duration
}

// timings는 작업 차례와 점검, 종료에 쓰는 시간 설정이다.
type timings struct {
	lease, commandSilence, checkInterval, grace time.Duration
}

// newRunner는 서버가 돌리는 Runner를 만든다. 보고를 처리하는 q에도 같은 점검 설정을 넣는다.
func newRunner(q *queue.Queue, gate remote.Gate, logger *slog.Logger, domain string, l limits, t timings) *remote.Runner {
	runner := &remote.Runner{
		Gate:         gate,
		RestartRetry: q.RestartRetry,
		Queue:        q, Log: logger.With("component", "runner"),
		AppDomain:      domain,
		RestartEnabled: os.Getenv("LIFTOFF_CONTAINER_RESTART_ENABLED") == "true",
		MaxDeployments: l.maxDeployments, MaxMaintenance: l.maxMaintenance, ImageRetain: l.imageRetain,
		CheckInterval: t.checkInterval, Grace: t.grace,
	}
	q.CheckInterval, q.RestartEnabled = runner.CheckInterval, runner.RestartEnabled
	return runner
}

// readLimits는 동시 작업 상한과 이미지 보관 설정을 읽는다. DB에 연결하기 전에 불러 잘못된 값이면 바로 끝낸다.
func readLimits() (limits, error) {
	var (
		l   limits
		err error
	)
	if l.maxDeployments, err = envInt("LIFTOFF_MAX_DEPLOYMENTS", remote.DefaultMaxDeployments, 1); err != nil {
		return l, err
	}
	if l.maxMaintenance, err = envInt("LIFTOFF_MAX_MAINTENANCE", remote.DefaultMaxMaintenance, 1); err != nil {
		return l, err
	}
	if l.imageRetain, err = envInt("LIFTOFF_IMAGE_RETAIN", remote.DefaultImageRetain, 0); err != nil {
		return l, err
	}
	if l.pruneInterval, err = envDuration("LIFTOFF_IMAGE_PRUNE_INTERVAL", queue.DefaultPruneInterval, time.Second); err != nil {
		return l, err
	}
	return l, nil
}

// readTimings는 시간 설정을 읽는다. 스키마를 바꾸고 나서 멈추지 않게 readLimits처럼 DB에 연결하기 전에 부른다.
func readTimings() (timings, error) {
	var t timings
	for _, setting := range []struct {
		key   string
		def   time.Duration
		value *time.Duration
	}{
		{"LIFTOFF_LEASE", queue.DefaultLease, &t.lease},
		{"LIFTOFF_COMMAND_SILENCE", queue.DefaultCommandSilence, &t.commandSilence},
		{"LIFTOFF_PROXY_CHECK_INTERVAL", remote.DefaultCheckInterval, &t.checkInterval},
		{"LIFTOFF_SHUTDOWN_GRACE", remote.DefaultGrace, &t.grace},
	} {
		var err error
		if *setting.value, err = envDuration(setting.key, setting.def, time.Second); err != nil {
			return t, err
		}
	}
	return t, nil
}

// envInt는 환경 변수의 정수를 읽는다. 없으면 def를 돌려주고, 정수가 아니거나 min보다 작으면 오류다.
func envInt(key string, def, min int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min {
		return 0, fmt.Errorf("%s must be an integer of at least %d", key, min)
	}
	return n, nil
}

// envDuration은 환경 변수의 시간을 읽는다. 없으면 def를 돌려주고, min보다 작으면 오류다.
func envDuration(key string, def, min time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < min {
		return 0, fmt.Errorf("%s must be a duration of at least %s", key, min)
	}
	return d, nil
}
