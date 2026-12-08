package webhook

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Repo는 등록할 수 있는 저장소 주소다.
type Repo struct {
	// URL은 받은 그대로의 주소다. git에는 이 값을 넘긴다.
	URL string
	// Key는 같은 저장소를 가리키는 주소끼리 같은 값이다. 등록한 주소와 웹훅의 주소를 이 값으로 맞춰 본다.
	Key string
}

// ParseRepo는 저장소 주소를 읽는다. 등록 때의 검증과 웹훅과 맞춰 볼 키를 이 함수 하나가 정한다.
// 주소를 읽는 곳이 둘이면 한쪽이 받은 주소를 다른 쪽이 다르게 읽는 일이 생긴다.
//
// 받는 주소는 아래 네 가지로 시작하는 것뿐이다. git은 주소의 앞부분으로 전송 수단을 정하므로,
// 이렇게 시작하는 주소는 git도 http(s)나 로컬 저장소로 읽는다(TestParseRepoAgreesWithGit이 git으로 확인한다).
//
//	https://호스트[:포트]/경로   http://호스트[:포트]/경로   인증 없이 받는 원격 저장소
//	/절대/경로                   file:///절대/경로            로컬 시험용 저장소
//
// 검증하는 것:
//   - git이 다른 전송 수단(SSH, ext:: 등)이나 옵션으로 읽지 않는다.
//   - 주소에 자격 증명이 없다.
//   - 공백, 제어 문자, 대체 문자(U+FFFD)가 없어, 받은 그대로 저장하고 명령 인자와 로그에 쓸 수 있다.
//   - http(s) 주소에서 호스트와 포트를 읽을 수 있다. 키를 만들려면 필요하다.
//
// 검증하지 않는 것: 저장소가 실제로 있는지, 닿을 수 있는지. 그런 주소는 첫 배포의 저장소 받기 단계에서
// git의 오류와 함께 실패한다. 주소는 고치지 않는다(앞뒤 공백을 떼지 않고 거절한다).
//
// 키는 아래 목록의 표기만 하나로 맞춘다. 그 밖의 다른 표기는 다른 주소로 본다.
// 다른 저장소가 같은 키가 되면 남의 push에 배포가 시작되지만, 같은 저장소가 다른 키가 되면 push가 맞지 않을 뿐이고
// 웹훅 응답에 맞는 앱이 없다고 나온다.
//
//   - 모든 http(s) 주소: 스킴과 호스트의 ASCII 대소문자, 기본 포트(80, 443), 호스트 뒤가 비어 있는 것과 "/" 하나인 것
//     (이 목록의 근거는 RFC 3986 6.2.2.1, 6.2.3). 호스트 뒤(경로, 쿼리, 프래그먼트)는 퍼센트 인코딩 표기
//     (%ed와 %ED)를 포함해 글자 그대로 둔다.
//   - 저장소 호스팅의 관례가 확인된 호스트(hostingHosts): 호스트 뒤 전체(쿼리와 프래그먼트 포함)의 ASCII 대소문자,
//     끝의 "/"와 ".git".
//   - 로컬 경로: 끝의 "/". app과 app.git, App은 서로 다른 폴더다.
//
// 대소문자는 ASCII의 A-Z와 a-z만 뜻한다. 호스트 이름의 대소문자 구분 없음이 ASCII 범위다. 유니코드 소문자 변환은
// 다른 호스트를 합친다(İ는 i가 되어 gİthub.com이 github.com이 된다). ASCII가 아닌 글자는 그대로 둔다.
// http와 https, "/경로"와 "file:///경로"는 서로 다른 주소다.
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

// RepoKey는 주소의 키다. ParseRepo가 받지 않는 주소는 그대로 돌려준다. 키는 모두 ParseRepo가 받는 주소이므로
// 그런 값은 등록된 어떤 키와도 같지 않다.
func RepoKey(raw string) string {
	repo, err := ParseRepo(raw)
	if err != nil {
		return raw
	}
	return repo.Key
}

var defaultPorts = map[string]string{"http": "80", "https": "443"}

// hostingHosts는 저장소 경로의 대소문자를 가리지 않고 끝의 "/"와 ".git"이 있든 없든 같은 저장소로 보는 호스트다.
// GitHub가 그렇다. 그런 호스트를 더 지원하게 되면 여기에 더한다.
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
	// 주소를 호스트와 그 뒤(tail)로 나눈다. 퍼센트 인코딩으로 적은 호스트는 받지 않는다. url.Parse가 풀어서
	// 읽으므로, 풀린 글자로 만든 키는 주소로 다시 읽을 수 없거나 다른 호스트가 된다.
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
		// 끝의 "/"와 ".git"은 더 뗄 것이 없을 때까지 뗀다. 그래야 키를 주소로 다시 읽어도 같은 키다.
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

// localKey는 로컬 경로의 키다. 끝의 "/"만 뗀다. 로컬에서는 app과 app.git, App이 서로 다른 폴더다.
func localKey(prefix, path string) string {
	if path = strings.TrimRight(path, "/"); path == "" {
		path = "/"
	}
	return prefix + path
}

// unstorable은 c가 든 값을 그대로 저장하고 명령 인자와 로그에 쓸 수 없는지 본다: 공백, 제어 문자, 그리고
// 대체 문자(U+FFFD). 대체 문자는 해석기가 읽지 못한 글자를 바꿔 넣는 자리다(encoding/json은 잘못된 UTF-8과
// 짝이 없는 서로게이트를 이 문자로 바꾼다). 이 문자가 든 값은 보낸 값과 다를 수 있다.
func unstorable(c rune) bool {
	return unicode.IsSpace(c) || unicode.IsControl(c) || c == utf8.RuneError
}

// Plain은 s를 받은 그대로 저장하고 명령 인자와 로그에 쓸 수 있는지 본다.
func Plain(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unstorable)
}
