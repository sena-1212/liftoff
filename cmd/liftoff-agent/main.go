// liftoff-agent는 앱 컨테이너와 프록시가 있는 머신에서 돌며 서버의 명령을 실행한다.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/dockerrt"
	"github.com/sena-1212/liftoff/internal/kamalproxy"
	"github.com/sena-1212/liftoff/internal/logging"
)

func main() {
	logger, err := logging.New(os.Stderr, os.Getenv("LIFTOFF_LOG_LEVEL"), os.Getenv("LIFTOFF_LOG_FORMAT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "liftoff-agent:", err)
		os.Exit(1)
	}
	// 표준 log 패키지로 남기는 줄(라이브러리 등)도 같은 형식으로 나간다.
	slog.SetDefault(logger)
	if err := run(logger); err != nil {
		logger.Error("liftoff-agent stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	serverURL := os.Getenv("LIFTOFF_SERVER_URL")
	if serverURL == "" {
		return errors.New("LIFTOFF_SERVER_URL is required")
	}
	network := envOr("LIFTOFF_DOCKER_NETWORK", "liftoff")
	proxyContainer := envOr("LIFTOFF_PROXY_CONTAINER", "kamal-proxy")

	// Docker 엔진의 위치는 DOCKER_HOST로 정한다.
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return fmt.Errorf("docker client: %w", err)
	}
	defer cli.Close()

	proxy := kamalproxy.New(cli, proxyContainer)
	if proxy.DeployTimeout, err = envDuration("LIFTOFF_DEPLOY_TIMEOUT", proxy.DeployTimeout); err != nil {
		return err
	}
	if proxy.DrainTimeout, err = envDuration("LIFTOFF_DRAIN_TIMEOUT", proxy.DrainTimeout); err != nil {
		return err
	}
	builder := &dockerrt.Builder{}
	if builder.CloneTimeout, err = envDuration("LIFTOFF_CLONE_TIMEOUT", 0); err != nil {
		return err
	}
	if builder.BuildTimeout, err = envDuration("LIFTOFF_BUILD_TIMEOUT", 0); err != nil {
		return err
	}

	// 인스턴스 ID는 프로세스마다 새로 만든다. 서버는 이 값이 바뀐 것으로 에이전트의 재시작을 안다.
	instance := make([]byte, 8)
	if _, err := rand.Read(instance); err != nil {
		return err
	}
	runtime := dockerrt.NewRuntime(cli, network)
	a := &agent.Agent{
		Server:     agent.NewHTTPServer(serverURL, os.Getenv("LIFTOFF_AGENT_TOKEN")),
		Builder:    builder,
		Runtime:    runtime,
		Containers: runtime,
		Freezer:    runtime,
		Proxy:      proxy,
		InstanceID: hex.EncodeToString(instance),
		Log:        logger.With("component", "agent"),
	}

	// 시험 전용: 이 폴더에 중단 지점 이름의 파일이 있는 동안 그 지점에서 멈춘다.
	if dir := os.Getenv("LIFTOFF_TEST_HOLD_DIR"); dir != "" {
		logger.Warn("test hold points are enabled: commands stop while a hold file exists", "dir", dir)
		a.Hold = func(ctx context.Context, point string) {
			for ctx.Err() == nil {
				if _, err := os.Stat(filepath.Join(dir, point)); err != nil {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger.Info("liftoff-agent started", "server", serverURL, "instance", a.InstanceID, "proxy", proxyContainer, "network", network)
	a.Run(ctx)
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 30s", key)
	}
	return d, nil
}
