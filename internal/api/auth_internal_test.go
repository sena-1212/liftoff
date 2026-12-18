package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const internalOperatorToken = "internal-operator-token"

// countingReader는 본문을 몇 번 읽었는지 센다.
type countingReader struct {
	r     io.Reader
	reads int
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.reads++
	return c.r.Read(p)
}

// authOnlyServer는 저장소와 대기열 없이 운영자 토큰과 로거만 가진 Server다. 인증을 지나 앱을 조회하거나
// 상태를 바꾸려 하면 nil 저장소에서 panic이 나므로, 401이 나오면 저장소에 닿지 않았다는 뜻이다.
func authOnlyServer() http.Handler {
	s := &Server{operatorTokenHash: hashOperatorToken(internalOperatorToken), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return s.Handler()
}

// badAuthorizations는 관리 경로가 거부해야 하는 Authorization 헤더다. 빈 값은 헤더를 보내지 않는다.
var badAuthorizations = map[string]string{
	"no token":        "",
	"not bearer":      "Basic " + internalOperatorToken,
	"lowercase":       "bearer " + internalOperatorToken,
	"empty bearer":    "Bearer ",
	"wrong token":     "Bearer wrong-token",
	"token prefix":    "Bearer " + internalOperatorToken[:len(internalOperatorToken)-1],
	"token and more":  "Bearer " + internalOperatorToken + "x",
	"agent-like":      "Bearer 0123456789abcdef0123456789abcdef",
	"space in prefix": "Bearer  " + internalOperatorToken,
}

// 요구 3: 인증에 실패하면 경로 값·쿼리·본문을 검사하거나 앱을 조회하기 전에 401로 거부한다.
// 그래서 잘못된 입력이어도 404·400·413이 아니라 401이고, 본문은 한 번도 읽지 않는다.
func TestOperatorAuthRejectsBeforeValidation(t *testing.T) {
	handler := authOnlyServer()
	cases := []struct {
		name, method, path, body string
	}{
		{"unknown app", http.MethodGet, "/apps/nope", ""},
		{"unknown app history", http.MethodGet, "/apps/nope/deployments", ""},
		{"unknown app update", http.MethodPatch, "/apps/nope", `{"deploy_timeout_seconds":60}`},
		{"invalid update", http.MethodPatch, "/apps/blog", `{"deploy_timeout_seconds":-1}`},
		{"oversized update body", http.MethodPatch, "/apps/blog", `{"x":"` + strings.Repeat("a", 2<<20) + `"}`},
		{"invalid JSON", http.MethodPost, "/apps", `{"name":`},
		{"oversized body", http.MethodPost, "/apps", `{"name":"` + strings.Repeat("a", 2<<20) + `"}`},
		{"oversized action body", http.MethodPost, "/apps/blog/auto-deploy/resume", `{"x":"` + strings.Repeat("a", 2<<20) + `"}`},
		{"invalid limit", http.MethodGet, "/apps/blog/deployments?limit=0", ""},
		{"invalid before", http.MethodGet, "/apps/blog/deployments?before=abc", ""},
		{"non-numeric redeploy ID", http.MethodPost, "/apps/blog/deployments/abc/redeploy", ""},
		{"missing deployment_id", http.MethodPost, "/apps/blog/rollbacks", `{}`},
		{"HEAD app", http.MethodHead, "/apps/blog", ""},
		{"HEAD history", http.MethodHead, "/apps/blog/deployments", ""},
	}
	for i, c := range cases {
		// 토큰 검사는 경로와 상관없는 한 곳(requireOperator)에서 한다. 헤더 모양은 첫 경로에서 모두 보고,
		// 나머지 경로는 토큰이 없을 때와 틀렸을 때 검사를 거치는지 본다.
		auths := map[string]string{"no token": badAuthorizations["no token"], "wrong token": badAuthorizations["wrong token"]}
		if i == 0 {
			auths = badAuthorizations
		}
		for authName, auth := range auths {
			t.Run(c.name+"/"+authName, func(t *testing.T) {
				body := &countingReader{r: strings.NewReader(c.body)}
				req := httptest.NewRequest(c.method, c.path, body)
				if auth != "" {
					req.Header.Set("Authorization", auth)
				}
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, req)
				if resp.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d, body = %s, want 401", resp.Code, resp.Body)
				}
				if got := resp.Header().Get("WWW-Authenticate"); got != "Bearer" {
					t.Errorf("WWW-Authenticate = %q, want Bearer", got)
				}
				if body.reads != 0 {
					t.Errorf("the body was read %d times before the token was checked", body.reads)
				}
				if c.method == http.MethodHead {
					return
				}
				var parsed errorBody
				if err := json.Unmarshal(resp.Body.Bytes(), &parsed); err != nil || parsed.Error.Code != "invalid_operator_token" || parsed.Error.Message == "" {
					t.Errorf("body = %s, want error.code invalid_operator_token", resp.Body)
				}
			})
		}
	}
}

// 맞는 토큰이면 래퍼를 지나 핸들러가 검사한다(저장소에 닿기 전에 끝나는 잘못된 입력으로 확인한다).
func TestOperatorAuthPassesValidToken(t *testing.T) {
	handler := authOnlyServer()
	for _, c := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"invalid JSON", http.MethodPost, "/apps", `{"name":`, http.StatusBadRequest},
		{"oversized body", http.MethodPost, "/apps", `{"name":"` + strings.Repeat("a", 2<<20) + `"}`, http.StatusRequestEntityTooLarge},
		{"invalid limit", http.MethodGet, "/apps/blog/deployments?limit=0", "", http.StatusBadRequest},
		{"invalid update", http.MethodPatch, "/apps/blog", `{"deploy_timeout_seconds":-1}`, http.StatusBadRequest},
		{"empty update", http.MethodPatch, "/apps/blog", `{}`, http.StatusBadRequest},
		{"non-numeric redeploy ID", http.MethodPost, "/apps/blog/deployments/abc/redeploy", "", http.StatusNotFound},
		{"missing deployment_id", http.MethodPost, "/apps/blog/rollbacks", `{}`, http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			req.Header.Set("Authorization", "Bearer "+internalOperatorToken)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != c.want {
				t.Fatalf("status = %d, body = %s, want %d", resp.Code, resp.Body, c.want)
			}
			if resp.Header().Get("WWW-Authenticate") != "" {
				t.Errorf("an authenticated request got WWW-Authenticate %q", resp.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

// 설정한 토큰이 비어 있으면 빈 Bearer 값을 포함해 모든 요청을 거부한다.
func TestOperatorAuthWithoutConfiguredToken(t *testing.T) {
	s := &Server{operatorTokenHash: hashOperatorToken(""), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	handler := s.Handler()
	for _, auth := range []string{"", "Bearer ", "Bearer x"} {
		req := httptest.NewRequest(http.MethodGet, "/apps/blog", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Errorf("Authorization %q: status = %d, want 401", auth, resp.Code)
		}
	}
}
