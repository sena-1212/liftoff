package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/dockerrt"
)

func TestRunRejectsInvalidLimits(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"LIFTOFF_MAX_COMMANDS", "0"},
		{"LIFTOFF_MAX_COMMANDS", "many"},
		{"LIFTOFF_MAX_BUILDS", "-1"},
		{"LIFTOFF_MAX_BUILDS", "9"},
		{"LIFTOFF_APP_MEMORY", "0m"},
		{"LIFTOFF_APP_MEMORY", "-1m"},
		{"LIFTOFF_APP_MEMORY", "1000000p"},
		{"LIFTOFF_APP_CPUS", "0"},
		{"LIFTOFF_APP_CPUS", "-1"},
		{"LIFTOFF_APP_CPUS", "NaN"},
		{"LIFTOFF_APP_CPUS", "+Inf"},
		{"LIFTOFF_APP_CPUS", "0.0000000001"},
		{"LIFTOFF_APP_CPUS", "9223372036.854776"},
		{"LIFTOFF_APP_PIDS", "0"},
		{"LIFTOFF_APP_PIDS", "-1"},
		{"LIFTOFF_APP_PIDS", "9223372036854775808"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Setenv("LIFTOFF_SERVER_URL", "http://127.0.0.1:1")
			// 검증을 통과했다면 잘못된 Docker 주소에서 멈춰 폴링을 시작하지 않는다.
			t.Setenv("DOCKER_HOST", "invalid")
			t.Setenv("LIFTOFF_MAX_COMMANDS", "8")
			t.Setenv("LIFTOFF_MAX_BUILDS", "2")
			t.Setenv("LIFTOFF_APP_MEMORY", "")
			t.Setenv("LIFTOFF_APP_CPUS", "")
			t.Setenv("LIFTOFF_APP_PIDS", "")
			t.Setenv(tc.key, tc.value)
			err := run(slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("run() = %v, want an error for %s", err, tc.key)
			}
		})
	}
}

func TestAppLimits(t *testing.T) {
	t.Setenv("LIFTOFF_APP_MEMORY", "")
	t.Setenv("LIFTOFF_APP_CPUS", "")
	t.Setenv("LIFTOFF_APP_PIDS", "")
	if got, err := appLimits(); err != nil || got != (dockerrt.Limits{Memory: 512 << 20, NanoCPUs: 1e9, Pids: 512}) {
		t.Fatalf("default appLimits() = %+v, %v", got, err)
	}
	t.Setenv("LIFTOFF_APP_MEMORY", "1.5g")
	t.Setenv("LIFTOFF_APP_CPUS", "0.75")
	t.Setenv("LIFTOFF_APP_PIDS", "128")
	if got, err := appLimits(); err != nil || got != (dockerrt.Limits{Memory: 1536 << 20, NanoCPUs: 750_000_000, Pids: 128}) {
		t.Fatalf("configured appLimits() = %+v, %v", got, err)
	}
}
