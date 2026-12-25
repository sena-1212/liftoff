//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 이 파일은 Dockerfile이 없는 저장소의 자동 빌드(spec/user-onboarding-9-auto-build.md)를 실제 Railpack과 Docker로 시험한다.
// 평소에는 JavaScript, Python, 정적 사이트만 빌드한다. 모든 언어는 Railpack을 올릴 때 본다:
// LIFTOFF_E2E_ALL_LANGUAGES=1 make e2e VERBOSE=1 RUN='^TestAutoBuild(Languages|Rails)$'

const autoBuildWait = 15 * time.Minute

func allLanguages() bool { return os.Getenv("LIFTOFF_E2E_ALL_LANGUAGES") == "1" }

// copyExample은 testdata/autobuild의 예제 저장소를 넣는다.
func (r *gitRepo) copyExample(name string) {
	r.t.Helper()
	if err := os.CopyFS(r.dir, os.DirFS(filepath.Join("testdata", "autobuild", name))); err != nil {
		r.t.Fatal(err)
	}
}

// page는 앱이 path에서 돌려준 상태와 본문이다.
func (s *system) page(app, path string) (int, string) {
	s.t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.proxyBase()+path, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Host = s.appHost(app)
	resp, err := appClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func (s *system) wantPage(app, path, want string) {
	s.t.Helper()
	if status, body := s.page(app, path); status != http.StatusOK || !strings.Contains(body, want) {
		s.t.Fatalf("GET %s of the app: %d %.300q, want 200 with %q", path, status, body, want)
	}
}

// buildLog는 그 배포의 빌드 로그다.
func (s *system) buildLog(id int64) (log string) {
	s.t.Helper()
	if err := s.st.Pool().QueryRow(testContext(s.t), `SELECT coalesce(string_agg(body, '' ORDER BY seq), '') FROM build_log_chunks WHERE deployment_id = $1`, id).Scan(&log); err != nil {
		s.t.Fatal(err)
	}
	return log
}

// autoBuilt는 자동 빌드한 배포가 성공하기를 기다리고, 감지와 이미지 만들기에 걸린 시간과 이미지 크기를 남긴다.
func (s *system) autoBuilt(app string, id int64) {
	s.t.Helper()
	var started, image, built time.Time
	eventually(s.t, autoBuildWait, "the automatic build to finish", func() bool {
		log, now := s.buildLog(id), time.Now()
		if started.IsZero() && strings.Contains(log, "==> railpack prepare") {
			started = now
		}
		if image.IsZero() && strings.Contains(log, "==> docker build") {
			image = now
		}
		status := s.storedStatus(app, id)
		done := status == "succeeded" || status == "failed"
		if built.IsZero() && (done || s.image(id) != "") {
			built = now
		}
		return done
	})
	if s.storedStatus(app, id) != "succeeded" {
		s.t.Fatalf("deployment %d failed: %+v\n%s", id, s.record(app, id).Failure, lastLines(s.buildLog(id), 60))
	}
	s.t.Logf("detect %.0fs, image %.0fs, size %s", image.Sub(started).Seconds(), built.Sub(image).Seconds(),
		docker(s.t, "image", "ls", "--format", "{{.Size}}", "liftoff-"+app))
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// 기준 1·2·8: 토큰 API로 등록한 Dockerfile 없는 저장소가 따로 설정하지 않고 배포되어 200으로 응답한다. Vite 앱은 다른 화면 주소로
// 바로 열어도 앱이 나온다. 로그에 감지한 언어와 버전, 실행한 명령이 있다.
func TestAutoBuildLanguages(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: "60s", maxBuilds: "3"})
	for _, c := range []struct {
		name, body, path string
		log              []string
		always           bool
	}{
		{name: "javascript", body: "hello from javascript", log: []string{"node", "npm install"}, always: true},
		{name: "python", body: "hello from python", log: []string{"python", "pip install"}, always: true},
		{name: "vite", body: "hello from vite", path: "/some/page", log: []string{"node", "npm run build"}, always: true},
		{name: "html", body: "hello from html", always: true},
		{name: "typescript", body: "hello from typescript", log: []string{"node", "npm run build"}},
		{name: "java", body: "hello from java", log: []string{"java"}},
		{name: "kotlin", body: "hello from kotlin", log: []string{"java", "./gradlew"}},
		{name: "go", body: "hello from go", log: []string{"go build"}},
		{name: "php", body: "hello from php", log: []string{"php"}},
		{name: "csharp", body: "hello from csharp", log: []string{"dotnet publish"}},
		{name: "rust", body: "hello from rust", log: []string{"cargo build"}},
	} {
		if !c.always && !allLanguages() {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := s.forSubtest(t)
			repo := newRepo(t)
			repo.copyExample(c.name)
			sha := repo.commit("app")
			app := s.registerApp(repo, appPort, "/")
			id := s.push(repo, sha)
			s.autoBuilt(app, id)
			s.wantPage(app, "/", c.body)
			if c.path != "" {
				s.wantPage(app, c.path, c.body)
			}
			log := s.buildLog(id)
			for _, want := range c.log {
				if !strings.Contains(log, want) {
					t.Errorf("the build log does not show %q:\n%s", want, lastLines(log, 80))
				}
			}
		})
	}
}

// 기준 1: Rails 앱은 환경 변수 RAILS_ENV와 SECRET_KEY_BASE만 넣으면 배포된다.
func TestAutoBuildRails(t *testing.T) {
	if !allLanguages() {
		t.Skip("set LIFTOFF_E2E_ALL_LANGUAGES=1")
	}
	repo := newRepo(t)
	repo.copyExample("rails")
	sha := repo.commit("app")
	var head atomic.Value
	head.Store(sha)
	s, _, owner := removalSystem(t, repo, &head)
	app := uniqueName("e2e")
	s.apps = append(s.apps, app)
	body, err := json.Marshal(map[string]any{"name": app, "owner": "o", "repo": "r", "branch": "main", "port": appPort, "health_path": "/",
		"env": []map[string]any{{"name": "RAILS_ENV", "value": "production", "secret": false}, {"name": "SECRET_KEY_BASE", "value": fmt.Sprintf("%0128d", 7)}}})
	if err != nil {
		t.Fatal(err)
	}
	s.webApp(owner, "POST", "/api/apps", string(body), 201)
	s.autoBuilt(app, s.history(app)[0].ID)
	s.wantPage(app, "/", "hello from rails")
}
