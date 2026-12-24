package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/remote"
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

// statusOf는 새 연결로 path를 불러 상태 코드를 돌려준다. 연결하지 못하면 0이다.
func statusOf(addr, path string) int {
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Get("http://" + addr + path)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func wantStatuses(t *testing.T, when, addr string, want map[string]int) {
	t.Helper()
	for path, status := range want {
		if got := statusOf(addr, path); got != status {
			t.Fatalf("%s: %s = %d, want %d", when, path, got, status)
		}
	}
}

// runServer는 run을 띄우고 주소와, 종료 신호를 보내는 함수와, run의 결과를 돌려준다.
func runServer(t *testing.T, env map[string]string) (addr string, stop func(), exited <-chan error) {
	t.Helper()
	addrFile := filepath.Join(t.TempDir(), "addr")
	env["LIFTOFF_LISTEN_ADDR_FILE"] = addrFile
	setServerEnv(t, env)
	errc := make(chan error, 1)
	go func() { errc <- run(discardLogger()) }()
	deadline := time.Now().Add(30 * time.Second)
	for addr == "" {
		select {
		case err := <-errc:
			t.Fatalf("run() = %v before listening", err)
		case <-time.After(20 * time.Millisecond):
		}
		data, err := os.ReadFile(addrFile)
		if err == nil {
			addr = string(data)
		} else if time.Now().After(deadline) {
			t.Fatal("the server did not write its address")
		}
	}
	return addr, func() {
		t.Helper()
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}, errc
}

func waitExited(t *testing.T, exited <-chan error, within time.Duration) {
	t.Helper()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("run() after SIGTERM = %v, want a clean shutdown", err)
		}
	case <-time.After(within):
		t.Fatalf("the server did not stop within %s", within)
	}
}

// 기준 1·3: 준비 상태는 DB가 끊겨도 200이다. 종료 신호를 받으면 바로 503이지만, 진행 중인 배포가 없어도 정한 시간 동안
// 새 연결로 온 요청에 평소처럼 답한 뒤 종료한다.
func TestServerKeepsAnsweringAfterStopSignal(t *testing.T) {
	_, dsn := storetest.New(t)
	proxied, db := storetest.NewProxy(t, dsn)
	const drain = 2 * time.Second
	addr, stop, exited := runServer(t, map[string]string{"LIFTOFF_DATABASE_URL": proxied, "LIFTOFF_SHUTDOWN_DRAIN": drain.String()})
	wantStatuses(t, "running", addr, map[string]int{"/readyz": 200, "/healthz": 200})

	db.Cut()
	select {
	case <-db.Rejected():
	case <-time.After(10 * time.Second):
		t.Fatal("no DB reconnect attempt")
	}
	wantStatuses(t, "without the DB", addr, map[string]int{"/readyz": 200, "/healthz": 200})
	db.Restore()

	signaled := time.Now()
	stop()
	for statusOf(addr, "/readyz") != http.StatusServiceUnavailable {
		if time.Since(signaled) > drain/2 {
			t.Fatal("/readyz is not 503 right after the signal")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for time.Since(signaled) < drain-500*time.Millisecond {
		// 토큰이 없는 요청의 401은 요청이 평소처럼 처리됐다는 뜻이다.
		wantStatuses(t, "draining", addr, map[string]int{"/readyz": 503, "/healthz": 200, "/apps/blog": 401})
		time.Sleep(50 * time.Millisecond)
	}
	waitExited(t, exited, 10*time.Second)
	if took := time.Since(signaled); took < drain {
		t.Fatalf("the server stopped after %s, want at least %s", took, drain)
	}
	if got := statusOf(addr, "/healthz"); got != 0 {
		t.Fatalf("a stopped server answered %d", got)
	}
}

// 기준 3·5: 0이면 기다리지 않는다. 새 연결을 닫기 전에 온 요청은 전의 종료 대기(15초)보다 오래 걸려도 답을 받는다.
func TestServerFinishesReceivedRequest(t *testing.T) {
	_, dsn := storetest.New(t)
	addr, stop, exited := runServer(t, map[string]string{"LIFTOFF_DATABASE_URL": dsn, "LIFTOFF_SHUTDOWN_DRAIN": "0s"})

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"zen":"ok"}`
	fmt.Fprintf(conn, "POST /webhooks/github HTTP/1.1\r\nHost: liftoff\r\nContent-Length: %d\r\n%s: ping\r\n%s: %s\r\n\r\n%s",
		len(body), webhook.HeaderEvent, webhook.HeaderSignature, webhook.Sign([]byte("webhook-secret"), []byte(body)), body[:3])
	time.Sleep(200 * time.Millisecond) // 서버가 요청을 읽기 시작하게 한다
	stop()
	for deadline := time.Now().Add(5 * time.Second); statusOf(addr, "/healthz") != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the server still accepts connections without a drain time")
		}
	}
	time.Sleep(16 * time.Second)
	fmt.Fprint(conn, body[3:])
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the request received before the shutdown: %v %v, want 200", resp, err)
	}
	resp.Body.Close()
	waitExited(t, exited, 5*time.Second)
}

// 기준 4: 대기 시간과 진행 중인 작업을 함께 기다리고, 더 늦은 쪽이 끝날 때까지 새 요청을 받는다.
func TestCloseWaitsForDrainAndWorkTogether(t *testing.T) {
	const short, long = 300 * time.Millisecond, 1200 * time.Millisecond
	for name, tc := range map[string]struct{ drain, work time.Duration }{
		"the work takes longer":  {short, long},
		"the drain takes longer": {long, short},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			srv := newHTTPServer("", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }), nil)
			go func() { _ = srv.Serve(ln) }()
			start := time.Now()
			done := make(chan error, 1)
			go func() { done <- closeAfter(srv, tc.drain, func() { time.Sleep(tc.work) }) }()
			time.Sleep(long - 300*time.Millisecond)
			if got := statusOf(ln.Addr().String(), "/"); got != http.StatusOK {
				t.Fatalf("a new request while waiting = %d, want 200", got)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took < long || took >= short+long {
				t.Fatalf("closed after %s, want between %s and %s", took, long, short+long)
			}
		})
	}
}

// 기준 5: 종료 유예를 다 쓰고 마지막에 온 요청까지 기다려도 VM이 강제로 끄는 180초보다 여유 있게 짧다.
func TestLongestShutdownFitsStopLimit(t *testing.T) {
	const stopLimit, margin = 180 * time.Second, 5 * time.Second
	if longest := max(defaultDrain, remote.DefaultGrace) + closeTimeout; longest+margin > stopLimit {
		t.Fatalf("the longest shutdown is %s, want at most %s", longest, stopLimit-margin)
	}
}

// 기준 7: 쉬는 연결은 620초 유지하고, 요청 읽기 제한보다 오래 쉰 연결로 보낸 요청도 처리한다.
func TestIdleConnectionOutlivesReadTimeout(t *testing.T) {
	srv := newHTTPServer("", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }), nil)
	if srv.IdleTimeout != 620*time.Second {
		t.Fatalf("IdleTimeout = %s, want 620s", srv.IdleTimeout)
	}
	srv.ReadTimeout, srv.ReadHeaderTimeout = 100*time.Millisecond, 100*time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for i, idle := range []time.Duration{0, 500 * time.Millisecond} {
		time.Sleep(idle)
		fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: liftoff\r\n\r\n")
		resp, err := http.ReadResponse(reader, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d after %s idle: %v %v, want 200", i+1, idle, resp, err)
		}
		resp.Body.Close()
	}
}
