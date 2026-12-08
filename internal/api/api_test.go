package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"github.com/sena-1212/liftoff/internal/webhook"
)

const (
	testSecret = "test-secret"
	repoURL    = "https://github.com/acme/blog.git"
	sha1       = "1111111111111111111111111111111111111111"
	sha2       = "2222222222222222222222222222222222222222"
	zeroSHA    = "0000000000000000000000000000000000000000"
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
	srv := httptest.NewServer(api.New(st, []byte(testSecret), logger).Handler())
	t.Cleanup(srv.Close)
	return srv, dsn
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

func postJSON(t *testing.T, url, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return do(t, req)
}

func get(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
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

// 앱 등록 전에 온 전달은 등록 뒤에 다시 보내도 무시된다.
func TestWebhookRedeliveryAfterRegistrationStaysIgnored(t *testing.T) {
	srv := newServer(t)
	h := hook{delivery: "early-id", body: pushBody("refs/heads/main", sha1, repoURL, false)}

	status, body := sendHook(t, srv, h)
	if status != http.StatusOK || body["result"] != "ignored" {
		t.Fatalf("delivery before registration: %d %v", status, body)
	}
	registerBlog(t, srv)
	status, body = sendHook(t, srv, h)
	if status != http.StatusOK || body["result"] != "ignored" {
		t.Fatalf("redelivery after registration: %d %v", status, body)
	}
	if n := len(history(t, srv, "blog")); n != 0 {
		t.Fatalf("history has %d records, want 0", n)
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
