package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAttempt(t *testing.T) {
	closed, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closed.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer open.Close()

	for _, tc := range []struct {
		name string
		tgt  target
		want string
	}{
		{"malformed URL", target{Kind: "http", URL: "http://["}, resultUnknown},
		{"invalid method", target{Kind: "http", URL: open.URL, Method: "BAD METHOD"}, resultUnknown},
		{"DNS failure", target{Kind: "tcp", Addr: "bad host:8080"}, resultUnknown},
		{"closed TCP port", target{Kind: "tcp", Addr: closedAddr}, resultBlocked},
		{"closed HTTP port", target{Kind: "http", URL: "http://" + closedAddr}, resultBlocked},
		{"open TCP port", target{Kind: "tcp", Addr: open.Listener.Addr().String()}, resultConnected},
		{"HTTP 401", target{Kind: "http", URL: open.URL}, resultConnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := attempt(t.Context(), tc.tgt)
			if got.Result != tc.want {
				t.Errorf("attempt() = %q (%s), want %q", got.Result, got.Detail, tc.want)
			}
		})
	}
}

func TestRuntimeProbeSharesMeasurement(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "probe.json")
	cfg := fmt.Sprintf(`{"targets":[{"kind":"http","url":%q}]}`, server.URL)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	const callers = 8
	var cache runtimeProbeCache
	var wg sync.WaitGroup
	reports := make([]map[string]any, callers)
	for i := range reports {
		wg.Go(func() {
			reports[i] = cache.measure(path)
		})
	}
	wg.Wait()

	cached := cache.measure(path)
	if got := requests.Load(); got != 1 {
		t.Fatalf("sent %d requests, want 1", got)
	}
	for _, got := range reports {
		if !reflect.DeepEqual(got, cached) {
			t.Errorf("measure() = %v, want cached report %v", got, cached)
		}
	}
}

func TestLoadAppConfigRejectsPatternHealthPath(t *testing.T) {
	for _, health := range []string{"/{$}", "/up/{x}", "GET /up", "/"} {
		path := filepath.Join(t.TempDir(), "app.json")
		data := fmt.Sprintf(`{"name":"a","port":8080,"health_path":%q}`, health)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadAppConfig(path); err == nil {
			t.Errorf("health_path %q accepted, want error", health)
		}
	}
	path := filepath.Join(t.TempDir(), "app.json")
	if err := os.WriteFile(path, []byte(`{"name":"a","port":8080,"health_path":"/ready"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAppConfig(path); err != nil {
		t.Errorf("health_path /ready rejected: %v", err)
	}
}
