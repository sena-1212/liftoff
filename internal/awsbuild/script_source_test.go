package awsbuild

import (
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/gittest"
)

const scriptCredential = "source-credential_0123.abc-DEF"

// sourceAnswer는 자격 증명 요청에 대한 서버의 답 하나다.
type sourceAnswer struct {
	status int
	body   string
}

func refused(status int, code string) sourceAnswer {
	return sourceAnswer{status, `{"error":{"code":"` + code + `","message":"no"}}`}
}

var (
	given       = sourceAnswer{200, `{"token":"` + scriptCredential + `"}`}
	lostAccess  = refused(409, "access_lost")
	githubDown  = refused(503, "github_unavailable")
	serverDown  = sourceAnswer{502, "<html>bad gateway</html>"}
	unknownPath = sourceAnswer{404, "404 page not found\n"}
)

// sourceScript는 인증을 요구하는 저장소와 자격 증명 API로 빌드 스크립트를 돌린다.
type sourceScript struct {
	repo          *gittest.Server
	dropped, head string // 브랜치에서 빠진 커밋과 브랜치의 최신 커밋
	web           *httptest.Server
	proof         string // 서버가 받을 증명. 비어 있으면 scriptProof다

	mu      sync.Mutex
	answers []sourceAnswer // 차례로 답하고, 마지막 답을 되풀이한다
	asked   int
}

func newSourceScript(t *testing.T, answers ...sourceAnswer) *sourceScript {
	t.Helper()
	work, root := filepath.Join(t.TempDir(), "work"), t.TempDir()
	gitScriptTest(t, "", "init", "-q", "--initial-branch=main", work)
	writeScriptFile(t, work, "Dockerfile", "FROM scratch\n", 0o600)
	commitScriptTest(t, work)
	writeScriptFile(t, work, "pushed", "first\n", 0o600)
	s := &sourceScript{dropped: commitScriptTest(t, work), answers: answers}
	gitScriptTest(t, work, "branch", "keep")
	gitScriptTest(t, work, "reset", "-q", "--hard", "HEAD~1")
	writeScriptFile(t, work, "pushed", "again\n", 0o600)
	s.head = commitScriptTest(t, work)
	gitScriptTest(t, "", "clone", "-q", "--bare", work, filepath.Join(root, "o", "r"))
	s.repo = gittest.New(t, root, scriptCredential)
	mux := http.NewServeMux()
	mux.Handle("/o/r/", s.repo)
	mux.HandleFunc("POST /build/v1/source-credential", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer "+cmp.Or(s.proof, scriptProof) {
			t.Errorf("Authorization = %q", got)
		}
		answer := s.answers[min(s.asked, len(s.answers)-1)]
		s.asked++
		w.WriteHeader(answer.status)
		_, _ = fmt.Fprint(w, answer.body)
	})
	s.web = httptest.NewServer(mux)
	t.Cleanup(s.web.Close)
	return s
}

// run은 git·curl·docker가 받은 인자와 docker의 환경·빌드 컨텍스트를 <시험 폴더>/seen에 남긴다. sleep은 바로 끝난다.
func (s *sourceScript) run(t *testing.T, cfg scriptConfig) scriptLogRun {
	t.Helper()
	stubs := map[string]string{"sleep": "exit 0"}
	for _, name := range []string{"git", "curl"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		stubs[name] = `mkdir -p 'DIR/seen'; printf '%s\n' "$*" >> 'DIR/seen/args'` + "\n" + cfg.stubs[name] + "\nexec '" + path + `' "$@"`
	}
	if cfg.iptables != "" {
		stubs["iptables"] = cfg.iptables
	}
	cfg.stubs = stubs
	cfg.build = `mkdir -p "$dir/seen"; printf '%s\n' "$*" >> "$dir/seen/args"; env > "$dir/seen/env"
find "$dir" -name credential > "$dir/seen/left"
cp -R "${!#}" "$dir/seen/context"`
	cfg.env = append([]string{"LIFTOFF_REPO_URL=" + s.web.URL + "/o/r"}, cfg.env...)
	return runScript(t, cfg)
}

func (s *sourceScript) sourceEnv() []string {
	return []string{"LIFTOFF_SOURCE_URL=" + s.web.URL + "/build/v1/source-credential"}
}

// wantNoSourceValues는 폴더의 모든 파일과 text에 자격 증명, 그 basic 인코딩, 신원 증명이 없는지 본다.
func wantNoSourceValues(t *testing.T, dir, text string) {
	t.Helper()
	contents := map[string]string{"script output, reason or log": text}
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // git과 docker를 부르기 전에 끝났다.
		}
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		contents[path] = string(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	basic := base64.StdEncoding.EncodeToString([]byte(deploy.SourceUser + ":" + scriptCredential))
	for name, content := range contents {
		for _, value := range []string{scriptCredential, basic, scriptProof} {
			if strings.Contains(content, value) {
				t.Errorf("%s has %q", name, value)
			}
		}
	}
}

// 7단위 기준 2·3·17: 비공개 저장소를 자격 증명으로 받고, 고른 커밋이 브랜치에서 빠졌어도 받는다. 공개로
// 바뀌어도 같은 요청으로 받는다. 자격 증명과 신원 증명은 명령 인자, docker의 환경, 이미지에 복사할 수 있는 .git, 로그에 남지 않는다.
func TestBuildScriptPrivateRepository(t *testing.T) {
	for _, tc := range []struct {
		name   string
		commit bool
		public bool
	}{
		{name: "latest"},
		{name: "dropped commit", commit: true},
		{name: "became public", public: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSourceScript(t, given)
			logs := newScriptLogServer(t)
			cfg := scriptConfig{mode: logsOn, logURL: logs.URL + "/build/v1", env: s.sourceEnv()}
			want := s.head
			if tc.commit {
				want = s.dropped
				cfg.env = append(cfg.env, "LIFTOFF_REQUEST_COMMIT="+want)
			}
			if tc.public {
				s.repo.SetPassword("")
			}
			got := s.run(t, cfg)
			if got.result != "succeeded" {
				t.Fatalf("result = %q %q %q", got.result, got.code, got.reason)
			}
			seen := filepath.Join(got.dir, "seen")
			if built := gitScriptTest(t, filepath.Join(seen, "context"), "rev-parse", "HEAD"); built != want {
				t.Errorf("the build context is at %s, want %s", built, want)
			}
			if left, err := os.ReadFile(filepath.Join(seen, "left")); err != nil || len(left) != 0 {
				t.Errorf("credential files during docker build = %q, %v", left, err)
			}
			_, log := logs.log()
			wantNoSourceValues(t, seen, got.raw+got.reason+log)
			if used := s.repo.Used(); !tc.public && !slices.Contains(used, scriptCredential) {
				t.Errorf("the repository was read with %q", used)
			}
		})
	}
}

// 7단위 기준 8·9·19·20·22: 자격 증명을 받지 못한 까닭이 실패 사유 코드가 된다. 신원을 인정받지 못했거나 자격 증명 없이 도는 빌드는 공개 저장소만 받는다.
func TestBuildScriptSourceFailures(t *testing.T) {
	const failFetch = `[[ " $* " != *" fetch "* ]] || exit 1`
	for _, tc := range []struct {
		name     string
		answers  []sourceAnswer
		password string // 저장소가 받는 값. 비어 있으면 공개 저장소다
		git      string
		commit   bool
		noURL    bool
		noProof  bool
		result   string
		code     string
		asked    int
	}{
		{name: "recovers", answers: []sourceAnswer{githubDown, serverDown, given}, password: scriptCredential, result: "succeeded", asked: 3},
		{name: "access lost", answers: []sourceAnswer{lostAccess}, password: scriptCredential, code: "access_lost", asked: 1},
		{name: "GitHub unavailable", answers: []sourceAnswer{githubDown}, password: scriptCredential, code: "github_unavailable", asked: 5},
		{name: "server unavailable", answers: []sourceAnswer{serverDown}, password: scriptCredential, asked: 5},
		{name: "invalid identity", answers: []sourceAnswer{refused(401, "invalid_build_identity")}, password: scriptCredential, asked: 1},
		{name: "asked before the server recorded the build", answers: []sourceAnswer{refused(503, "build_not_recorded"), given}, password: scriptCredential, result: "succeeded", asked: 2},
		{name: "invalid identity, public", answers: []sourceAnswer{refused(401, "invalid_build_identity")}, result: "succeeded", asked: 1},
		{name: "no identity", noProof: true, answers: []sourceAnswer{refused(401, "invalid_build_identity")}, password: scriptCredential, asked: 1},
		{name: "no identity, public", noProof: true, answers: []sourceAnswer{refused(401, "invalid_build_identity")}, result: "succeeded", asked: 1},
		{name: "not running", answers: []sourceAnswer{refused(409, "build_not_running")}, password: scriptCredential, asked: 1},
		{name: "lost while cloning", answers: []sourceAnswer{given, lostAccess}, password: "another-value", code: "access_lost", asked: 2},
		{name: "lost while fetching the commit", answers: []sourceAnswer{given, lostAccess}, password: scriptCredential, git: failFetch, commit: true, code: "access_lost", asked: 2},
		{name: "still connected", answers: []sourceAnswer{given}, password: "another-value", asked: 2},
		{name: "old server, public", answers: []sourceAnswer{unknownPath}, result: "succeeded", asked: 1},
		{name: "old server, private", answers: []sourceAnswer{unknownPath}, password: scriptCredential, asked: 1},
		{name: "no source URL, public", noURL: true, result: "succeeded"},
		{name: "no source URL, private", noURL: true, password: scriptCredential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSourceScript(t, tc.answers...)
			s.repo.SetPassword(tc.password)
			logs := newScriptLogServer(t)
			cfg := scriptConfig{mode: logsOn, logURL: logs.URL + "/build/v1", stubs: map[string]string{"git": tc.git}}
			if !tc.noURL {
				cfg.env = s.sourceEnv()
			}
			if tc.noProof {
				s.proof = "unproven"
				cfg.env = append(cfg.env, "SCRIPT_TEST_NO_PROOF=1")
			}
			if tc.commit {
				cfg.env = append(cfg.env, "LIFTOFF_REQUEST_COMMIT="+s.dropped)
			}
			got := s.run(t, cfg)
			want := tc.result
			if want == "" {
				want = "failed"
			}
			if got.result != want || got.code != tc.code || s.asked != tc.asked {
				t.Fatalf("result = %q %q %q after %d requests, want %q %q after %d", got.result, got.code, got.reason, s.asked, want, tc.code, tc.asked)
			}
			if want == "failed" {
				if tc.name == "server unavailable" {
					// 서버가 없어 실패한 것은 새로 빌드한다.
					if err := got.readError(t); !errors.Is(err, deploy.ErrBuildLost) {
						t.Errorf("the server read %v, want a lost build", err)
					}
				} else if f := got.failure(t); f.Code != deploy.ReasonCode(tc.code) || f.Code.WaivesBuild() != (tc.code != "access_lost") {
					t.Errorf("the server read %+v, want code %q", f, tc.code)
				}
			}
			_, log := logs.log()
			wantNoSourceValues(t, filepath.Join(got.dir, "seen"), got.raw+got.reason+log)
		})
	}
}

// git이 자격 증명을 출력해도 로그와 실패 사유에는 가린 값만 남는다.
func TestBuildScriptRedactsSourceCredential(t *testing.T) {
	s := newSourceScript(t, given)
	logs := newScriptLogServer(t)
	got := s.run(t, scriptConfig{mode: logsOn, logURL: logs.URL + "/build/v1", env: s.sourceEnv(), stubs: map[string]string{
		"git": `token=$(sed -n 's/^password=//p' "$HOME/../credential"); echo "fatal: $token $(printf '%s' "x-access-token:$token" | base64 -w 0)" >&2; exit 1`}})
	_, log := logs.log()
	if got.result != "failed" || !strings.Contains(got.reason, "fatal: [redacted] [redacted]") || !strings.Contains(log, "fatal: [redacted] [redacted]") {
		t.Fatalf("reason = %q, log = %q; want both forms redacted", got.reason, log)
	}
	wantNoSourceValues(t, filepath.Join(got.dir, "seen"), got.raw+got.reason+log)
}

// 저장소가 다른 호스트로 넘기면 그 호스트에는 자격 증명을 주지 않는다.
func TestBuildScriptKeepsCredentialOnHost(t *testing.T) {
	s := newSourceScript(t, given)
	elsewhere := gittest.New(t, t.TempDir(), "another-value")
	other := httptest.NewServer(elsewhere)
	t.Cleanup(other.Close)
	redirect := httptest.NewServer(http.RedirectHandler(other.URL+"/o/r/info/refs?service=git-upload-pack", http.StatusFound))
	t.Cleanup(redirect.Close)
	got := s.run(t, scriptConfig{env: append(s.sourceEnv(), "LIFTOFF_REPO_URL="+redirect.URL+"/o/r")})
	used := elsewhere.Used()
	if got.result != "failed" || len(used) == 0 {
		t.Fatalf("result = %q, the other host got %d requests; want a failed fetch from it", got.result, len(used))
	}
	for _, value := range used {
		if value != "" {
			t.Errorf("the other host received %q", value)
		}
	}
}

// 신원 증명은 빌더의 자격 증명 주소를 막기 전에 이 서버 앞으로 만들고, 그 주소를 막은 뒤에야 사용자 저장소를 받는다.
func TestBuildScriptProvesIdentityBeforeFetching(t *testing.T) {
	s := newSourceScript(t, given)
	got := s.run(t, scriptConfig{env: s.sourceEnv(), stubs: map[string]string{"git": `echo "git, blocked: $(grep -c -- '-I OUTPUT -d 169.254.170.2' 'DIR/rules')" >> 'DIR/order'`},
		iptables: `[[ "$*" != *"-I OUTPUT -d 169.254.170.2"* ]] || echo "blocked after $(wc -l < 'DIR/proofs') proofs" >> 'DIR/order'; printf '%s\n' "$*" >> 'DIR/rules'`})
	order, err := os.ReadFile(filepath.Join(got.dir, "order"))
	if err != nil || got.result != "succeeded" || !strings.HasPrefix(string(order), "blocked after 1 proofs\ngit, blocked: 1\n") {
		t.Errorf("result = %q %q, order = %q, %v", got.result, got.reason, order, err)
	}
	proofs, err := os.ReadFile(filepath.Join(got.dir, "proofs"))
	want := "eks get-token --cluster-name " + strings.TrimPrefix(s.web.URL, "http://") + " --region ap-northeast-2 --query status.token --output text\n"
	if err != nil || string(proofs) != want {
		t.Errorf("proof commands = %q, %v; want %q", proofs, err, want)
	}
}
