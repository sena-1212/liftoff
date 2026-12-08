package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// 본문 제한을 넘긴 요청에는 오류로 답하고 연결을 닫는다. 요청 로그 미들웨어가 ResponseWriter를 감싸도 같다
// (실제 라우터를 거친 응답에 요청 ID 헤더가 있는 것으로 미들웨어를 지났음을 확인한다).
func TestOversizedBodyClosesConnection(t *testing.T) {
	srv := newServer(t)
	// 제한(1MB)을 조금만 넘긴다. 많이 넘긴 본문은 net/http가 남은 본문을 읽지 않으려고 어차피 연결을 닫으므로,
	// 본문 제한이 닫게 한 것인지 구별되지 않는다.
	body := `{"name":"` + strings.Repeat("a", 1<<20) + `"}`
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/apps", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}
	if resp.Header.Get("X-Request-Id") == "" {
		t.Fatal("the response has no request ID; the request did not pass the logging middleware")
	}
	if !resp.Close {
		t.Fatal("the connection is kept open after the body limit was exceeded")
	}
}
