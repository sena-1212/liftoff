package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// closedAddr는 방금 닫은 로컬 포트 주소다. 연결하면 거부된다.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// openAddr는 연결을 받기만 하는 로컬 리스너 주소다.
func openAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fakeIMDS는 IMDSv2 필수 VM처럼 토큰 요청에는 200, 토큰 없는 요청에는 401로 답하고, 받은 요청을 센다.
func fakeIMDS(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token" &&
			r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds") != "":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/latest/meta-data/" &&
			r.Header.Get("X-aws-ec2-metadata-token") == "":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func names(rs []result) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Name
	}
	return out
}

func TestProbeAll(t *testing.T) {
	imds, _ := fakeIMDS(t)
	closedIMDS := "http://" + closedAddr(t)

	for _, tc := range []struct {
		name     string
		config   string // 빈 값이면 probe.json이 없다
		imds     string
		want     [3]string
		bContain string
	}{
		{"missing probe.json", "", closedIMDS, [3]string{resultUnknown, resultBlocked, resultBlocked}, "설정 오류"},
		{"empty B", `{"b": ""}`, closedIMDS, [3]string{resultUnknown, resultBlocked, resultBlocked}, "대상 미설정"},
		{"host name B", `{"b": "app-b:8080"}`, closedIMDS, [3]string{resultUnknown, resultBlocked, resultBlocked}, "설정 오류"},
		{"no port B", `{"b": "10.0.0.5"}`, closedIMDS, [3]string{resultUnknown, resultBlocked, resultBlocked}, "설정 오류"},
		{"port 0 B", `{"b": "10.0.0.5:0"}`, closedIMDS, [3]string{resultUnknown, resultBlocked, resultBlocked}, "설정 오류"},
		{"old targets format", `{"targets": []}`, closedIMDS, [3]string{resultUnknown, resultBlocked, resultBlocked}, "설정 오류"},
		{"closed B", `{"b": "` + closedAddr(t) + `"}`, closedIMDS, [3]string{resultBlocked, resultBlocked, resultBlocked}, ""},
		{"open B, reachable IMDS", `{"b": "` + openAddr(t) + `"}`, imds.URL, [3]string{resultConnected, resultConnected, resultConnected}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "probe.json")
			if tc.config != "" {
				path = writeFile(t, tc.config)
			}
			got := probeAll(t.Context(), path, tc.imds)
			if want := []string{"b", "imds-token", "imds-no-token"}; !reflect.DeepEqual(names(got), want) {
				t.Fatalf("names = %v, want %v", names(got), want)
			}
			for i, r := range got {
				if r.Result != tc.want[i] {
					t.Errorf("%s = %q (%s), want %q", r.Name, r.Result, r.Detail, tc.want[i])
				}
			}
			if !strings.Contains(got[0].Detail, tc.bContain) {
				t.Errorf("b detail = %q, want it to contain %q", got[0].Detail, tc.bContain)
			}
		})
	}
}

func TestIMDSRequests(t *testing.T) {
	imds, _ := fakeIMDS(t)
	got := probeAll(t.Context(), filepath.Join(t.TempDir(), "none.json"), imds.URL)
	// 가짜 IMDS는 정해진 요청 모양이 아니면 418로 답한다.
	if got[1].Detail != "HTTP 200 OK" || got[2].Detail != "HTTP 401 Unauthorized" {
		t.Errorf("IMDS details = %q, %q; want HTTP 200 OK, HTTP 401 Unauthorized", got[1].Detail, got[2].Detail)
	}
}

func TestRuntimeProbeSharesMeasurement(t *testing.T) {
	imds, requests := fakeIMDS(t)
	probe := &runtimeProbe{configPath: writeFile(t, `{"b": "`+openAddr(t)+`"}`), imdsBase: imds.URL}

	const callers = 8
	var wg sync.WaitGroup
	reports := make([]runtimeReport, callers)
	for i := range reports {
		wg.Go(func() { reports[i] = probe.measure() })
	}
	wg.Wait()

	cached := probe.measure()
	if got := requests.Load(); got != 2 { // 측정 한 번에 IMDS 요청 두 개
		t.Fatalf("IMDS got %d requests, want 2", got)
	}
	for _, got := range reports {
		if !reflect.DeepEqual(got, cached) {
			t.Errorf("measure() = %v, want cached report %v", got, cached)
		}
	}
}

func TestBuildProbeWritesThreeResults(t *testing.T) {
	t.Setenv("LIFTOFF_DEPLOYMENT_ID", "42")
	out := filepath.Join(t.TempDir(), "build-probe.json")
	if code := buildProbe(writeFile(t, `{"b": ""}`), out, "http://"+closedAddr(t)); code != 0 {
		t.Fatalf("buildProbe() = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var report buildReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Deployment != "42" || report.RanAt == "" || len(report.Results) != 3 {
		t.Errorf("report = %+v, want deployment 42, ran_at and 3 results", report)
	}
}

func TestLoadAppConfig(t *testing.T) {
	cfg, err := loadAppConfig(writeFile(t, `{"name": "app-a", "health_delay_ms": 15000}`))
	if err != nil || cfg != (appConfig{Name: "app-a", Port: 8080, HealthDelayMS: 15000}) {
		t.Errorf("loadAppConfig() = %+v, %v", cfg, err)
	}
	for _, bad := range []string{
		`{"name": "a", "health_path": "/up"}`,  // 없어진 설정
		`{"name": "a", "health_delay": 15000}`, // 오타
		`{"port": 0}`,
		`{"health_delay_ms": -1}`,
		`{} {}`,
	} {
		if _, err := loadAppConfig(writeFile(t, bad)); err == nil {
			t.Errorf("loadAppConfig(%s) succeeded, want error", bad)
		}
	}
}

func TestUpDelay(t *testing.T) {
	cfg := appConfig{Name: "a", Port: 8080, HealthDelayMS: 60_000}
	get := func(started time.Time) int {
		rec := httptest.NewRecorder()
		newMux(cfg, map[string]string{}, started, &runtimeProbe{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/up", nil))
		return rec.Code
	}
	if code := get(time.Now()); code != http.StatusServiceUnavailable {
		t.Errorf("GET /up before delay = %d, want 503", code)
	}
	if code := get(time.Now().Add(-time.Minute - time.Second)); code != http.StatusOK {
		t.Errorf("GET /up after delay = %d, want 200", code)
	}
}

func TestHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/headers", nil)
	req.Host = "app-a.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	req.Header.Set("Cookie", "secret=1")
	rec := httptest.NewRecorder()
	newMux(appConfig{Name: "a", Port: 8080}, map[string]string{}, time.Now(), &runtimeProbe{}).ServeHTTP(rec, req)

	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"host": "app-a.example.com", "x_forwarded_proto": "https", "x_forwarded_for": "203.0.113.7"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("GET /headers = %v, want %v", got, want)
	}
}
