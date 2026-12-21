package deploy

import (
	"regexp"
	"slices"
	"strings"
)

const (
	// 비밀값을 담는 키 이름의 단어다. 앞에는 무엇이 와도 되지만(access_token, githubToken), 뒤에는 구분자로 이어지는 것만
	// 받아 tokenizer·js-tokens 같은 이름은 비밀값으로 보지 않는다.
	secretWord = `(?:password|passwd|token|secret|access_key|api[_-]?key|credentials?|private_key|LIFTOFF_[A-Z_]+)`
	// 따옴표 안의 값: 큰따옴표는 이스케이프를, 작은따옴표는 YAML의 ''와 셸의 '\'' 이어 붙이기를 값에 넣는다.
	doubleQuoted = `"((?:[^"\\\n]|\\.)*)"`
	singleQuoted = `'((?:[^'\n]|''|'\\'')*)'`
)

var (
	registryHost = regexp.MustCompile(`(?i)\b[0-9]{12}\.dkr\.ecr[.-][a-z0-9.-]+\.amazonaws\.com(\.cn)?\b`)
	credential   = regexp.MustCompile(`(?i)\b(?:(?:AKIA|ASIA)[A-Z0-9]{16}|[0-9]{12}|gh[pousr]_[a-z0-9_]+|github_pat_[a-z0-9_]+|liftoff-[a-z0-9-]+-[0-9]+)\b|(?:password|token|secret|access_key|authorization|LIFTOFF_[A-Z_]+)\s*[:=]\s*(?:bearer\s+)?[^\s]+|[a-z]+://[^/\s]+@|\b(?:10|127)(?:\.[0-9]{1,3}){3}\b|\b(?:192\.168|172\.(?:1[6-9]|2[0-9]|3[01]))(?:\.[0-9]{1,3}){2}\b`)
	privateKey   = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?(?:-----END [^-]*PRIVATE KEY-----|$)`)

	// secrets는 모두 같은 원문에서 찾고, 찾은 구간을 합쳐 한 번에 가린다(GitHub Actions 러너의 SecretMasker와 같은 방식).
	// 한 규칙이 다른 규칙의 단서를 지우지 않으므로, 규칙을 더해도 credential이 가리던 구간은 그대로 가려진다.
	// 묶음이 있는 규칙은 묶음(값)만 가리고 키 이름은 남긴다.
	secrets = []*regexp.Regexp{
		credential,
		// HTTP 인증 헤더: Basic·Bearer·token은 값 하나, 매개변수가 여러 개인 Digest 등은 줄 끝까지 가린다.
		regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?[ \t]*[:=][ \t]*["']?(?:(?:basic|bearer|token)[ \t]+([^\s"',]+)|(?:digest|negotiate|ntlm)[ \t]+([^\s][^\n]*))`),
		// 따옴표 키(JSON·사전)와 문자열 값. JSON은 키와 값 사이에 줄바꿈이 올 수 있다.
		regexp.MustCompile(`(?i)"[^"\n]*` + secretWord + `(?:[_.-][^"\n]*)?"\s*:\s*` + doubleQuoted),
		regexp.MustCompile(`(?i)'[^'\n]*` + secretWord + `(?:[_.-][^'\n]*)?'\s*:\s*` + singleQuoted),
		// 따옴표 없는 키(설정 파일·환경 변수·셸·명령 인자)와 값. 값은 따옴표 문자열이거나 공백 전까지다.
		// 키 뒤에 .이 오면(token.go:14) 파일 경로로, 앞에 /가 오면(https://x-access-token:...) URL로 보고 이 규칙은 쓰지 않는다.
		regexp.MustCompile(`(?i)(?:^|[^\w/.-])[\w.-]*` + secretWord + `(?:[_-][\w-]*)?[ \t]*[:=][ \t]*(?:` + doubleQuoted + `|` + singleQuoted + `|([^\s]+))`),
	}
)

// Redact는 명령 결과와 로그에 넣기 전에 두 빌더의 출력을 같은 방식으로 가린다.
// 이미 가린 출력에 다시 써도 결과가 같다.
func Redact(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", "")
	text = privateKey.ReplaceAllString(text, "[redacted]")
	text = registryHost.ReplaceAllString(text, "[registry]")
	var spans [][]int
	for _, rule := range secrets {
		for _, m := range rule.FindAllStringSubmatchIndex(text, -1) {
			span := m[:2]
			for g := 2; g < len(m); g += 2 { // 묶음이 있으면 일치한 묶음(값)만 가린다.
				if m[g] >= 0 {
					span = m[g : g+2]
					break
				}
			}
			if span[0] < span[1] {
				spans = append(spans, span)
			}
		}
	}
	if len(spans) == 0 {
		return text
	}
	slices.SortFunc(spans, func(a, b []int) int { return a[0] - b[0] })
	var out strings.Builder
	at, start, end := 0, spans[0][0], spans[0][1]
	for _, s := range spans[1:] {
		if s[0] <= end { // 겹치거나 맞닿은 구간은 하나로 합친다.
			end = max(end, s[1])
			continue
		}
		out.WriteString(text[at:start] + "[redacted]")
		at, start, end = end, s[0], s[1]
	}
	out.WriteString(text[at:start] + "[redacted]" + text[end:])
	return out.String()
}
