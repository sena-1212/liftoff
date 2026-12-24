package kamalproxy_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/kamalproxy"
)

type dockerExec struct {
	output string
	exit   int
}

// Docker exec의 생성, TTY 연결 전환, 종료 상태 조회를 실제 클라이언트로 거친다.
func proxyDriver(t *testing.T, inspect string, results []string, list string) *kamalproxy.Driver {
	t.Helper()
	var mu sync.Mutex
	execs := map[string]dockerExec{}
	instance := "old"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/v1.53")
		w.Header().Set("Content-Type", "application/json")
		switch path {
		case "/containers/proxy/exec":
			var req struct{ Cmd []string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Cmd) < 3 {
				t.Errorf("exec: %v %v", req, err)
				w.WriteHeader(400)
				return
			}
			var reply dockerExec
			switch {
			case req.Cmd[0] == "kamal-proxy":
				reply.output = list
			case strings.Contains(req.Cmd[2], ".rc"):
				if len(results) == 0 || results[0] == "" {
					reply.exit = 3
				} else {
					reply.output = results[0]
				}
				if len(results) > 0 {
					results = results[1:]
				}
			case strings.Contains(req.Cmd[2], ".proxy"):
				reply.output = "old\r\n"
				instance = "now" // 호출 기록을 읽는 동안 프록시가 교체된다.
			default:
				reply.output = instance + "\r\n"
			}
			id := fmt.Sprint(len(execs) + 1)
			execs[id] = reply
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"Id":%q}`, id)
		case "/exec/switch/json":
			if inspect == "missing" {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"message":"missing"}`)
				return
			}
			if inspect == "error" {
				w.WriteHeader(500)
				fmt.Fprint(w, `{"message":"unavailable"}`)
				return
			}
			fmt.Fprint(w, inspect)
		default:
			parts := strings.Split(path, "/")
			if len(parts) != 4 || parts[1] != "exec" {
				t.Errorf("unexpected Docker request %s", path)
				w.WriteHeader(400)
				return
			}
			ex, ok := execs[parts[2]]
			if !ok {
				t.Errorf("unknown exec %s", path)
				w.WriteHeader(404)
				return
			}
			switch parts[3] {
			case "start":
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
					return
				}
				conn, rw, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n%s", ex.output)
				if err := rw.Flush(); err != nil {
					t.Error(err)
				}
			case "json":
				fmt.Fprintf(w, `{"Running":false,"ExitCode":%d}`, ex.exit)
			default:
				t.Errorf("unexpected path %s", path)
				w.WriteHeader(400)
			}
		}
	}))
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithAPIVersion("1.53"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return kamalproxy.New(cli, "proxy")
}

func TestObserve(t *testing.T) {
	const ended = `{"Pid":42,"Running":false}`
	const targets = `{"app":{"targets":["a:80","b:81"]}}`
	for _, tc := range []struct {
		name, inspect string
		results       []string
		want          deploy.CallState
	}{
		{"result survives exec removal", "error", []string{"0\r\n---\r\n"}, deploy.CallSucceeded},
		{"health rejected", "error", []string{"1\n---\nError: target failed to become healthy"}, deploy.CallRejected},
		{"socket unavailable", "error", []string{"1\n---\nError: dial unix /proxy: connection refused"}, deploy.CallRejected},
		{"CLI killed", "error", []string{"137\n---\nKilled"}, deploy.CallLost},
		{"running", `{"Running":true}`, nil, deploy.CallRunning},
		{"prepared", `{"Pid":0}`, nil, deploy.CallNotStarted},
		{"missing", "missing", nil, deploy.CallMissing},
		{"ended without result", ended, nil, deploy.CallLost},
		{"result during inspect", ended, []string{"", "0\n---\n"}, deploy.CallSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := proxyDriver(t, tc.inspect, tc.results, targets)
			obs, err := d.Observe(t.Context(), "call", "switch", "app")
			if err != nil || (obs.Code == deploy.HealthFailed) != (tc.name == "health rejected") || obs.Call != tc.want || obs.ProxyInstance != "now" || obs.CallProxy != "old" || !obs.TargetKnown || !slices.Equal(obs.Targets, []string{"a", "b"}) {
				t.Fatalf("Observe = %+v, %v, want %s and both targets", obs, err, tc.want)
			}
		})
	}
	for _, list := range []string{"{}", "invalid"} {
		d := proxyDriver(t, "missing", nil, list)
		obs, err := d.Observe(t.Context(), "call", "switch", "app")
		if err != nil || obs.TargetKnown != (list == "{}") || len(obs.Targets) != 0 {
			t.Fatalf("list %q: %+v, %v", list, obs, err)
		}
	}
	d := proxyDriver(t, "error", nil, targets)
	if _, err := d.Observe(t.Context(), "call", "switch", "app"); err == nil {
		t.Fatal("inspect failure was ignored")
	}
}

// 결과 파일의 종료 코드와 출력으로 호출의 상태를 정한다. 문구와 종료 코드는 고정한 kamal-proxy 이미지에서 실제로
// 나온 값이다(test/e2e/proxyfacts_test.go).
func TestObserveClassifiesResult(t *testing.T) {
	for _, tt := range []struct {
		name       string
		rc, output string
		want       deploy.CallState
		wantReason string
		wantCode   deploy.ReasonCode // 비어 있으면 거절이어도 다시 하면 될 수 있다
	}{
		{"success", "0", "", deploy.CallSucceeded, "", ""},
		{"health check failed", "1", "Error: target failed to become healthy within configured timeout (3s)",
			deploy.CallRejected, "target failed to become healthy within configured timeout (3s)", deploy.HealthFailed},
		{"socket unreachable", "1", "Error: dial unix /nonexistent.sock: connect: no such file or directory",
			deploy.CallRejected, "dial unix /nonexistent.sock: connect: no such file or directory", ""},
		// CLI만 죽으면 셸이 137과 "Killed"를 남긴다. 프록시 안의 전환은 계속되므로 거절이 아니다.
		{"cli killed", "137", "Killed", deploy.CallLost, "", ""},
		{"cli terminated", "143", "Terminated", deploy.CallLost, "", ""},
		{"connection cut mid-call", "1", "Error: unexpected EOF", deploy.CallLost, "", ""},
		// 프록시는 대상을 바꾸기 전에 설정 충돌을 거절하므로 확정된 실패다.
		{"settings conflict", "1", "Error: host settings conflict with another service",
			deploy.CallRejected, "host settings conflict with another service", deploy.Liftoff},
		{"other proxy error", "1", "Error: service not found", deploy.CallLost, "", ""},
		{"exit 1 without output", "1", "", deploy.CallLost, "", ""},
		{"empty result", "", "", deploy.CallLost, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := proxyDriver(t, "error", []string{tt.rc + "\n---\n" + tt.output}, "{}")
			obs, err := d.Observe(t.Context(), "call", "switch", "app")
			if err != nil || obs.Call != tt.want || obs.Reason != tt.wantReason || obs.Code != tt.wantCode {
				t.Fatalf("result %q %q: call = %q, reason = %q, code = %q, %v; want %q, %q, %q", tt.rc, tt.output, obs.Call, obs.Reason, obs.Code, err, tt.want, tt.wantReason, tt.wantCode)
			}
		})
	}
}
