package deploy

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strings"
)

var (
	registryHost = regexp.MustCompile(`(?i)\b[0-9]{12}\.dkr\.ecr[.-][a-z0-9.-]+\.amazonaws\.com(\.cn)?\b`)
	// GitHub 토큰은 점과 -로 끝날 수 있어 \b로 끝을 정하지 않는다(ghs_<App ID>_<JWT>, 약 520자).
	credential = regexp.MustCompile(`(?i)\bgh[pousr]_[a-z0-9_.-]+|\b(?:(?:AKIA|ASIA)[A-Z0-9]{16}|[0-9]{12}|github_pat_[a-z0-9_]+|liftoff-[a-z0-9-]+-[0-9]+)\b|authorization[ \t]*[:=][ \t]*(?:[a-z0-9._~-]+[ \t]+)?[^\s]+|(?:password|token|secret|access_key|LIFTOFF_[A-Z_]+)[ \t]*[:=][ \t]*(?:bearer[ \t]+)?[^\s]+|[a-z]+://[^/\s]+@|\b(?:10|127)(?:\.[0-9]{1,3}){3}\b|\b(?:192\.168|172\.(?:1[6-9]|2[0-9]|3[01]))(?:\.[0-9]{1,3}){2}\b`)
	privateKey = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?(?:-----END [^-]*PRIVATE KEY-----|$)`)
)

// Redact는 text에서 알려진 형식의 비밀값을 가린다.
func Redact(text string) string {
	text = normalizeText(text)
	text = privateKey.ReplaceAllString(text, "[redacted]")
	text = registryHost.ReplaceAllString(text, "[registry]")
	return credential.ReplaceAllString(text, "[redacted]")
}

// normalizeText는 잘못된 UTF-8과 NUL을 지운다. 지우면 값이 새로 이어질 수 있어 비교하기 전에 부른다.
func normalizeText(text string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", "")
}

// Secrets는 가릴 비밀값과 표시 문자열이다. 다 채운 뒤에는 읽기만 하므로 여러 빌드가 함께 써도 된다.
type Secrets struct {
	values map[string]string
}

// Add는 value를 가릴 값에 더한다. 셸이 출력하며 앞뒤 공백을 떼기도 하므로 공백을 뗀 값도 더한다.
func (s *Secrets) Add(value string) {
	s.add(value, "[redacted]")
	if trimmed := strings.TrimSpace(value); trimmed != value {
		s.add(trimmed, "[redacted]")
	}
}

func (s *Secrets) add(value, replacement string) {
	if len(value) < 6 {
		return
	}
	if s.values == nil {
		s.values = make(map[string]string)
	}
	// 출력은 정리한 뒤 비교하므로 값도 정리해 둔다.
	if clean := normalizeText(value); len(clean) >= 6 {
		s.values[clean] = replacement
	}
	query := url.QueryEscape(value)
	s.values[query] = replacement
	s.values[strings.ReplaceAll(query, "+", "%20")] = replacement
	s.values[url.PathEscape(value)] = replacement
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		s.values[enc.EncodeToString([]byte(value))] = replacement
	}
}

func (s *Secrets) AddBasic(user, password string) {
	if len(password) < 6 {
		return
	}
	s.Add(password)
	s.Add(user + ":" + password)
}

func (s *Secrets) AddRegistry(host, account string) {
	s.add(host, "[registry]")
	s.Add(account)
}

func (s Secrets) Redact(text string) string {
	if len(s.values) == 0 {
		return Redact(text)
	}
	text = normalizeText(text)
	// 계정 ID를 먼저 지우면 같은 계정의 다른 리전 호스트를 알아볼 수 없다.
	hosts := registryHost.FindAllStringIndex(text, -1)
	// 원문에서 겹친 구간을 합친다. 먼저 치환하면 다른 값의 뒷부분이 남을 수 있다.
	var out strings.Builder
	end := 0
	for i := 0; i < len(text); i++ {
		longest, replacement := 0, ""
		for value, mask := range s.values {
			if len(value) > longest && strings.HasPrefix(text[i:], value) {
				longest, replacement = len(value), mask
			}
		}
		if len(hosts) > 0 && hosts[0][0] == i {
			longest = max(longest, hosts[0][1]-i)
			replacement = "[registry]"
			hosts = hosts[1:]
		}
		if longest == 0 {
			continue
		}
		if i >= end {
			out.WriteString(text[end:i])
			out.WriteString(replacement)
		}
		end = max(end, i+longest)
	}
	if end == 0 {
		return Redact(text)
	}
	out.WriteString(text[end:])
	return Redact(out.String())
}
