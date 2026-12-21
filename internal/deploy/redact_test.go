package deploy_test

import (
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 기준 16: 빌드 출력의 레지스트리 주소·계정 ID·접근 키 ID와 자격 증명·내부 주소·컨테이너 이름은 가리고, 그 밖의 출력은 그대로 둔다.
// 가리는 범위의 경계(자릿수·접두어·사설 대역)를 하나씩 본다.
func TestRedactBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"compiler output stays", "main.go:3:1: syntax error\nStep 3/5 : RUN go build ./...", "main.go:3:1: syntax error\nStep 3/5 : RUN go build ./..."},
		{"ECR host keeps the repository path", "pushing 123456789012.dkr.ecr.ap-northeast-2.amazonaws.com/liftoff-apps/7-site:abc", "pushing [registry]/liftoff-apps/7-site:abc"},
		{"ECR host in China", "123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn/app", "[registry]/app"},
		{"12-digit account ID", "account 123456789012 denied", "account [redacted] denied"},
		{"11 and 13 digits are not account IDs", "build 12345678901 took 1234567890123", "build 12345678901 took 1234567890123"},
		{"access key IDs", "AKIAIOSFODNN7EXAMPLE ASIAIOSFODNN7EXAMPLE", "[redacted] [redacted]"},
		{"too short for an access key ID", "AKIAIOSFODNN7EXAMPL", "AKIAIOSFODNN7EXAMPL"}, // gitleaks:allow 가리기 시험용 가짜 값
		{"GitHub tokens", "ghs_abcDEF123 github_pat_11ABC_def", "[redacted] [redacted]"}, // gitleaks:allow 가리기 시험용 가짜 값
		{"key=value secrets", "password=hunter2 token: abc Authorization: Bearer xyz LIFTOFF_AGENT_TOKEN=t0k", "[redacted] [redacted] [redacted] [redacted]"},
		{"Basic and token schemes", "Authorization: Basic ZGVtbzpkZW1v authorization=token abc123", "[redacted] [redacted]"},
		{"quoted keys and values", `{"password":"demo-secret","token": "t0k"} secret: 'x y'`, `{[redacted],[redacted]} [redacted]`},
		{"quotes inside a value", `password="can'tGuess123" password=can'tGuess123`, "[redacted] [redacted]"},
		{"a value never takes the next line", "token=basic\nERROR: compilation failed", "[redacted]\nERROR: compilation failed"},
		{"a non-string value does not take the next key", "{\"token\":null,\"password\": \"demo-secret\"}\nERROR: compilation failed", "{\"token\":null,[redacted]}\nERROR: compilation failed"},
		{"JSON value on the next line", "\"password\":\n  \"demo-secret\"", "[redacted]"},
		{"escaped quote in a JSON value", `{"client_secret":"a\"b","name":"web"}`, `{[redacted],"name":"web"}`},
		{"dictionary repr", `{'api_key': 'k1', 'name': 'web'}`, `{[redacted], 'name': 'web'}`},
		{"non-secret keys stay", `{"name":"web","max_tokens":5} tokens: 3`, `{"name":"web","max_tokens":5} tokens: 3`},
		{"credentials in a URL", "git clone https://x-access-token:ghs@github.com/o/r", "git clone [redacted]github.com/o/r"},
		{"private addresses", "dial 10.0.3.7:5432 127.0.0.1 192.168.1.20 172.16.0.1 172.31.255.9", "dial [redacted]:5432 [redacted] [redacted] [redacted] [redacted]"},
		{"public and non-private addresses stay", "8.8.8.8 172.15.0.1 172.32.0.1", "8.8.8.8 172.15.0.1 172.32.0.1"},
		{"version numbers stay", "npm@10.8.2 node@10.24.1 python 3.10.12 v127.0.1", "npm@10.8.2 node@10.24.1 python 3.10.12 v127.0.1"},
		{"container names", "container liftoff-site-12 exited", "container [redacted] exited"},
		{"private key block", "a\n-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----\nb", "a\n[redacted]\nb"}, // gitleaks:allow 가리기 시험용 가짜 값
		{"unterminated private key", "x -----BEGIN PRIVATE KEY-----\nMIIE", "x [redacted]"},
		{"NUL and invalid UTF-8 are dropped", "ok\x00\xffdone", "okdone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := deploy.Redact(tc.in); got != tc.want {
				t.Fatalf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
			}
			// 이미 가린 출력(저장된 출력)을 응답 때 다시 가려도 결과가 같다.
			if again := deploy.Redact(tc.want); again != tc.want {
				t.Fatalf("Redact(%q) = %q, want unchanged", tc.want, again)
			}
		})
	}
}
