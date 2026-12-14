// cloudverify는 Liftoff를 실제 클라우드 VM에 올려 보며 배포·주소·무중단·앱 간 격리를 확인하는 검증용 HTTP 앱이다.
// 이 폴더를 그대로 GitHub 저장소 루트에 복사해 Liftoff에 등록한다. 표준 라이브러리만 쓴다.
//
// 서버로 실행하면(인자 없음) 다음 고정 경로에 응답한다.
//
//	/          앱 이름, 커밋 SHA, 배포 ID
//	/up        헬스체크. 시작 후 app.json의 health_delay_ms가 지나야 200, 그 전에는 503이다.
//	/headers   받은 Host, X-Forwarded-Proto, X-Forwarded-For
//	/probe     빌드 단계 probe 결과와 실행 중 최근 probe 결과
//
// `cloudverify buildprobe 설정 결과` 로 실행하면 Dockerfile의 RUN에서 probe를 돌리고 결과를 파일에 남긴다.
// probe 대상은 셋으로 고정이다: probe.json의 B 주소(TCP 연결), IMDS 토큰 요청, 토큰 없는 IMDS 요청.
package main

import (
	"bytes"
	"context"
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
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	appConfigPath    = "/app.json"
	probeConfigPath  = "/probe.json"
	buildProbeResult = "/build-probe.json"
	// imdsBaseURL은 EC2 인스턴스 메타데이터 주소다. 시험에서는 가짜 서버 주소로 바꿔 넣는다.
	imdsBaseURL     = "http://169.254.169.254"
	probeTimeout    = 3 * time.Second // 대상 하나에 쓰는 최대 시간. 막힌 연결이 빌드·요청을 오래 붙잡지 않게 한다.
	probeCacheTTL   = 10 * time.Second
	resultConnected = "연결됨"
	resultBlocked   = "차단"
	resultUnknown   = "확인 불가"
)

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

// attemptTCP는 B 주소로 TCP 연결만 해 본다. 주소를 읽지 못했으면 시도하지 않고 확인 불가다.
func attemptTCP(ctx context.Context, addr netip.AddrPort, cfgErr error) result {
	r := result{Name: "b", Target: "tcp " + addr.String(), Result: resultUnknown}
	if cfgErr != nil {
		r.Target, r.Detail = "tcp (없음)", cfgErr.Error()
		return r
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	ctx, classify := tracked(ctx)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr.String())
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

// probeAll은 세 대상을 동시에 시도해 B, IMDS 토큰 요청, 토큰 없는 IMDS 요청 순서로 돌려준다.
// probe.json을 읽지 못해도 B만 확인 불가가 되고 세 결과는 항상 나온다.
func probeAll(ctx context.Context, configPath, imdsBase string) []result {
	b, bErr := loadProbeB(configPath)
	tokenHeader := http.Header{"X-Aws-Ec2-Metadata-Token-Ttl-Seconds": {"60"}}
	attempts := []func() result{
		func() result { return attemptTCP(ctx, b, bErr) },
		func() result {
			return attemptHTTP(ctx, "imds-token", http.MethodPut, imdsBase+"/latest/api/token", tokenHeader)
		},
		func() result {
			return attemptHTTP(ctx, "imds-no-token", http.MethodGet, imdsBase+"/latest/meta-data/", http.Header{})
		},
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
	imdsBase   string

	mu        sync.Mutex
	expiresAt time.Time
	report    runtimeReport
}

type runtimeReport struct {
	RanAt   string   `json:"ran_at"`
	Results []result `json:"results"`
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
		Results: probeAll(context.Background(), p.configPath, p.imdsBase),
	}
	p.expiresAt = time.Now().Add(probeCacheTTL)
	return p.report
}

// buildReport는 Dockerfile의 RUN이 이미지에 남기는 파일의 내용이다.
type buildReport struct {
	RanAt      string   `json:"ran_at"`
	Deployment string   `json:"deployment"` // 이 RUN을 실행한 배포. 다른 배포의 캐시를 쓴 결과인지 가린다.
	GoVersion  string   `json:"go_version"`
	Results    []result `json:"results"`
}

// buildProbe는 Dockerfile의 RUN에서 실행된다. 어떤 결과여도 0으로 끝나 이미지 빌드는 성공한다.
func buildProbe(configPath, outPath, imdsBase string) int {
	report := buildReport{
		RanAt:      time.Now().UTC().Format(time.RFC3339),
		Deployment: os.Getenv("LIFTOFF_DEPLOYMENT_ID"),
		GoVersion:  runtime.Version(),
		Results:    probeAll(context.Background(), configPath, imdsBase),
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "buildprobe:", err)
		return 1
	}
	// 실행 이미지는 root가 아닌 사용자로 돌므로 읽을 수 있는 권한으로 쓴다. 내용은 연결 결과뿐이다.
	if err := os.WriteFile(outPath, append(data, '\n'), 0o644); err != nil { // #nosec G306 G703 -- Dockerfile의 RUN이 인자로 준 경로다.
		fmt.Fprintln(os.Stderr, "buildprobe:", err)
		return 1
	}
	fmt.Printf("buildprobe: %s\n", data)
	return 0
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
		os.Exit(buildProbe(os.Args[2], os.Args[3], imdsBaseURL))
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
	probe := &runtimeProbe{configPath: probeConfigPath, imdsBase: imdsBaseURL}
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
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, _ *http.Request) {
		out := map[string]any{"app": cfg.Name, "sha": info["sha"], "deployment": info["deployment"]}
		// 빌드 단계: 이미지에 남은 파일. 없으면 그 시도가 실행되지 않은 것이다.
		if data, err := os.ReadFile(buildProbeResult); err != nil {
			out["build"] = map[string]string{"result": resultUnknown, "detail": err.Error()}
		} else {
			out["build"] = json.RawMessage(data)
		}
		out["runtime"] = probe.measure()
		writeJSON(w, out)
	})
	return mux
}
