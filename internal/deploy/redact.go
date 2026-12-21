package deploy

import (
	"regexp"
	"strings"
)

// 키 이름으로 비밀값을 알아보는 단어다. 형식별 규칙이 함께 쓴다.
const secretKey = `(?:password|passwd|token|secret|access_key|api_?key|authorization|credential|private_key|LIFTOFF_[A-Z_]+)`

var (
	registryHost = regexp.MustCompile(`(?i)\b[0-9]{12}\.dkr\.ecr[.-][a-z0-9.-]+\.amazonaws\.com(\.cn)?\b`)
	credential   = regexp.MustCompile(`(?i)\b(?:(?:AKIA|ASIA)[A-Z0-9]{16}|[0-9]{12}|gh[pousr]_[a-z0-9_]+|github_pat_[a-z0-9_]+|liftoff-[a-z0-9-]+-[0-9]+)\b|(?:password|token|secret|access_key|authorization|LIFTOFF_[A-Z_]+)\s*[:=]\s*(?:bearer\s+)?[^\s]+|[a-z]+://[^/\s]+@|\b(?:10|127)(?:\.[0-9]{1,3}){3}\b|\b(?:192\.168|172\.(?:1[6-9]|2[0-9]|3[01]))(?:\.[0-9]{1,3}){2}\b`)
	privateKey   = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?(?:-----END [^-]*PRIVATE KEY-----|$)`)

	// 형식별 규칙은 credential보다 먼저 적용한다. 값 하나만 지우고 다음 키·다음 줄로 넘어가지 않는다.
	formats = []*regexp.Regexp{
		// HTTP 인증 헤더: 방식(Basic·Bearer 등) 뒤의 값까지.
		regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?[ \t]*[:=][ \t]*["']?(?:basic|bearer|token|digest)[ \t]+[^\s"']+["']?`),
		// JSON·사전의 따옴표 키와 문자열 값. JSON은 키와 값 사이에 줄바꿈이 올 수 있다.
		regexp.MustCompile(`(?i)"[^"\n]*` + secretKey + `[^"\n]*"\s*:\s*"(?:[^"\\\n]|\\.)*"`),
		regexp.MustCompile(`(?i)'[^'\n]*` + secretKey + `[^'\n]*'\s*:\s*'(?:[^'\\\n]|\\.)*'`),
		// 따옴표 없는 키와 따옴표 값(설정 파일·환경 변수). 값 속의 다른 종류 따옴표에서 멈추지 않는다.
		regexp.MustCompile(`(?i)\b\w*` + secretKey + `\w*[ \t]*[:=][ \t]*(?:"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*')`),
	}
)

// Redact는 명령 결과와 로그에 넣기 전에 두 빌더의 출력을 같은 방식으로 가린다.
// 이미 가린 출력에 다시 써도 결과가 같다.
func Redact(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", "")
	text = privateKey.ReplaceAllString(text, "[redacted]")
	text = registryHost.ReplaceAllString(text, "[registry]")
	for _, format := range formats {
		text = format.ReplaceAllString(text, "[redacted]")
	}
	return credential.ReplaceAllString(text, "[redacted]")
}
