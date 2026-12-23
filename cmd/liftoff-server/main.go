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
	// 표준 log 패키지로 남기는 줄(라이브러리 등)도 같은 형식으로 나간다.
	slog.SetDefault(logger)
	if err := run(logger); err != nil {
		logger.Error("liftoff-server stopped", "error", err)
		os.Exit(1)
	}
}

// runCommand는 관리용 하위 명령을 실행한다.
//
//	liftoff-server machine add <이름>   머신을 만들고(이미 있으면 토큰만 바꾸고) 에이전트 토큰을 출력한다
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
	// 토큰은 해시만 저장되므로 지금만 볼 수 있다. 에이전트의 LIFTOFF_AGENT_TOKEN으로 준다.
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

	// 앱마다 작업 차례를 잡아 배포 기록을 실행하고, 중단된 작업을 확정하고, 프록시를 점검한다.
	// 서버 프로세스마다 다른 ID를 쓴다. 앱의 작업 차례를 누가 잡았는지 구별한다.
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
	if q.Lease, err = envDuration("LIFTOFF_LEASE", q.Lease, time.Second); err != nil {
		return err
	}
	if q.CommandSilence, err = envDuration("LIFTOFF_COMMAND_SILENCE", q.CommandSilence, time.Second); err != nil {
		return err
	}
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
	runner, err := newRunner(q, access, logger, domain, limits)
	if err != nil {
		return err
	}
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
	// 새 작업은 가져가지 않는다. 진행 중인 작업이 결과를 기록할 수 있게, 에이전트가 쓰는 API는 그동안 열어 둔다.
	logger.Info("shutting down; waiting for the work in progress", "limit", runner.Grace)
	workers.Wait()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// logHelperSum은 서버 이미지(Dockerfile)에 든 빌드 로그 처리기의 SHA-256(16진수)이다. 처리기 이미지는 이 값을 태그로
// 게시한다(main-ci). 서버마다 자기 버전의 처리기를 가리키므로 출시 중 버전이 섞여도 빌드 스크립트와 처리기가 맞는다.
const logHelperSum = "/usr/local/lib/liftoff/liftoff-buildlog.sha256"

func awsBuilder(ctx context.Context, log *slog.Logger) (*awsbuild.Builder, error) {
	switch os.Getenv("LIFTOFF_BUILDER") {
	case "":
		return nil, nil
	case "aws":
		timeout, err := envDuration("LIFTOFF_BUILD_TIMEOUT", awsbuild.DefaultBuildTimeout, time.Second)
		if err != nil {
			return nil, err
		}
		var helper logship.Helper
		if os.Getenv("LIFTOFF_PUBLIC_URL") == "" {
			log.Warn("LIFTOFF_PUBLIC_URL is not set; CodeBuild builds run without logs and cannot fetch private repositories")
		} else {
			// 처리기 이미지 저장소나 해시가 없으면(로컬 실행 등) CodeBuild는 로그 없이 빌드한다.
			sum, err := os.ReadFile(logHelperSum)
			if err == nil {
				helper, err = logship.NewHelper(os.Getenv("LIFTOFF_AWS_BUILD_LOG_HELPER_REPOSITORY"), string(sum))
			}
			if err != nil {
				log.Warn("CodeBuild builds run without logs; no build log helper image", "error", err)
			}
		}
		return awsbuild.New(ctx, os.Getenv("AWS_REGION"), os.Getenv("LIFTOFF_AWS_BUILD_PROJECT"),
			os.Getenv("LIFTOFF_AWS_APP_REGISTRY"), timeout, log, awsbuild.WithPublicURL(os.Getenv("LIFTOFF_PUBLIC_URL")),
			awsbuild.WithLogHelper(helper))
	default:
		return nil, errors.New("LIFTOFF_BUILDER must be empty or aws")
	}
}

// 요청을 읽는 시간 상한이다. readTimeout은 헤더와 본문을 합친 값이며, 웹훅이 서명 검사 전에 본문을 최대 25 MiB까지
// 읽으므로 느리게 보내는 연결을 끊는다. keep-alive 대기는 IdleTimeout이 없어 readTimeout을 따른다.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 20 * time.Second
)

// newHTTPServer는 handler를 listenAddr에서 받는 서버를 만든다. errorLog는 net/http가 스스로 남기는
// 오류(핸들러의 panic, 잘못된 연결)를 받는다.
func newHTTPServer(listenAddr string, handler http.Handler, errorLog *log.Logger) *http.Server {
	return &http.Server{
		Addr:              listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      time.Minute, // 요청 처리 후 응답을 보낼 여유를 둔다.
		ErrorLog:          errorLog,
	}
}

// listen은 addr에서 연결을 받기 시작한다. addr의 포트가 0이면 OS가 빈 포트를 고른다.
// addrFile이 있으면 실제로 받는 주소(host:port)를 그 파일에 쓴다. 다른 이름으로 쓴 뒤 바꿔 달아
// 읽는 쪽이 덜 쓴 내용을 보지 않는다. 파일이 생기면 그 주소로 연결을 받고 있다는 뜻이다.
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

// operatorToken은 토큰 API가 받는 운영 토큰(LIFTOFF_OPERATOR_TOKEN)을 읽는다.
func operatorToken(getenv func(string) string) (string, error) {
	return requiredToken(getenv, "LIFTOFF_OPERATOR_TOKEN")
}

// requiredToken은 필수인 토큰이나 비밀값을 읽는다. 없거나 비었거나 앞뒤에 공백·개행이 있거나
// 제어 문자(CR·LF·탭 등)가 들어 있으면 오류다(HTTP 헤더로 보낼 수 없어 인증이 영원히 실패한다). 오류에는 값을 넣지 않는다(시작 실패 로그에 남지 않게).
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

// clientIPHeader는 요청 로그의 client_ip를 읽을 헤더 이름(LIFTOFF_CLIENT_IP_HEADER)을 읽는다. 비어 있으면
// 쓰지 않는다는 뜻이다. 값이 HTTP 헤더 이름(RFC 9110 token)으로 쓸 수 없으면 오류다. 오류에는 값을 넣지 않는다.
func clientIPHeader(getenv func(string) string) (string, error) {
	v := getenv("LIFTOFF_CLIENT_IP_HEADER")
	for i := 0; i < len(v); i++ {
		if !isTokenChar(v[i]) {
			return "", errors.New("LIFTOFF_CLIENT_IP_HEADER must be an HTTP header name")
		}
	}
	return v, nil
}

// isTokenChar는 c가 RFC 9110 token에 쓸 수 있는 문자(영문자, 숫자, !#$%&'*+-.^_`|~)인지 본다.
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

// newRunner는 서버가 돌리는 Runner를 만든다. 동시 작업 상한과 이미지 보관 개수는 l의 값이고, 점검 주기와 종료 유예는
// 환경 변수에서 읽는다.
func newRunner(q *queue.Queue, gate remote.Gate, logger *slog.Logger, domain string, l limits) (*remote.Runner, error) {
	runner := &remote.Runner{
		Gate:         gate,
		RestartRetry: q.RestartRetry,
		Queue:        q, Log: logger.With("component", "runner"),
		AppDomain:      domain,
		RestartEnabled: os.Getenv("LIFTOFF_CONTAINER_RESTART_ENABLED") == "true",
		MaxDeployments: l.maxDeployments, MaxMaintenance: l.maxMaintenance, ImageRetain: l.imageRetain,
	}
	var err error
	if runner.CheckInterval, err = envDuration("LIFTOFF_PROXY_CHECK_INTERVAL", remote.DefaultCheckInterval, time.Second); err != nil {
		return nil, err
	}
	if runner.Grace, err = envDuration("LIFTOFF_SHUTDOWN_GRACE", remote.DefaultGrace, time.Second); err != nil {
		return nil, err
	}
	return runner, nil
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
