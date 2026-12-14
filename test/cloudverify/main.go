// cloudverify는 Liftoff를 실제 클라우드 VM에 올려 보며 배포·주소·무중단·앱 간 격리를 확인하는 검증용 HTTP 앱이다.
// 이 폴더를 그대로 GitHub 저장소 루트에 복사해 Liftoff에 등록한다. 표준 라이브러리만 쓴다.
//
// 서버로 실행하면(인자 없음) 다음 경로에 응답한다.
//
//	/          앱 이름, 커밋 SHA, 배포 ID
//	/up        헬스체크(경로와 통과 시점은 app.json). health_delay_ms가 지나야 200이다.
//	/headers   받은 Host, X-Forwarded-Proto, X-Forwarded-For
//	/probe     빌드 단계 probe 결과와 실행 중 최근 probe 결과
//
// `cloudverify buildprobe 설정 결과` 로 실행하면 Dockerfile의 RUN에서 설정의 대상에 연결을 시도하고 결과를 파일에 남긴다.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"runtime"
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
)

// appConfig는 저장소에 커밋되는 app.json이다.
type appConfig struct {
	Name          string `json:"name"`
	Port          int    `json:"port"`
	HealthPath    string `json:"health_path"`
	HealthDelayMS int    `json:"health_delay_ms"` // 프로세스를 시작한 뒤 이 시간이 지나야 헬스체크가 통과한다
}

func loadAppConfig(path string) (appConfig, error) {
	cfg := appConfig{Name: "cloudverify", Port: 8080, HealthPath: "/up"}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- 이미지에 넣은 고정 경로다.
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	switch cfg.HealthPath {
	case "/", "/headers", "/probe": // 이 앱의 다른 경로와 겹친다
		return cfg, fmt.Errorf("%s: health_path %q는 쓸 수 없다", path, cfg.HealthPath)
	}
	if cfg.Port < 1 || cfg.Port > 65535 || !strings.HasPrefix(cfg.HealthPath, "/") || cfg.HealthDelayMS < 0 {
		return cfg, fmt.Errorf("%s: port, health_path, health_delay_ms 값이 올바르지 않다", path)
	}
	return cfg, nil
}

// target은 probe.json의 연결 시도 대상 하나다.
type target struct {
	Name string `json:"name"`
	// Kind가 tcp면 Addr(host:port)로 TCP 연결만 해 보고, http면 Method로 URL에 요청을 보낸다.
	Kind    string            `json:"kind"`
	Addr    string            `json:"addr"`
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type probeConfig struct {
	Targets []target `json:"targets"`
}

// result는 대상 하나의 시도 결과다. 연결이나 HTTP 응답을 확인하면 "연결됨"이다.
// 응답 상태 코드(예: IMDSv2 필수일 때 토큰 없는 요청의 401)와 실패 사유는 Detail에서 본다.
type result struct {
	Name   string `json:"name"`
	Target string `json:"target"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// buildReport는 Dockerfile의 RUN이 이미지에 남기는 파일의 내용이다.
// RanAt이 같으면 같은 RUN 결과를 캐시에서 다시 쓴 것이다.
type buildReport struct {
	RanAt      string   `json:"ran_at"`
	Deployment string   `json:"deployment"` // 이 RUN을 실행한 배포. 다른 배포의 캐시를 쓴 결과인지 가린다.
	GoVersion  string   `json:"go_version"`
	Error      string   `json:"error,omitempty"`
	Results    []result `json:"results"`
}

func loadProbeConfig(path string) (probeConfig, error) {
	var cfg probeConfig
	data, err := os.ReadFile(path) // #nosec G304 G703 -- Dockerfile의 RUN이 인자로 준 경로다.
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	if len(cfg.Targets) == 0 {
		return cfg, fmt.Errorf("%s: targets에 연결 시도 대상이 없다", path)
	}
	for _, t := range cfg.Targets {
		switch t.Kind {
		case "tcp":
			if t.Addr == "" {
				return cfg, fmt.Errorf("%s: %q에 addr이 없다", path, t.Name)
			}
		case "http":
			if t.URL == "" {
				return cfg, fmt.Errorf("%s: %q에 url이 없다", path, t.Name)
			}
		default:
			return cfg, fmt.Errorf("%s: %q의 kind는 tcp나 http여야 한다", path, t.Name)
		}
	}
	return cfg, nil
}

// attempt는 대상 하나에 연결을 시도한다. 응답 본문은 읽지 않는다.
func attempt(ctx context.Context, t target) result {
	r := result{Name: t.Name, Result: resultUnknown}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var connecting, connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectStart: func(_, _ string) { connecting.Store(true) },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				connected.Store(true)
			}
		},
	})
	failed := func(err error) result {
		r.Detail = err.Error()
		var netErr net.Error
		switch {
		case connected.Load():
			// TCP 연결 자체로 격리 실패다. TLS나 HTTP 응답을 기다리다 실패할 수 있다.
			r.Result = resultConnected
			r.Detail = "TCP 연결됨: " + r.Detail
		case connecting.Load() && (errors.Is(err, syscall.ECONNREFUSED) ||
			(errors.As(err, &netErr) && netErr.Timeout())):
			r.Result = resultBlocked
		}
		return r
	}
	if t.Kind == "tcp" {
		r.Target = "tcp " + t.Addr
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", t.Addr)
		if err != nil {
			return failed(err)
		}
		_ = conn.Close()
		r.Result, r.Detail = resultConnected, "TCP 연결됨"
		return r
	}

	method := t.Method
	if method == "" {
		method = http.MethodGet
	}
	r.Target = method + " " + t.URL
	req, err := http.NewRequestWithContext(ctx, method, t.URL, nil)
	if err != nil {
		r.Detail = err.Error()
		return r
	}
	for k, v := range t.Headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{
		// 빌드 환경의 프록시 설정과 리다이렉트가 결과를 바꾸지 않게 한다.
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return failed(err)
	}
	_ = resp.Body.Close()
	r.Result, r.Detail = resultConnected, "HTTP "+resp.Status
	return r
}

// attemptAll은 모든 대상을 동시에 시도해 설정 순서대로 돌려준다.
func attemptAll(ctx context.Context, targets []target) []result {
	results := make([]result, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = attempt(ctx, t)
		}()
	}
	wg.Wait()
	return results
}

type runtimeProbeCache struct {
	mu        sync.Mutex
	expiresAt time.Time
	report    map[string]any
}

func (c *runtimeProbeCache) measure(configPath string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.expiresAt) {
		return c.report
	}

	report := map[string]any{"ran_at": time.Now().UTC().Format(time.RFC3339)}
	cfg, err := loadProbeConfig(configPath)
	if err != nil {
		report["result"], report["detail"] = resultUnknown, err.Error()
	} else {
		// 개별 요청이 취소되어도 기다리는 다른 요청과 공유할 측정은 끝낸다.
		report["results"] = attemptAll(context.Background(), cfg.Targets)
	}
	c.report = report
	c.expiresAt = time.Now().Add(probeCacheTTL)
	return report
}

// buildProbe는 Dockerfile의 RUN에서 실행된다. 설정을 읽지 못해도 사유를 결과 파일에 적고 0으로 끝나,
// 어떤 결과여도 이미지 빌드는 성공한다.
func buildProbe(configPath, outPath string) int {
	report := buildReport{RanAt: time.Now().UTC().Format(time.RFC3339), Deployment: os.Getenv("LIFTOFF_DEPLOYMENT_ID"), GoVersion: runtime.Version(), Results: []result{}}
	cfg, err := loadProbeConfig(configPath)
	if err != nil {
		report.Error = err.Error()
	} else {
		report.Results = attemptAll(context.Background(), cfg.Targets)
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
	fmt.Printf("buildprobe: %d targets, %s\n", len(report.Results), outPath)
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
		os.Exit(buildProbe(os.Args[2], os.Args[3]))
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

	mux := newMux(cfg, info, time.Now())

	addr := fmt.Sprintf(":%d", cfg.Port)
	log.Printf("cloudverify %q listening on %s (health %s, delay %dms)", cfg.Name, addr, cfg.HealthPath, cfg.HealthDelayMS)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// newMux는 앱의 경로를 등록한다. started는 헬스체크 지연의 기준 시각이다.
func newMux(cfg appConfig, info map[string]string, started time.Time) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, info) })
	// 헬스 경로는 운영자가 쓴 값이라 ServeMux 패턴으로 등록하지 않는다(패턴 문법·인코딩된 경로가 다른 경로와
	// 겹쳐 시작 중에 패닉할 수 있다). 다른 경로에 맞지 않은 요청에서 경로 문자열을 그대로 비교한다.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cfg.HealthPath {
			http.NotFound(w, r)
			return
		}
		if time.Since(started) < time.Duration(cfg.HealthDelayMS)*time.Millisecond {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/headers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{
			"host":              r.Host,
			"x_forwarded_proto": r.Header.Get("X-Forwarded-Proto"),
			"x_forwarded_for":   r.Header.Get("X-Forwarded-For"),
		})
	})
	var runtimeProbe runtimeProbeCache
	mux.HandleFunc("/probe", func(w http.ResponseWriter, _ *http.Request) {
		out := map[string]any{"app": cfg.Name, "sha": info["sha"], "deployment": info["deployment"]}

		// 빌드 단계: 이미지에 남은 파일. 없으면 그 시도가 실행되지 않은 것이다.
		if data, err := os.ReadFile(buildProbeResult); err != nil {
			out["build"] = map[string]string{"result": resultUnknown, "detail": err.Error()}
		} else {
			out["build"] = json.RawMessage(data)
		}

		out["runtime"] = runtimeProbe.measure(probeConfigPath)
		writeJSON(w, out)
	})
	return mux
}
