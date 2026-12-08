package api

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// 등록 입력의 저장소 주소는 받은 그대로 두고, 웹훅과 맞춰 볼 키는 webhook.ParseRepo가 만든 것을 쓴다.
// 주소와 키의 사례는 internal/webhook의 repoCases에 있다.
func TestValidateKeepsRepoURLAndBuildsKey(t *testing.T) {
	tests := map[string]string{
		"https://Example.com/Acme/Blog.git": "https://example.com/Acme/Blog.git",
		"https://GitHub.com/Acme/Blog.git":  "https://github.com/acme/blog",
		"https://example.com/acme/blog/":    "https://example.com/acme/blog/",
		"/tmp/repos/blog.git":               "/tmp/repos/blog.git",
	}
	for repoURL, wantKey := range tests {
		app, err := createAppRequest{Name: "blog", RepoURL: repoURL, Branch: "main"}.validate()
		if err != nil {
			t.Fatalf("validate(%q): %v", repoURL, err)
		}
		if app.RepoURL != repoURL || app.RepoKey != wantKey {
			t.Errorf("validate(%q) = url %q, key %q, want url %q, key %q", repoURL, app.RepoURL, app.RepoKey, repoURL, wantKey)
		}
	}
}

// storable은 값을 그대로 저장할 수 있는지에 대한 시험 쪽의 기준이다. 검증 코드의 함수를 부르지 않고 따로 적는다.
// 검증 코드에서 조건이 빠지면 이 기준과 어긋나 드러난다. U+FFFD는 encoding/json이 잘못된 UTF-8과 짝이 없는
// 서로게이트를 바꿔 넣는 글자라, 이 글자가 든 값은 보낸 값과 다를 수 있다.
func storable(value string) bool {
	if value == "" || !utf8.ValidString(value) {
		return false
	}
	for _, c := range value {
		if unicode.IsSpace(c) || unicode.IsControl(c) || c == '\uFFFD' {
			return false
		}
	}
	return true
}

// 어떤 입력이 오든, 받은 등록 값은 그대로 저장할 수 있는 글자로만 되어 있다(PostgreSQL은 NUL과 잘못된 UTF-8을
// 받지 않는다). 받은 값은 기본값을 채우는 것 말고는 고치지 않는다.
func FuzzValidateApp(f *testing.F) {
	f.Add("blog", "https://example.com/acme/blog.git", "main", "/up", 80)
	f.Add("api", "/tmp/repos/api", "release/1.0", "", 0)
	f.Add("blog", "https://example.com/r", "기능/로그인", "/healthz?full=1", 3000)
	f.Add("blog", "https://example.com/r", "main", "/up\x00", 80)
	f.Add("blog", "file:/tmp/repos/blog", "HEAD", "/a\u00a0b", 65536)
	f.Add("blog", "/tmp/repos/blog", "\xea", "/\xff", 3000)                                             // 잘못된 UTF-8(fuzz가 찾음)
	f.Add("blog", "https://example.com/"+strings.Repeat("가", 300), strings.Repeat("a", 256), "/up", 80) // 길이 한도
	f.Add("blog", "https://"+strings.Repeat("\u023a", 1019)+"/r", "main", "/up", 80)                    // 유니코드 소문자가 더 긴 글자, 2048바이트
	f.Add("blog", "https://example.com/r", "main", "/"+strings.Repeat("a", 1024), 80)                   // health_path 길이 한도
	f.Add("blog", "https://example.com/r\ufffd", "main\ufffd", "/up\ufffd", 80)                         // 대체 문자
	f.Fuzz(func(t *testing.T, name, repoURL, branch, healthPath string, port int) {
		req := createAppRequest{Name: name, RepoURL: repoURL, Branch: branch, HealthPath: healthPath, Port: port}
		app, err := req.validate()
		if err != nil {
			return
		}
		for field, value := range map[string]string{
			"name": app.Name, "repo_url": app.RepoURL, "repo_key": app.RepoKey, "branch": app.Branch, "health_path": app.HealthPath,
		} {
			if !storable(value) {
				t.Fatalf("accepted %+v with %s %q, which cannot be stored as it is", req, field, value)
			}
		}
		if app.Name != name || app.RepoURL != repoURL || app.Branch != branch ||
			(healthPath != "" && app.HealthPath != healthPath) || (port != 0 && app.Port != port) {
			t.Fatalf("validate(%+v) changed a value: %+v", req, app)
		}
		if app.Port < 1 || app.Port > 65535 || !strings.HasPrefix(app.HealthPath, "/") || strings.HasPrefix(app.Branch, "-") ||
			len(app.RepoURL) > 2048 || len(app.RepoKey) > 2048 || len(app.Branch) > 255 || len(app.HealthPath) > 1024 {
			t.Fatalf("validate(%+v) accepted %+v", req, app)
		}
	})
}
