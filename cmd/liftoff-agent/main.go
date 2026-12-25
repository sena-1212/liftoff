// liftoff-agent는 앱 컨테이너와 프록시가 있는 머신에서 서버의 명령을 실행한다.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/docker/go-units"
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
	// 라이브러리가 표준 log로 남기는 줄도 같은 형식으로 낸다.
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
	maxCommands, err := envPositiveInt("LIFTOFF_MAX_COMMANDS", agent.DefaultMaxCommands)
	if err != nil {
		return err
	}
	maxBuilds, err := envPositiveInt("LIFTOFF_MAX_BUILDS", agent.DefaultMaxBuilds)
	if err != nil {
		return err
	}
	if maxBuilds > maxCommands {
		return errors.New("LIFTOFF_MAX_BUILDS must not exceed LIFTOFF_MAX_COMMANDS")
	}
	silence, err := envDuration("LIFTOFF_COMMAND_SILENCE", agent.DefaultCommandSilence)
	if err != nil {
		return err
	}
	reportInterval, err := envDuration("LIFTOFF_REPORT_INTERVAL", agent.DefaultReportInterval)
	if err != nil {
		return err
	}
	limits, err := appLimits()
	if err != nil {
		return err
	}
	proxyContainer := envOr("LIFTOFF_PROXY_CONTAINER", "kamal-proxy")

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
	token := os.Getenv("LIFTOFF_AGENT_TOKEN")
	builder := &dockerrt.Builder{SecretEnv: map[string]string{"LIFTOFF_AGENT_TOKEN": token}, Scope: serverURL}
	if builder.CloneTimeout, err = envDuration("LIFTOFF_CLONE_TIMEOUT", 0); err != nil {
		return err
	}
	if builder.BuildTimeout, err = envDuration("LIFTOFF_BUILD_TIMEOUT", 0); err != nil {
		return err
	}

	// 서버는 이 값이 바뀐 것으로 에이전트의 재시작을 안다.
	instance := make([]byte, 8)
	if _, err := rand.Read(instance); err != nil {
		return err
	}
	runtime := dockerrt.NewRuntime(cli, proxyContainer, limits, logger.With("component", "docker"))
	runtime.RegistryConfig = os.Getenv("LIFTOFF_REGISTRY_CONFIG")
	runtime.AllowPrivilegeEscalation = os.Getenv("LIFTOFF_APP_ALLOW_PRIVILEGE_ESCALATION") == "true"
	a := &agent.Agent{
		Server:         agent.NewHTTPServer(serverURL, token),
		BuildSecrets:   builder.Secrets(),
		Builder:        builder,
		Runtime:        runtime,
		Containers:     runtime,
		Freezer:        runtime,
		States:         runtime,
		Proxy:          proxy,
		ProxyNetworks:  runtime,
		ImagePruner:    runtime,
		Resources:      runtime,
		ImagePuller:    runtime,
		Apps:           runtime,
		ProxyTargets:   proxy,
		ReportInterval: reportInterval,
		CommandSilence: silence,
		MaxCommands:    maxCommands,
		MaxBuilds:      maxBuilds,
		InstanceID:     hex.EncodeToString(instance),
		Log:            logger.With("component", "agent"),
	}

	configureHolds(a, logger)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	warnDockerCPUCapacity(ctx, logger, cli, limits.NanoCPUs)
	if err := builder.RemoveIntermediateImages(ctx); err != nil {
		logger.Warn("could not remove intermediate images", "error", err)
	}
	logger.Info("liftoff-agent started", "server", serverURL, "instance", a.InstanceID, "proxy", proxyContainer,
		"max_commands", maxCommands, "max_builds", maxBuilds)
	a.Run(ctx)
	return nil
}

func appLimits() (dockerrt.Limits, error) {
	memory, err := units.RAMInBytes(envOr("LIFTOFF_APP_MEMORY", "512m"))
	// RAMInBytes가 넘치면 일부 플랫폼에서 MaxInt64가 된다.
	if err != nil || memory < 6*units.MiB || memory == math.MaxInt64 {
		return dockerrt.Limits{}, errors.New("LIFTOFF_APP_MEMORY must be a valid size of at least 6MiB (6291456 bytes)")
	}
	cpus, err := strconv.ParseFloat(envOr("LIFTOFF_APP_CPUS", "1"), 64)
	nanoCPUs := cpus * 1e9
	// float64의 2^63은 int64로 표현할 수 없다. NaN도 거른다.
	if err != nil || !(nanoCPUs >= 1 && nanoCPUs < float64(math.MaxInt64)) {
		return dockerrt.Limits{}, errors.New("LIFTOFF_APP_CPUS must be positive and fit in Docker's NanoCPUs")
	}
	pids, err := strconv.ParseInt(envOr("LIFTOFF_APP_PIDS", "512"), 10, 64)
	if err != nil || pids <= 0 {
		return dockerrt.Limits{}, errors.New("LIFTOFF_APP_PIDS must be a positive integer")
	}
	return dockerrt.Limits{Memory: memory, NanoCPUs: int64(nanoCPUs), Pids: pids}, nil
}

func warnDockerCPUCapacity(ctx context.Context, logger *slog.Logger, cli *client.Client, nanoCPUs int64) {
	// 데몬이 응답하지 않아도 시작이 오래 막히지 않게 한다.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		logger.Warn("could not read Docker CPU count", "error", err)
		return
	}
	if cpus := float64(nanoCPUs) / 1e9; cpus > float64(res.Info.NCPU) {
		logger.Warn("LIFTOFF_APP_CPUS exceeds Docker CPU count", "app_cpus", cpus, "docker_cpus", res.Info.NCPU)
	}
}

func envPositiveInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return n, nil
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
