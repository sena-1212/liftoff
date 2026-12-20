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

	"github.com/sena-1212/liftoff/internal/kamalproxy"
)

// removeProxy는 서비스 목록을 가진 프록시다. `kamal-proxy remove`는 실제 프록시처럼 있는 서비스는 지우고 0으로, 없는
// 서비스는 "Error: service not found"와 1로 끝난다(고정한 kamal-proxy 이미지에서 확인한 값). stuck이면 지우지 못하고
// 1로 끝난다. 받은 명령을 차례로 적는다.
type removeProxy struct {
	mu       sync.Mutex
	services map[string][]string
	stuck    bool
	listFail bool
	commands [][]string
}

func (p *removeProxy) driver(t *testing.T) *kamalproxy.Driver {
	t.Helper()
	execs := map[string]struct {
		output string
		exit   int
	}{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/v1.53")
		w.Header().Set("Content-Type", "application/json")
		parts := strings.Split(path, "/")
		switch {
		case path == "/containers/proxy/exec":
			var req struct{ Cmd []string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			p.commands = append(p.commands, req.Cmd)
			reply := execs[""]
			switch {
			case slices.Equal(req.Cmd, []string{"kamal-proxy", "list", "--json"}):
				if p.listFail {
					reply.output, reply.exit = "Error: dial unix: connection refused\r\n", 1
					break
				}
				listed := map[string]map[string][]string{}
				for name, targets := range p.services {
					listed[name] = map[string][]string{"targets": targets}
				}
				out, _ := json.Marshal(listed)
				reply.output = string(out)
			case len(req.Cmd) == 3 && req.Cmd[0] == "kamal-proxy" && req.Cmd[1] == "remove":
				if _, ok := p.services[req.Cmd[2]]; !ok {
					reply.output, reply.exit = "Error: service not found\r\n", 1
				} else if p.stuck {
					reply.output, reply.exit = "Error: unexpected EOF\r\n", 1
				} else {
					delete(p.services, req.Cmd[2])
				}
			default:
				t.Errorf("unexpected command %q", req.Cmd)
			}
			id := fmt.Sprint(len(execs) + 1)
			execs[id] = reply
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"Id":%q}`, id)
		case len(parts) == 4 && parts[1] == "exec" && parts[3] == "start":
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
			fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n%s", execs[parts[2]].output)
			if err := rw.Flush(); err != nil {
				t.Error(err)
			}
		case len(parts) == 4 && parts[1] == "exec" && parts[3] == "json":
			fmt.Fprintf(w, `{"Running":false,"ExitCode":%d}`, execs[parts[2]].exit)
		default:
			t.Errorf("unexpected Docker request %s", path)
			w.WriteHeader(http.StatusBadRequest)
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

// Remove는 그 앱의 서비스만 지우고, 이미 없는 서비스는 지운 것으로 본다. 지우지 못했으면(서비스가 남았거나 남았는지 읽지
// 못하면) 오류다.
func TestRemove(t *testing.T) {
	ctx := t.Context()
	proxy := &removeProxy{services: map[string][]string{"blog": {"liftoff-blog-2:80"}, "shop": {"liftoff-shop-3:80"}}}
	d := proxy.driver(t)

	if err := d.Remove(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if got, err := d.Targets(ctx, "blog"); err != nil || len(got) != 0 {
		t.Fatalf("targets of the removed app = %v, %v", got, err)
	}
	if got, err := d.Targets(ctx, "shop"); err != nil || !slices.Equal(got, []string{"liftoff-shop-3"}) {
		t.Fatalf("targets of the other app = %v, %v", got, err)
	}
	if !slices.Equal(proxy.commands[0], []string{"kamal-proxy", "remove", "blog"}) {
		t.Fatalf("command = %q", proxy.commands[0])
	}

	// 다시 지워도(프록시는 "service not found"로 답한다) 성공이다.
	if err := d.Remove(ctx, "blog"); err != nil {
		t.Fatalf("removing a missing service = %v, want success", err)
	}

	proxy.stuck = true
	if err := d.Remove(ctx, "shop"); err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Fatalf("remove that left the service = %v, want the proxy's error", err)
	}
	proxy.stuck, proxy.listFail = false, true
	if err := d.Remove(ctx, "blog"); err == nil {
		t.Fatal("remove failed and the services could not be listed, but it was reported as removed")
	}
}
