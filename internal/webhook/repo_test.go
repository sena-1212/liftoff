package webhook

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// repoCases는 저장소 주소와 그 키다. key가 빈 값이면 받지 않는 주소다.
// 리뷰에서 한 번이라도 문제가 된 주소는 여기에 남겨, 같은 종류의 문제가 다시 생기면 실패하게 한다.
var repoCases = []struct {
	name string
	in   string
	key  string
}{
	// 받는 주소
	{"https", "https://github.com/o/r", "https://github.com/o/r"},
	{"http", "http://example.com/team/app", "http://example.com/team/app"},
	{"host only", "https://example.com", "https://example.com"},
	{"host only with slash is the same", "https://example.com/", "https://example.com"},
	{"other port", "https://example.com:8443/r", "https://example.com:8443/r"},
	{"IPv6 host", "https://[::1]:8443/r", "https://[::1]:8443/r"},
	{"local path", "/tmp/repos/app", "/tmp/repos/app"},
	{"local path keeps .git", "/tmp/repos/app.git/", "/tmp/repos/app.git"},
	{"local path keeps case", "/tmp/Repos/App", "/tmp/Repos/App"},
	{"root", "/", "/"},
	{"local path that git refuses to read (fuzz)", "/tmp/a://b", "/tmp/a://b"},
	{"file URL", "file:///tmp/repos/app.git", "file:///tmp/repos/app.git"},
	{"file URL keeps case", "file:///tmp/Repos/App/", "file:///tmp/Repos/App"},

	// 모든 http(s) 주소에서 같은 키가 되는 표기: 스킴과 호스트의 ASCII 대소문자, 기본 포트.
	{"host case (#6 리뷰)", "https://GitHub.com/O/R.git", "https://github.com/o/r"},
	{"default https port (3차)", "https://GitHub.com:443/O/R.git", "https://github.com/o/r"},
	{"default http port (3차)", "http://example.com:80/r", "http://example.com/r"},
	{"default port with leading zero (4차)", "https://github.com:0443/O/R.git", "https://github.com/o/r"},
	{"empty port", "https://github.com:/o/r", "https://github.com/o/r"},
	// 대소문자는 ASCII만 맞춘다. 유니코드 소문자 변환에서 İ는 i가 되어 다른 호스트가 github.com이 됐다.
	{"non-ASCII host is kept as written", "https://gİthub.com/Victim/Repo", "https://gİthub.com/Victim/Repo"},
	{"dotted capital I in a host is not i", "https://İ.com/r", "https://İ.com/r"},
	{"non-ASCII host next to ASCII capitals", "https://Ⱥ.Example/r", "https://Ⱥ.example/r"},

	// github.com이 아닌 호스트에서는 호스트 뒤를 글자 그대로 둔다. 같은 저장소라도 다른 키가 될 수 있다.
	{"path case is kept on a host not known to ignore it (2차)", "https://Example.com/Team/App.git", "https://example.com/Team/App.git"},
	{"repeated .git is kept (5차)", "https://example.com/team/app.git.git", "https://example.com/team/app.git.git"},
	{".git and slashes mixed are kept", "https://example.com/team/app/.git//", "https://example.com/team/app/.git//"},
	{"trailing slash is kept", "https://example.com/team/app/", "https://example.com/team/app/"},
	{"non-ASCII path is kept as written", "https://example.com/팀/앱", "https://example.com/팀/앱"},
	{"percent-encoding case is kept", "https://example.com/%ed%8c%80", "https://example.com/%ed%8c%80"},
	{"query is kept (was dropped)", "https://example.com/r?ref=x", "https://example.com/r?ref=x"},
	{"fragment is kept", "https://example.com/r#x", "https://example.com/r#x"},
	{"two slashes are not one", "https://example.com//", "https://example.com//"},

	// github.com에서는 호스트 뒤 전체를 ASCII 소문자로 하고 끝의 "/"와 ".git"을 뗀다.
	{"github.com .git", "https://github.com/o/r.git", "https://github.com/o/r"},
	{"github.com trailing slash", "https://github.com/o/r/", "https://github.com/o/r"},
	{"github.com .git and slash", "https://github.com/o/r.git/", "https://github.com/o/r"},
	{"github.com repeated .git", "https://github.com/o/r.git.git", "https://github.com/o/r"},
	{"github.com .git and slashes mixed", "https://github.com/O/R/.git//", "https://github.com/o/r"},
	{"path case on github.com with a port", "https://GitHub.com:443/Team/App", "https://github.com/team/app"},
	{"github.com on another port and http", "http://github.com:8080/O/R.git", "http://github.com:8080/o/r"},
	{"github.com host only", "https://github.com/", "https://github.com"},
	{"non-ASCII path on github.com is kept as written", "https://github.com/Ⱥ/R", "https://github.com/Ⱥ/r"},

	// git이 http(s)나 로컬 저장소가 아닌 것으로 읽는 주소
	{"scp-like SSH", "git@github.com:o/r.git", ""},
	{"ssh URL", "ssh://git@github.com/o/r", ""},
	{"git protocol", "git://github.com/o/r", ""},
	{"remote helper", "ext::sh", ""},
	{"file: without // is SSH to a host named file (2차)", "file:/tmp/repos/blog", ""},
	{"file URL with a host", "file://host/tmp/repos/blog", ""},
	{"uppercase scheme", "HTTPS://github.com/o/r", ""},
	{"option", "--upload-pack=x", ""},
	{"relative path", "repos/app", ""},
	{"empty", "", ""},

	// 자격 증명
	{"password", "https://user:pw@example.com/r", ""},
	{"token as user", "https://token@example.com/r", ""},

	// 호스트나 포트를 읽을 수 없는 주소
	{"no host", "https:///org/repo", ""},
	{"port without host", "https://:443/org/repo.git", ""},
	{"port out of range (4차)", "https://example.com:65536/org/repo.git", ""},
	{"port zero", "https://example.com:0/r", ""},
	{"port not a number", "https://example.com:x/r", ""},
	{"bad escape", "https://example.com/%zz", ""},
	{"percent-encoded host (fuzz)", "http://%25", ""},
	{"percent-encoded letter in host", "https://ex%41mple.com/r", ""},

	// 공백, 제어 문자, 대체 문자. 주소를 고쳐서 받지 않는다.
	{"leading space (4차)", " https://github.com/o/r.git", ""},
	{"trailing space", "https://github.com/o/r.git ", ""},
	{"space inside", "https://example.com/a b", ""},
	{"newline", "https://example.com/r\n", ""},
	{"NUL", "https://example.com/r\x00", ""},
	{"no-break space", "https://example.com/a\u00a0b", ""},
	{"C1 control", "/tmp/repos/a\u0085b", ""},
	{"invalid UTF-8", "/tmp/repos/\xff", ""},
	{"replacement character in a URL", "https://example.com/r\ufffd", ""},
	{"replacement character in a path", "/tmp/repos/\ufffd", ""},
}

func TestParseRepo(t *testing.T) {
	for _, c := range repoCases {
		t.Run(c.name, func(t *testing.T) {
			repo, err := ParseRepo(c.in)
			if c.key == "" {
				if err == nil {
					t.Fatalf("ParseRepo(%q) = %+v, want an error", c.in, repo)
				}
				if got := RepoKey(c.in); got != c.in {
					t.Errorf("RepoKey(%q) = %q, want the input back for an address that is not accepted", c.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRepo(%q): %v", c.in, err)
			}
			if repo.URL != c.in || repo.Key != c.key || RepoKey(c.in) != c.key {
				t.Errorf("ParseRepo(%q) = %+v, RepoKey = %q, want the address unchanged and key %q", c.in, repo, RepoKey(c.in), c.key)
			}
		})
	}
}

// 서로 다른 저장소일 수 있는 주소는 키가 달라야 한다. github.com이 아닌 서버에서는 경로를 어떻게 읽는지 모르므로,
// 같은 저장소일 것 같은 표기도 다른 키로 남긴다. 키가 다르면 push가 맞지 않을 뿐이지만, 같으면 남의 push에 배포된다.
func TestRepoKeyKeepsDifferentRepositoriesApart(t *testing.T) {
	for _, pair := range [][2]string{
		{"https://github.com/o/r", "https://github.com/o/other"},
		{"https://github.com/o/r", "https://example.com/o/r"},
		{"https://github.com/o/r", "http://github.com/o/r"},
		{"https://gİthub.com/Victim/Repo", "https://github.com/victim/repo"},
		{"https://İ.com/r", "https://i.com/r"},
		{"https://github.com/Ⱥ/r", "https://github.com/ⱥ/r"},
		{"https://example.com/r", "https://example.com:8443/r"},
		{"https://example.com/team/App", "https://example.com/team/app"},
		{"https://example.com/team/app", "https://example.com/team/app.git"},
		{"https://example.com/team/app.git", "https://example.com/team/app.git.git"},
		{"https://example.com/team/app", "https://example.com/team/app/"},
		{"https://example.com/%ed%8c%80", "https://example.com/%ED%8C%80"},
		{"https://example.com/r", "https://example.com/r?p=other"},
		{"https://example.com", "https://example.com//"},
		{"/tmp/repos/app", "/tmp/repos/app.git"},
		{"/tmp/repos/app", "/tmp/repos/App"},
		{"/tmp/repos/app", "file:///tmp/repos/app"},
	} {
		if a, b := RepoKey(pair[0]), RepoKey(pair[1]); a == b {
			t.Errorf("RepoKey(%q) and RepoKey(%q) are both %q", pair[0], pair[1], a)
		}
	}
}

// storable은 받은 주소를 그대로 저장하고 명령 인자와 로그에 쓸 수 있는지에 대한 시험 쪽의 기준이다. 검증 코드의 함수를
// 부르지 않고 따로 적는다. U+FFFD는 해석기가 읽지 못한 글자를 바꿔 넣은 자리일 수 있어 받지 않는다.
func storable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if unicode.IsSpace(c) || unicode.IsControl(c) || c == '\uFFFD' {
			return false
		}
	}
	return true
}

// upperASCII는 ASCII의 a-z만 대문자로 바꾼다. 키가 맞추는 대소문자는 ASCII뿐이다.
func upperASCII(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' {
			c -= 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

var (
	transportNotAllowed  = regexp.MustCompile(`transport '([^']+)' not allowed`)
	protocolNotSupported = regexp.MustCompile(`(?s)protocol '.*' is not supported`)
)

// gitRefused는 git이 어떤 전송 수단도 고르지 않고 주소를 거절했다는 뜻이다.
const gitRefused = "refused"

// gitTransport는 git이 address를 어떤 전송 수단의 주소로 읽는지 알려 준다. 모든 전송 수단을 막아 두면
// git이 접속하지 않고 고른 전송 수단의 이름만 알려 준다. git이 주소 자체를 거절하면 gitRefused다
// (경로 안에 "://"가 든 로컬 경로가 그렇다). 사용자의 git 설정(url.*.insteadOf 등)은 읽지 않게 한다.
func gitTransport(t testing.TB, dir, address string) string {
	t.Helper()
	cmd := exec.Command("git", "-c", "protocol.allow=never", "ls-remote", "--", address)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	out, _ := cmd.CombinedOutput()
	if found := transportNotAllowed.FindSubmatch(out); found != nil {
		return string(found[1])
	}
	if protocolNotSupported.Match(out) {
		return gitRefused
	}
	t.Fatalf("git neither named a transport nor refused %q: %s", address, out)
	return ""
}

// agreesWithGit은 ParseRepo가 받은 주소를 git이 같은 종류로 읽거나, 아무 데도 접속하지 않고 거절하는지 본다.
// 거절되는 주소는 첫 배포의 저장소 받기 단계에서 git의 오류로 실패한다. 다른 전송 수단으로 읽히면 안 된다.
func agreesWithGit(t testing.TB, dir, address string) {
	t.Helper()
	if got, want := gitTransport(t, dir, address), wantTransport(address); got != want && got != gitRefused {
		t.Fatalf("git reads %q as %s, ParseRepo accepted it as %s", address, got, want)
	}
}

// wantTransport는 ParseRepo가 받은 주소를 git이 읽어야 하는 전송 수단이다.
func wantTransport(address string) string {
	switch {
	case strings.HasPrefix(address, "https://"):
		return "https"
	case strings.HasPrefix(address, "http://"):
		return "http"
	}
	return "file"
}

func needGit(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

// ParseRepo가 받은 주소는 git도 같은 종류의 주소로 읽는다. 기준은 이 코드의 규칙이 아니라 git 자신이다.
func TestParseRepoAgreesWithGit(t *testing.T) {
	needGit(t)
	dir := t.TempDir()
	for _, c := range repoCases {
		if c.key == "" {
			continue
		}
		repo, err := ParseRepo(c.in)
		if err != nil {
			t.Errorf("ParseRepo(%q): %v", c.in, err)
			continue
		}
		agreesWithGit(t, dir, repo.URL)
	}
}

func seedRepoCases(f *testing.F) {
	for _, c := range repoCases {
		f.Add(c.in)
	}
}

// 어떤 문자열이 오든 지켜야 하는 것을 모든 주소, 모든 http(s) 주소, github.com과 그 밖의 호스트로 나눠 본다.
func FuzzParseRepo(f *testing.F) {
	seedRepoCases(f)
	f.Fuzz(func(t *testing.T, raw string) {
		repo, err := ParseRepo(raw)
		if err != nil {
			if got := RepoKey(raw); got != raw {
				t.Fatalf("RepoKey(%q) = %q for an address that is not accepted", raw, got)
			}
			return
		}
		key := func(variant string) (string, error) {
			again, err := ParseRepo(variant)
			return again.Key, err
		}
		sameKey := func(what, variant string) {
			t.Helper()
			if got, err := key(variant); err != nil || got != repo.Key {
				t.Fatalf("%s: ParseRepo(%q) gives key %q, %v; want key %q as for %q", what, variant, got, err, repo.Key, raw)
			}
		}

		// 모든 주소: 받은 주소는 고치지 않고 저장할 수 있는 글자로만 되어 있다. 키는 그 자체로 받는 주소이고
		// 다시 읽어도 같은 키다.
		if repo.URL != raw || RepoKey(raw) != repo.Key {
			t.Fatalf("ParseRepo(%q) = %+v, RepoKey = %q", raw, repo, RepoKey(raw))
		}
		if !storable(raw) {
			t.Fatalf("accepted %q, which cannot be stored and passed on as it is", raw)
		}
		sameKey("the key itself", repo.Key)
		// 키는 주소보다 길지 않다. 인덱스에 들어가는 키의 길이를 주소의 길이 한도로 막을 수 있다.
		if len(repo.Key) > len(raw) {
			t.Fatalf("ParseRepo(%q) gives key %q, longer than the address", raw, repo.Key)
		}

		if wantTransport(raw) == "file" {
			sameKey("trailing slash on a local path", raw+"/")
			return
		}

		// 모든 http(s) 주소: 호스트의 ASCII 대소문자, 빈 경로와 "/".
		scheme, rest, _ := strings.Cut(raw, "://")
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}
		authority, tail := rest[:end], rest[end:]
		sameKey("host in upper case", scheme+"://"+upperASCII(authority)+tail)
		switch tail {
		case "":
			sameKey("empty path written as /", raw+"/")
		case "/":
			sameKey("/ written as an empty path", strings.TrimSuffix(raw, "/"))
		}

		keyHost, _, _ := strings.Cut(strings.TrimPrefix(repo.Key, scheme+"://"), "/")
		keyHost, _, _ = strings.Cut(keyHost, "?")
		keyHost, _, _ = strings.Cut(keyHost, "#")
		if keyHost == "github.com" || strings.HasPrefix(keyHost, "github.com:") {
			// github.com: 호스트 뒤의 ASCII 대소문자, 끝의 "/"와 ".git".
			sameKey("trailing slash on github.com", raw+"/")
			if strings.TrimRight(tail, "/") != "" {
				sameKey(".git suffix on github.com", strings.TrimRight(raw, "/")+".git")
			}
			sameKey("path in upper case on github.com", scheme+"://"+authority+upperASCII(tail))
			return
		}

		// 그 밖의 호스트: 호스트 뒤는 글자 그대로 키에 남으므로, 끝에 무엇을 붙이면 다른 키가 된다.
		if tail != "/" && !strings.HasSuffix(repo.Key, tail) {
			t.Fatalf("ParseRepo(%q) gives key %q, which does not keep %q as written", raw, repo.Key, tail)
		}
		if tail != "" {
			for _, variant := range []string{raw + "/", raw + ".git"} {
				if got, err := key(variant); err == nil && got == repo.Key {
					t.Fatalf("ParseRepo(%q) and ParseRepo(%q) both give key %q", raw, variant, got)
				}
			}
		}
	})
}

// 받은 주소를 git이 다른 전송 수단으로 읽는 일이 없는지 git에 물어 확인한다.
func FuzzParseRepoAgreesWithGit(f *testing.F) {
	needGit(f)
	dir := f.TempDir()
	seedRepoCases(f)
	f.Fuzz(func(t *testing.T, raw string) {
		if _, err := ParseRepo(raw); err != nil {
			return
		}
		agreesWithGit(t, dir, raw)
	})
}
