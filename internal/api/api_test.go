package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

const (
	testSecret = "test-secret"
	repoURL    = "https://github.com/acme/blog.git"
	sha1       = "1111111111111111111111111111111111111111"
	sha2       = "2222222222222222222222222222222222222222"
	zeroSHA    = "0000000000000000000000000000000000000000"

	// testOperatorToken은 시험 서버의 운영 토큰이다. postJSON과 get이 토큰 API 경로에 보낸다.
	testOperatorToken = "test-operator-token"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv, _ := newServerWithDSN(t)
	return srv
}

// newServerWithDSN은 newServer와 같지만 시험용 스키마의 접속 주소도 돌려준다.
func newServerWithDSN(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	st, dsn := storetest.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := newEnabledDeployLatestServer(st, logger)
	t.Cleanup(srv.Close)
	return srv, dsn
}

func newEnabledDeployLatestServer(st *store.Store, logger *slog.Logger) *httptest.Server {
	server := api.New(st, queue.New(st, "api"), []byte(testSecret), testOperatorToken, logger)
	server.DeployLatestEnabled = true
	return httptest.NewServer(server.Handler())
}

func TestDeployLatestDisabled(t *testing.T) {
	st, _ := storetest.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := httptest.NewServer(api.New(st, queue.New(st, "api"), []byte(testSecret), testOperatorToken, logger).Handler())
	defer server.Close()
	status, body := postJSON(t, server.URL+"/apps/blog/deployments", "")
	if status != http.StatusServiceUnavailable || errorCode(body) != "deploy_latest_disabled" {
		t.Fatalf("disabled deploy latest = %d, %v", status, body)
	}
}

func do(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var body map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("response is not JSON: %s", raw)
		}
	}
	return resp.StatusCode, body
}

func errorCode(body map[string]any) string {
	detail, _ := body["error"].(map[string]any)
	code, _ := detail["code"].(string)
	return code
}

// postJSON은 토큰 API 경로에 운영 토큰과 함께 JSON 본문을 보낸다.
func postJSON(t *testing.T, url, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return do(t, req)
}

// get은 토큰 API 경로를 운영 토큰과 함께 조회한다.
func get(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return do(t, req)
}

func registerBlog(t *testing.T, srv *httptest.Server) {
	t.Helper()
	status, body := postJSON(t, srv.URL+"/apps", fmt.Sprintf(`{"name":"blog","repo_url":%q,"branch":"main"}`, repoURL))
	if status != http.StatusCreated {
		t.Fatalf("register app: %d %v", status, body)
	}
}

type hook struct {
	delivery  string
	event     string
	signature *string // nil이면 올바른 서명
	body      string
}

func pushBody(ref, after, cloneURL string, deleted bool) string {
	return fmt.Sprintf(`{"ref":%q,"after":%q,"deleted":%t,"repository":{"clone_url":%q}}`, ref, after, deleted, cloneURL)
}

func sendHook(t *testing.T, srv *httptest.Server, h hook) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", bytes.NewBufferString(h.body))
	if h.event == "" {
		h.event = "push"
	}
	req.Header.Set(webhook.HeaderEvent, h.event)
	if h.delivery != "" {
		req.Header.Set(webhook.HeaderDelivery, h.delivery)
	}
	switch {
	case h.signature == nil:
		req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(testSecret), []byte(h.body)))
	case *h.signature != "":
		req.Header.Set(webhook.HeaderSignature, *h.signature)
	}
	return do(t, req)
}

func history(t *testing.T, srv *httptest.Server, app string) []map[string]any {
	t.Helper()
	status, body := get(t, srv.URL+"/apps/"+app+"/deployments")
	if status != http.StatusOK {
		t.Fatalf("history: %d %v", status, body)
	}
	items := body["deployments"].([]any)
	out := make([]map[string]any, len(items))
	for i, item := range items {
		out[i] = item.(map[string]any)
	}
	return out
}

func TestGetAppHost(t *testing.T) {
	st, _ := storetest.New(t)
	_, err := st.CreateApp(t.Context(), store.NewApp{
		Name: "blog", RepoURL: repoURL, RepoKey: webhook.RepoKey(repoURL), Branch: "main", HealthPath: "/up", Port: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct{ domain, want string }{
		{"", "blog.localhost"},
		{"mainship.site", "blog.mainship.site"},
	} {
		t.Run(c.want, func(t *testing.T) {
			server := api.New(st, queue.New(st, "api"), []byte(testSecret), testOperatorToken, logger)
			server.AppDomain = c.domain
			srv := httptest.NewServer(server.Handler())
			defer srv.Close()
			status, body := get(t, srv.URL+"/apps/blog")
			if status != http.StatusOK || body["host"] != c.want {
				t.Fatalf("get app = %d %v, want 200 with host %q", status, body, c.want)
			}
		})
	}
}

func TestCreateApp(t *testing.T) {
	srv := newServer(t)

	status, body := postJSON(t, srv.URL+"/apps", fmt.Sprintf(`{"name":"blog","repo_url":%q,"branch":"main"}`, repoURL))
	if status != http.StatusCreated {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	// 헬스체크 경로와 포트는 기본값이 채워진다.
	if body["health_path"] != "/up" || body["port"] != float64(80) || body["host"] != "blog.localhost" {
		t.Fatalf("unexpected app: %v", body)
	}

	status, body = postJSON(t, srv.URL+"/apps", fmt.Sprintf(`{"name":"blog","repo_url":%q,"branch":"dev"}`, repoURL))
	if status != http.StatusConflict {
		t.Fatalf("duplicate name: status = %d, body = %v", status, body)
	}

	status, body = postJSON(t, srv.URL+"/apps", `{"name":"api","repo_url":"/tmp/repos/api","branch":"release/1.0","health_path":"/healthz","port":3000}`)
	if status != http.StatusCreated || body["health_path"] != "/healthz" || body["port"] != float64(3000) {
		t.Fatalf("custom port and path: %d %v", status, body)
	}

	status, body = get(t, srv.URL+"/apps/api")
	if status != http.StatusOK || body["branch"] != "release/1.0" {
		t.Fatalf("get app: %d %v", status, body)
	}
	if status, _ := get(t, srv.URL+"/apps/nope"); status != http.StatusNotFound {
		t.Fatalf("get unknown app: status = %d", status)
	}
}

func TestCreateAppValidation(t *testing.T) {
	srv := newServer(t)
	long := strings.Repeat("a", 33)
	tests := map[string]string{
		"empty name":          `{"name":"","repo_url":"https://example.com/r","branch":"main"}`,
		"uppercase name":      `{"name":"Blog","repo_url":"https://example.com/r","branch":"main"}`,
		"underscore in name":  `{"name":"my_blog","repo_url":"https://example.com/r","branch":"main"}`,
		"dot in name":         `{"name":"my.blog","repo_url":"https://example.com/r","branch":"main"}`,
		"leading hyphen":      `{"name":"-blog","repo_url":"https://example.com/r","branch":"main"}`,
		"trailing hyphen":     `{"name":"blog-","repo_url":"https://example.com/r","branch":"main"}`,
		"name too long":       `{"name":"` + long + `","repo_url":"https://example.com/r","branch":"main"}`,
		"missing repo":        `{"name":"blog","branch":"main"}`,
		"ssh repo":            `{"name":"blog","repo_url":"git@github.com:o/r.git","branch":"main"}`,
		"repo with password":  `{"name":"blog","repo_url":"https://user:pw@example.com/r","branch":"main"}`,
		"repo looks like opt": `{"name":"blog","repo_url":"--upload-pack=x","branch":"main"}`,
		"repo with space":     `{"name":"blog","repo_url":"https://example.com/a b","branch":"main"}`,
		"ext transport":       `{"name":"blog","repo_url":"ext::sh -c id","branch":"main"}`,
		"file without //":     `{"name":"blog","repo_url":"file:/tmp/repos/blog","branch":"main"}`,
		"file with host":      `{"name":"blog","repo_url":"file://host/tmp/repos/blog","branch":"main"}`,
		"missing branch":      `{"name":"blog","repo_url":"https://example.com/r"}`,
		"branch option":       `{"name":"blog","repo_url":"https://example.com/r","branch":"-x"}`,
		"branch with space":   `{"name":"blog","repo_url":"https://example.com/r","branch":"a b"}`,
		"repo leading space":  `{"name":"blog","repo_url":" https://example.com/r","branch":"main"}`,
		"repo port too large": `{"name":"blog","repo_url":"https://example.com:65536/r","branch":"main"}`,
		"health path no /":    `{"name":"blog","repo_url":"https://example.com/r","branch":"main","health_path":"up"}`,
		"health path NUL":     `{"name":"blog","repo_url":"https://example.com/r","branch":"main","health_path":"/up\u0000"}`,
		"health path space":   `{"name":"blog","repo_url":"https://example.com/r","branch":"main","health_path":"/a b"}`,
		"health path NBSP":    `{"name":"blog","repo_url":"https://example.com/r","branch":"main","health_path":"/a\u00a0b"}`,
		"health path C1":      `{"name":"blog","repo_url":"https://example.com/r","branch":"main","health_path":"/a\u0085b"}`,
		"repo with NBSP":      `{"name":"blog","repo_url":"https://example.com/a\u00a0b","branch":"main"}`,
		"port too large":      `{"name":"blog","repo_url":"https://example.com/r","branch":"main","port":70000}`,
		"negative port":       `{"name":"blog","repo_url":"https://example.com/r","branch":"main","port":-1}`,
		"unknown field":       `{"name":"blog","repo_url":"https://example.com/r","branch":"main","extra":1}`,
		"not json":            `name=blog`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			status, resp := postJSON(t, srv.URL+"/apps", body)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %v", status, resp)
			}
			if e, _ := resp["error"].(map[string]any); e == nil || e["code"] != "invalid_request" || e["message"] == "" {
				t.Fatalf("unexpected error body: %v", resp)
			}
		})
	}
	if status, _ := get(t, srv.URL+"/apps/blog"); status != http.StatusNotFound {
		t.Fatalf("rejected registration created an app (status %d)", status)
	}
}

// 기준 1(접수 부분): 유효한 push 웹훅은 after 커밋의 자동 배포를 대기 상태로 만든다.
func TestWebhookCreatesQueuedDeployment(t *testing.T) {
	srv := newServer(t)
	registerBlog(t, srv)

	status, body := sendHook(t, srv, hook{delivery: "d-1", body: pushBody("refs/heads/main", sha1, repoURL, false)})
	if status != http.StatusAccepted || body["result"] != "accepted" {
		t.Fatalf("webhook: %d %v", status, body)
	}
	// github.com의 저장소 주소는 끝의 .git 유무와 상관없이 맞춘다.
	status, body = sendHook(t, srv, hook{delivery: "d-2", body: pushBody("refs/heads/main", sha2, strings.TrimSuffix(repoURL, ".git"), false)})
	if status != http.StatusAccepted {
		t.Fatalf("webhook without .git: %d %v", status, body)
	}

	items := history(t, srv, "blog")
	if len(items) != 2 {
		t.Fatalf("history has %d records, want 2", len(items))
	}
	newest := items[0]
	if newest["commit_sha"] != sha2 || newest["kind"] != "auto" || newest["status"] != "queued" || newest["serving"] != false {
		t.Fatalf("unexpected record: %v", newest)
	}
	for _, key := range []string{"id", "created_at", "started_at", "finished_at"} {
		if _, ok := newest[key]; !ok {
			t.Fatalf("history record has no %q: %v", key, newest)
		}
	}
	if items[1]["commit_sha"] != sha1 {
		t.Fatalf("history is not newest-first: %v", items)
	}

	status, page := get(t, srv.URL+"/apps/blog/deployments?limit=1")
	if status != http.StatusOK || len(page["deployments"].([]any)) != 1 || page["proxy_mismatch"] != false || page["app"] != "blog" {
		t.Fatalf("limit=1: %d %v", status, page)
	}
	if status, _ := get(t, srv.URL+"/apps/blog/deployments?limit=0"); status != http.StatusBadRequest {
		t.Fatalf("limit=0: status = %d", status)
	}
	status, big := get(t, srv.URL+"/apps/blog/deployments?before=4294967296")
	if status != http.StatusOK || len(big["deployments"].([]any)) != len(items) {
		t.Fatalf("before=4294967296: %d %v", status, big)
	}
	for _, bad := range []string{"0", "abc"} {
		if status, _ := get(t, srv.URL+"/apps/blog/deployments?before="+bad); status != http.StatusBadRequest {
			t.Fatalf("before=%s: status = %d", bad, status)
		}
	}
	if status, _ := get(t, srv.URL+"/apps/nope/deployments"); status != http.StatusNotFound {
		t.Fatalf("history of unknown app: status = %d", status)
	}
}

// 배포 ID가 32비트 범위를 넘어도 before 커서가 그 값보다 오래된 기록만 돌려준다.
func TestHistoryBeforeCursorBeyond32Bits(t *testing.T) {
	srv, dsn := newServerWithDSN(t)
	registerBlog(t, srv)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `ALTER TABLE deployments ALTER COLUMN id RESTART WITH 8589934592`); err != nil {
		t.Fatal(err)
	}
	for i, sha := range []string{sha1, sha2} {
		if status, body := sendHook(t, srv, hook{delivery: fmt.Sprintf("d-%d", i), body: pushBody("refs/heads/main", sha, repoURL, false)}); status != http.StatusAccepted {
			t.Fatalf("webhook %d: %d %v", i, status, body)
		}
	}
	items := history(t, srv, "blog")
	if len(items) != 2 || items[0]["id"].(float64) <= 1<<32 {
		t.Fatalf("history = %v, want two records with ids above 2^32", items)
	}
	newestID := int64(items[0]["id"].(float64))
	status, page := get(t, fmt.Sprintf("%s/apps/blog/deployments?before=%d", srv.URL, newestID))
	got, _ := page["deployments"].([]any)
	if status != http.StatusOK || len(got) != 1 || got[0].(map[string]any)["commit_sha"] != sha1 {
		t.Fatalf("before=%d: %d %v, want only the older record", newestID, status, page)
	}
}

// 한도를 넘는 웹훅 본문은 서명을 보기 전에 413으로 거절한다.
func TestWebhookRejectsOversizedBody(t *testing.T) {
	srv := newServer(t)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", strings.NewReader(strings.Repeat("a", 25<<20+1)))
	req.Header.Set(webhook.HeaderEvent, "push")
	if status, body := do(t, req); status != http.StatusRequestEntityTooLarge || errorCode(body) != "payload_too_large" {
		t.Fatalf("status = %d, body = %v, want 413", status, body)
	}
}

// 기준 2: 서명이 틀리거나 없는 웹훅은 거절하고 배포를 만들지 않는다.
func TestWebhookRejectsBadSignature(t *testing.T) {
	srv := newServer(t)
	registerBlog(t, srv)
	body := pushBody("refs/heads/main", sha1, repoURL, false)
	missing := ""
	wrong := webhook.Sign([]byte("other-secret"), []byte(body))
	forOtherBody := webhook.Sign([]byte(testSecret), []byte(body+" "))

	for name, sig := range map[string]*string{"missing": &missing, "wrong secret": &wrong, "other body": &forOtherBody} {
		t.Run(name, func(t *testing.T) {
			status, resp := sendHook(t, srv, hook{delivery: "d-" + name, signature: sig, body: body})
			if status != http.StatusUnauthorized {
				t.Fatalf("status = %d, body = %v", status, resp)
			}
		})
	}
	if n := len(history(t, srv, "blog")); n != 0 {
		t.Fatalf("history has %d records, want 0", n)
	}
}

// 기준 3: 다른 저장소·브랜치, 태그, 브랜치 삭제는 배포를 만들지 않는다.
func TestWebhookIgnoresOtherPushes(t *testing.T) {
	srv := newServer(t)
	registerBlog(t, srv)
	tests := map[string]hook{
		"other repo":     {body: pushBody("refs/heads/main", sha1, "https://github.com/acme/other.git", false)},
		"other branch":   {body: pushBody("refs/heads/dev", sha1, repoURL, false)},
		"tag":            {body: pushBody("refs/tags/v1.0.0", sha1, repoURL, false)},
		"tag named main": {body: pushBody("refs/tags/main", sha1, repoURL, false)},
		"branch deleted": {body: pushBody("refs/heads/main", zeroSHA, repoURL, true)},
		"ping event":     {event: "ping", body: `{"zen":"Keep it logically awesome."}`},
	}
	for name, h := range tests {
		t.Run(name, func(t *testing.T) {
			h.delivery = "d-" + name
			status, resp := sendHook(t, srv, h)
			if status != http.StatusOK || resp["result"] != "ignored" || resp["reason"] == "" {
				t.Fatalf("status = %d, body = %v", status, resp)
			}
		})
	}
	if n := len(history(t, srv, "blog")); n != 0 {
		t.Fatalf("history has %d records, want 0", n)
	}
}

// 요구 3: 같은 전달 ID의 재전송은 배포를 만들지 않는다.
func TestWebhookDeduplicatesDelivery(t *testing.T) {
	srv := newServer(t)
	registerBlog(t, srv)
	h := hook{delivery: "same-id", body: pushBody("refs/heads/main", sha1, repoURL, false)}

	if status, body := sendHook(t, srv, h); status != http.StatusAccepted {
		t.Fatalf("first delivery: %d %v", status, body)
	}
	status, body := sendHook(t, srv, h)
	if status != http.StatusOK || body["result"] != "ignored" {
		t.Fatalf("redelivery: %d %v", status, body)
	}
	if n := len(history(t, srv, "blog")); n != 1 {
		t.Fatalf("history has %d records, want 1", n)
	}
}

func TestWebhookRequiresDeliveryID(t *testing.T) {
	srv := newServer(t)
	registerBlog(t, srv)
	status, body := sendHook(t, srv, hook{body: pushBody("refs/heads/main", sha1, repoURL, false)})
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	if n := len(history(t, srv, "blog")); n != 0 {
		t.Fatalf("history has %d records, want 0", n)
	}
}

// tokenRoutes는 운영 토큰을 요구하는 토큰 API 경로 8개다. 본문은 토큰이 맞으면 처리될 만한 값이다.
var tokenRoutes = []struct {
	name, method, path, body string
}{
	{"create app", http.MethodPost, "/apps", fmt.Sprintf(`{"name":"other","repo_url":%q,"branch":"main"}`, repoURL)},
	{"get app", http.MethodGet, "/apps/blog", ""},
	{"update app", http.MethodPatch, "/apps/blog", `{"deploy_timeout_seconds":60}`},
	{"history", http.MethodGet, "/apps/blog/deployments", ""},
	{"deploy latest", http.MethodPost, "/apps/blog/deployments", ""},
	{"redeploy", http.MethodPost, "/apps/blog/deployments/1/redeploy", ""},
	{"rollback", http.MethodPost, "/apps/blog/rollbacks", `{"deployment_id":1}`},
	{"resume", http.MethodPost, "/apps/blog/auto-deploy/resume", `{"deploy_latest":true}`},
}

func TestResumeWithoutDeployingLatest(t *testing.T) {
	srv, st, _, _ := newAuthServerWithStore(t)
	actionSetup["resume"](t, srv, st)
	records := len(history(t, srv, "blog"))

	status, body := postJSON(t, srv.URL+"/apps/blog/auto-deploy/resume", `{"deploy_latest":false}`)
	if _, created := body["deployment_id"]; status != http.StatusOK || created || body["auto_deploy_paused"] != false {
		t.Fatalf("resume without deployment = %d %v", status, body)
	}
	_, app := get(t, srv.URL+"/apps/blog")
	if app["auto_deploy_paused"] != false || len(history(t, srv, "blog")) != records {
		t.Fatal("resume should unpause the app without adding a deployment")
	}
}

func TestDeployLatestAPIWhilePaused(t *testing.T) {
	srv, st, dsn, _ := newAuthServerWithStore(t)
	q := agentQueue(t, st)
	releaseTurn(t, q, serveTwo(t, srv, q))
	// 롤백을 접수하면 자동 배포가 멈춘다. 그 롤백이 끝나기 전에는 최신 배포를 거절한다.
	if status, body := postJSON(t, srv.URL+"/apps/blog/rollbacks", `{"deployment_id":1}`); status != http.StatusAccepted {
		t.Fatalf("rollback: %d %v", status, body)
	}
	path := "/apps/blog/deployments"
	auth := "Bearer " + testOperatorToken

	before := dbSnapshot(t, dsn)
	status, _, raw := sendTokenAPI(t, srv, http.MethodPost, path, "", auth)
	var rejected map[string]any
	if err := json.Unmarshal(raw, &rejected); err != nil || status != http.StatusConflict || errorCode(rejected) != "rollback_unfinished" {
		t.Fatalf("deploy latest during rollback = %d %s", status, raw)
	}
	if after := dbSnapshot(t, dsn); after != before {
		t.Fatalf("rejected deploy latest changed the database: %s", after)
	}

	finishNext(t, q, deploy.Result{Outcome: deploy.Succeeded})
	status, _, raw = sendTokenAPI(t, srv, http.MethodPost, path, "", auth)
	var accepted struct {
		DeploymentID int64 `json:"deployment_id"`
		Paused       bool  `json:"auto_deploy_paused"`
	}
	if err := json.Unmarshal(raw, &accepted); err != nil || status != http.StatusAccepted || accepted.DeploymentID <= 0 || !accepted.Paused {
		t.Fatalf("deploy latest while paused = %d %s", status, raw)
	}
	items := history(t, srv, "blog")
	if len(items) != 4 || items[0]["id"] != float64(accepted.DeploymentID) || items[0]["kind"] != "deploy_latest" ||
		items[0]["status"] != "queued" || items[0]["commit_sha"] != "" {
		t.Fatalf("deploy latest history = %v", items)
	}
	_, app := get(t, srv.URL+"/apps/blog")
	if app["auto_deploy_paused"] != true {
		t.Fatalf("deploy latest changed auto deploy pause: %v", app)
	}
}

// 기준 24: 이력 API는 지금 서비스 중인 기록 하나를 표시하고, 실패한 기록에는 단계와 사유를, 끝난 기록에는 끝난 시각을,
// 대기 중인 기록에는 대기 사유를 준다. 상태마다 실제로 그렇게 기록되는 것은 queue 시험과 e2e가 확인한다.
func TestHistoryShowsServingFailureAndTimes(t *testing.T) {
	st, _ := storetest.New(t)
	clock := storetest.Freeze(st)
	srv := newEnabledDeployLatestServer(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer srv.Close()
	registerBlog(t, srv)
	// 배포 1은 서비스했던 기록, 2는 서비스 중, 3은 실패, 4는 에이전트 연결을 기다리는 롤백이다.
	q := agentQueue(t, st)
	pushBlog(t, srv, sha1)
	releaseTurn(t, q, serveTwo(t, srv, q))
	pushBlog(t, srv, sha2)
	finishNext(t, q, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "Dockerfile not found"})
	if status, body := postJSON(t, srv.URL+"/apps/blog/rollbacks", `{"deployment_id":1}`); status != http.StatusAccepted {
		t.Fatalf("rollback: %d %v", status, body)
	}
	clock.Advance(queue.AgentTimeout)
	if err := q.UpdateWaitingReasons(t.Context()); err != nil {
		t.Fatal(err)
	}

	items := history(t, srv, "blog")
	if len(items) != 4 {
		t.Fatalf("history has %d records, want 4", len(items))
	}
	queued, failed, serving, old := items[0], items[1], items[2], items[3]
	if reason, _ := queued["waiting_reason"].(string); queued["status"] != "queued" || queued["kind"] != "rollback" || !strings.Contains(reason, "is not connected") ||
		queued["finished_at"] != nil || queued["serving"] != false {
		t.Errorf("queued record = %v", queued)
	}
	failure, _ := failed["failure"].(map[string]any)
	if failed["status"] != "failed" || failed["kind"] != "auto" || failure["stage"] != "build" || failure["reason"] != "Dockerfile not found" {
		t.Errorf("failed record = %v, want the failure stage and reason", failed)
	}
	if serving["status"] != "succeeded" || serving["serving"] != true || old["serving"] != false {
		t.Errorf("serving = %v, old = %v; want only the newer succeeded record marked as serving", serving, old)
	}
	for _, rec := range []map[string]any{failed, serving, old} {
		at, _ := rec["finished_at"].(string)
		if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
			t.Errorf("finished_at of %v: %v", rec, err)
		}
		if _, ok := rec["failure"]; ok != (rec["status"] == "failed") {
			t.Errorf("record %v: failure is shown only for failed records", rec)
		}
	}
}

// publicHistory는 앱들의 공개 이력과 앱 정보를 글자열 하나로 읽는다.
func publicHistory(t *testing.T, srv *httptest.Server, apps ...string) string {
	t.Helper()
	var out strings.Builder
	for _, app := range apps {
		status, body := get(t, srv.URL+"/apps/"+app)
		if status != http.StatusOK {
			t.Fatalf("app %s: %d %v", app, status, body)
		}
		raw, _ := json.Marshal([]any{body, history(t, srv, app)})
		out.Write(raw)
		out.WriteString("\n")
	}
	return out.String()
}

// 다시 배포 요구 1·3·4: 끝난 기록은 결과와 관계없이 202로 받아 대기시키고, 앞선 작업이 있어도 unfinished_work로
// 거절하지 않는다. 끝나지 않았거나 커밋이 정해지지 않은 원본은 409 not_redeployable과 까닭을 주고 이력을 바꾸지 않는다.
func TestRedeployResponses(t *testing.T) {
	srv, st, _ := newFrozenBlogServer(t)
	const shopURL = "https://github.com/acme/shop.git"
	if status, body := postJSON(t, srv.URL+"/apps", fmt.Sprintf(`{"name":"shop","repo_url":%q,"branch":"main"}`, shopURL)); status != http.StatusCreated {
		t.Fatalf("register shop: %d %v", status, body)
	}
	// blog: 배포 1은 서비스했던 기록, 2는 서비스 중.
	q := agentQueue(t, st)
	releaseTurn(t, q, serveTwo(t, srv, q))

	redeploy := func(id any) (int, map[string]any) {
		t.Helper()
		return postJSON(t, fmt.Sprintf("%s/apps/blog/deployments/%v/redeploy", srv.URL, id), "")
	}
	accepted := func(source any, sha string) float64 {
		t.Helper()
		status, body := redeploy(source)
		id, _ := body["deployment_id"].(float64)
		if status != http.StatusAccepted || id == 0 || body["auto_deploy_paused"] != false {
			t.Fatalf("redeploy of %v: %d %v, want 202 with the new deployment", source, status, body)
		}
		rec := history(t, srv, "blog")[0]
		if rec["id"] != id || rec["kind"] != "redeploy" || rec["status"] != "queued" || rec["commit_sha"] != sha {
			t.Fatalf("new record = %v, want a queued redeploy of %s", rec, sha)
		}
		return id
	}
	// 서비스했던 기록과 서비스 중인 기록 모두 받고, 나중 것만 대기한다.
	first := accepted(1, sha1)
	accepted(2, sha2)
	if items := history(t, srv, "blog"); items[1]["id"] != first || items[1]["status"] != "skipped" {
		t.Fatalf("earlier redeploy = %v, want skipped", items[1])
	}
	// 진행 중인 배포가 있어도 받는다.
	turn, err := q.ClaimTurn(t.Context(), queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		t.Fatalf("claim: %v, %v", turn, err)
	}
	if job, err := q.StartNext(t.Context(), *turn); err != nil || job == nil {
		t.Fatalf("start: %v, %v", job, err)
	}
	running := history(t, srv, "blog")[0]["id"]
	accepted(1, sha1)

	type rejection struct {
		name, reason, source string
	}
	check := func(r rejection) {
		t.Helper()
		before := publicHistory(t, srv, "blog", "shop")
		status, body := redeploy(r.source)
		detail, _ := body["error"].(map[string]any)
		message, _ := detail["message"].(string)
		if status != http.StatusConflict || errorCode(body) != "not_redeployable" || !strings.Contains(message, r.reason) ||
			strings.Contains(message, "only a failed") {
			t.Errorf("redeploy of %s: %d %v, want 409 not_redeployable saying %q", r.name, status, body, r.reason)
		}
		if after := publicHistory(t, srv, "blog", "shop"); after != before {
			t.Errorf("redeploy of %s changed the history\nbefore:\n%s\nafter:\n%s", r.name, before, after)
		}
	}
	check(rejection{"a running deployment", "has not finished", fmt.Sprint(running)})
	status, body := postJSON(t, srv.URL+"/apps/blog/deployments", "")
	latest, _ := body["deployment_id"].(float64)
	if status != http.StatusAccepted || latest == 0 {
		t.Fatalf("deploy latest: %d %v", status, body)
	}
	check(rejection{"a queued deploy latest", "has not finished", fmt.Sprint(latest)})
	pushBlog(t, srv, sha2) // 대기 중인 최신 배포는 커밋이 정해지지 않은 채 건너뜀이 된다
	check(rejection{"a skipped deploy latest without a commit", "never resolved", fmt.Sprint(latest)})
}

// newFrozenBlogServer는 시계를 고정한 저장소로 blog 앱과 sha1의 대기 중인 배포 하나를 가진 서버를 만든다.
// 시계가 멈춰 있어 시험이 오래 걸려도 에이전트 연결이 끊긴 것으로 보이지 않는다.
func newFrozenBlogServer(t *testing.T) (*httptest.Server, *store.Store, string) {
	t.Helper()
	st, dsn := storetest.New(t)
	storetest.Freeze(st)
	srv := newEnabledDeployLatestServer(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(srv.Close)
	registerBlog(t, srv)
	pushBlog(t, srv, sha1)
	return srv, st, dsn
}

// resumeFirst는 실제 큐를 감싸, 핸들러가 앱을 읽은 뒤 다시 배포 접수에 들어온 순간 다른 요청의 재개(마지막 커밋 배포
// 지정)가 먼저 확정된 상황을 만든다. 재개를 실제 큐로 끝낸 뒤 원래 요청을 그대로 위임한다.
type resumeFirst struct {
	*queue.Queue
	resumed    *int64
	resumedErr error
}

func (r *resumeFirst) RequestRedeploy(ctx context.Context, appID, sourceID int64, conditions ...queue.AppCondition) (int64, bool, error) {
	r.resumed, r.resumedErr = r.ResumeAutoDeploy(ctx, appID, true)
	return r.Queue.RequestRedeploy(ctx, appID, sourceID, conditions...)
}

// 다시 배포 요구 6: 다시 배포의 202 응답은 접수할 때 본 멈춤 여부를 준다. 다시 배포 요청이 앱을 읽은 뒤 다른 요청의
// 재개가 먼저 확정되면, 다시 배포는 재개가 만든 자동 배포를 건너뛰고 멈추지 않았다고 답한다.
func TestRedeployReportsPauseSeenWhenAccepted(t *testing.T) {
	st, _ := storetest.New(t)
	storetest.Freeze(st)
	requests := &resumeFirst{Queue: queue.New(st, "api")}
	server := api.New(st, requests, []byte(testSecret), testOperatorToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	registerBlog(t, srv)
	pushBlog(t, srv, sha1)
	q := agentQueue(t, st)
	releaseTurn(t, q, serveTwo(t, srv, q))
	if status, body := postJSON(t, srv.URL+"/apps/blog/rollbacks", `{"deployment_id":1}`); status != http.StatusAccepted {
		t.Fatalf("rollback: %d %v", status, body)
	}
	finishNext(t, q, deploy.Result{Outcome: deploy.Succeeded})
	pushBlog(t, srv, sha2) // 멈춘 동안의 push. 재개가 이 커밋으로 자동 배포를 만든다
	if _, app := get(t, srv.URL+"/apps/blog"); app["auto_deploy_paused"] != true {
		t.Fatalf("app = %v, want auto deploy paused before the redeploy", app)
	}

	status, body := postJSON(t, srv.URL+"/apps/blog/deployments/2/redeploy", "")
	if requests.resumedErr != nil || requests.resumed == nil {
		t.Fatalf("resume = %v, %v; want a new auto deployment", requests.resumed, requests.resumedErr)
	}
	if status != http.StatusAccepted || body["auto_deploy_paused"] != false {
		t.Fatalf("redeploy after the resume: %d %v, want 202 with auto_deploy_paused false", status, body)
	}
	items := history(t, srv, "blog")
	if items[0]["id"] != body["deployment_id"] || items[0]["status"] != "queued" ||
		items[1]["id"] != float64(*requests.resumed) || items[1]["status"] != "skipped" {
		t.Fatalf("history = %v, want the redeploy queued after the resumed auto deployment was skipped", items[:2])
	}
	if _, app := get(t, srv.URL+"/apps/blog"); app["auto_deploy_paused"] != false {
		t.Fatalf("app = %v, want auto deploy resumed", app)
	}
}

// 기준 10·12·14: 롤백·재개·다시 배포를 거절할 때는 까닭에 맞는 HTTP 상태와 오류 코드를 주고 아무것도 바꾸지 않는다.
// 어떤 요청을 거절하는지는 queue 시험(TestRollbackTargetRules, TestRollbackRejectedOnceSwitchIsSent, TestRedeployRejectsSources,
// TestRedeployDuringRollback)이 확인하고, 여기서는 오류가 응답으로 바뀌는 것을 본다.
func TestActionRejections(t *testing.T) {
	srv, st, dsn, _ := newAuthServerWithStore(t)
	const shopURL = "https://github.com/acme/shop.git"
	if status, body := postJSON(t, srv.URL+"/apps", fmt.Sprintf(`{"name":"shop","repo_url":%q,"branch":"main"}`, shopURL)); status != http.StatusCreated {
		t.Fatalf("register shop: %d %v", status, body)
	}
	// blog: 배포 1은 서비스했던 기록, 2는 서비스 중, 3은 실패. shop: 배포 4는 성공.
	q := agentQueue(t, st)
	releaseTurn(t, q, serveTwo(t, srv, q))
	pushBlog(t, srv, sha2)
	finishNext(t, q, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "it failed"})
	if status, body := sendHook(t, srv, hook{delivery: "d-shop", body: pushBody("refs/heads/main", sha1, shopURL, false)}); status != http.StatusAccepted {
		t.Fatalf("webhook of shop: %d %v", status, body)
	}
	finishNext(t, q, deploy.Result{Outcome: deploy.Succeeded, Image: "sha256:shop-1"})

	type rejection struct {
		name, path, body string
		status           int
		code             string
	}
	// checkWith는 거절 응답의 상태와 코드를 보고, 요청 전후의 state가 같은지 본다.
	checkWith := func(state func() string, rows []rejection) {
		t.Helper()
		for _, r := range rows {
			before := state()
			status, _, raw := sendTokenAPI(t, srv, http.MethodPost, r.path, r.body, "Bearer "+testOperatorToken)
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil || status != r.status || errorCode(body) != r.code {
				t.Errorf("%s: %d %s, want %d %s", r.name, status, raw, r.status, r.code)
			}
			if after := state(); after != before {
				t.Errorf("%s: the rejected request changed the app\nbefore:\n%s\nafter:\n%s", r.name, before, after)
			}
		}
	}
	check := func(rows []rejection) {
		t.Helper()
		checkWith(func() string { return dbSnapshot(t, dsn) }, rows)
	}
	const rollbacks, resume = "/apps/blog/rollbacks", "/apps/blog/auto-deploy/resume"
	check([]rejection{
		{"rollback to the serving deployment", rollbacks, `{"deployment_id":2}`, http.StatusConflict, "already_serving"},
		{"rollback to a deployment that never served", rollbacks, `{"deployment_id":3}`, http.StatusConflict, "never_served"},
		{"rollback to a deployment of another app", rollbacks, `{"deployment_id":4}`, http.StatusNotFound, "deployment_not_found"},
		{"rollback to a missing deployment", rollbacks, `{"deployment_id":987654321}`, http.StatusNotFound, "deployment_not_found"},
		{"rollback without a deployment", rollbacks, `{}`, http.StatusBadRequest, "invalid_request"},
		{"redeploy of a deployment of another app", "/apps/blog/deployments/4/redeploy", "", http.StatusNotFound, "deployment_not_found"},
		{"redeploy of a missing deployment", "/apps/blog/deployments/987654321/redeploy", "", http.StatusNotFound, "deployment_not_found"},
	})

	// 진행 중인 배포나 롤백 때문에 거절할 때는 앱 조회와 배포 이력 API의 결과가 그대로인지 본다.
	apiState := func() string {
		t.Helper()
		status, app := get(t, srv.URL+"/apps/blog")
		if status != http.StatusOK {
			t.Fatalf("get app: %d %v", status, app)
		}
		return fmt.Sprint(app, history(t, srv, "blog"))
	}
	checkAPI := func(rows []rejection) {
		t.Helper()
		checkWith(apiState, rows)
	}

	// 기준 10: 진행 중인 배포가 전환 명령을 만든 뒤에는 롤백을 받지 않고, 그 배포는 그대로 끝나 서비스한다.
	pushBlog(t, srv, sha1)
	turn, err := q.ClaimTurn(t.Context(), queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		t.Fatalf("claim: %v, %v", turn, err)
	}
	job, err := q.StartNext(t.Context(), *turn)
	if err != nil || job == nil {
		t.Fatalf("start: %v, %v", job, err)
	}
	if _, err := q.CreateCommand(t.Context(), *job, queue.CommandSwitch, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	checkAPI([]rejection{
		{"rollback after the switch command", rollbacks, `{"deployment_id":1}`, http.StatusConflict, "switch_in_progress"},
	})
	if err := q.Finish(t.Context(), *job, deploy.Result{Outcome: deploy.Succeeded, Image: "sha256:image-5",
		Containers: []string{deploy.ContainerName(job.AppName, job.DeploymentID)}}); err != nil {
		t.Fatalf("finish the deployment after the rejected rollback: %v", err)
	}
	releaseTurn(t, q, turn)
	if newest := history(t, srv, "blog")[0]; newest["id"] != float64(job.DeploymentID) || newest["status"] != "succeeded" || newest["serving"] != true {
		t.Fatalf("newest record = %v, want deployment %d succeeded and serving", newest, job.DeploymentID)
	}
	if _, app := get(t, srv.URL+"/apps/blog"); app["auto_deploy_paused"] != false {
		t.Fatalf("app = %v, want auto deploy not paused by the rejected rollback", app)
	}

	// 끝나지 않은 롤백이 있는 동안.
	if status, body := postJSON(t, srv.URL+rollbacks, `{"deployment_id":1}`); status != http.StatusAccepted {
		t.Fatalf("rollback: %d %v", status, body)
	}
	unfinished := []rejection{
		{"second rollback", rollbacks, `{"deployment_id":1}`, http.StatusConflict, "rollback_unfinished"},
		{"resume during a rollback", resume, `{"deploy_latest":true}`, http.StatusConflict, "rollback_unfinished"},
		{"redeploy during a rollback", "/apps/blog/deployments/3/redeploy", "", http.StatusConflict, "rollback_unfinished"},
	}
	check(unfinished)
	// 롤백이 대기에서 실행으로 넘어간 뒤에도 같다.
	turn, err = q.ClaimTurn(t.Context(), queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		t.Fatalf("claim the rollback: %v, %v", turn, err)
	}
	rollback, err := q.StartNext(t.Context(), *turn)
	if err != nil || rollback == nil || rollback.Kind != store.KindRollback {
		t.Fatalf("start the rollback: %+v, %v", rollback, err)
	}
	if newest := history(t, srv, "blog")[0]; newest["kind"] != "rollback" || newest["status"] != "running" {
		t.Fatalf("newest record = %v, want a running rollback", newest)
	}
	checkAPI(append(unfinished,
		rejection{"rollback to another target during a running rollback", rollbacks, `{"deployment_id":2}`, http.StatusConflict, "rollback_unfinished"}))
	if _, app := get(t, srv.URL+"/apps/blog"); app["auto_deploy_paused"] != true {
		t.Fatalf("app = %v, want auto deploy paused while the rollback runs", app)
	}
	// 거절한 요청들은 실행 중인 롤백을 막지 않는다. 롤백은 끝나서 서비스하고 자동 배포는 멈춘 채다.
	if err := q.Finish(t.Context(), *rollback, deploy.Result{Outcome: deploy.Succeeded,
		Containers: []string{deploy.ContainerName(rollback.AppName, rollback.DeploymentID)}}); err != nil {
		t.Fatalf("finish the rollback after the rejected requests: %v", err)
	}
	releaseTurn(t, q, turn)
	if newest := history(t, srv, "blog")[0]; newest["id"] != float64(rollback.DeploymentID) || newest["status"] != "succeeded" || newest["serving"] != true {
		t.Fatalf("newest record = %v, want the rollback %d succeeded and serving", newest, rollback.DeploymentID)
	}
	if _, app := get(t, srv.URL+"/apps/blog"); app["auto_deploy_paused"] != true {
		t.Fatalf("app = %v, want auto deploy still paused after the rollback", app)
	}
}

// sendTokenAPI는 토큰 API 경로에 auth를 Authorization 헤더로 보낸다(빈 값이면 헤더 없음). 응답 헤더도 돌려준다.
func sendTokenAPI(t *testing.T, srv *httptest.Server, method, path, body, auth string) (int, http.Header, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw
}

// newAuthServer는 blog 앱과 대기 중인 배포 하나, 에이전트 토큰을 가진 서버를 만든다.
func newAuthServer(t *testing.T) (srv *httptest.Server, dsn, agentToken string) {
	t.Helper()
	srv, _, dsn, agentToken = newAuthServerWithStore(t)
	return srv, dsn, agentToken
}

// newAuthServerWithStore는 newAuthServer와 같지만 Store도 돌려준다. 시험이 배포를 진행시켜 상태를 만들 때 쓴다.
func newAuthServerWithStore(t *testing.T) (srv *httptest.Server, st *store.Store, dsn, agentToken string) {
	t.Helper()
	st, dsn = storetest.New(t)
	agentToken, err := st.IssueMachineToken(context.Background(), "edge")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv = newEnabledDeployLatestServer(st, logger)
	t.Cleanup(srv.Close)
	registerBlog(t, srv)
	if status, body := sendHook(t, srv, hook{delivery: "d-auth", body: pushBody("refs/heads/main", sha1, repoURL, false)}); status != http.StatusAccepted {
		t.Fatalf("webhook: %d %v", status, body)
	}
	return srv, st, dsn, agentToken
}

// agentQueue는 앱이 놓인 default 머신의 에이전트를 연결된 것으로 만들고, 서버 대신 배포를 진행시킬 Queue를 돌려준다.
func agentQueue(t *testing.T, st *store.Store) *queue.Queue {
	t.Helper()
	ctx := t.Context()
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "server")
	if _, err := q.Poll(ctx, machine, "agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	return q
}

// runNext는 가장 오래 기다린 배포를 시작해 res로 끝내고, 아직 놓지 않은 차례와 그 작업을 돌려준다.
// 성공인데 컨테이너를 적지 않았으면 그 배포의 컨테이너로 기록한다.
func runNext(t *testing.T, q *queue.Queue, res deploy.Result) (*queue.Turn, *queue.Job) {
	t.Helper()
	ctx := t.Context()
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		t.Fatalf("claim: %v, %v", turn, err)
	}
	job, err := q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("start: %v, %v", job, err)
	}
	if res.Outcome == deploy.Succeeded && res.Containers == nil {
		res.Containers = []string{deploy.ContainerName(job.AppName, job.DeploymentID)}
	}
	if err := q.Finish(ctx, *job, res); err != nil {
		t.Fatal(err)
	}
	return turn, job
}

func releaseTurn(t *testing.T, q *queue.Queue, turn *queue.Turn) {
	t.Helper()
	if err := q.ReleaseTurn(t.Context(), *turn, 0, 0, ""); err != nil {
		t.Fatal(err)
	}
}

// finishNext는 가장 오래 기다린 배포를 res로 끝내고 차례를 놓는다.
func finishNext(t *testing.T, q *queue.Queue, res deploy.Result) {
	t.Helper()
	turn, _ := runNext(t, q, res)
	releaseTurn(t, q, turn)
}

// pushBlog는 blog 저장소의 main에 sha를 push한 웹훅을 보낸다.
func pushBlog(t *testing.T, srv *httptest.Server, sha string) {
	t.Helper()
	if status, body := sendHook(t, srv, hook{delivery: "d-" + rand.Text(), body: pushBody("refs/heads/main", sha, repoURL, false)}); status != http.StatusAccepted {
		t.Fatalf("webhook: %d %v", status, body)
	}
}

// serveTwo는 대기 중인 배포를 image-1로 성공시키고 sha2의 push를 image-2로 성공시킨다. 처음 것은 서비스했던 기록,
// 나중 것은 서비스 중인 기록이 된다. 두 번째 배포의 차례는 놓지 않고 돌려준다.
func serveTwo(t *testing.T, srv *httptest.Server, q *queue.Queue) *queue.Turn {
	t.Helper()
	finishNext(t, q, deploy.Result{Outcome: deploy.Succeeded, Image: "sha256:image-1"})
	pushBlog(t, srv, sha2)
	turn, _ := runNext(t, q, deploy.Result{Outcome: deploy.Succeeded, Image: "sha256:image-2"})
	return turn
}

// 요구 2·3·4: 토큰 API 경로 7개는 토큰이 없거나, Bearer 형식이 아니거나, 틀리거나, 에이전트 토큰이면 401과
// WWW-Authenticate: Bearer, error.code=invalid_operator_token으로 답하고 앱 정보를 담지 않는다.
func TestTokenRoutesRequireOperatorToken(t *testing.T) {
	srv, _, agentToken := newAuthServer(t)
	for _, route := range tokenRoutes {
		for authName, auth := range map[string]string{
			"no token":    "",
			"not bearer":  "Token " + testOperatorToken,
			"wrong token": "Bearer wrong-" + testOperatorToken,
			"agent token": "Bearer " + agentToken,
		} {
			t.Run(route.name+"/"+authName, func(t *testing.T) {
				status, header, raw := sendTokenAPI(t, srv, route.method, route.path, route.body, auth)
				if status != http.StatusUnauthorized || header.Get("WWW-Authenticate") != "Bearer" {
					t.Fatalf("status = %d, WWW-Authenticate = %q, body = %s; want 401 with Bearer", status, header.Get("WWW-Authenticate"), raw)
				}
				var body map[string]any
				if err := json.Unmarshal(raw, &body); err != nil || errorCode(body) != "invalid_operator_token" || len(body) != 1 {
					t.Fatalf("body = %s, want only an error with code invalid_operator_token", raw)
				}
				for _, appInfo := range []string{"blog", repoURL, sha1} {
					if bytes.Contains(raw, []byte(appInfo)) {
						t.Errorf("the response contains app information %q: %s", appInfo, raw)
					}
				}
			})
		}
	}
}

// 요구 5: 운영 토큰은 서버 설정으로만 받는다. 같은 DB로 서버를 새 토큰과 함께 다시 띄우면 이전 토큰은
// 401 invalid_operator_token이고, 새 토큰으로는 이전 서버가 등록한 앱을 읽는다.
func TestOperatorTokenChangeOnSameDatabase(t *testing.T) {
	st, _ := storetest.New(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	before := httptest.NewServer(api.New(st, queue.New(st, "api"), []byte(testSecret), testOperatorToken, logger).Handler())
	t.Cleanup(before.Close)
	registerBlog(t, before)
	before.Close()

	const newToken = "rotated-operator-token"
	after := httptest.NewServer(api.New(st, queue.New(st, "api"), []byte(testSecret), newToken, logger).Handler())
	t.Cleanup(after.Close)
	status, header, raw := sendTokenAPI(t, after, http.MethodGet, "/apps/blog", "", "Bearer "+testOperatorToken)
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || status != http.StatusUnauthorized ||
		header.Get("WWW-Authenticate") != "Bearer" || errorCode(body) != "invalid_operator_token" {
		t.Fatalf("get app with the previous token: %d %s, want 401 invalid_operator_token", status, raw)
	}
	status, _, raw = sendTokenAPI(t, after, http.MethodGet, "/apps/blog", "", "Bearer "+newToken)
	body = nil
	if err := json.Unmarshal(raw, &body); err != nil || status != http.StatusOK || body["name"] != "blog" {
		t.Fatalf("get app with the new token: %d %s, want 200 with the app registered before the change", status, raw)
	}
}

// dbSnapshot은 앱·배포·작업 대기열·웹훅 전달 기록을 글자열 하나로 읽는다.
func dbSnapshot(t *testing.T, dsn string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var out strings.Builder
	for _, table := range []string{"apps", "deployments", "commands", "webhook_deliveries"} {
		var rows *string
		if err := conn.QueryRow(ctx, `SELECT json_agg(t ORDER BY t::text)::text FROM `+table+` t`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		out.WriteString(table + ": ")
		if rows != nil {
			out.WriteString(*rows)
		}
		out.WriteString("\n")
	}
	return out.String()
}

// actionSetup은 쓰기 경로마다, 올바른 운영 토큰이면 실제로 성공하고 DB를 바꾸도록 newAuthServer의 데이터(대기 중인
// 자동 배포 1)를 진행시킨다. 동작끼리 전제를 깨뜨릴 수 있어(롤백은 자동 배포를 멈춘다) 동작마다 서버를 따로 만든다.
var actionSetup = map[string]func(t *testing.T, srv *httptest.Server, st *store.Store){
	"create app":    nil,
	"update app":    nil,
	"deploy latest": nil,
	// 실패한 자동 배포 1은 다시 배포할 수 있다.
	"redeploy": func(t *testing.T, _ *httptest.Server, st *store.Store) {
		finishNext(t, agentQueue(t, st), deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "it failed"})
	},
	// 배포 1은 서비스된 적이 있고(성공, 이미지 있음), 지금은 다른 이미지의 배포 2가 서비스 중이다.
	"rollback": func(t *testing.T, srv *httptest.Server, st *store.Store) {
		q := agentQueue(t, st)
		releaseTurn(t, q, serveTwo(t, srv, q))
	},
	// 끝난 롤백으로 자동 배포가 멈춰 있고, 멈춘 동안 받아 건너뛴 push가 재개 때 고를 후보다.
	"resume": func(t *testing.T, srv *httptest.Server, st *store.Store) {
		q := agentQueue(t, st)
		releaseTurn(t, q, serveTwo(t, srv, q))
		if status, body := postJSON(t, srv.URL+"/apps/blog/rollbacks", `{"deployment_id":1}`); status != http.StatusAccepted {
			t.Fatalf("rollback: %d %v", status, body)
		}
		finishNext(t, q, deploy.Result{Outcome: deploy.Succeeded})
		pushBlog(t, srv, sha1)
	},
}

// 요구 3: 인증에 실패한 쓰기 요청은 아무것도 바꾸지 않는다. 쓰기 경로마다 올바른 토큰이면 성공하고 DB를 바꾸는
// 상태를 만들어, 같은 요청이 토큰 없음·Basic·틀린 토큰·에이전트 토큰이면 401이고 DB가 그대로인 것(a)과 운영
// 토큰이면 2xx이고 DB가 바뀌는 것(b)을 함께 확인한다.
func TestFailedOperatorAuthChangesNothing(t *testing.T) {
	for _, route := range tokenRoutes {
		if route.method == http.MethodGet {
			continue
		}
		t.Run(route.name, func(t *testing.T) {
			srv, st, dsn, agentToken := newAuthServerWithStore(t)
			if setup, ok := actionSetup[route.name]; !ok {
				t.Fatalf("no setup for %q", route.name)
			} else if setup != nil {
				setup(t, srv, st)
			}
			before := dbSnapshot(t, dsn)
			for _, auth := range []string{"", "Basic " + testOperatorToken, "Bearer wrong", "Bearer " + agentToken} {
				if status, _, raw := sendTokenAPI(t, srv, route.method, route.path, route.body, auth); status != http.StatusUnauthorized {
					t.Fatalf("with %q: status = %d, body = %s, want 401", auth, status, raw)
				}
			}
			if after := dbSnapshot(t, dsn); after != before {
				t.Fatalf("rejected requests changed the database\nbefore:\n%s\nafter:\n%s", before, after)
			}
			status, _, raw := sendTokenAPI(t, srv, route.method, route.path, route.body, "Bearer "+testOperatorToken)
			if status < 200 || status > 299 {
				t.Fatalf("with the operator token: status = %d, body = %s, want 2xx", status, raw)
			}
			if after := dbSnapshot(t, dsn); after == before {
				t.Fatalf("the accepted request did not change the database: %s", raw)
			}
		})
	}
}

// 요구 4: 에이전트 API는 에이전트 토큰으로만 검사한다. 운영 토큰만 담으면 401이고, 에이전트 토큰이면
// 운영 토큰 없이 poll·grant·result를 한다.
func TestAgentAPIIgnoresOperatorToken(t *testing.T) {
	srv, _, agentToken := newAuthServer(t)
	const commandID = "00000000-0000-4000-8000-000000000000"
	paths := map[string]string{
		"poll":   "/agent/v1/poll",
		"grant":  "/agent/v1/commands/" + commandID + "/grant",
		"result": "/agent/v1/commands/" + commandID + "/result",
	}
	bodies := map[string]string{
		"poll":   `{"instance_id":"i-1"}`,
		"grant":  `{"instance_id":"i-1"}`,
		"result": `{"instance_id":"i-1","outcome":"ok"}`,
	}
	for name, path := range paths {
		status, _, raw := sendTokenAPI(t, srv, http.MethodPost, path, bodies[name], "Bearer "+testOperatorToken)
		var body map[string]any
		json.Unmarshal(raw, &body)
		if status != http.StatusUnauthorized || errorCode(body) != "invalid_agent_token" {
			t.Errorf("%s with the operator token: %d %s, want 401 invalid_agent_token", name, status, raw)
		}
		if status, _, raw := sendTokenAPI(t, srv, http.MethodPost, path, bodies[name], "Bearer "+agentToken); status != http.StatusOK {
			t.Errorf("%s with the agent token: %d %s, want 200", name, status, raw)
		}
	}
}

// 요구 4: 웹훅은 서명으로만 검사한다. 운영 토큰 없이도 서명이 맞으면 접수하고, 서명을 빼고 운영 토큰만
// 보내면 401 invalid_signature다. /healthz와 /readyz는 토큰 없이 200이다.
func TestWebhookAndHealthIgnoreOperatorToken(t *testing.T) {
	srv := newServer(t)
	registerBlog(t, srv)
	body := pushBody("refs/heads/main", sha1, repoURL, false)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", strings.NewReader(body))
	req.Header.Set(webhook.HeaderEvent, "push")
	req.Header.Set(webhook.HeaderDelivery, "d-operator-only")
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	if status, resp := do(t, req); status != http.StatusUnauthorized || errorCode(resp) != "invalid_signature" {
		t.Fatalf("webhook with only the operator token: %d %v, want 401 invalid_signature", status, resp)
	}
	if n := len(history(t, srv, "blog")); n != 0 {
		t.Fatalf("history has %d records after a rejected webhook, want 0", n)
	}

	status, resp := sendHook(t, srv, hook{delivery: "d-signed", body: body})
	if status != http.StatusAccepted || resp["result"] != "accepted" {
		t.Fatalf("signed webhook without the operator token: %d %v, want 202", status, resp)
	}
	if items := history(t, srv, "blog"); len(items) != 1 || items[0]["commit_sha"] != sha1 {
		t.Fatalf("history = %v, want one deployment of %s", items, sha1)
	}

	health, _ := http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	if status, resp := do(t, health); status != http.StatusOK || resp["status"] != "ok" {
		t.Fatalf("healthz without a token: %d %v", status, resp)
	}
	ready, _ := http.NewRequest(http.MethodGet, srv.URL+"/readyz", nil)
	if status, resp := do(t, ready); status != http.StatusOK || resp["status"] != "ok" {
		t.Fatalf("readyz without a token: %d %v", status, resp)
	}
}
