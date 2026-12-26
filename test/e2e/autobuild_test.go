//go:build e2e

package e2e

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/autobuild"
)

// 자동 빌드를 실제 Railpack과 Docker로 시험한다. 평소에는 일부 언어만 빌드하고, 모든 언어는 Railpack을 올릴 때 본다
// (docs/operations.md의 "Railpack 올리기").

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

// buildSlots는 에이전트의 빌드 자리만큼만 시험을 함께 돌려, autoBuildWait가 줄 선 시간이 아니라 빌드 시간을 재게 한다.
type buildSlots chan struct{}

// take는 자리를 얻고 돌려주는 함수를 준다.
func (b buildSlots) take() func() {
	b <- struct{}{}
	return func() { <-b }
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
	slots := make(buildSlots, 3)
	for _, c := range []struct {
		name, body, path string
		language         string // 이어 쓸 언어. 정적 파일만 있으면 비어 있다.
		log              []string
		tools            string // 실행 이미지에 없어야 할 컴파일러나 SDK
		always           bool
	}{
		{name: "javascript", language: "node", body: "hello from javascript", log: []string{"node", "npm install"}, always: true},
		{name: "python", language: "python", body: "hello from python", log: []string{"python", "pip install"}, always: true},
		{name: "vite", language: "node", body: "hello from vite", path: "/some/page", log: []string{"node", "npm run build"}, always: true},
		{name: "html", body: "hello from html", always: true},
		{name: "typescript", language: "node", body: "hello from typescript", log: []string{"node", "npm run build"}},
		{name: "java", language: "java", body: "hello from java", log: []string{"mvnw"}, tools: "javac"},
		{name: "kotlin", language: "java", body: "hello from kotlin", log: []string{"java", "./gradlew"}, tools: "javac"},
		{name: "go", language: "go", body: "hello from go", log: []string{"go build"}},
		{name: "php", language: "php", body: "hello from php", log: []string{"php"}},
		{name: "csharp", language: "dotnet", body: "hello from csharp", log: []string{"dotnet publish"}, tools: "sdk"},
		{name: "rust", language: "rust", body: "hello from rust", log: []string{"cargo build"}},
	} {
		if !c.always && !allLanguages() {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer slots.take()()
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
			if status, body := s.page(app, "/.git/HEAD"); strings.Contains(body, "ref: ") || strings.Contains(body, sha) {
				t.Errorf("GET /.git/HEAD: %d %.200q, want nothing of the repository", status, body)
			}
			s.wantNoHistory(app, id)
			if c.tools != "" {
				s.wantNoTools(app, id, c.tools)
			}
			log := s.buildLog(id)
			s.wantRailpackImages(log)
			s.wantLanguages(app, id, log, c.language)
			for _, want := range c.log {
				if !strings.Contains(log, want) {
					t.Errorf("the build log does not show %q:\n%s", want, lastLines(log, 80))
				}
			}
		})
	}
}

// wantNoTools는 실행 이미지에 이름이 name인 컴파일러나 SDK가 없는지 본다.
func (s *system) wantNoTools(app string, id int64, name string) {
	s.t.Helper()
	images, err := deploymentImages(app, id)
	if err != nil || len(images) != 1 {
		s.t.Fatalf("images of deployment %d: %v, %v", id, images, err)
	}
	if found := docker(s.t, "run", "--rm", "--network", "none", "--user", "0", "--entrypoint", "find", images[0], "/app", "/mise", "/root", "-name", name); found != "" {
		s.t.Errorf("the image of %s has the tools that built it: %s", app, found)
	}
}

// wantNoHistory는 이미지의 앱 폴더에 저장소의 이력이 없는지 본다.
func (s *system) wantNoHistory(app string, id int64) {
	s.t.Helper()
	images, err := deploymentImages(app, id)
	if err != nil || len(images) != 1 {
		s.t.Fatalf("images of deployment %d: %v, %v", id, images, err)
	}
	container := docker(s.t, "create", images[0])
	defer tryDocker("rm", "--force", container)
	list, err := exec.Command("bash", "-c", `set -o pipefail; docker export "$1" | tar -t`, "bash", container).Output()
	if err != nil || len(list) == 0 {
		s.t.Fatalf("list the files of the image of %s: %d bytes, %v", app, len(list), err)
	}
	if found := repositoryHistory.Find(list); found != nil {
		s.t.Errorf("the image of %s has the repository history: %s", app, found)
	}
}

var (
	repositoryHistory = regexp.MustCompile(`(?m)^(app/)?\.git(/.*)?$`)
	pulledImage       = regexp.MustCompile(`docker-image://(\S+)`)
)

// wantLanguages는 language의 버전이 저장됐는지, 로그에 저장된 언어의 이름과 버전이 있는지 본다.
// Java면 로그와 저장된 버전을 이미지가 실제로 띄우는 JDK와 맞춘다.
func (s *system) wantLanguages(app string, id int64, log, language string) {
	s.t.Helper()
	var packages map[string]string
	if err := s.st.Pool().QueryRow(testContext(s.t), `SELECT build_packages FROM deployments WHERE id = $1`, id).Scan(&packages); err != nil {
		s.t.Fatal(err)
	}
	if language != "" && packages[language] == "" {
		s.t.Errorf("languages of deployment %d = %v, want %s", id, packages, language)
	}
	for name, version := range packages {
		if name == "java" {
			continue
		}
		if !regexp.MustCompile(`(?m)^.*\b` + regexp.QuoteMeta(name) + `\b.*` + regexp.QuoteMeta(version)).MatchString(log) {
			s.t.Errorf("the build log does not show %s %s:\n%s", name, version, lastLines(log, 80))
		}
	}
	if packages["java"] == "" {
		return
	}
	images, err := deploymentImages(app, id)
	if err != nil || len(images) != 1 {
		s.t.Fatalf("images of deployment %d: %v, %v", id, images, err)
	}
	settings := docker(s.t, "run", "--rm", "--network", "none", "--entrypoint", "sh", images[0], "-c", "java -XshowSettings:properties -version 2>&1")
	runtime := regexp.MustCompile(`java\.runtime\.version = (\S+)`).FindStringSubmatch(settings)
	if runtime == nil || !strings.Contains(log, "Runtime JDK: "+runtime[1]+"\n") {
		s.t.Errorf("the build log does not show the JDK that runs the app, %q:\n%s", runtime, lastLines(log, 40))
		return
	}
	// Gradle이 스스로 받은 JDK는 저장된 것과 패치가 다를 수 있다.
	stored := regexp.MustCompile(`(?:^|-)(\d+)`).FindStringSubmatch(packages["java"])
	runs := regexp.MustCompile(`java\.specification\.version = (?:1\.)?(\d+)`).FindStringSubmatch(settings)
	if stored == nil || runs == nil || stored[1] != runs[1] {
		s.t.Errorf("stored JDK %s, but the app runs on %s", packages["java"], runtime[1])
	}
}

// wantRailpackImages는 Railpack이 쓰는 이미지를 분류 코드가 아는지 본다.
func (s *system) wantRailpackImages(log string) {
	s.t.Helper()
	found := pulledImage.FindAllStringSubmatch(log, -1)
	if len(found) == 0 {
		s.t.Errorf("the build log shows no image:\n%s", lastLines(log, 40))
	}
	for _, m := range found {
		if !autobuild.RailpackImage(m[1]) {
			s.t.Errorf("the build uses %s, which internal/autobuild does not know", m[1])
		}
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

// intermediateImages는 이 시험의 에이전트가 만든 라벨 없는 중간 이미지다.
func (s *system) intermediateImages() []string {
	s.t.Helper()
	return strings.Fields(docker(s.t, "image", "ls", "--format", "{{.Repository}}:{{.Tag}}", "--filter", "reference="+s.intermediatePrefix()+"*"))
}

func (s *system) intermediatePrefix() string {
	sum := sha256.Sum256([]byte(s.agentURL))
	return fmt.Sprintf("liftoff-auto-build:%x-", sum[:6])
}

func (s *system) wantAutoImage(app string, id int64) {
	s.t.Helper()
	if images, err := deploymentImages(app, id); err != nil || len(images) != 1 {
		s.t.Fatalf("images labelled with deployment %d: %v, %v; want one", id, images, err)
	}
	if left := s.intermediateImages(); len(left) != 0 {
		s.t.Fatalf("intermediate images remain: %v", left)
	}
}

const envServer = `const http = require("node:http"), fs = require("node:fs");
http.createServer((req, res) => {
  if (req.url === "/env") return res.end(JSON.stringify(process.env));
  if (req.url === "/build") return res.end(fs.readFileSync("build.json"));
  res.end("started by " + __filename);
}).listen(process.env.PORT, "0.0.0.0");
`

// 기준 6·10~12·16: 빌드 명령이 비밀값과 일반 변수를 읽고, 비밀값은 이미지·DB·로그에 남지 않는다. 바꾼 변수를 빌드 없이와 새로 빌드해서
// 배포한 결과가 고른 대로다. 비밀값으로 넣은 RAILPACK_START_CMD는 쓰이지 않고 일반 변수로 넣은 것은 쓰인다.
func TestAutoBuildEnv(t *testing.T) {
	random := func(prefix string) string {
		raw := make([]byte, 24)
		rand.Read(raw)
		return prefix + base64.RawURLEncoding.EncodeToString(raw)
	}
	key, nextKey, color, nextColor, hidden, pem := random("key-"), random("next-"), random("color-"), random("nextcolor-"), random("hidden-"), random("pem-")
	repo := newRepo(t)
	repo.write("package.json", `{"name":"demo","scripts":{"build":"node build.js","start":"node server.js"}}`)
	repo.write("server.js", envServer)
	repo.write("alt.js", envServer)
	repo.write("build.js", `const { createHash } = require("node:crypto");
const seen = {};
for (const name of ["API_KEY", "PEM", "EMPTY", "VITE_COLOR", "HIDDEN_PLAIN"])
  if (name in process.env) seen[name] = createHash("sha256").update(process.env[name]).digest("hex");
require("node:fs").writeFileSync("build.json", JSON.stringify(seen));
console.log("build secret API_KEY: " + process.env.API_KEY);
`)
	sha := repo.commit("reads variables")
	var head atomic.Value
	head.Store(sha)
	s, _, owner := removalSystem(t, repo, &head)
	app := uniqueName("e2e")
	s.apps = append(s.apps, app)
	quote := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	type variable = map[string]any
	created := s.webApp(owner, "POST", "/api/apps", quote(map[string]any{"name": app, "owner": "o", "repo": "r", "branch": "main", "port": appPort, "health_path": "/",
		"env": []variable{{"name": "API_KEY", "value": key}, {"name": "PEM", "value": "BEGIN\n" + pem + "\n"}, {"name": "EMPTY", "value": ""},
			{"name": "RAILPACK_START_CMD", "value": "node missing.js"}, {"name": "VITE_COLOR", "value": color, "secret": false},
			{"name": "HIDDEN_PLAIN", "value": hidden, "secret": false}}}), 201)
	built := func(key, color string) {
		t.Helper()
		sum := func(v string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(v))) }
		var got map[string]string
		s.appJSON(app, "/build", &got)
		if want := map[string]string{"API_KEY": sum(key), "PEM": sum("BEGIN\n" + pem + "\n"), "EMPTY": sum(""), "VITE_COLOR": sum(color), "HIDDEN_PLAIN": sum(hidden)}; !maps.Equal(got, want) {
			t.Fatalf("the build read %v, want %v", got, want)
		}
	}
	change := func(set []variable, unset ...string) {
		t.Helper()
		s.webApp(owner, "PATCH", fmt.Sprintf("/api/apps/%s/env?id=%d", app, created.ID), quote(map[string]any{"set": set, "unset": unset}), 200)
	}
	deployEnv := func(body string, builds int) int64 {
		t.Helper()
		s.webApp(owner, "POST", fmt.Sprintf("/api/apps/%s/env/deployments?id=%d", app, created.ID), body, 202)
		id := s.history(app)[0].ID
		if rec := s.waitStatus(app, id, "succeeded", autoBuildWait); rec.Kind != "env_change" || rec.CommitSHA != sha || s.buildCount(id) != builds {
			t.Fatalf("deployment = %+v with %d builds, want an environment change of the serving commit with %d", rec, s.buildCount(id), builds)
		}
		return id
	}

	first := s.history(app)[0].ID
	s.autoBuilt(app, first)
	s.wantPage(app, "/", "started by /app/server.js")
	s.wantAutoImage(app, first)
	built(key, color)

	change([]variable{{"name": "API_KEY", "value": nextKey}})
	deployEnv("", 0)
	s.wantAppEnv(app, map[string]string{"API_KEY": nextKey, "VITE_COLOR": color, "EMPTY": ""})
	built(key, color)
	s.wantAutoImage(app, deployEnv(`{"rebuild":true}`, 1))
	built(nextKey, color)

	change([]variable{{"name": "VITE_COLOR", "value": nextColor, "secret": false}})
	deployEnv(`{"rebuild":false}`, 0)
	s.wantAppEnv(app, map[string]string{"VITE_COLOR": nextColor})
	built(nextKey, color)

	change(nil, "RAILPACK_START_CMD")
	change([]variable{{"name": "RAILPACK_START_CMD", "value": "node alt.js", "secret": false}})
	deployEnv("", 1)
	s.wantPage(app, "/", "started by /app/alt.js")
	built(nextKey, nextColor)

	patterns := filepath.Join(t.TempDir(), "patterns")
	search := func(image string, values ...string) string {
		if err := os.WriteFile(patterns, []byte(strings.Join(values, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return docker(t, "run", "--rm", "--network", "none", "--user", "0", "--volume", patterns+":/patterns:ro", "--entrypoint", "sh", image,
			"-c", "find / -xdev -type f ! -path /patterns -exec grep -lF -f /patterns {} + || true")
	}
	s.wantNoEnv(app, []string{key, nextKey, pem}, hidden, func(image string) {
		if found := search(image, key, nextKey, pem); found != "" {
			t.Errorf("a secret is in the files of image %s: %s", image, found)
		}
		if found := search(image, fmt.Sprintf("%x", sha256.Sum256([]byte(hidden)))); found != "/app/build.json" {
			t.Errorf("the search finds a value that is in /app/build.json only in %q", found)
		}
	})

	s.webApp(owner, "DELETE", fmt.Sprintf("/api/apps/%s?id=%d", app, created.ID), "", 202)
	eventually(t, deployWait, "the images of the deleted app to be removed", func() bool { return len(labeledImages(t, app)) == 0 })
}

var scriptPath = regexp.MustCompile(`src="(/assets/[^"]+\.js)"`)

// 기준 11: Vite 앱의 일반 변수를 바꾸고 "지금 배포"를 누르면 브라우저가 받는 코드에 새 값이 있다.
func TestAutoBuildViteVariable(t *testing.T) {
	repo := newRepo(t)
	repo.copyExample("vite")
	var head atomic.Value
	head.Store(repo.commit("app"))
	s, _, owner := removalSystem(t, repo, &head)
	app := uniqueName("e2e")
	s.apps = append(s.apps, app)
	wantBundle := func(want, gone string) {
		t.Helper()
		_, index := s.page(app, "/")
		script := scriptPath.FindStringSubmatch(index)
		if script == nil {
			t.Fatalf("the page has no script: %s", index)
		}
		if status, body := s.page(app, script[1]); status != http.StatusOK || !strings.Contains(body, want) || gone != "" && strings.Contains(body, gone) {
			t.Fatalf("GET %s: %d %.500q, want %q and not %q", script[1], status, body, want, gone)
		}
	}
	created := s.webApp(owner, "POST", "/api/apps", fmt.Sprintf(`{"name":%q,"owner":"o","repo":"r","branch":"main","port":%d,"health_path":"/",
		"env":[{"name":"VITE_COLOR","value":"first-color","secret":false}]}`, app, appPort), 201)
	s.autoBuilt(app, s.history(app)[0].ID)
	wantBundle("first-color", "")

	s.webApp(owner, "PATCH", fmt.Sprintf("/api/apps/%s/env?id=%d", app, created.ID), `{"set":[{"name":"VITE_COLOR","value":"second-color","secret":false}]}`, 200)
	s.webApp(owner, "POST", fmt.Sprintf("/api/apps/%s/env/deployments?id=%d", app, created.ID), "", 202)
	s.autoBuilt(app, s.history(app)[0].ID)
	wantBundle("second-color", "first-color")
}

// 기준 3·4·6·16: Dockerfile이 있으면 언어 파일이 있어도 그것으로, 지운 커밋은 자동으로(Procfile의 시작 명령으로) 빌드한다. 읽을 수 없는
// Dockerfile은 자동 빌드로 넘어가지 않는다. 보관 수를 넘은 자동 빌드 이미지는 지워진다.
func TestAutoBuildFollowsCommit(t *testing.T) {
	s := newSystem(t, systemOptions{imageRetain: "1", imagePruneInterval: "3s", checkInterval: "2s"})
	repo := newRepo(t)
	repo.write("package.json", `{"name":"demo","scripts":{"start":"node server.js"}}`)
	repo.write("server.js", envServer)
	repo.write("procfile.js", envServer)
	repo.write("Procfile", "web: node procfile.js\n")
	first := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	s.deployed(app, repo, first)

	repo.remove("Dockerfile")
	sha := repo.commit("remove Dockerfile")
	auto := s.push(repo, sha)
	s.autoBuilt(app, auto)
	s.wantPage(app, "/", "started by /app/procfile.js")

	if err := os.Symlink("missing", filepath.Join(repo.dir, "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	broken := s.push(repo, repo.commit("broken link"))
	s.waitStatus(app, broken, "failed", deployWait)
	s.wantReason(broken, "build_failed")
	s.wantPage(app, "/", "started by /app/procfile.js")

	repo.remove("Dockerfile")
	back := repo.commitApp(sampleConfig{})
	second := s.deployed(app, repo, back)
	wantAnswer(t, app, back, second)
	s.wantImages(app, auto, second)
	third := s.deployed(app, repo, repo.commit("next"))
	s.wantImages(app, second, third)
}

func (s *system) wantReason(id int64, want string) {
	s.t.Helper()
	var got string
	if err := s.st.Pool().QueryRow(testContext(s.t), `SELECT coalesce(reason_code, '') FROM deployments WHERE id = $1`, id).Scan(&got); err != nil || got != want {
		s.t.Fatalf("reason of deployment %d = %q, %v; want %q\n%s", id, got, err, want, lastLines(s.buildLog(id), 40))
	}
}

// 기준 7·8·16: 빌드할 수 없는 저장소는 까닭마다 다른 이유로 실패하고 로그에 그 출력이 있다. 중간 이미지는 남지 않고,
// 앞서 죽은 에이전트가 남긴 것은 다시 뜰 때 지운다.
func TestAutoBuildFailures(t *testing.T) {
	s := newSystem(t, systemOptions{maxBuilds: "4"})
	t.Run("builds", func(t *testing.T) {
		for name, c := range map[string]struct {
			files     map[string]string
			code, log string
		}{
			"no language":          {map[string]string{"README.md": "hello"}, "build_method_missing", "could not determine how to build the app"},
			"no start command":     {map[string]string{"package.json": `{"name":"demo"}`}, "start_command_missing", "No start command"},
			"broken railpack.json": {map[string]string{"package.json": `{"scripts":{"start":"node x.js"}}`, "railpack.json": "{"}, "build_failed", "railpack.json"},
			"unknown version":      {map[string]string{"package.json": `{"engines":{"node":"999.1.1"},"scripts":{"start":"node x.js"}}`}, "build_failed", "999.1.1"},
			"build command fails":  {map[string]string{"package.json": `{"scripts":{"build":"echo it-is-broken && exit 3","start":"node x.js"}}`}, "build_failed", "it-is-broken"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s := s.forSubtest(t)
				repo := newRepo(t)
				for file, content := range c.files {
					repo.write(file, content)
				}
				sha := repo.commit("app")
				app := s.registerApp(repo, appPort, "/")
				id := s.push(repo, sha)
				s.waitStatus(app, id, "failed", autoBuildWait)
				s.wantReason(id, c.code)
				if log := s.buildLog(id); !strings.Contains(log, c.log) {
					t.Errorf("the build log does not show %q:\n%s", c.log, lastLines(log, 60))
				}
			})
		}
	})
	if left := s.intermediateImages(); len(left) != 0 {
		t.Fatalf("intermediate images remain after the failures: %v", left)
	}

	s.agent.kill()
	source := sampleImage(t, "intermediate", sampleConfig{})
	left, other := s.intermediatePrefix()+"1-left", "liftoff-auto-build:"+uniqueName("other")
	docker(t, "tag", source, left)
	docker(t, "tag", source, other)
	t.Cleanup(func() { tryDocker("rmi", left, other) })
	s.restartAgent()
	eventually(t, deployWait, "the intermediate image of the dead agent to be removed", func() bool { return len(s.intermediateImages()) == 0 })
	if id := mustImageID(t, other); id == "" {
		t.Fatal("the image of another agent was removed")
	}
}

// 기준 15: 감지에서 저장소의 명령이 실행되지 않고, 빌드 명령은 자격 증명, 메타데이터, Docker 소켓, 다른 앱의 캐시 폴더에 닿지 않는다.
// 실제 클라우드에서는 같은 저장소를 test/cloudverify의 절차로 본다.
func TestAutoBuildIsolation(t *testing.T) {
	s := newSystem(t, systemOptions{})
	build := func(repo *gitRepo, app, cached string) {
		t.Helper()
		id := s.push(repo, repo.commit("probe"))
		s.autoBuilt(app, id)
		log := s.buildLog(id)
		detected, _, _ := strings.Cut(log, "==> docker build")
		if !strings.Contains(log, "autobuildprobe: 판정 = 통과") || !strings.Contains(log, "캐시 폴더의 파일 = "+cached+"개") || !strings.Contains(detected, "exec() is disabled") {
			t.Fatalf("want a passing probe and %s cached files:\n%s", cached, lastLines(log, 60))
		}
	}
	repos, apps := []*gitRepo{newRepo(t), newRepo(t)}, []string{}
	for _, repo := range repos {
		if err := os.CopyFS(repo.dir, os.DirFS(filepath.Join("..", "cloudverify", "buildcases", "auto-build"))); err != nil {
			t.Fatal(err)
		}
		apps = append(apps, s.registerApp(repo, appPort, "/"))
	}
	build(repos[0], apps[0], "0")
	build(repos[0], apps[0], "1") // 대조: 같은 앱은 자기 캐시를 다시 쓴다
	build(repos[1], apps[1], "0")
}
