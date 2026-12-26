//go:build e2e

package e2e

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

// appJSON은 앱이 path에서 돌려준 JSON을 v에 읽는다.
func (s *system) appJSON(app, path string, v any) {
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
	if err != nil || resp.StatusCode != http.StatusOK || json.Unmarshal(body, v) != nil {
		s.t.Fatalf("GET %s of the app: status %d (%v)", path, resp.StatusCode, err)
	}
}

// wantAppEnv는 실행 중인 앱이 want의 변수를 그 값대로 읽고 absent의 변수는 없는지 본다. 값은 출력하지 않는다.
func (s *system) wantAppEnv(app string, want map[string]string, absent ...string) {
	s.t.Helper()
	var env map[string]string
	s.appJSON(app, "/env", &env)
	for name, value := range want {
		if got, ok := env[name]; !ok || got != value {
			s.t.Fatalf("the app reads %s: present %v, %d bytes; want the saved %d bytes", name, ok, len(got), len(value))
		}
	}
	for _, name := range absent {
		if _, ok := env[name]; ok {
			s.t.Fatalf("the app still has %s", name)
		}
	}
}

// buildEnv는 빌드의 RUN에서 보인 환경 변수와 비밀값의 SHA-256이다.
type buildEnv struct {
	Env, Secrets map[string]string
}

// 기준 1, 3, 5, 7, 10, 17, 23: 실제 에이전트, Docker, 프록시로 변수를 빌드와 실행에 주고, 바꾸고, 지운다. 앱이 읽은 값은 넣은 그대로이고,
// 비밀값은 DB, 로그, 이미지에 없다.
func TestUserAppEnv(t *testing.T) {
	random := func(prefix string) string {
		raw := make([]byte, 24)
		rand.Read(raw)
		return prefix + base64.RawURLEncoding.EncodeToString(raw)
	}
	key, nextKey, color, hidden := random("key-"), random("next-"), random("color-"), random("hidden-")
	pemLines := []string{random("pem1"), random("pem2")}
	pem := "-----BEGIN SAMPLE DATA-----\n" + strings.Join(pemLines, "\n") + "\n-----END SAMPLE DATA-----\n"

	repo := newRepo(t)
	repo.commitApp(sampleConfig{})
	dockerfile, err := os.ReadFile(filepath.Join(repo.dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	repo.write("Dockerfile", string(dockerfile)+`
RUN ["/sampleapp", "record-env", "/undeclared.json"]
ARG VITE_COLOR
RUN --mount=type=secret,id=API_KEY --mount=type=secret,id=PEM ["/sampleapp", "record-env", "/declared.json"]
`)
	sha := repo.commit("reads variables")
	var head atomic.Value
	head.Store(sha)
	s, _, owner := removalSystem(t, repo, &head, newOwnProxy(t))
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

	created := s.webApp(owner, "POST", "/api/apps", quote(map[string]any{"name": app, "owner": "o", "repo": "r", "branch": "main", "port": appPort, "health_path": appHealthPath,
		"env": []variable{{"name": "API_KEY", "value": key}, {"name": "PEM", "value": pem}, {"name": "EMPTY", "value": ""},
			{"name": "VITE_COLOR", "value": color}, {"name": "HIDDEN_PLAIN", "value": hidden, "secret": false}}}), 201)
	first := s.history(app)[0].ID
	s.waitStatus(app, first, "succeeded", deployWait)
	s.wantAnswer(app, sha, first)
	port := fmt.Sprint(appPort)
	s.wantAppEnv(app, map[string]string{"API_KEY": key, "PEM": pem, "EMPTY": "", "VITE_COLOR": color, "HIDDEN_PLAIN": hidden, "PORT": port})

	// 빌드에서는 적은 변수만, 적은 명령에서만 보인다.
	var undeclared, declared buildEnv
	s.appJSON(app, "/build-env/undeclared", &undeclared)
	s.appJSON(app, "/build-env/declared", &declared)
	for _, name := range []string{"API_KEY", "PEM", "EMPTY", "VITE_COLOR", "HIDDEN_PLAIN"} {
		if _, ok := undeclared.Env[name]; ok {
			t.Errorf("%s is visible in a build step that did not declare it", name)
		}
		if _, ok := declared.Env[name]; ok != (name == "VITE_COLOR") {
			t.Errorf("%s in the environment of the declaring build step: %v", name, ok)
		}
	}
	sum := func(v string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(v))) }
	if len(undeclared.Secrets) != 0 || declared.Env["VITE_COLOR"] != color || !maps.Equal(declared.Secrets, map[string]string{"API_KEY": sum(key), "PEM": sum(pem)}) {
		t.Fatalf("build secrets without a mount %d, with the mounts %d; want none, and the two saved values", len(undeclared.Secrets), len(declared.Secrets))
	}

	save := func(set []variable, unset ...string) {
		t.Helper()
		s.webApp(owner, "PATCH", fmt.Sprintf("/api/apps/%s/env?id=%d", app, created.ID), quote(map[string]any{"set": set, "unset": unset}), 200)
	}
	deployEnv := func(want string) int64 {
		t.Helper()
		s.webApp(owner, "POST", fmt.Sprintf("/api/apps/%s/env/deployments?id=%d", app, created.ID), "", 202)
		id := s.history(app)[0].ID
		if rec := s.waitStatus(app, id, want, deployWait); rec.Kind != "env_change" || rec.CommitSHA != sha {
			t.Fatalf("deployment = %+v, want an environment change of the serving commit", rec)
		}
		return id
	}

	// 비밀값만 바꾸면 빌드하지 않고 같은 이미지로 뜬다. 최신 커밋은 배포하지 않는다.
	head.Store(repo.commit("newer code"))
	save([]variable{{"name": "API_KEY", "value": nextKey}})
	secretOnly := deployEnv("succeeded")
	s.wantAnswer(app, sha, first)
	s.wantAppEnv(app, map[string]string{"API_KEY": nextKey, "PEM": pem, "VITE_COLOR": color, "PORT": port})
	if n := s.buildCount(secretOnly); n != 0 {
		t.Fatalf("a change of a secret sent %d build commands", n)
	}

	// PORT를 저장만 한 동안 프록시가 앱을 잃어도 서비스 중인 포트로 다시 연결한다.
	save([]variable{{"name": "PORT", "value": "9000"}}, "EMPTY")
	s.loseApp(app)
	s.eventuallyAnswers(app, sha, first)
	s.wantAppEnv(app, map[string]string{"PORT": port, "EMPTY": ""})
	moved := deployEnv("succeeded")
	s.wantAnswer(app, sha, moved)
	s.wantAppEnv(app, map[string]string{"PORT": "9000", "API_KEY": nextKey}, "EMPTY")
	s.loseApp(app)
	s.eventuallyAnswers(app, sha, moved)

	// 새 값으로 뜬 앱이 준비 확인에 실패하면 이전 버전이 이전 값으로 서비스한다.
	save([]variable{{"name": "SAMPLE_HEALTH_FAIL", "value": "yes"}})
	deployEnv("failed")
	s.wantAnswer(app, sha, moved)
	s.wantAppEnv(app, map[string]string{"PORT": "9000", "API_KEY": nextKey}, "SAMPLE_HEALTH_FAIL")

	// PORT를 지우면 앱을 만들 때 정한 포트로 돌아간다.
	save(nil, "SAMPLE_HEALTH_FAIL", "PORT")
	back := deployEnv("succeeded")
	s.wantAnswer(app, sha, back)
	s.wantAppEnv(app, map[string]string{"PORT": port, "PEM": pem}, "SAMPLE_HEALTH_FAIL")

	secrets := append([]string{key, nextKey}, pemLines...)
	s.wantNoEnv(app, secrets, hidden, func(image string) {
		search := []string{"run", "--rm", "--network", "none", "--entrypoint", "/sampleapp", image, "search", "/declared.json"}
		for _, value := range secrets {
			search = append(search, base32.StdEncoding.EncodeToString([]byte(value)))
		}
		docker(t, search...)
	})
}

// wantNoEnv는 비밀값이 DB의 모든 표, 서버와 에이전트의 로그, 앱의 이미지에 없고, plain이 DB와 로그에 없는지 본다.
// searchFiles는 이미지의 파일에 비밀값이 있으면 시험을 멈춘다.
func (s *system) wantNoEnv(app string, secrets []string, plain string, searchFiles func(image string)) {
	s.t.Helper()
	ctx, db := testContext(s.t), s.st.Pool()
	var forms []string
	for _, value := range append([]string{plain}, secrets...) {
		forms = append(forms, value, base64.StdEncoding.EncodeToString([]byte(value)), hex.EncodeToString([]byte(value)))
	}
	var redacted bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM build_log_chunks WHERE body LIKE '%build secret API_KEY: [redacted]%')`).Scan(&redacted); err != nil || !redacted {
		s.t.Fatalf("the build log shows the printed secret as redacted: %v, %v", redacted, err)
	}
	places := map[string]string{}
	for name, file := range map[string]string{"server log": s.serverLog, "agent log": s.agent.log} {
		content, err := os.ReadFile(file)
		if err != nil || len(content) == 0 {
			s.t.Fatalf("%s: %d bytes, %v", name, len(content), err)
		}
		places[name] = string(content)
	}
	for place, content := range places {
		for _, form := range forms {
			if strings.Contains(content, form) {
				s.t.Errorf("a value is in the %s", place)
			}
		}
	}
	rows, err := db.Query(ctx, `SELECT quote_ident(table_schema) || '.' || quote_ident(table_name) FROM information_schema.tables
		WHERE table_type = 'BASE TABLE' AND table_schema NOT IN ('pg_catalog', 'information_schema')`)
	if err != nil {
		s.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		s.t.Fatalf("tables = %q, %v", tables, err)
	}
	for _, table := range tables {
		var n int
		if err := db.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s AS row, unnest($1::text[]) AS form WHERE strpos(row::text, form) > 0`, table), forms).Scan(&n); err != nil {
			s.t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			s.t.Errorf("a value is in %d places of %s", n, table)
		}
	}
	images := labeledImages(s.t, app)
	if len(images) == 0 {
		s.t.Fatal("no app image")
	}
	for _, image := range images {
		settings := docker(s.t, "history", "--no-trunc", image) + docker(s.t, "image", "inspect", image)
		for _, value := range secrets {
			if strings.Contains(settings, value) {
				s.t.Errorf("a secret is in the history or settings of image %s", image)
			}
		}
		searchFiles(image)
	}
}
