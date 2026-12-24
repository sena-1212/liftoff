package dockerrt

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 컨테이너를 멈출 때 기다리는 시간은 요청이 정한 값이고, 정하지 않았으면 Docker의 기본값(10초)이다.
// 일시 정지된 컨테이너는 멈추지 않고 바로 지운다. 처음 조회한 ID로 멈추고 지워, 그사이 같은 이름으로 새로 띄운 컨테이너는 건드리지 않는다.
func TestRemoveUsesTheRequestedStopTimeout(t *testing.T) {
	tests := []struct {
		name     string
		opts     []deploy.RemoveOption
		paused   bool
		wantStop string // 멈춤 요청의 t 값. 멈추지 않으면 빈 값
	}{
		{"default", nil, false, "10"},
		{"zero means the default", []deploy.RemoveOption{deploy.WithStopTimeout(0)}, false, "10"},
		{"requested", []deploy.RemoveOption{deploy.WithStopTimeout(45 * time.Second)}, false, "45"},
		{"partial seconds round up", []deploy.RemoveOption{deploy.WithStopTimeout(1500 * time.Millisecond)}, false, "2"},
		{"paused container is not stopped", []deploy.RemoveOption{deploy.WithStopTimeout(45 * time.Second)}, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stopped, removed := "", false
			cli := dockerAPI(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "GET /containers/blog-1/json":
					fmt.Fprintf(w, `{"Id":"x","State":{"Paused":%t}}`, tt.paused)
				case "POST /containers/x/stop":
					stopped = "t=" + req.URL.Query().Get("t")
					w.WriteHeader(http.StatusNoContent)
				case "DELETE /containers/x":
					removed = true
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected Docker call %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			r := NewRuntime(cli, "proxy", Limits{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := r.Remove(t.Context(), "blog-1", tt.opts...); err != nil {
				t.Fatal(err)
			}
			want := ""
			if tt.wantStop != "" {
				want = "t=" + tt.wantStop
			}
			if stopped != want || !removed {
				t.Fatalf("stop request %q (want %q), removed = %t", stopped, want, removed)
			}
		})
	}
}
