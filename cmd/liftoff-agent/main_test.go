package main

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/dockerrt"
)

func TestRunRejectsInvalidLimits(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"LIFTOFF_MAX_COMMANDS", "0"},
		{"LIFTOFF_COMMAND_SILENCE", "0s"},
		{"LIFTOFF_MAX_COMMANDS", "many"},
		{"LIFTOFF_MAX_BUILDS", "-1"},
		{"LIFTOFF_MAX_BUILDS", "9"},
		{"LIFTOFF_APP_MEMORY", "0m"},
		{"LIFTOFF_APP_MEMORY", "-1m"},
		{"LIFTOFF_APP_MEMORY", "6291455"},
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
			t.Setenv("LIFTOFF_COMMAND_SILENCE", "")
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
	t.Setenv("LIFTOFF_APP_MEMORY", "6m")
	if got, err := appLimits(); err != nil || got.Memory != 6<<20 {
		t.Fatalf("appLimits() at minimum memory = %+v, %v", got, err)
	}
}

func TestWarnDockerCPUCapacity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		nanoCPUs int64
		want     string
	}{
		{"at capacity", http.StatusOK, 2e9, ""},
		{"over capacity", http.StatusOK, 2_500_000_000, "LIFTOFF_APP_CPUS exceeds Docker CPU count"},
		{"info unavailable", http.StatusServiceUnavailable, 2e9, "could not read Docker CPU count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/v1.53/info" {
					t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					fmt.Fprint(w, `{"NCPU":2}`)
				} else {
					fmt.Fprint(w, `{"message":"daemon unavailable"}`)
				}
			}))
			defer server.Close()
			cli, err := client.New(client.WithHost(server.URL), client.WithAPIVersion("1.53"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			var logs bytes.Buffer
			warnDockerCPUCapacity(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), cli, tc.nanoCPUs)
			if tc.want == "" {
				if logs.Len() != 0 {
					t.Fatalf("unexpected logs: %s", &logs)
				}
			} else if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), tc.want) {
				t.Fatalf("logs = %q, want warning %q", &logs, tc.want)
			}
		})
	}
}
