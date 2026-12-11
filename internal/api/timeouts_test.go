package api_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// patchJSON은 관리 경로에 운영자 토큰과 함께 PATCH 요청을 보낸다.
func patchJSON(t *testing.T, url, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPatch, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return do(t, req)
}

func newStoreServer(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	st, _ := storetest.New(t)
	srv := httptest.NewServer(api.New(st, []byte(testSecret), testOperatorToken, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(srv.Close)
	return srv, st
}

func timeoutsOf(t *testing.T, st *store.Store, name string) (deploy, stop int) {
	t.Helper()
	app, err := st.AppByName(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return app.DeployTimeoutSeconds, app.StopTimeoutSeconds
}

func createBody(extra string) string {
	return fmt.Sprintf(`{"name":"blog","repo_url":%q,"branch":"main"%s}`, repoURL, extra)
}

// 값을 주지 않고 등록한 앱은 기본값(30초, 10초)으로 보이고 저장은 "정하지 않음"이다. 그래서 에이전트에 따로 정한
// 설정이 있으면 그것을 따르는 기존 동작이 그대로다.
func TestCreateAppTimeoutDefaults(t *testing.T) {
	srv, st := newStoreServer(t)
	status, body := postJSON(t, srv.URL+"/apps", createBody(""))
	if status != http.StatusCreated || body["deploy_timeout_seconds"] != float64(30) || body["stop_timeout_seconds"] != float64(10) {
		t.Fatalf("status = %d, body = %v, want 30 and 10", status, body)
	}
	if d, s := timeoutsOf(t, st, "blog"); d != 0 || s != 0 {
		t.Fatalf("stored %d and %d, want 0 (not set)", d, s)
	}
	// 0을 보내도 같다(port와 같은 규칙).
	if status, _ := postJSON(t, srv.URL+"/apps", strings.Replace(createBody(`,"deploy_timeout_seconds":0,"stop_timeout_seconds":0`), "blog", "zero", 1)); status != http.StatusCreated {
		t.Fatalf("zero values: status = %d, want 201", status)
	}
	if d, s := timeoutsOf(t, st, "zero"); d != 0 || s != 0 {
		t.Fatalf("stored %d and %d for explicit zeros, want 0", d, s)
	}
}

// 등록할 때 정한 값은 응답과 저장에 그대로 나온다. 경계 값(1, 상한)도 받는다.
func TestCreateAppWithTimeouts(t *testing.T) {
	srv, st := newStoreServer(t)
	for name, c := range map[string]struct{ deploy, stop int }{
		"slow":   {120, 45},
		"lowest": {1, 1},
		"top":    {300, 120},
	} {
		body := fmt.Sprintf(`{"name":%q,"repo_url":%q,"branch":"main","deploy_timeout_seconds":%d,"stop_timeout_seconds":%d}`, name, repoURL, c.deploy, c.stop)
		status, resp := postJSON(t, srv.URL+"/apps", body)
		if status != http.StatusCreated || resp["deploy_timeout_seconds"] != float64(c.deploy) || resp["stop_timeout_seconds"] != float64(c.stop) {
			t.Fatalf("%s: status = %d, body = %v", name, status, resp)
		}
		if d, s := timeoutsOf(t, st, name); d != c.deploy || s != c.stop {
			t.Errorf("%s: stored %d and %d, want %d and %d", name, d, s, c.deploy, c.stop)
		}
	}
}

// 범위 밖의 값은 등록하지 않고 거절한다.
func TestCreateAppRejectsTimeoutsOutOfRange(t *testing.T) {
	srv, _ := newStoreServer(t)
	for name, extra := range map[string]string{
		"deploy negative":     `,"deploy_timeout_seconds":-1`,
		"deploy over the max": `,"deploy_timeout_seconds":301`,
		"stop negative":       `,"stop_timeout_seconds":-1`,
		"stop over the max":   `,"stop_timeout_seconds":121`,
		"deploy fraction":     `,"deploy_timeout_seconds":1.5`,
		"deploy string":       `,"deploy_timeout_seconds":"30"`,
		// 나노초로 바꾸면 int64를 넘쳐 음수가 되는 값이다(9223372037초).
		"deploy overflows as nanoseconds": `,"deploy_timeout_seconds":9223372037`,
		"stop overflows as nanoseconds":   `,"stop_timeout_seconds":9223372037`,
		"deploy max int64":                `,"deploy_timeout_seconds":9223372036854775807`,
		"deploy beyond int64":             `,"deploy_timeout_seconds":9223372036854775808`,
	} {
		t.Run(name, func(t *testing.T) {
			status, resp := postJSON(t, srv.URL+"/apps", createBody(extra))
			if status != http.StatusBadRequest || errorCode(resp) != "invalid_request" {
				t.Fatalf("status = %d, body = %v, want 400 invalid_request", status, resp)
			}
		})
	}
	if status, _ := get(t, srv.URL+"/apps/blog"); status != http.StatusNotFound {
		t.Fatalf("a rejected request registered the app (status %d)", status)
	}
}

// 등록된 앱도 바꿀 수 있다. 보낸 필드만 바뀌고, 0은 기본값으로 되돌린다.
func TestUpdateAppTimeouts(t *testing.T) {
	srv, st := newStoreServer(t)
	registerBlog(t, srv)

	status, body := patchJSON(t, srv.URL+"/apps/blog", `{"deploy_timeout_seconds":90}`)
	if status != http.StatusOK || body["deploy_timeout_seconds"] != float64(90) || body["stop_timeout_seconds"] != float64(10) || body["name"] != "blog" {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	if d, s := timeoutsOf(t, st, "blog"); d != 90 || s != 0 {
		t.Fatalf("stored %d and %d, want 90 and 0", d, s)
	}
	// 다른 필드만 보내면 앞서 정한 값은 그대로다.
	if status, body = patchJSON(t, srv.URL+"/apps/blog", `{"stop_timeout_seconds":60}`); status != http.StatusOK || body["deploy_timeout_seconds"] != float64(90) || body["stop_timeout_seconds"] != float64(60) {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	if status, body = get(t, srv.URL+"/apps/blog"); status != http.StatusOK || body["deploy_timeout_seconds"] != float64(90) || body["stop_timeout_seconds"] != float64(60) {
		t.Fatalf("get: status = %d, body = %v", status, body)
	}
	// 0은 기본값으로 되돌린다.
	if status, body = patchJSON(t, srv.URL+"/apps/blog", `{"deploy_timeout_seconds":0,"stop_timeout_seconds":0}`); status != http.StatusOK || body["deploy_timeout_seconds"] != float64(30) || body["stop_timeout_seconds"] != float64(10) {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	if d, s := timeoutsOf(t, st, "blog"); d != 0 || s != 0 {
		t.Fatalf("stored %d and %d after the reset, want 0", d, s)
	}
}

// 잘못된 수정 요청은 아무것도 바꾸지 않는다. 없는 앱은 404다.
func TestUpdateAppRejections(t *testing.T) {
	srv, st := newStoreServer(t)
	registerBlog(t, srv)
	if status, _ := patchJSON(t, srv.URL+"/apps/blog", `{"deploy_timeout_seconds":90,"stop_timeout_seconds":30}`); status != http.StatusOK {
		t.Fatal("setup failed")
	}
	for name, body := range map[string]string{
		"empty object":             `{}`,
		"no body":                  ``,
		"null values":              `{"deploy_timeout_seconds":null}`,
		"deploy over max":          `{"deploy_timeout_seconds":301}`,
		"stop over max":            `{"stop_timeout_seconds":121}`,
		"negative":                 `{"deploy_timeout_seconds":-5}`,
		"overflows as nanoseconds": `{"deploy_timeout_seconds":9223372037}`,
		"stop overflows":           `{"stop_timeout_seconds":9223372037}`,
		"max int64":                `{"deploy_timeout_seconds":9223372036854775807}`,
		"beyond int64":             `{"stop_timeout_seconds":9223372036854775808}`,
		"one valid, one bad":       `{"deploy_timeout_seconds":100,"stop_timeout_seconds":500}`,
		"unknown field":            `{"deploy_timeout_seconds":100,"port":81}`,
		"not json":                 `deploy_timeout_seconds=100`,
		"trailing value":           `{"deploy_timeout_seconds":100}{}`,
	} {
		t.Run(name, func(t *testing.T) {
			status, resp := patchJSON(t, srv.URL+"/apps/blog", body)
			if status != http.StatusBadRequest || errorCode(resp) != "invalid_request" {
				t.Fatalf("status = %d, body = %v, want 400 invalid_request", status, resp)
			}
			if d, s := timeoutsOf(t, st, "blog"); d != 90 || s != 30 {
				t.Fatalf("a rejected request changed the app to %d and %d", d, s)
			}
		})
	}
	status, resp := patchJSON(t, srv.URL+"/apps/nope", `{"deploy_timeout_seconds":60}`)
	if status != http.StatusNotFound || errorCode(resp) != "app_not_found" {
		t.Fatalf("unknown app: status = %d, body = %v, want 404 app_not_found", status, resp)
	}
}

// 수정 요청은 운영자 토큰이 있어야 한다. 토큰이 없거나 틀리면 401이고 값은 그대로다.
func TestUpdateAppRequiresOperatorToken(t *testing.T) {
	srv, st := newStoreServer(t)
	registerBlog(t, srv)
	for name, auth := range map[string]string{"no token": "", "wrong token": "Bearer wrong", "not bearer": "Basic " + testOperatorToken} {
		status, header, raw := sendManagement(t, srv, http.MethodPatch, "/apps/blog", `{"deploy_timeout_seconds":90}`, auth)
		if status != http.StatusUnauthorized || header.Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("%s: status = %d, body = %s, want 401", name, status, raw)
		}
	}
	if d, s := timeoutsOf(t, st, "blog"); d != 0 || s != 0 {
		t.Fatalf("an unauthorized request changed the app to %d and %d", d, s)
	}
}
