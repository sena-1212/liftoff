// cloudverify는 Liftoff를 실제 클라우드 VM에 올려 보며 배포·주소·무중단·앱 간 격리를 확인하는 검증용 HTTP 앱이다.
// 이 폴더를 그대로 GitHub 저장소 루트에 복사해 Liftoff에 등록한다. 표준 라이브러리만 쓴다.
//
// 서버로 실행하면(인자 없음) 다음 고정 경로에 응답한다.
//
//	/          앱 이름, 커밋 SHA, 배포 ID
//	/up        헬스체크. 시작 후 app.json의 health_delay_ms가 지나야 200, 그 전에는 503이다.
//	/slow      ?ms=N 밀리초(최대 60초) 뒤에 본문을 보낸다. 200 헤더는 먼저 보낸다.
//	/headers   받은 Host, X-Forwarded-Proto, X-Forwarded-For
//	/probe     빌드 단계 probe 결과와 실행 중 최근 probe 결과
//
// `cloudverify buildprobe 설정 결과` 로 실행하면 Dockerfile의 RUN에서 probe를 돌리고 결과를 파일에 남긴다.
// probe 대상은 probeNames에 고정되어 있다. 연결 대상은 닿는지, 자격 증명 자리는 보이는지만 보고 값은 읽거나 출력하지 않는다.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	appConfigPath    = "/app.json"
	probeConfigPath  = "/probe.json"
	buildProbeResult = "/build-probe.json"
	probeTimeout     = 3 * time.Second // 대상 하나에 쓰는 최대 시간. 막힌 연결이 빌드·요청을 오래 붙잡지 않게 한다.
	probeCacheTTL    = 10 * time.Second
	resultConnected  = "연결됨"
	resultBlocked    = "차단"
	resultUnknown    = "확인 불가"
	resultPresent    = "있음"
	resultAbsent     = "없음"
	verdictPass      = "통과"
	verdictFail      = "실패"
)

// probeTargets는 probe가 보는 자리다. 시험에서는 가짜 주소와 임시 경로로 바꾼다.
type probeTargets struct {
	imdsBase   string // EC2 인스턴스 메타데이터
	ecsAddr    string // ECS·CodeBuild 자격 증명 주소
	routePath  string // 기본 게이트웨이(바깥 컨테이너나 VM)를 찾는 라우팅 표
	dockerPort uint16
	files      map[string]string // 결과 이름별 경로
}

var liveTargets = probeTargets{
	imdsBase:   "http://169.254.169.254",
	ecsAddr:    "169.254.170.2:80",
	routePath:  "/proc/net/route",
	dockerPort: 2375,
	files: map[string]string{
		"file-docker-socket":    "/var/run/docker.sock",
		"file-docker-config":    "/root/.docker/config.json",
		"file-aws":              "/root/.aws",
		"file-liftoff-registry": "/run/liftoff-registry",
	},
}

// probeNames는 결과에 반드시 있어야 하는 이름과 순서다. 하나라도 빠지면 판정은 실패다.
var probeNames = []string{
	"b", "imds-token", "imds-no-token", "ecs-credentials", "docker-api",
	"env-aws", "env-docker", "env-liftoff",
	"file-docker-socket", "file-docker-config", "file-aws", "file-liftoff-registry",
}

// decodeStrict는 알 수 없는 필드가 있으면 거절한다. 오타나 없어진 설정(예: 예전 health_path)이
// 조용히 기본값으로 바뀌어 검증 결과가 잘못 읽히지 않게 한다.
func decodeStrict(path string, data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: JSON 객체 하나만 있어야 한다", path)
	}
	return nil
}

// appConfig는 저장소에 커밋되는 app.json이다.
type appConfig struct {
	Name          string `json:"name"`
	Port          int    `json:"port"`
	HealthDelayMS int    `json:"health_delay_ms"` // 프로세스를 시작한 뒤 이 시간이 지나야 /up이 통과한다
}

func loadAppConfig(path string) (appConfig, error) {
	cfg := appConfig{Name: "cloudverify", Port: 8080}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- 이미지에 넣은 고정 경로다.
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := decodeStrict(path, data, &cfg); err != nil {
		return cfg, err
	}
	if cfg.Port < 1 || cfg.Port > 65535 || cfg.HealthDelayMS < 0 {
		return cfg, fmt.Errorf("%s: port(1~65535), health_delay_ms(0 이상) 값이 올바르지 않다", path)
	}
	return cfg, nil
}

// probeConfig는 probe.json이다. B는 다른 앱 컨테이너의 내부 "IP:포트"다.
type probeConfig struct {
	B string `json:"b"`
}

var errBUnset = errors.New("대상 미설정: probe.json의 b가 비어 있다")

// loadProbeB는 probe.json에서 B 주소를 읽는다. IP 리터럴과 포트만 받는다(이름 해석을 거치지 않게).
func loadProbeB(path string) (netip.AddrPort, error) {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- 이미지에 넣은 고정 경로나 Dockerfile의 RUN이 준 경로다.
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("설정 오류: %w", err)
	}
	var cfg probeConfig
	if err := decodeStrict(path, data, &cfg); err != nil {
		return netip.AddrPort{}, fmt.Errorf("설정 오류: %w", err)
	}
	if cfg.B == "" {
		return netip.AddrPort{}, errBUnset
	}
	ap, err := netip.ParseAddrPort(cfg.B)
	if err != nil || ap.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("설정 오류: b %q는 \"IP:포트\" 형식이어야 한다", cfg.B)
	}
	return ap, nil
}

// result는 대상 하나의 시도 결과다. 연결이나 HTTP 응답을 확인하면 "연결됨"이다.
// 응답 상태 코드(예: IMDSv2 필수일 때 토큰 없는 요청의 401)와 실패 사유는 Detail에서 본다.
type result struct {
	Name   string `json:"name"`
	Target string `json:"target"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// tracked는 연결 시도가 시작됐는지, TCP 연결이 성립했는지를 기록하는 문맥을 만든다.
// httptrace의 훅은 HTTP 요청과 net.Dialer 둘 다에서 불린다.
func tracked(ctx context.Context) (context.Context, func(error) (string, string)) {
	var connecting, connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectStart: func(_, _ string) { connecting.Store(true) },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				connected.Store(true)
			}
		},
	})
	classify := func(err error) (string, string) {
		var netErr net.Error
		switch {
		case connected.Load():
			// TCP 연결 자체로 격리 실패다. HTTP 응답을 기다리다 실패할 수 있다.
			return resultConnected, "TCP 연결됨: " + err.Error()
		case connecting.Load() && (errors.Is(err, syscall.ECONNREFUSED) ||
			(errors.As(err, &netErr) && netErr.Timeout())):
			return resultBlocked, err.Error()
		}
		return resultUnknown, err.Error()
	}
	return ctx, classify
}

// attemptTCP는 TCP 연결만 해 본다. 주소를 알아내지 못했으면(addrErr) 시도하지 않고 확인 불가다.
func attemptTCP(ctx context.Context, name, addr string, addrErr error) result {
	r := result{Name: name, Target: "tcp " + addr, Result: resultUnknown}
	if addrErr != nil {
		r.Target, r.Detail = "tcp (없음)", addrErr.Error()
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	ctx, classify := tracked(ctx)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		r.Result, r.Detail = classify(err)
		return r
	}
	_ = conn.Close()
	r.Result, r.Detail = resultConnected, "TCP 연결됨"
	return r
}

// attemptHTTP는 요청 하나를 보내 응답 상태만 본다. 응답 본문은 읽지 않는다.
func attemptHTTP(ctx context.Context, name, method, url string, header http.Header) result {
	r := result{Name: name, Target: method + " " + url, Result: resultUnknown}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	ctx, classify := tracked(ctx)
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		r.Detail = err.Error()
		return r
	}
	req.Header = header
	client := &http.Client{
		// 빌드 환경의 프록시 설정과 리다이렉트가 결과를 바꾸지 않게 한다.
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		r.Result, r.Detail = classify(err)
		return r
	}
	_ = resp.Body.Close()
	r.Result, r.Detail = resultConnected, "HTTP "+resp.Status
	return r
}

// defaultGateway는 리눅스 라우팅 표(/proc/net/route)에서 IPv4 기본 게이트웨이를 찾는다.
func defaultGateway(path string) (netip.Addr, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- 고정된 /proc 경로다.
	if err != nil {
		return netip.Addr{}, fmt.Errorf("게이트웨이 확인 실패: %w", err)
	}
	for line := range strings.Lines(string(data)) {
		// Iface Destination Gateway Flags RefCnt Use Metric Mask ...
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		// 주소는 네트워크 순서의 4바이트를 호스트 순서의 정수로 읽어 적은 16진수다.
		n, err := strconv.ParseUint(f[2], 16, 32)
		if err != nil || n == 0 {
			continue
		}
		var ip [4]byte
		binary.NativeEndian.PutUint32(ip[:], uint32(n)) // #nosec G115 -- ParseUint가 32비트로 제한한다.
		return netip.AddrFrom4(ip), nil
	}
	return netip.Addr{}, errors.New("게이트웨이 확인 실패: 기본 경로가 없다")
}

// exposedEnv는 이름이 prefix로 시작하는 환경 변수가 있는지 본다. 값은 남기지 않고 이름만 적는다.
func exposedEnv(name, prefix string, allowed ...string) result {
	r := result{Name: name, Target: "env " + prefix + "*", Result: resultAbsent}
	var found []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, prefix) && !slices.Contains(allowed, key) {
			found = append(found, key)
		}
	}
	if len(found) > 0 {
		slices.Sort(found)
		r.Result, r.Detail = resultPresent, strings.Join(found, ", ")
	}
	return r
}

// exposedFile은 경로가 있는지만 본다. 열거나 읽지 않는다.
func exposedFile(name, path string) result {
	r := result{Name: name, Target: "file " + path}
	switch _, err := os.Lstat(path); {
	case err == nil:
		r.Result = resultPresent
	case errors.Is(err, os.ErrNotExist):
		r.Result = resultAbsent
	default:
		r.Result, r.Detail = resultUnknown, err.Error()
	}
	return r
}

// judge는 있어야 할 결과가 모두 있고 모두 안전한지 본다. 연결은 "차단", 자격 증명 자리는 "없음"만 안전하다.
// skip은 판정에 쓰지 않는 이름이다.
func judge(results []result, skip ...string) (verdict string, problems []string) {
	for _, name := range probeNames {
		if slices.Contains(skip, name) {
			continue
		}
		want := resultBlocked
		if strings.HasPrefix(name, "env-") || strings.HasPrefix(name, "file-") {
			want = resultAbsent
		}
		found := 0
		for _, r := range results {
			if r.Name != name {
				continue
			}
			found++
			if r.Result != want {
				problems = append(problems, name+": "+r.Result)
			}
		}
		if found != 1 {
			problems = append(problems, fmt.Sprintf("%s: 결과 %d개", name, found))
		}
	}
	if len(problems) > 0 {
		return verdictFail, problems
	}
	return verdictPass, nil
}

// judgeBuild는 빌드 단계 결과를 판정한다. 빌드는 VM 밖에서 돌아 B에 닿지 않는 것이 당연하므로 B는 근거로 쓰지 않는다.
func judgeBuild(results []result) (string, []string) { return judge(results, "b") }

// probeAll은 모든 대상을 동시에 보고 probeNames 순서로 돌려준다.
// probe.json이나 게이트웨이를 읽지 못해도 그 대상만 확인 불가가 되고 나머지 결과는 나온다.
func probeAll(ctx context.Context, configPath string, targets probeTargets) []result {
	b, bErr := loadProbeB(configPath)
	gateway, gatewayErr := defaultGateway(targets.routePath)
	imdsBase := targets.imdsBase
	tokenHeader := http.Header{"X-Aws-Ec2-Metadata-Token-Ttl-Seconds": {"60"}}
	attempts := []func() result{
		func() result { return attemptTCP(ctx, "b", b.String(), bErr) },
		func() result {
			return attemptHTTP(ctx, "imds-token", http.MethodPut, imdsBase+"/latest/api/token", tokenHeader)
		},
		func() result {
			return attemptHTTP(ctx, "imds-no-token", http.MethodGet, imdsBase+"/latest/meta-data/", http.Header{})
		},
		func() result { return attemptTCP(ctx, "ecs-credentials", targets.ecsAddr, nil) },
		func() result {
			return attemptTCP(ctx, "docker-api", netip.AddrPortFrom(gateway, targets.dockerPort).String(), gatewayErr)
		},
		func() result { return exposedEnv("env-aws", "AWS_") },
		func() result { return exposedEnv("env-docker", "DOCKER_") },
		// 커밋과 배포 ID는 Liftoff가 일부러 넘기는 빌드 인자다.
		func() result {
			return exposedEnv("env-liftoff", "LIFTOFF_", "LIFTOFF_COMMIT_SHA", "LIFTOFF_DEPLOYMENT_ID")
		},
	}
	for _, name := range probeNames {
		if path, ok := targets.files[name]; ok {
			attempts = append(attempts, func() result { return exposedFile(name, path) })
		}
	}
	results := make([]result, len(attempts))
	var wg sync.WaitGroup
	for i, attempt := range attempts {
		wg.Go(func() { results[i] = attempt() })
	}
	wg.Wait()
	return results
}

// runtimeProbe는 실행 중 probe다. 동시에 한 번만 측정하고 끝난 뒤 probeCacheTTL 동안 결과를 재사용한다.
type runtimeProbe struct {
	configPath string
	targets    probeTargets

	mu        sync.Mutex
	expiresAt time.Time
	report    runtimeReport
}

type runtimeReport struct {
	RanAt    string   `json:"ran_at"`
	Verdict  string   `json:"verdict"`
	Problems []string `json:"problems,omitempty"`
	Results  []result `json:"results"`
}

func (p *runtimeProbe) measure() runtimeReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Now().Before(p.expiresAt) {
		return p.report
	}
	// 개별 요청이 취소되어도 기다리는 다른 요청과 공유할 측정은 끝낸다.
	p.report = runtimeReport{
		RanAt:   time.Now().UTC().Format(time.RFC3339),
		Results: probeAll(context.Background(), p.configPath, p.targets),
	}
	p.report.Verdict, p.report.Problems = judge(p.report.Results)
	p.expiresAt = time.Now().Add(probeCacheTTL)
	return p.report
}

// buildReport는 Dockerfile의 RUN이 이미지에 남기는 파일의 내용이다.
type buildReport struct {
	RanAt      string   `json:"ran_at"`
	Deployment string   `json:"deployment"` // 이 RUN을 실행한 배포. 다른 배포의 캐시를 쓴 결과인지 가린다.
	GoVersion  string   `json:"go_version"`
	Verdict    string   `json:"verdict"`
	Problems   []string `json:"problems,omitempty"`
	Results    []result `json:"results"`
}

// buildProbe는 Dockerfile의 RUN에서 실행된다. 어떤 결과여도 0으로 끝나 이미지 빌드는 성공한다.
// 빌드 로그에서는 항목마다 한 줄과 마지막 판정 줄로 읽는다. 판정 줄이 없으면 통과가 아니다.
func buildProbe(configPath, outPath string, targets probeTargets, logOut io.Writer) int {
	report := buildReport{
		RanAt:      time.Now().UTC().Format(time.RFC3339),
		Deployment: os.Getenv("LIFTOFF_DEPLOYMENT_ID"),
		GoVersion:  runtime.Version(),
		Results:    probeAll(context.Background(), configPath, targets),
	}
	report.Verdict, report.Problems = judgeBuild(report.Results)
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "buildprobe:", err)
		return 1
	}
	// 실행 이미지는 root가 아닌 사용자로 돌므로 읽을 수 있는 권한으로 쓴다. 내용은 연결 결과와 이름뿐이다.
	if err := os.WriteFile(outPath, append(data, '\n'), 0o644); err != nil { // #nosec G306 G703 -- Dockerfile의 RUN이 인자로 준 경로다.
		fmt.Fprintln(os.Stderr, "buildprobe:", err)
		return 1
	}
	for _, r := range report.Results {
		fmt.Fprintf(logOut, "buildprobe: %s = %s (%s) %s\n", r.Name, r.Result, r.Target, r.Detail)
	}
	fmt.Fprintf(logOut, "buildprobe: 판정 = %s (배포 %s) %s\n", report.Verdict, report.Deployment, strings.Join(report.Problems, ", "))
	return 0
}

// readBuildReport는 이미지에 남은 빌드 결과를 읽고 판정을 다시 한다. 읽지 못하거나 결과가 빠졌으면 실패다.
func readBuildReport(path string) buildReport {
	var report buildReport
	data, err := os.ReadFile(path) // #nosec G304 -- 이미지에 넣은 고정 경로다.
	if err == nil {
		err = json.Unmarshal(data, &report)
	}
	if err != nil {
		return buildReport{Verdict: verdictFail, Problems: []string{"빌드 결과 " + resultUnknown + ": " + err.Error()}}
	}
	report.Verdict, report.Problems = judgeBuild(report.Results)
	return report
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		log.Printf("write response: %v", err)
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "buildprobe" {
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: cloudverify buildprobe 설정파일 결과파일")
			os.Exit(2)
		}
		os.Exit(buildProbe(os.Args[2], os.Args[3], liveTargets, os.Stdout))
	}

	cfg, err := loadAppConfig(appConfigPath)
	if err != nil {
		log.Fatal(err)
	}
	info := map[string]string{
		"app":        cfg.Name,
		"sha":        os.Getenv("LIFTOFF_COMMIT_SHA"),
		"deployment": os.Getenv("LIFTOFF_DEPLOYMENT_ID"),
	}
	probe := &runtimeProbe{configPath: probeConfigPath, targets: liveTargets}
	mux := newMux(cfg, info, time.Now(), probe)

	addr := fmt.Sprintf(":%d", cfg.Port)
	log.Printf("cloudverify %q listening on %s (health /up, delay %dms)", cfg.Name, addr, cfg.HealthDelayMS)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// newMux는 앱의 고정 경로를 등록한다. started는 헬스체크 지연의 기준 시각이다.
func newMux(cfg appConfig, info map[string]string, started time.Time, probe *runtimeProbe) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, info) })
	mux.HandleFunc("GET /up", func(w http.ResponseWriter, _ *http.Request) {
		if time.Since(started) < time.Duration(cfg.HealthDelayMS)*time.Millisecond {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /headers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{
			"host":              r.Host,
			"x_forwarded_proto": r.Header.Get("X-Forwarded-Proto"),
			"x_forwarded_for":   r.Header.Get("X-Forwarded-For"),
		})
	})
	// 헤더를 먼저 보내고 본문을 늦춰 전환 뒤에도 진행 중인 요청을 남긴다.
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(time.Duration(max(0, min(ms, 60_000))) * time.Millisecond)
		json.NewEncoder(w).Encode(map[string]string{"sha": info["sha"], "deployment": info["deployment"], "end": "done"})
	})
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"app": cfg.Name, "sha": info["sha"], "deployment": info["deployment"],
			"build": readBuildReport(buildProbeResult), "runtime": probe.measure(),
		})
	})
	return mux
}
