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
