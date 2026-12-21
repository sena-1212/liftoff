package api_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// jsonString은 s를 JSON 문자열로 적는다. 따옴표, 역슬래시, 제어 문자만 이스케이프하고 나머지 바이트는 잘못된
// UTF-8이라도 그대로 둔다. encoding/json으로 적으면 잘못된 UTF-8이 U+FFFD로 바뀌어 보낸 값이 달라진다.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(s) {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20:
			fmt.Fprintf(&b, `\u%04x`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// 요구 2: 등록할 수 있는 값은 등록되고, 조회하면 보낸 그대로다(헬스체크 경로와 포트를 비우면 기본값).
func TestCreateAppKeepsValues(t *testing.T) {
	srv := newServer(t)
	for _, c := range []struct{ name, repoURL, branch, healthPath string }{
		{"blog", "https://example.com/acme/blog.git", "main", "/up"},
		{"api", "/tmp/repos/api", "release/1.0", "/"},
		{"site", "https://example.com/r", "기능/로그인", "/healthz?full=1"},
	} {
		body := fmt.Sprintf(`{"name":%q,"repo_url":%q,"branch":%q,"health_path":%q,"port":3000}`, c.name, c.repoURL, c.branch, c.healthPath)
		if status, resp := postJSON(t, srv.URL+"/apps", body); status != http.StatusCreated {
			t.Errorf("POST /apps %s = %d %v, want 201", body, status, resp)
			continue
		}
		status, got := get(t, srv.URL+"/apps/"+c.name)
		if status != http.StatusOK || got["name"] != c.name || got["repo_url"] != c.repoURL || got["branch"] != c.branch ||
			got["health_path"] != c.healthPath || got["port"] != float64(3000) {
			t.Errorf("GET /apps/%s = %d %v, want the values of %s", c.name, status, got, body)
		}
	}
}

// 요구 2: 어떤 입력이 오든 등록 요청은 201이나 400으로 끝난다(본문이 1MiB를 넘으면 413). 받은 등록은 저장되어(PostgreSQL은 NUL과 잘못된 UTF-8을
// 받지 않는다), 조회하면 보낸 값 그대로다. 받은 값은 기본값을 채우는 것 말고는 고치지 않는다.
func FuzzCreateApp(f *testing.F) {
	f.Add("blog", "https://example.com/acme/blog.git", "main", "/up", 80)
	f.Add("api", "/tmp/repos/api", "release/1.0", "", 0)
	f.Add("blog", "https://example.com/r", "기능/로그인", "/healthz?full=1", 3000)
	f.Add("blog", "https://example.com/r", "main", "/up\x00", 80)
	f.Add("blog", "file:/tmp/repos/blog", "HEAD", "/a\u00a0b", 65536)
	f.Add("blog", "/tmp/repos/blog", "\xea", "/\xff", 3000)                                             // 잘못된 UTF-8(fuzz가 찾음)
	f.Add("blog", "https://example.com/r", "main\xea", "/up", 80)                                       // 브랜치만 잘못된 UTF-8: 받으면 U+FFFD로 바뀐다
	f.Add("blog", "https://example.com/"+strings.Repeat("가", 300), strings.Repeat("a", 256), "/up", 80) // 길이 한도
	f.Add("blog", "https://"+strings.Repeat("\u023a", 1019)+"/r", "main", "/up", 80)                    // 유니코드 소문자가 더 긴 글자, 2048바이트
	f.Add("blog", "https://example.com/r", "main", "/"+strings.Repeat("a", 1024), 80)                   // health_path 길이 한도
	f.Add("blog", "https://example.com/r\ufffd", "main\ufffd", "/up\ufffd", 80)                         // 대체 문자
	f.Add("blog", "https://example.com/r", strings.Repeat("\x00", 200_000), "/up", 80)                  // 이스케이프하면 본문 한도(1MiB)를 넘는다
	f.Fuzz(func(t *testing.T, name, repoURL, branch, healthPath string, port int) {
		srv := newServer(t)
		body := fmt.Sprintf(`{"name":%s,"repo_url":%s,"branch":%s,"health_path":%s,"port":%d}`,
			jsonString(name), jsonString(repoURL), jsonString(branch), jsonString(healthPath), port)
		status, resp := postJSON(t, srv.URL+"/apps", body)
		switch {
		case status == http.StatusBadRequest && errorCode(resp) == "invalid_request",
			len(body) > 1<<20 && status == http.StatusRequestEntityTooLarge && errorCode(resp) == "payload_too_large":
			return
		case status != http.StatusCreated:
			t.Fatalf("POST /apps (%d bytes) = %d %v, want 201, 400 invalid_request or (only above 1 MiB) 413 payload_too_large", len(body), status, resp)
		}
		status, got := get(t, srv.URL+"/apps/"+url.PathEscape(name))
		if status != http.StatusOK || got["name"] != name || got["repo_url"] != repoURL || got["branch"] != branch ||
			(healthPath != "" && got["health_path"] != healthPath) || (port != 0 && got["port"] != float64(port)) {
			t.Fatalf("accepted %q, but GET returned %d %v", body, status, got)
		}
	})
}
