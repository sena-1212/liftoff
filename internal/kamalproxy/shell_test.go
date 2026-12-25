package kamalproxy_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/kamalproxy"
)

// shellProxy는 프록시 컨테이너의 exec를 이 머신의 셸로 실제로 돌리는 가짜 Docker다. kamal-proxy만 시험용 명령이고,
// 결과 파일의 폴더(/tmp/liftoff)는 시험용 폴더로 바꿔 돌린다.
type shellProxy struct{ dir string }

const fakeKamalProxy = `#!/bin/sh
dir="$(dirname "$0")/.."
case "$1" in
list) cat "$dir/services" 2>/dev/null || echo '{}' ;;
deploy)
	printf '%s\n' "$@" > "$dir/args"
	if [ -e "$dir/unhealthy" ]; then echo 'Error: target failed to become healthy'; exit 1; fi
	app=$2
	targets=
	while [ $# -gt 0 ]; do
		if [ "$1" = --target ]; then targets="$targets${targets:+,}\"$2\""; fi
		shift
	done
	printf '{"%s":{"targets":[%s]}}' "$app" "$targets" > "$dir/services" ;;
*) exit 1 ;;
esac
`

func newShellProxy(t *testing.T) shellProxy {
	t.Helper()
	p := shellProxy{dir: t.TempDir()}
	if err := os.Mkdir(filepath.Join(p.dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	p.write(t, "bin/kamal-proxy", fakeKamalProxy)
	return p
}

func (p shellProxy) write(t *testing.T, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, name), []byte(contents), 0o700); err != nil {
		t.Fatal(err)
	}
}

// deployArgs는 전환 명령이 kamal-proxy에 넘긴 인자다.
func (p shellProxy) deployArgs(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (p shellProxy) run(cmd []string) (output []byte, exit int) {
	args := slices.Clone(cmd)
	for i := range args {
		args[i] = strings.ReplaceAll(args[i], "/tmp/liftoff", filepath.Join(p.dir, "results"))
	}
	bin := filepath.Join(p.dir, "bin")
	if args[0] == "kamal-proxy" {
		args[0] = filepath.Join(bin, args[0])
	}
	c := exec.Command(args[0], args[1:]...)
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, err := c.CombinedOutput()
	if err != nil {
		return output, c.ProcessState.ExitCode()
	}
	return output, 0
}

// driver는 이 가짜 Docker를 쓰는 Driver다. 분리해 실행한 exec는 끝나면 Docker가 지운 것으로 답해(404),
// 그 호출의 결과는 남긴 파일로만 알 수 있다.
func (p shellProxy) driver(t *testing.T) *kamalproxy.Driver {
	t.Helper()
	type execution struct {
		cmd      []string
		detached bool
		exit     int
	}
	var mu sync.Mutex
	execs := map[string]*execution{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/v1.53")
		w.Header().Set("Content-Type", "application/json")
		if path == "/containers/proxy/exec" {
			var req struct{ Cmd []string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Cmd) == 0 {
				t.Errorf("exec: %v %v", req, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id := fmt.Sprint(len(execs) + 1)
			execs[id] = &execution{cmd: req.Cmd}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"Id":%q}`, id)
			return
		}
		parts := strings.Split(path, "/")
		if len(parts) != 4 || parts[1] != "exec" || execs[parts[2]] == nil {
			t.Errorf("unexpected Docker request %s", path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ex := execs[parts[2]]
		switch parts[3] {
		case "start":
			var options struct{ Detach bool }
			if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
				t.Error(err)
				return
			}
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
				return
			}
			output, exit := p.run(ex.cmd)
			ex.detached, ex.exit = options.Detach, exit
			if options.Detach {
				return
			}
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n%s", output)
			if err := rw.Flush(); err != nil {
				t.Error(err)
			}
		case "json":
			switch {
			case ex.detached:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"No such exec instance"}`)
			case len(ex.cmd) > 2 && strings.Contains(ex.cmd[2], "kamal-proxy deploy"):
				fmt.Fprint(w, `{"Pid":0}`) // 만들기만 한 전환 호출
			default:
				fmt.Fprintf(w, `{"Running":false,"ExitCode":%d}`, ex.exit)
			}
		default:
			t.Errorf("unexpected path %s", path)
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

// 전환 스크립트를 실제로 돌려, 시작 전·뒤·지운 뒤에 조회되는 호출 상태와 라우팅 대상을 본다.
func TestSwitchLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name      string
		unhealthy bool
		want      deploy.CallState
		reason    string
		targets   []string
	}{
		{"switched", false, deploy.CallSucceeded, "", []string{"new"}},
		{"health check failed", true, deploy.CallRejected, "target failed to become healthy", []string{"old"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			proxy := newShellProxy(t)
			proxy.write(t, "services", `{"app":{"targets":["old:80"]}}`)
			if tc.unhealthy {
				proxy.write(t, "unhealthy", "")
			}
			d := proxy.driver(t)
			handle, err := d.PrepareSwitch(ctx, "call", deploy.SwitchRequest{AppName: "app", Containers: []string{"new"}, Port: 80, Host: "app.localhost", HealthPath: "/up"})
			if err != nil {
				t.Fatal(err)
			}
			obs, err := d.Observe(ctx, "call", handle, "app")
			if err != nil || obs.Call != deploy.CallNotStarted || !slices.Equal(obs.Targets, []string{"old"}) {
				t.Fatalf("before start: %+v, %v", obs, err)
			}
			if err := d.StartSwitch(ctx, handle); err != nil {
				t.Fatal(err)
			}
			obs, err = d.Observe(ctx, "call", handle, "app")
			if err != nil || obs.Call != tc.want || obs.Reason != tc.reason || !slices.Equal(obs.Targets, tc.targets) {
				t.Fatalf("after start: %+v, %v; want %s with targets %v", obs, err, tc.want, tc.targets)
			}
			if obs.CallProxy == "" || obs.CallProxy != obs.ProxyInstance {
				t.Fatalf("after start: the call ran in %q, the proxy is %q", obs.CallProxy, obs.ProxyInstance)
			}
			if err := os.RemoveAll(filepath.Join(proxy.dir, "results")); err != nil {
				t.Fatal(err)
			}
			if obs, err := d.Observe(ctx, "call", handle, "app"); err != nil || obs.Call != deploy.CallMissing || obs.CallProxy != "" {
				t.Fatalf("without the result files: %+v, %v", obs, err)
			}
		})
	}
}

// 컨테이너마다 --target으로 넘기고, 나머지는 요청과 Driver가 정한 값을 넘긴다.
func TestPrepareSwitchTargets(t *testing.T) {
	for _, tc := range []struct {
		name       string
		containers []string
		want       []string
	}{
		{"one", []string{"liftoff-blog-1"}, []string{"liftoff-blog-1:80"}},
		{"two", []string{"liftoff-blog-1", "liftoff-blog-2"}, []string{"liftoff-blog-1:80", "liftoff-blog-2:80"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := newShellProxy(t)
			d := proxy.driver(t)
			handle, err := d.PrepareSwitch(t.Context(), "call-1", deploy.SwitchRequest{
				AppName: "blog", Containers: tc.containers, Port: 80, Host: "blog.localhost", HealthPath: "/up",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.StartSwitch(t.Context(), handle); err != nil {
				t.Fatal(err)
			}
			args := proxy.deployArgs(t)
			if len(args) < 2 || args[0] != "deploy" || args[1] != "blog" {
				t.Fatalf("kamal-proxy arguments = %q, want deploy of blog", args)
			}
			var targets []string
			options := map[string]string{}
			for i := 2; i+1 < len(args); i += 2 {
				if args[i] == "--target" {
					targets = append(targets, args[i+1])
				} else {
					options[args[i]] = args[i+1]
				}
			}
			slices.Sort(targets)
			if !slices.Equal(targets, tc.want) {
				t.Errorf("targets = %q, want %q", targets, tc.want)
			}
			for flag, want := range map[string]string{
				"--host": "blog.localhost", "--health-check-path": "/up", "--deploy-timeout": "30s", "--drain-timeout": "30s",
			} {
				if options[flag] != want {
					t.Errorf("%s = %q, want %q", flag, options[flag], want)
				}
			}
		})
	}
}
