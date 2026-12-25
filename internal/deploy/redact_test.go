package deploy_test

import (
	"encoding/base64"
	"net/url"
	"strings"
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
		})
	}
}

func TestKnownSecrets(t *testing.T) {
	const value = "ab?cd> /+&"
	var secrets deploy.Secrets
	secrets.AddBasic("tester", value)
	secrets.Add("")
	secrets.Add("short")
	secrets.Add("한글")
	for _, v := range []string{value, url.QueryEscape(value), url.PathEscape(value),
		base64.StdEncoding.EncodeToString([]byte(value)), base64.RawStdEncoding.EncodeToString([]byte(value)),
		base64.URLEncoding.EncodeToString([]byte(value)), base64.RawURLEncoding.EncodeToString([]byte(value)),
		base64.StdEncoding.EncodeToString([]byte("tester:" + value)), "한글"} {
		if got := secrets.Redact(v + " short " + v + v); got != "[redacted] short [redacted][redacted]" {
			t.Errorf("variant %q: %q", v, got)
		}
	}
}

// 환경 변수 spec 기준 23: 셸이 따옴표 없이 출력하면 값 앞뒤의 공백이 빠진다. 그 값도 가린다.
func TestSecretsPrintedWithoutSurroundingSpace(t *testing.T) {
	var secrets deploy.Secrets
	secrets.Add(" \tpadded-value \n")
	secrets.Add("{\n  indented-line-1\n  indented-line-2  \n}")
	secrets.Add("  tiny  ")
	const (
		in   = "a padded-value b\n[ padded-value ]\nindented-line-1 indented-line-2\ntiny\n"
		want = "a [redacted] b\n[ [redacted] ]\n[redacted] [redacted]\ntiny\n"
	)
	var got strings.Builder
	log := deploy.NewLogStream(secrets, func(line string) { got.WriteString(line + "\n") })
	if _, err := log.Write([]byte(in)); err != nil {
		t.Fatal(err)
	}
	if got.String() != want {
		t.Errorf("log = %q, want %q", got.String(), want)
	}
}

// 등록한 값 사이에 NUL이나 잘못된 UTF-8이 끼어도, 지운 뒤 다시 붙은 값은 가린다.
func TestKnownSecretsSplitByRemovedBytes(t *testing.T) {
	var secrets deploy.Secrets
	secrets.Add("hunter2-secret")
	for _, in := range []string{"hunter2-\x00secret", "hunter2-\xffsecret", "hun\x00ter2-sec\xc3ret", "\x00hunter2-secret\x00"} {
		if got := secrets.Redact("pw " + in + " end"); got != "pw [redacted] end" {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestOverlappingSecrets(t *testing.T) {
	var secrets deploy.Secrets
	for _, v := range []string{"abcdef", "abcdefg", "defghij", "ghp_fake/suffix", "aaaaaa"} {
		secrets.Add(v)
	}
	if got := secrets.Redact("abcdefghij aaaaaaa ghp_fake/suffix password=abc"); got != "[redacted] [redacted] [redacted] [redacted]" {
		t.Errorf("got %q", got)
	}
}

func TestRedactAuthorization(t *testing.T) {
	for _, in := range []string{"Authorization: Basic abc", "Authorization: Negotiate abc", "authorization:\tBearer abc", "Authorization: abc"} {
		const rest = " next\nlast error\n\"token-types\":\"^6.0.0\""
		// 단독 값 다음의 줄은 다른 헤더 값이 아니다.
		if in == "Authorization: abc" {
			if got := deploy.Redact(in + "\nlast error"); got != "[redacted]\nlast error" {
				t.Errorf("got %q", got)
			}
			continue
		}
		got := deploy.Redact(in + rest)
		if got != "[redacted]"+rest || deploy.Redact(got) != got {
			t.Errorf("%q: got %q", in, got)
		}
	}
	for _, in := range []string{"token:\nlast error", "Authorization: \r\nlast error", "password\n=abc"} {
		if got := deploy.Redact(in); got != in {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

// 7단위 기준 18: 점과 -가 든 약 520자의 새 GitHub 설치 토큰도 끝까지 가린다. 한 번에 받지 않거나 줄이 나뉘어도 같다.
func TestRedactLongInstallationToken(t *testing.T) {
	part := strings.Repeat("aB3-_x9Z", 30)
	for _, token := range []string{"ghs_" + "123456_" + part + "." + part + "." + strings.Repeat("Qw-", 12), "ghs_" + "123456_" + part + "." + part + ".end-_"} {
		if got := deploy.Redact("fatal: '" + token + "' rejected"); got != "fatal: '[redacted]' rejected" {
			t.Errorf("Redact = %q", got)
		}
		for cut := 1; cut < len(token); cut += 97 {
			lines, summary := streamLines(deploy.Secrets{}, strings.Repeat("a ", deploy.MaxLogLine/2-cut/2)+token[:cut], token[cut:]+" "+strings.Repeat("b ", 10)+"\n")
			for _, text := range append(lines, summary) {
				if strings.Contains(text, part[:16]) || strings.Contains(text, "Qw-Qw") || strings.Contains(text, "end-_") {
					t.Fatalf("cut at %d leaves a part of the token: %.300q", cut, text)
				}
			}
		}
	}
}

// 스트림을 만든 뒤에 받은 값도 그 뒤의 출력에서 가리고, 처음에 받은 Secrets는 바꾸지 않는다.
func TestLogStreamAddSecrets(t *testing.T) {
	var shared, more deploy.Secrets
	shared.Add("shared-secret")
	more.AddBasic(deploy.SourceUser, "late-secret")
	var lines []string
	s := deploy.NewLogStream(shared, func(line string) { lines = append(lines, line) })
	s.AddSecrets(more)
	basic := base64.StdEncoding.EncodeToString([]byte(deploy.SourceUser + ":late-secret"))
	s.Write([]byte("shared-secret late-secret " + basic + "\n"))
	if len(lines) != 1 || lines[0] != "[redacted] [redacted] [redacted]" {
		t.Errorf("lines = %q", lines)
	}
	if got := shared.Redact("late-secret"); got != "late-secret" {
		t.Errorf("the shared secrets were changed: %q", got)
	}
}
