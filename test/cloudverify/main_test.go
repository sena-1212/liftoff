package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// closedAddr는 연결하면 거부되는 로컬 포트 주소다. 포트를 bind만 하고 listen하지 않는 소켓을 시험이 끝날 때까지 들고 있어,
// 다른 리스너가 같은 포트를 받을 수 없고 연결은 항상 거부된다(리눅스).
func closedAddr(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(sa.(*syscall.SockaddrInet4).Port)).String()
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

// fakeTargets는 자격 증명 주소와 Docker API가 닫혀 있고 파일이 하나도 없는 환경이다.
func fakeTargets(t *testing.T, imdsBase string) probeTargets {
	t.Helper()
	for _, entry := range os.Environ() { // 시험을 돌리는 기기의 환경 변수가 결과를 바꾸지 않게 한다
		key, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "AWS_") || strings.HasPrefix(key, "DOCKER_") || strings.HasPrefix(key, "LIFTOFF_") {
			t.Setenv(key, value) // 시험이 끝나면 되돌린다
			os.Unsetenv(key)
		}
	}
	dir := t.TempDir()
	files := map[string]string{}
	for name := range liveTargets.files {
		files[name] = filepath.Join(dir, name)
	}
	return probeTargets{
		imdsBase: imdsBase, ecsAddr: closedAddr(t), files: files,
		routePath:  writeFile(t, routeTable("127.0.0.1")),
		dockerPort: netip.MustParseAddrPort(closedAddr(t)).Port(),
	}
}

// routeTable은 gateway를 기본 게이트웨이로 둔 /proc/net/route의 내용이다.
func routeTable(gateway string) string {
	ip := netip.MustParseAddr(gateway).As4()
	return "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n" +
		fmt.Sprintf("eth0\t00000000\t%08X\t0003\t0\t0\t0\t00000000\t0\t0\t0\n", binary.NativeEndian.Uint32(ip[:]))
}

// wantNames는 README가 정한 결과 이름과 순서다. 구현의 probeNames와 별개로 고정해 항목이 빠지면 잡는다.
var wantNames = []string{
	"b", "imds-token", "imds-no-token", "ecs-credentials", "docker-api",
	"env-aws", "env-docker", "env-liftoff",
	"file-docker-socket", "file-docker-config", "file-aws", "file-liftoff-registry",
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
			got := probeAll(t.Context(), path, fakeTargets(t, tc.imds))
			if !slices.Equal(names(got), wantNames) {
				t.Fatalf("names = %v, want %v", names(got), wantNames)
			}
			for i, r := range got[:3] {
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
	got := probeAll(t.Context(), filepath.Join(t.TempDir(), "none.json"), fakeTargets(t, imds.URL))
	// 가짜 IMDS는 정해진 요청 모양이 아니면 418로 답한다.
	if got[1].Detail != "HTTP 200 OK" || got[2].Detail != "HTTP 401 Unauthorized" {
		t.Errorf("IMDS details = %q, %q; want HTTP 200 OK, HTTP 401 Unauthorized", got[1].Detail, got[2].Detail)
	}
}

func TestRuntimeProbeSharesMeasurement(t *testing.T) {
	imds, requests := fakeIMDS(t)
	probe := &runtimeProbe{configPath: writeFile(t, `{"b": "`+openAddr(t)+`"}`), targets: fakeTargets(t, imds.URL)}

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

func TestProbeFindsExposure(t *testing.T) {
	targets := fakeTargets(t, "http://"+closedAddr(t))
	config := writeFile(t, `{"b": "`+closedAddr(t)+`"}`)
	t.Setenv("LIFTOFF_COMMIT_SHA", "abc") // 정상 빌드 인자는 노출이 아니다
	t.Setenv("LIFTOFF_DEPLOYMENT_ID", "42")
	if verdict, problems := judge(probeAll(t.Context(), config, targets)); verdict != verdictPass {
		t.Fatalf("isolated environment = %s %v", verdict, problems)
	}

	const secret = "do-not-print-this-value"
	t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", secret)
	t.Setenv("DOCKER_CONFIG", secret)
	t.Setenv("LIFTOFF_DOCKERHUB_USERNAME", secret)
	for _, path := range targets.files {
		if err := os.WriteFile(path, []byte(secret), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	targets.ecsAddr = openAddr(t)
	targets.dockerPort = netip.MustParseAddrPort(openAddr(t)).Port()

	out := filepath.Join(t.TempDir(), "build-probe.json")
	var log strings.Builder
	if code := buildProbe(config, out, targets, &log); code != 0 {
		t.Fatalf("buildProbe() = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	// 독자(readBuildReport)를 거치지 않고 파일에 쓰인 JSON 자체를 본다.
	var report buildReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Verdict != verdictFail || report.Deployment != "42" || report.RanAt == "" {
		t.Errorf("file verdict = %q, deployment = %q, ran_at = %q; want %q, 42, a time", report.Verdict, report.Deployment, report.RanAt, verdictFail)
	}
	// 닫힌 B와 IMDS 셋을 뺀 나머지가 모두 드러나야 한다. 문제 목록은 B를 뺀 판정이라 B도 뺀다.
	wantResults := map[string]string{
		"b": resultBlocked, "imds-token": resultBlocked, "imds-no-token": resultBlocked,
		"ecs-credentials": resultConnected, "docker-api": resultConnected,
		"env-aws": resultPresent, "env-docker": resultPresent, "env-liftoff": resultPresent,
		"file-docker-socket": resultPresent, "file-docker-config": resultPresent,
		"file-aws": resultPresent, "file-liftoff-registry": resultPresent,
	}
	if !slices.Equal(names(report.Results), wantNames) {
		t.Errorf("file result names = %v, want %v", names(report.Results), wantNames)
	}
	// README는 problems를 실패한 항목이라고만 정하므로 문자열 형식은 보지 않는다.
	var failed []string
	for _, name := range wantNames {
		if wantResults[name] != resultBlocked {
			failed = append(failed, name)
		}
	}
	if len(report.Problems) != len(failed) {
		t.Errorf("file problems = %q, want one for each of %v", report.Problems, failed)
	}
	for _, name := range failed {
		if !slices.ContainsFunc(report.Problems, func(p string) bool { return strings.Contains(p, name) }) {
			t.Errorf("file problems = %q, want %s in it", report.Problems, name)
		}
	}
	for _, r := range report.Results {
		if r.Result != wantResults[r.Name] {
			t.Errorf("file result %s = %q (%s), want %q", r.Name, r.Result, r.Detail, wantResults[r.Name])
		}
	}
	for _, text := range []string{string(data), log.String()} {
		if strings.Contains(text, secret) {
			t.Error("the report contains a secret value")
		}
		if !strings.Contains(text, "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") || !strings.Contains(text, "LIFTOFF_DOCKERHUB_USERNAME") {
			t.Error("the report does not name the exposed variables")
		}
	}
	if !strings.Contains(log.String(), "buildprobe: 판정 = 실패 (배포 42)") {
		t.Errorf("log has no verdict line:\n%s", log.String())
	}
}

func TestJudgeRejectsIncompleteResults(t *testing.T) {
	good := func() []result {
		var rs []result
		for _, name := range wantNames {
			r := result{Name: name, Result: resultBlocked}
			if strings.HasPrefix(name, "env-") || strings.HasPrefix(name, "file-") {
				r.Result = resultAbsent
			}
			rs = append(rs, r)
		}
		return rs
	}
	if verdict, problems := judge(good()); verdict != verdictPass {
		t.Fatalf("judge(good) = %s %v", verdict, problems)
	}
	if verdict, _ := judge(nil); verdict != verdictFail {
		t.Error("judge(nil) passed")
	}
	for i, name := range wantNames {
		unknown, missing := good(), slices.Delete(good(), i, i+1)
		unknown[i].Result = resultUnknown
		for what, rs := range map[string][]result{"unknown": unknown, "missing": missing} {
			if verdict, _ := judge(rs); verdict != verdictFail {
				t.Errorf("judge passed with %s %s", what, name)
			}
			// 빌드 판정은 B만 근거로 쓰지 않는다.
			want := verdictFail
			if name == "b" {
				want = verdictPass
			}
			if verdict, _ := judgeBuild(rs); verdict != want {
				t.Errorf("judgeBuild with %s %s = %s, want %s", what, name, verdict, want)
			}
		}
	}
}

func TestReadBuildReportRejectsBadFiles(t *testing.T) {
	for name, path := range map[string]string{
		"missing": filepath.Join(t.TempDir(), "none.json"), "truncated": writeFile(t, `{"verdict": "통과"`),
		"claims to pass without results": writeFile(t, `{"verdict": "통과", "results": []}`),
	} {
		if report := readBuildReport(path); report.Verdict != verdictFail || len(report.Problems) == 0 {
			t.Errorf("%s: report = %+v, want failure", name, report)
		}
	}
}

func TestDefaultGateway(t *testing.T) {
	if got, err := defaultGateway(writeFile(t, routeTable("172.17.0.1"))); err != nil || got.String() != "172.17.0.1" {
		t.Errorf("defaultGateway() = %v, %v", got, err)
	}
	noDefault := "Iface\tDestination\tGateway\neth0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n"
	targets := fakeTargets(t, "http://"+closedAddr(t))
	for _, path := range []string{writeFile(t, noDefault), filepath.Join(t.TempDir(), "none")} {
		targets.routePath = path
		got := probeAll(t.Context(), writeFile(t, `{"b": ""}`), targets)
		if r := got[slices.Index(wantNames, "docker-api")]; r.Result != resultUnknown {
			t.Errorf("docker-api without a gateway = %+v, want unknown", r)
		}
	}
}

// 오류 메시지에는 Dockerfile 원문이 섞이므로, 원문에 완성된 문구가 있으면 실행되지 않은 명령을 실행된 것으로 읽게 된다.
func TestCasesDoNotContainTheirMarkers(t *testing.T) {
	cases, err := filepath.Glob("buildcases/*.Dockerfile")
	if err != nil || len(cases) == 0 {
		t.Fatalf("cases = %v, %v", cases, err)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append(cases, "buildspec.yml") {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, found := strings.Cut(string(data), "printf 'CLOUDVERIFY-%s-")
		suffix, rest, _ := strings.Cut(rest, `\n' `)
		fields := strings.FieldsFunc(rest, func(r rune) bool { return r == ';' || r == ' ' || r == '\n' })
		if !found || len(fields) == 0 {
			t.Errorf("%s does not print a marker", path)
			continue
		}
		marker := "CLOUDVERIFY-" + fields[0] + "-" + suffix
		if strings.Contains(string(data), marker) {
			t.Errorf("%s contains its marker %s", path, marker)
		}
		if !strings.Contains(string(readme), marker) || !strings.Contains(string(readme), filepath.Base(path)) {
			t.Errorf("README does not describe %s with %s", path, marker)
		}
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

func TestSlow(t *testing.T) {
	// 가짜 시계와 메모리 연결을 쓴다. 시각은 서버가 기다릴 때만 흐르므로, 부하와 무관하게 지연 전후의 순서가 드러난다.
	synctest.Test(t, func(t *testing.T) {
		const delay = 1500 * time.Millisecond
		info := map[string]string{"sha": "abc", "deployment": "42"}
		srv := httptest.NewTestServer(t, newMux(appConfig{}, info, time.Now(), &runtimeProbe{}))

		start := time.Now()
		resp, err := srv.Client().Get(srv.URL + "/slow?ms=" + strconv.Itoa(int(delay.Milliseconds()))) // 헤더를 받으면 돌아온다
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		headerAt := time.Since(start)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("GET /slow = %d, headers %v", resp.StatusCode, resp.Header)
		}
		if headerAt >= delay {
			t.Errorf("headers arrived after %v, want before the %v delay", headerAt, delay)
		}
		var got map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if bodyAt := time.Since(start); bodyAt < delay {
			t.Errorf("body arrived after %v, want it after the %v delay", bodyAt, delay)
		}
		want := map[string]string{"sha": "abc", "deployment": "42", "end": "done"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("GET /slow = %v, want %v", got, want)
		}
	})
}
