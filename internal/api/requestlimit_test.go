package api_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 에이전트 요청과 동작 요청도 본문 한도를 넘기면 앱 등록처럼 413이고, 한도 안의 잘못된 JSON은 400이다.
func TestOversizedBodyIs413ForAgentAndActionRequests(t *testing.T) {
	st, _ := storetest.New(t)
	token, err := st.IssueMachineToken(context.Background(), "edge")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(api.New(st, queue.New(st, "api"), []byte(testSecret), testOperatorToken, logger).Handler())
	t.Cleanup(srv.Close)
	registerBlog(t, srv)

	// 한도(1MB)를 조금만 넘기는 본문. 첫 값 뒤의 두 번째 Decode가 한도에 걸리는 경우도 함께 본다.
	big := `{"instance_id":"` + strings.Repeat("a", 1<<20) + `"}`
	afterFirst := "{}" + strings.Repeat(" ", 1<<20) + "{}"

	// agent면 에이전트 토큰을, 아니면 운영자 토큰을 보낸다.
	post := func(url, body string, agent bool) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if agent {
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			req.Header.Set("Authorization", "Bearer "+testOperatorToken)
		}
		status, _ := do(t, req)
		return status
	}
	poll := srv.URL + "/agent/v1/poll"
	resume := srv.URL + "/apps/blog/auto-deploy/resume"
	cases := []struct {
		name, url, body string
		agent           bool
		want            int
	}{
		{"poll too large", poll, big, true, http.StatusRequestEntityTooLarge},
		{"poll invalid JSON", poll, `{"instance_id":`, true, http.StatusBadRequest},
		{"resume too large", resume, `{"deploy_latest":true,"x":"` + strings.Repeat("a", 1<<20) + `"}`, false, http.StatusRequestEntityTooLarge},
		{"resume second value too large", resume, afterFirst, false, http.StatusRequestEntityTooLarge},
		{"resume invalid JSON", resume, `{"deploy_latest":`, false, http.StatusBadRequest},
	}
	for _, c := range cases {
		if got := post(c.url, c.body, c.agent); got != c.want {
			t.Errorf("%s: status = %d, want %d", c.name, got, c.want)
		}
	}
}
