package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// API로 등록하면 주소는 받은 그대로, 웹훅과 맞춰 볼 키는 정규화해 DB에 저장된다. github.com이 아닌 호스트에서는
// 경로를 글자 그대로 두고(".git"도 남는다), github.com에서는 경로의 대소문자와 끝의 "/", ".git"을 맞춘다.
func TestCreateAppStoresRepoKey(t *testing.T) {
	st, _ := storetest.New(t)
	srv := httptest.NewServer(api.New(st, queue.New(st, "api"), []byte(testSecret), testOperatorToken, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(srv.Close)

	otherURL := "https://Example.com/acme/blog.git"
	gitHubURL := "https://GitHub.com/Acme/Blog.git/"
	for name, url := range map[string]string{"blog": otherURL, "gh": gitHubURL} {
		body, _ := json.Marshal(map[string]any{"name": name, "repo_url": url, "branch": "main"})
		if status, resp := postJSON(t, srv.URL+"/apps", string(body)); status != http.StatusCreated {
			t.Fatalf("register %q: %d %v", url, status, resp)
		}
	}
	for name, want := range map[string][2]string{
		"blog": {otherURL, "https://example.com/acme/blog.git"},
		"gh":   {gitHubURL, "https://github.com/acme/blog"},
	} {
		app, err := st.AppByName(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		if app.RepoURL != want[0] || app.RepoKey != want[1] {
			t.Errorf("stored url %q, key %q, want url %q, key %q", app.RepoURL, app.RepoKey, want[0], want[1])
		}
	}
}

// 브랜치 이름은 저장하고 git 명령의 인자로 넘길 수 있는지만 본다. git의 이름 규칙은 다시 구현하지 않는다.
func TestCreateAppBranchNames(t *testing.T) {
	srv := newServer(t)
	accepted := []string{"main", "release/1.0", "release+fix", "feature/add_login", "v1.0", "user@fix", "기능/로그인",
		strings.Repeat("a", 255),
		// git이 받지 않는 이름도 등록은 된다. 어떤 push와도 맞지 않아 배포가 시작되지 않을 뿐이다.
		"@", "HEAD", "a..b", "release.lock"}
	for i, branch := range accepted {
		name := fmt.Sprintf("ok-%d", i)
		body, _ := json.Marshal(map[string]any{"name": name, "repo_url": "https://example.com/r", "branch": branch})
		status, resp := postJSON(t, srv.URL+"/apps", string(body))
		if status != http.StatusCreated || resp["branch"] != branch {
			t.Errorf("branch %q: status = %d, body = %v, want 201 with the branch as given", branch, status, resp)
		}
	}
	rejected := []string{"", "-x", "--upload-pack=x", "a b", "a\tb", "a\nb", "a\x00b", "a\u00a0b", "a\u0085b", "a\ufffdb",
		strings.Repeat("a", 256)}
	for _, branch := range rejected {
		body, _ := json.Marshal(map[string]any{"name": "bad", "repo_url": "https://example.com/r", "branch": branch})
		if status, resp := postJSON(t, srv.URL+"/apps", string(body)); status != http.StatusBadRequest {
			t.Errorf("branch %q: status = %d, body = %v, want 400", branch, status, resp)
		}
	}
}

// randomText는 압축되지 않는 n바이트 글자열이다. PostgreSQL은 긴 값을 압축해 인덱스에 넣으므로,
// 길이 한도는 압축되지 않는 값으로 확인해야 한다.
func randomText(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)[:n]
}

// randomBranch는 '-'로 시작하지 않는 무작위 브랜치 이름이다. base64url 글자는 '-'로 시작할 수 있어 검증이 거절한다.
func randomBranch(t *testing.T, n int) string {
	t.Helper()
	return "b" + randomText(t, n-1)
}

// 받은 등록은 그대로 저장되고 그대로 조회된다. 검증을 통과한 값이 저장에서 실패하면(500) 안 된다.
// 기준은 검증 코드가 아니라 실제 HTTP 해석과 PostgreSQL이다.
func TestCreateAppStoresWhatItAccepts(t *testing.T) {
	srv := newServer(t)
	longest := "https://example.com/" + randomText(t, 2048-len("https://example.com/"))
	for i, c := range []struct{ repoURL, branch, healthPath string }{
		{"https://GitHub.com:443/O/R.git", "main", "/up"},
		{"https://example.com/팀/앱", "기능/로그인", "/healthz?full=1"},
		{"http://example.com:8080/r/", "main", "/상태"},
		{"/tmp/repos/a://b", "main", "/"},
		{"file:///tmp/Repos/App.git", "main", "/up"},
		// 받는 가장 긴 주소와 브랜치. (repo_key, branch) 인덱스에 들어가야 한다.
		{longest, randomBranch(t, 255), "/" + randomText(t, 1023)},
		{"/" + randomText(t, 2047), randomBranch(t, 255), "/up"},
		// 유니코드 소문자가 더 긴 글자(U+023A는 2바이트, 소문자 U+2C65는 3바이트)도 키에서 그대로라 길어지지 않는다.
		{"https://github.com/" + strings.Repeat("\u023a", 1014) + "x", "main", "/up"},
		{"https://" + strings.Repeat("\u023a", 1019) + "/r", "main", "/up"},
	} {
		name := fmt.Sprintf("ok-%d", i)
		body, _ := json.Marshal(map[string]any{"name": name, "repo_url": c.repoURL, "branch": c.branch, "health_path": c.healthPath})
		if status, resp := postJSON(t, srv.URL+"/apps", string(body)); status != http.StatusCreated {
			t.Errorf("%.60q: status = %d, body = %v, want 201", c.repoURL, status, resp)
			continue
		}
		status, resp := get(t, srv.URL+"/apps/"+name)
		if status != http.StatusOK || resp["repo_url"] != c.repoURL || resp["branch"] != c.branch || resp["health_path"] != c.healthPath {
			t.Errorf("%.60q: read back status %d, %.200v", c.repoURL, status, resp)
		}
	}
	// 한도를 넘는 값은 저장을 시도하지 않고 거절한다. 주소는 2048, health_path는 1024바이트까지 받고(위의 사례) 한 바이트 더 길면 거절한다.
	for _, c := range []struct{ repoURL, healthPath string }{
		{"https://example.com/" + randomText(t, 2049-len("https://example.com/")), "/up"},
		{"https://example.com/r", "/" + randomText(t, 1024)},
	} {
		body, _ := json.Marshal(map[string]any{"name": "bad", "repo_url": c.repoURL, "branch": "main", "health_path": c.healthPath})
		if status, resp := postJSON(t, srv.URL+"/apps", string(body)); status != http.StatusBadRequest {
			t.Errorf("%.60q, health_path %.20q (%d bytes): status = %d, body = %v, want 400", c.repoURL, c.healthPath, len(c.healthPath), status, resp)
		}
	}
}

// 본문 한도(1MB)를 넘으면 400이 아니라 413으로 답하고 앱을 등록하지 않는다.
func TestCreateAppRejectsOversizedBody(t *testing.T) {
	srv := newServer(t)
	raw := `{"name":"big","repo_url":"https://example.com/r","branch":"main","health_path":"/` + strings.Repeat("a", 1<<20) + `"}`
	status, resp := postJSON(t, srv.URL+"/apps", raw)
	if status != http.StatusRequestEntityTooLarge || errorCode(resp) != "payload_too_large" {
		t.Fatalf("status = %d, body = %v, want 413", status, resp)
	}
	if status, _ := get(t, srv.URL+"/apps/big"); status != http.StatusNotFound {
		t.Fatalf("an oversized request registered the app (status %d)", status)
	}
}

// encoding/json은 잘못된 UTF-8 바이트와 짝이 없는 서로게이트 이스케이프(\uD800)를 U+FFFD로 바꿔 읽는다.
// 그런 값은 보낸 것과 다르므로, U+FFFD가 든 값으로 보고 거절한다.
func TestCreateAppRejectsInvalidUTF8(t *testing.T) {
	srv := newServer(t)
	for _, field := range []string{"branch", "repo_url", "health_path"} {
		values := map[string]string{"name": "blog", "repo_url": "https://example.com/r", "branch": "main", "health_path": "/up"}
		values[field] += "MARK"
		body, _ := json.Marshal(values)
		for what, replacement := range map[string]string{"invalid UTF-8": "\xea", "lone surrogate": `\uD800`} {
			raw := bytes.Replace(body, []byte("MARK"), []byte(replacement), 1)
			if status, resp := postJSON(t, srv.URL+"/apps", string(raw)); status != http.StatusBadRequest {
				t.Errorf("%s in %s (%s): status = %d, body = %v, want 400", what, field, raw, status, resp)
			}
		}
	}
	if status, _ := get(t, srv.URL+"/apps/blog"); status != http.StatusNotFound {
		t.Fatalf("a rejected request registered the app (status %d)", status)
	}
}

// 거절하는 기준은 본문이 아니라 저장할 값이다. 같은 이름의 필드가 두 번 오면 encoding/json이 뒤의 값을 쓰므로,
// 앞의 값에 잘못된 바이트가 있어도 저장되는 값(main)이 멀쩡하면 받는다.
func TestCreateAppDuplicateFieldUsesLastValue(t *testing.T) {
	srv := newServer(t)
	raw := "{\"name\":\"blog\",\"repo_url\":\"https://example.com/r\",\"branch\":\"main\xea\",\"branch\":\"main\"}"
	if status, resp := postJSON(t, srv.URL+"/apps", raw); status != http.StatusCreated {
		t.Fatalf("status = %d, body = %v, want 201", status, resp)
	}
	status, resp := get(t, srv.URL+"/apps/blog")
	if status != http.StatusOK {
		t.Fatalf("get: status = %d, body = %v", status, resp)
	}
	if got := resp["branch"]; got != "main" {
		t.Errorf("branch = %q, want %q", got, "main")
	}
}

// 유효한 객체 뒤에 다른 값이 이어지는 본문은 거절하고, 앞의 객체도 저장하지 않는다.
func TestCreateAppRejectsTrailingData(t *testing.T) {
	srv := newServer(t)
	app := `{"name":"blog","repo_url":"https://example.com/r","branch":"main"}`
	for _, body := range []string{app + app, app + ` 1`, app + ` {"name":"other"}`, app + ` x`} {
		if status, resp := postJSON(t, srv.URL+"/apps", body); status != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, body = %v, want 400", body, status, resp)
		}
	}
	if status, _ := get(t, srv.URL+"/apps/blog"); status != http.StatusNotFound {
		t.Fatalf("a rejected request registered the app (status %d)", status)
	}
	// 뒤에 공백만 있는 본문은 받는다.
	if status, resp := postJSON(t, srv.URL+"/apps", app+"\n  "); status != http.StatusCreated {
		t.Fatalf("trailing whitespace: status = %d, body = %v, want 201", status, resp)
	}
}

// 토큰 API 요청을 재전송해도 삭제하기 전에 읽은 ID로는 새 앱의 설정과 배포를 바꾸지 못한다.
func TestOperatorAppID(t *testing.T) {
	ctx := t.Context()
	st, _ := storetest.New(t)
	srv := newEnabledDeployLatestServer(st, slog.New(slog.DiscardHandler))
	defer srv.Close()
	owner, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	create := func(name string) store.UserApp {
		t.Helper()
		app, err := st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: name, Branch: "main", Port: 8080}, OwnerID: owner.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, sha1, 3)
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	url := srv.URL + "/apps/blog"
	old := create("blog")
	if status, body := get(t, url); status != 200 || body["id"] != float64(old.ID) {
		t.Errorf("read app: %d %v", status, body)
	}
	q := queue.New(st, "other")
	if err := q.Delete(ctx, old.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	finishDelete(t, agentQueue(t, st), old.ID)
	next := create("blog")
	other := create("shop")
	// 공개 동작으로 멈추려면 롤백이 필요한데, 그러면 아래 끝의 정상 ID 확인(재개·배포·다시 배포·롤백)이 달라져 직접 적는다.
	if _, err := st.Pool().Exec(ctx, "UPDATE apps SET auto_deploy_paused=true WHERE id=$1", next.ID); err != nil {
		t.Fatal(err)
	}
	const patch = `{"stop_timeout_seconds":42}`
	for _, change := range []struct{ path, body string }{
		{"", patch}, {"/deployments", ""}, {"/rollbacks", fmt.Sprintf(`{"deployment_id":%d}`, next.Last.ID)},
		{"/auto-deploy/resume", ""}, {fmt.Sprintf("/deployments/%d/redeploy", next.Last.ID), ""},
	} {
		for _, id := range []string{fmt.Sprint(old.ID), fmt.Sprint(other.ID), "", "bad", "0", "-1", "1&id=2"} {
			send := postJSON
			if change.path == "" {
				send = patchJSON
			}
			status, body := send(t, url+change.path+"?id="+id, change.body)
			if status != 404 || errorCode(body) != "app_not_found" {
				t.Errorf("%s?id=%s: %d %v", change.path, id, status, body)
			}
		}
	}
	for _, app := range []store.UserApp{next, other} {
		got, err := st.AppByName(ctx, app.Name)
		if err != nil || got.StopTimeoutSeconds != 0 || got.AutoDeployPaused != (app.ID == next.ID) {
			t.Fatalf("settings changed: %+v %v", got, err)
		}
		records, err := st.ListDeployments(ctx, app.ID, 0, 10)
		if err != nil || len(records) != 1 || records[0].ID != app.Last.ID || records[0].Status != store.StatusQueued {
			t.Fatalf("deployments changed: %+v %v", records, err)
		}
	}
	for _, query := range []string{fmt.Sprintf("?id=%d", next.ID), ""} {
		if status, body := patchJSON(t, url+query, patch); status != 200 || body["id"] != float64(next.ID) || body["stop_timeout_seconds"] != float64(42) {
			t.Fatalf("patch: %d %v", status, body)
		}
		if status, body := postJSON(t, url+"/auto-deploy/resume"+query, ""); status != 200 {
			t.Fatalf("resume: %d %v", status, body)
		}
		if status, body := postJSON(t, url+"/deployments"+query, ""); status != 202 {
			t.Fatalf("deploy: %d %v", status, body)
		}
		if status, body := postJSON(t, fmt.Sprintf("%s/deployments/%d/redeploy%s", url, next.Last.ID, query), ""); status != 202 {
			t.Fatalf("redeploy: %d %v", status, body)
		}
		if status, body := postJSON(t, url+"/rollbacks"+query, fmt.Sprintf(`{"deployment_id":%d}`, next.Last.ID)); status != 409 || errorCode(body) != "never_served" {
			t.Fatalf("rollback: %d %v", status, body)
		}
	}
}

// finishDelete는 Runner가 하듯 삭제를 요청한 앱을 일시 중지하는 차례를 잡아, 경로와 컨테이너를 지운 것으로 적고 삭제를 끝낸다.
func finishDelete(t *testing.T, q *queue.Queue, appID int64) {
	t.Helper()
	ctx := t.Context()
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Maintenance: true})
	if err != nil || turn == nil || turn.AppID != appID || turn.Purpose != queue.PurposeOffline {
		t.Fatalf("turn = %+v, %v, want the offline turn of app %d", turn, err, appID)
	}
	if _, err := q.BeginOffline(ctx, *turn); err != nil {
		t.Fatal(err)
	}
	if _, err := q.MarkOffline(ctx, *turn); err != nil {
		t.Fatal(err)
	}
	if err := q.FinishDelete(ctx, *turn); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorRollbackWithAppID(t *testing.T) {
	srv, st := newStoreServer(t)
	registerBlog(t, srv)
	pushBlog(t, srv, sha1)
	q := agentQueue(t, st)
	releaseTurn(t, q, serveTwo(t, srv, q))
	url := srv.URL + "/apps/blog"
	status, app := get(t, url)
	if status != 200 || app["id"] == nil {
		t.Fatal(status, app)
	}
	if status, body := postJSON(t, fmt.Sprintf("%s/rollbacks?id=%v", url, app["id"]), `{"deployment_id":1}`); status != http.StatusAccepted || body["auto_deploy_paused"] != true {
		t.Fatal(status, body)
	}
}
