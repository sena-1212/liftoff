//go:build e2e

package e2e

import (
	"net/http"
	"testing"
)

// 요구 5: 운영자 토큰을 바꿔 서버를 재시작하면 이전 토큰은 401, 새 토큰은 통과한다.
// 에이전트 토큰은 newSystem이 운영자 토큰 없이 machine add로 만든다(machineToken).
func TestOperatorTokenRotation(t *testing.T) {
	s := newSystem(t, systemOptions{noAgent: true})
	tokenA := s.operatorToken
	app := s.registerApp(newRepo(t), 80, "/up")
	if status, body := s.apiAs(tokenA, http.MethodGet, "/apps/"+app, nil); status != http.StatusOK || body["name"] != app {
		t.Fatalf("get app with token A: %d %v", status, body)
	}

	tokenB := tokenA + "-rotated"
	s.operatorToken = tokenB
	s.restartServers() // 같은 DB와 주소로 새 토큰을 주고 다시 띄운다

	status, body := s.apiAs(tokenA, http.MethodGet, "/apps/"+app, nil)
	if status != http.StatusUnauthorized || errorCode(body) != "invalid_operator_token" {
		t.Fatalf("get app with the old token A after the restart: %d %v, want 401 invalid_operator_token", status, body)
	}
	if status, body := s.apiAs(tokenB, http.MethodGet, "/apps/"+app, nil); status != http.StatusOK || body["name"] != app {
		t.Fatalf("get app with the new token B: %d %v, want 200", status, body)
	}
}
