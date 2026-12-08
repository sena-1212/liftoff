// sampleapp은 e2e 시험이 배포하는 앱이다.
// 어떤 버전이 응답했는지 알 수 있게 커밋 SHA와 배포 기록 ID를 돌려주고,
// 포트·헬스체크·응답 지연·비정상 종료를 설정 파일과 시험용 경로로 조절한다.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"
)

// config는 저장소에 커밋되어 이미지에 들어가는 app.json의 내용이다.
type config struct {
	Port          int    `json:"port"`
	HealthPath    string `json:"health_path"`
	HealthDelayMS int    `json:"health_delay_ms"` // 시작한 뒤 이 시간이 지나야 헬스체크가 통과한다
	HealthFail    bool   `json:"health_fail"`     // 헬스체크가 계속 실패한다
	// HealthFailAfterUnix가 0이 아니면 이 시각(유닉스 초) 뒤로는 헬스체크가 실패한다.
	// 한 번 서비스한 이미지가 나중에 롤백 대상으로는 실패하게 만들 때 쓴다.
	HealthFailAfterUnix int64 `json:"health_fail_after_unix"`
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

func main() {
	cfg, err := loadConfig("/app.json")
	if err != nil {
		log.Fatal(err)
	}
	started := time.Now()
	info := map[string]string{
		"sha":        os.Getenv("LIFTOFF_COMMIT_SHA"),
		"deployment": os.Getenv("LIFTOFF_DEPLOYMENT_ID"),
	}

	mux := http.NewServeMux()
	mux.HandleFunc(cfg.HealthPath, func(w http.ResponseWriter, r *http.Request) {
		expired := cfg.HealthFailAfterUnix != 0 && time.Now().Unix() >= cfg.HealthFailAfterUnix
		if cfg.HealthFail || expired || time.Since(started) < time.Duration(cfg.HealthDelayMS)*time.Millisecond {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	// /slow?ms=N 은 N밀리초 뒤에 응답한다. 본문 끝까지 받았는지 볼 수 있게 마지막 줄에 표식을 쓴다.
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(time.Duration(ms) * time.Millisecond)
		json.NewEncoder(w).Encode(map[string]string{"sha": info["sha"], "deployment": info["deployment"], "end": "done"})
	})
	// /crash 는 프로세스를 비정상 종료시킨다.
	mux.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "crashing")
		go func() {
			time.Sleep(100 * time.Millisecond)
			os.Exit(1)
		}()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(info)
	})

	addr := fmt.Sprintf(":%d", cfg.Port)
	log.Printf("sampleapp listening on %s (health %s)", addr, cfg.HealthPath)
	log.Fatal(http.ListenAndServe(addr, mux))
}
