package kamalproxy

import (
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 문구와 종료 코드는 고정한 kamal-proxy 이미지에서 실제로 나온 값이다(test/e2e/proxyfacts_test.go).
func TestClassifyResult(t *testing.T) {
	tests := []struct {
		name       string
		rc, output string
		want       deploy.CallState
		wantReason string
	}{
		{"success", "0", "", deploy.CallSucceeded, ""},
		{"health check failed", "1", "Error: target failed to become healthy within configured timeout (3s)",
			deploy.CallRejected, "target failed to become healthy within configured timeout (3s)"},
		{"socket unreachable", "1", "Error: dial unix /nonexistent.sock: connect: no such file or directory",
			deploy.CallRejected, "dial unix /nonexistent.sock: connect: no such file or directory"},
		// CLI만 죽으면 셸이 137과 "Killed"를 남긴다. 프록시 안의 전환은 계속되므로 거절이 아니다.
		{"cli killed", "137", "Killed", deploy.CallLost, ""},
		{"cli terminated", "143", "Terminated", deploy.CallLost, ""},
		{"connection cut mid-call", "1", "Error: unexpected EOF", deploy.CallLost, ""},
		{"other proxy error", "1", "Error: host settings conflict with another service", deploy.CallLost, ""},
		{"exit 1 without output", "1", "", deploy.CallLost, ""},
		{"empty result", "", "", deploy.CallLost, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := classifyResult(tt.rc, tt.output)
			if got != tt.want || reason != tt.wantReason {
				t.Fatalf("classifyResult(%q, %q) = %q, %q, want %q, %q", tt.rc, tt.output, got, reason, tt.want, tt.wantReason)
			}
		})
	}
}
