package deploy

import (
	"regexp"
	"strings"
)

var (
	registryHost = regexp.MustCompile(`(?i)\b[0-9]{12}\.dkr\.ecr[.-][a-z0-9.-]+\.amazonaws\.com(\.cn)?\b`)
	credential   = regexp.MustCompile(`(?i)\b(?:(?:AKIA|ASIA)[A-Z0-9]{16}|[0-9]{12}|gh[pousr]_[a-z0-9_]+|github_pat_[a-z0-9_]+|liftoff-[a-z0-9-]+-[0-9]+)\b|(?:password|token|secret|access_key|authorization|LIFTOFF_[A-Z_]+)["']?[ \t]*[:=][ \t]*(?:"[^"\n]*"?|'[^'\n]*'?|(?:(?:bearer|basic|token)[ \t]+)?[^\s]+)|[a-z]+://[^/\s]+@|\b(?:10|127)(?:\.[0-9]{1,3}){3}\b|\b(?:192\.168|172\.(?:1[6-9]|2[0-9]|3[01]))(?:\.[0-9]{1,3}){2}\b`)
	privateKey   = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?(?:-----END [^-]*PRIVATE KEY-----|$)`)
)

// Redact는 명령 결과와 로그에 넣기 전에 두 빌더의 출력을 같은 방식으로 가린다.
func Redact(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", "")
	text = privateKey.ReplaceAllString(text, "[redacted]")
	text = registryHost.ReplaceAllString(text, "[registry]")
	return credential.ReplaceAllString(text, "[redacted]")
}
