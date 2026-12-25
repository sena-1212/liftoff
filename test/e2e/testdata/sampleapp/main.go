// sampleapp은 e2e 시험이 배포하는 앱이다.
// 어떤 버전이 응답했는지 알 수 있게 커밋 SHA와 배포 기록 ID를 돌려주고,
// 포트·헬스체크·응답 지연·비정상 종료·메모리 소진을 설정 파일과 시험용 경로로 조절한다.
// 인자로 probe를 주면 서버가 아니라 연결 확인 도구로 돌아, 다른 컨테이너의 네트워크 안에서 연결을 시험한다.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// config는 저장소에 커밋되어 이미지에 들어가는 app.json의 내용이다.
type config struct {
	Redirect      bool   `json:"redirect"`
	Port          int    `json:"port"`
	HealthPath    string `json:"health_path"`
	HealthDelayMS int    `json:"health_delay_ms"` // 시작한 뒤 이 시간이 지나야 헬스체크가 통과한다
	HealthFail    bool   `json:"health_fail"`     // 헬스체크가 계속 실패한다
	HealthHeld    bool   `json:"health_held,omitempty"`
	// ShutdownDelayMS가 0보다 크면 종료 신호(SIGTERM)를 받은 뒤 이 시간이 지나서야 끝난다. 종료 처리가 긴 앱이다.
	ShutdownDelayMS int `json:"shutdown_delay_ms"`
}

func loadConfig(path string) (config, error) {
	cfg := config{Port: 80, HealthPath: "/up"}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// probe는 `probe tcp 주소` 또는 `probe http 주소`로 연결을 확인한다. 연결되면 0, 안 되면 1로 끝난다.
// 이미지에 셸과 도구가 없어도 시험이 컨테이너의 네트워크 안에서 연결을 시험할 수 있게 같은 바이너리에 넣었다.
func probe(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: probe tcp|http target")
		return 2
	}
	switch args[0] {
	case "tcp":
		conn, err := net.DialTimeout("tcp", args[1], 3*time.Second)
		if err != nil {
			fmt.Println("probe failed:", err)
			return 1
		}
		conn.Close()
	case "http":
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(args[1])
		if err != nil {
			fmt.Println("probe failed:", err)
			return 1
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			fmt.Println("probe failed: status", resp.StatusCode)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown probe mode", args[0])
		return 2
	}
	fmt.Println("probe ok")
	return 0
}

const leakLimit = 1 << 30 // 메모리 한도가 빠진 회귀가 생겨도 호스트 메모리를 다 쓰지 않게 하는 전체 할당 상한

var (
	leakMu    sync.Mutex // 동시에 한 요청만 할당한다
	leaked    [][]byte
	leakTotal int
)

// failAfter는 `fail-after 초 문구`로 문구를 출력하고 기다린 뒤 실패한다. 빌드 로그가 빌드가 끝나기 전에 보이는지
// 시험하려고 Dockerfile의 RUN에서 쓴다(이미지에 셸이 없다).
func failAfter(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: fail-after seconds text")
		return 2
	}
	seconds, err := strconv.Atoi(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "usage: fail-after seconds text")
		return 2
	}
	fmt.Println(args[1])
	time.Sleep(time.Duration(seconds) * time.Second)
	fmt.Println("failing after the wait")
	return 1
}

// search는 `search 파일 값...`으로 이미지의 모든 파일과 볼 수 있는 프로세스의 환경·인자에 값(base32)이 있는지 찾는다. 파일은 꼭 있어야
// 하는 것으로, 찾으려는 곳이 이미지에 들어 있는지 확인한다. Dockerfile의 RUN과 완성된 이미지에서 쓴다.
func search(args []string) int {
	if _, err := os.Stat(args[0]); err != nil {
		fmt.Println("search failed:", err)
		return 2
	}
	var values [][]byte
	for _, arg := range args[1:] {
		value, err := base32.StdEncoding.DecodeString(arg)
		if err != nil || len(value) == 0 {
			fmt.Println("search failed: bad value")
			return 2
		}
		values = append(values, value)
	}
	searched, found := 0, false
	check := func(name string, data []byte) {
		searched++
		for _, value := range values {
			if bytes.Contains(data, value) {
				fmt.Println("search found the value in", name)
				found = true
			}
		}
	}
	check("environment", []byte(strings.Join(os.Environ(), "\n")))
	for _, pattern := range []string{"/proc/*/environ", "/proc/*/cmdline"} {
		names, _ := filepath.Glob(pattern)
		for _, name := range names {
			if data, err := os.ReadFile(name); err == nil {
				check(name, data)
			}
		}
	}
	err := filepath.WalkDir("/", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == "/proc" || path == "/sys" || path == "/dev" {
			return fs.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		check(path, data)
		return nil
	})
	if err != nil {
		fmt.Println("search failed:", err)
		return 2
	}
	if found {
		return 1
	}
	fmt.Println("search ok:", searched, "places")
	return 0
}

// recordEnv는 `record-env 파일`로 지금 보이는 환경 변수와 /run/secrets의 파일을 JSON으로 파일에 남기고, 비밀값 파일의 내용을 출력한다.
// 비밀값은 해시만 남긴다. Dockerfile의 RUN에서 무엇이 보이는지와, 출력한 비밀값이 가려지는지 시험할 때 쓴다.
func recordEnv(out string) error {
	seen := map[string]map[string]string{"env": {}, "secrets": {}}
	for _, v := range os.Environ() {
		name, value, _ := strings.Cut(v, "=")
		seen["env"][name] = value
	}
	files, err := filepath.Glob("/run/secrets/*")
	if err != nil {
		return err
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		seen["secrets"][filepath.Base(file)] = fmt.Sprintf("%x", sha256.Sum256(data))
		fmt.Printf("build secret %s: %s\n", filepath.Base(file), data)
	}
	data, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	return os.WriteFile(out, data, 0o644)
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "record-env" {
		if err := recordEnv(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 3 && os.Args[1] == "search" {
		os.Exit(search(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "probe" {
		os.Exit(probe(os.Args[2:]))
	}
	if len(os.Args) > 2 && os.Args[1] == "fail-after" {
		os.Exit(failAfter(os.Args[2:]))
	}
	cfg, err := loadConfig("/app.json")
	if err != nil {
		log.Fatal(err)
	}
	if port := os.Getenv("PORT"); port != "" {
		cfg.Port, err = strconv.Atoi(port)
		if err != nil {
			log.Fatal(err)
		}
	}
	// 새 환경 변수로 뜬 버전이 준비 확인에 실패하게 한다.
	cfg.HealthFail = cfg.HealthFail || os.Getenv("SAMPLE_HEALTH_FAIL") != ""
	started := time.Now()
	info := map[string]string{
		"sha":        os.Getenv("LIFTOFF_COMMIT_SHA"),
		"deployment": os.Getenv("LIFTOFF_DEPLOYMENT_ID"),
	}

	mux := http.NewServeMux()
	var ready, checked atomic.Bool
	if cfg.HealthHeld {
		mux.HandleFunc("/ready-now", func(w http.ResponseWriter, r *http.Request) { ready.Store(true) })
		// /not-ready는 헬스체크를 다시 막고, 다음 헬스체크가 올 때까지 /checked를 503으로 되돌린다.
		mux.HandleFunc("/not-ready", func(w http.ResponseWriter, r *http.Request) {
			ready.Store(false)
			checked.Store(false)
		})
	}
	mux.HandleFunc("/checked", func(w http.ResponseWriter, r *http.Request) {
		if !checked.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc(cfg.HealthPath, func(w http.ResponseWriter, r *http.Request) {
		checked.Store(true)
		// 일시 정지한 컨테이너에는 HTTP 요청 대신 Docker로 파일을 넣는다.
		if cfg.HealthHeld && !ready.Load() {
			if _, err := os.Stat("/ready-now"); err == nil {
				ready.Store(true)
			}
		}
		if cfg.HealthFail || (cfg.HealthHeld && !ready.Load()) || time.Since(started) < time.Duration(cfg.HealthDelayMS)*time.Millisecond {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	// /slow?hold는 시험이 전환을 확인한 뒤 명시적으로 끝낸다.
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	mux.HandleFunc("/finish-slow", func(w http.ResponseWriter, r *http.Request) { finish() })
	// /slow?ms=N 은 N밀리초 뒤에 응답한다. 본문 끝까지 받았는지 볼 수 있게 마지막 줄에 표식을 쓴다.
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Sample-SHA", info["sha"])
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if r.URL.Query().Has("hold") {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		} else {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		json.NewEncoder(w).Encode(map[string]string{"sha": info["sha"], "deployment": info["deployment"], "end": "done"})
	})
	// /env는 실행 중인 앱의 환경 변수이고, /build-env/이름은 빌드에서 record-env가 남긴 /이름.json이다.
	mux.HandleFunc("/env", func(w http.ResponseWriter, r *http.Request) {
		env := map[string]string{}
		for _, v := range os.Environ() {
			name, value, _ := strings.Cut(v, "=")
			env[name] = value
		}
		json.NewEncoder(w).Encode(env)
	})
	mux.HandleFunc("/build-env/", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "/"+filepath.Base(r.URL.Path)+".json")
	})
	// /crash 는 프로세스를 비정상 종료시킨다.
	mux.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "crashing")
		go func() {
			time.Sleep(100 * time.Millisecond)
			os.Exit(1)
		}()
	})
	// /leak 은 요청이 끝나지 않은 채 메모리를 계속 할당한다. 컨테이너의 메모리 한도에 닿으면 커널이 프로세스를 죽인다.
	// 페이지를 실제로 쓰지 않으면 한도에 잡히지 않으므로 할당한 덩어리를 채운다.
	// 한도가 없어도 leakLimit까지만 할당하고, 요청이 끊기면 멈춘다.
	mux.HandleFunc("/leak", func(w http.ResponseWriter, r *http.Request) {
		if !leakMu.TryLock() {
			http.Error(w, "already leaking", http.StatusServiceUnavailable)
			return
		}
		defer leakMu.Unlock()
		for leakTotal < leakLimit {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
			chunk := make([]byte, 4<<20)
			for i := range chunk {
				chunk[i] = 1
			}
			leaked = append(leaked, chunk)
			leakTotal += len(chunk)
		}
		http.Error(w, "leak limit reached", http.StatusInsufficientStorage)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Redirect && r.URL.Path == "/" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(info)
	})

	if cfg.ShutdownDelayMS > 0 {
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		go func() {
			<-term
			log.Printf("terminating in %dms", cfg.ShutdownDelayMS)
			time.Sleep(time.Duration(cfg.ShutdownDelayMS) * time.Millisecond)
			os.Exit(0)
		}()
	}

	addr := fmt.Sprintf(":%d", cfg.Port)
	log.Printf("sampleapp listening on %s (health %s)", addr, cfg.HealthPath)
	log.Fatal(http.ListenAndServe(addr, mux))
}
