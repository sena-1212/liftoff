package webhook

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Repo struct {
	// URL은 받은 그대로의 주소다. git에 이 값을 넘긴다.
	URL string
	// Key는 같은 저장소를 가리키는 주소끼리 같다. 등록한 주소와 웹훅의 주소를 맞춰 볼 때 쓴다.
	Key string
}

// ParseRepo는 http(s) 주소나 로컬 절대 경로를 읽는다. 자격 증명·공백·제어 문자가 있거나 git이 옵션으로 읽을 주소는 거절한다.
// 키는 확인된 표기 차이(스킴과 호스트의 대소문자, 기본 포트, GitHub의 ".git" 등)만 합친다. 잘못 합치면 남의 push로 배포된다.
func ParseRepo(raw string) (Repo, error) {
	if raw == "" {
		return Repo{}, errors.New("is required")
	}
	if !Plain(raw) {
		return Repo{}, errors.New("must not contain whitespace, control characters or U+FFFD")
	}
	switch {
	case strings.HasPrefix(raw, "/"):
		return Repo{URL: raw, Key: localKey("", raw)}, nil
	case strings.HasPrefix(raw, "file:///"):
		return Repo{URL: raw, Key: localKey("file://", strings.TrimPrefix(raw, "file://"))}, nil
	case strings.HasPrefix(raw, "https://"), strings.HasPrefix(raw, "http://"):
		return parseHTTPRepo(raw)
	}
	return Repo{}, errors.New("must start with https://, http://, file:/// or /")
}

// RepoKey는 주소의 키다. ParseRepo가 받지 않는 주소는 그대로 돌려준다.
func RepoKey(raw string) string {
	repo, err := ParseRepo(raw)
	if err != nil {
		return raw
	}
	return repo.Key
}

var defaultPorts = map[string]string{"http": "80", "https": "443"}

// hostingHosts는 저장소 경로의 대소문자와 끝의 "/", ".git"을 가리지 않는 호스트다.
var hostingHosts = map[string]bool{"github.com": true}

func parseHTTPRepo(raw string) (Repo, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Repo{}, errors.New("is not a valid URL")
	}
	if u.User != nil {
		return Repo{}, errors.New("must not include credentials")
	}
	name := lowerASCII(u.Hostname())
	if name == "" {
		return Repo{}, errors.New("must include a host")
	}
	// 퍼센트 인코딩으로 적은 호스트는 풀면 다른 호스트가 될 수 있어 받지 않는다.
	rest := raw[len(u.Scheme)+len("://"):]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	if rest[:end] != u.Host {
		return Repo{}, errors.New("must not percent-encode the host")
	}
	tail := rest[end:]

	host := name
	if strings.Contains(host, ":") { // IPv6 주소
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return Repo{}, errors.New("has an invalid port")
		}
		if port = strconv.Itoa(n); port != defaultPorts[u.Scheme] {
			host += ":" + port
		}
	}
	switch {
	case hostingHosts[name]:
		// 키를 다시 읽어도 같은 키가 되도록 더 뗄 것이 없을 때까지 뗀다.
		tail = lowerASCII(tail)
		for {
			trimmed := strings.TrimSuffix(strings.TrimRight(tail, "/"), ".git")
			if trimmed == tail {
				break
			}
			tail = trimmed
		}
	case tail == "/":
		tail = ""
	}
	return Repo{URL: raw, Key: u.Scheme + "://" + host + tail}, nil
}

func lowerASCII(s string) string {
	return strings.Map(func(c rune) rune {
		if 'A' <= c && c <= 'Z' {
			return c + ('a' - 'A')
		}
		return c
	}, s)
}

// 로컬에서는 app과 app.git, App이 서로 다른 폴더다.
func localKey(prefix, path string) string {
	if path = strings.TrimRight(path, "/"); path == "" {
		path = "/"
	}
	return prefix + path
}

// unstorable은 공백, 제어 문자, 대체 문자(U+FFFD)인지다. 대체 문자가 있으면 보낸 값과 다를 수 있다.
func unstorable(c rune) bool {
	return unicode.IsSpace(c) || unicode.IsControl(c) || c == utf8.RuneError
}

// Plain은 s를 그대로 저장하고 명령 인자와 로그에 쓸 수 있는지 본다.
func Plain(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unstorable)
}
