package kamalproxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 문구와 종료 코드는 고정한 kamal-proxy 이미지에서 실제로 나온 값이다(test/e2e/proxyfacts_test.go).
func TestClassifyResult(t *testing.T) {
	tests := []struct {
		name       string
		rc, output string
		want       deploy.CallState
		wantReason string
	}{
		{"success", "0", "", deploy.CallSucceeded, ""},
		{"health check failed", "1", "Error: target failed to become healthy within configured timeout (3s)",
			deploy.CallRejected, "target failed to become healthy within configured timeout (3s)"},
		{"socket unreachable", "1", "Error: dial unix /nonexistent.sock: connect: no such file or directory",
			deploy.CallRejected, "dial unix /nonexistent.sock: connect: no such file or directory"},
		// CLI만 죽으면 셸이 137과 "Killed"를 남긴다. 프록시 안의 전환은 계속되므로 거절이 아니다.
		{"cli killed", "137", "Killed", deploy.CallLost, ""},
		{"cli terminated", "143", "Terminated", deploy.CallLost, ""},
		{"connection cut mid-call", "1", "Error: unexpected EOF", deploy.CallLost, ""},
		{"other proxy error", "1", "Error: host settings conflict with another service", deploy.CallLost, ""},
		{"exit 1 without output", "1", "", deploy.CallLost, ""},
		{"empty result", "", "", deploy.CallLost, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := classifyResult(tt.rc, tt.output)
			if got != tt.want || reason != tt.wantReason {
				t.Fatalf("classifyResult(%q, %q) = %q, %q, want %q, %q", tt.rc, tt.output, got, reason, tt.want, tt.wantReason)
			}
		})
	}
}

// 헬스체크 대기는 전환 요청이 정한 값을 쓰고, 정하지 않았으면 Driver의 값(기본 30초)을 쓴다.
func TestPrepareSwitchDeployTimeout(t *testing.T) {
	tests := []struct {
		name    string
		request time.Duration
		want    string
	}{
		{"not set in the request", 0, "30s"},
		{"set in the request", 2 * time.Minute, "2m0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var created struct{ Cmd []string }
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if !strings.HasSuffix(r.URL.Path, "/containers/kamal-proxy/exec") {
					t.Errorf("unexpected Docker call %s %s", r.Method, r.URL.Path)
				}
				_ = json.NewDecoder(r.Body).Decode(&created)
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"Id":"exec-1"}`)
			}))
			defer server.Close()
			cli, err := client.New(client.WithHost(server.URL), client.WithAPIVersion("1.53"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()

			d := New(cli, "kamal-proxy")
			handle, err := d.PrepareSwitch(t.Context(), "call-1", deploy.SwitchRequest{
				AppName: "blog", Containers: []string{"liftoff-blog-1"}, Port: 80, Host: "blog.localhost", HealthPath: "/up", DeployTimeout: tt.request,
			})
			if err != nil || handle != "exec-1" {
				t.Fatalf("PrepareSwitch = %q, %v", handle, err)
			}
			i := slices.Index(created.Cmd, "--deploy-timeout")
			if i < 0 || i+1 >= len(created.Cmd) || created.Cmd[i+1] != tt.want {
				t.Fatalf("command = %v, want --deploy-timeout %s", created.Cmd, tt.want)
			}
		})
	}
}

// 대상은 컨테이너마다 --target으로 넣는다. 하나면 대상을 하나만 다루던 때와 같은 명령이다.
func TestPrepareSwitchTargets(t *testing.T) {
	tests := []struct {
		name       string
		containers []string
		want       []string
	}{
		{"one", []string{"liftoff-blog-1"}, []string{"--target", "liftoff-blog-1:80"}},
		{"two", []string{"liftoff-blog-1", "liftoff-blog-2"}, []string{"--target", "liftoff-blog-1:80", "--target", "liftoff-blog-2:80"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var created struct{ Cmd []string }
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewDecoder(r.Body).Decode(&created)
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"Id":"exec-1"}`)
			}))
			defer server.Close()
			cli, err := client.New(client.WithHost(server.URL), client.WithAPIVersion("1.53"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()

			if _, err := New(cli, "kamal-proxy").PrepareSwitch(t.Context(), "call-1", deploy.SwitchRequest{
				AppName: "blog", Containers: tt.containers, Port: 80, Host: "blog.localhost", HealthPath: "/up",
			}); err != nil {
				t.Fatal(err)
			}
			want := slices.Concat([]string{"sh", "-c", deployScript, "sh", "call-1", "blog"}, tt.want,
				[]string{"--host", "blog.localhost", "--health-check-path", "/up", "--deploy-timeout", "30s", "--drain-timeout", "30s"})
			if !slices.Equal(created.Cmd, want) {
				t.Fatalf("command = %q, want %q", created.Cmd, want)
			}
		})
	}
}
