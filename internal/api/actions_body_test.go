package api_test

import (
	"net/http"
	"testing"
)

// 재개 요청의 본문에서 첫 JSON 값 뒤에 다른 것이 붙어 있으면 거절하고 아무것도 바꾸지 않는다.
func TestResumeRejectsTrailingData(t *testing.T) {
	srv := newServer(t)
	app := `{"name":"blog","repo_url":"https://example.com/r","branch":"main"}`
	if status, resp := postJSON(t, srv.URL+"/apps", app); status != http.StatusCreated {
		t.Fatalf("create app: status = %d, body = %v", status, resp)
	}
	resume := srv.URL + "/apps/blog/auto-deploy/resume"
	for _, body := range []string{`{"deploy_latest":true} x`, `{"deploy_latest":true}{"deploy_latest":false}`, `{} 1`} {
		if status, resp := postJSON(t, resume, body); status != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, body = %v, want 400", body, status, resp)
		}
	}
	// 본문이 없거나 뒤에 공백만 있으면 받는다.
	for _, body := range []string{``, "{}\n  "} {
		if status, resp := postJSON(t, resume, body); status != http.StatusOK {
			t.Errorf("body %q: status = %d, body = %v, want 200", body, status, resp)
		}
	}
}
