package dockerrt

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/gittest"
)

const testCredential = "source-credential_0123.abc-DEF"

// privateRepo는 인증을 요구하는 저장소 o/r과, 브랜치에서 빠진 커밋·브랜치의 최신 커밋을 준비한다.
func privateRepo(t *testing.T) (srv *gittest.Server, url, dropped, head string) {
	t.Helper()
	isolateGit(t)
	work, _ := dockerfileRepo(t)
	dropped = commit(t, work, "pushed first")
	git(t, work, "branch", "keep")
	git(t, work, "reset", "--quiet", "--hard", "HEAD~1")
	head = commit(t, work, "force-pushed")
	root := t.TempDir()
	git(t, "", "clone", "--quiet", "--bare", work, filepath.Join(root, "o", "r"))
	srv = gittest.New(t, root, testCredential)
	web := httptest.NewServer(srv)
	t.Cleanup(web.Close)
	return srv, web.URL + "/o/r", dropped, head
}

func fixedCredential(context.Context) (string, error) { return testCredential, nil }

// recordChildren은 git과 docker의 인자, docker의 환경과 빌드 컨텍스트(.git 포함)를 폴더에 남기는 시험용 명령을 둔다.
func recordChildren(t *testing.T) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stubCommands(t, map[string]string{
		"git": `printf '%s\n' "$*" >> '` + dir + `/args'; exec "` + realGit + `" "$@"`,
		"docker": `printf '%s\n' "$*" >> '` + dir + `/args'; env > '` + dir + `/env'
for context; do :; done
cp -R "$context" '` + dir + `/context'
while [ $# -gt 0 ]; do [ "$1" = --iidfile ] && printf '%s\n' 'sha256:test' > "$2"; shift; done`})
	return dir
}

// wantNoCredential은 폴더의 모든 파일에 자격 증명이나 그 basic 인코딩이 없는지 본다.
func wantNoCredential(t *testing.T, dir string) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		for _, value := range []string{testCredential, base64.StdEncoding.EncodeToString([]byte(deploy.SourceUser + ":" + testCredential))} {
			if bytes.Contains(data, []byte(value)) {
				t.Errorf("%s has the credential", path)
			}
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("checked %d files, %v", files, err)
	}
}

// 7단위 기준 2·3·17: 비공개 저장소는 자격 증명으로 받고, 고른 커밋이 브랜치에서 빠졌어도 받는다. 자격 증명은 명령 인자, docker의 환경,
// 이미지에 복사할 수 있는 .git, 호스트의 helper 어디에도 남지 않는다. 공개로 바뀌어도 같은 요청으로 받는다.
func TestBuildPrivateRepository(t *testing.T) {
	srv, url, dropped, head := privateRepo(t)
	stored := filepath.Join(t.TempDir(), "stored")
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, []byte("[credential]\n\thelper = store --file="+stored+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	for _, public := range []bool{false, true} {
		if public {
			srv.SetPassword("")
		}
		for sha, want := range map[string]string{"": head, dropped: dropped} {
			seen := recordChildren(t)
			log := &recordedLog{}
			got, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: url, Branch: "main", CommitSHA: sha,
				AppName: "blog", DeploymentID: 1, Log: log, SourceCredential: fixedCredential})
			if err != nil || got.CommitSHA != want {
				t.Fatalf("public=%v commit %q: Build = %+v, %v; want %s", public, sha, got, err, want)
			}
			if built := git(t, filepath.Join(seen, "context"), "rev-parse", "HEAD"); built != want {
				t.Errorf("the build context is at %s, want %s", built, want)
			}
			wantNoCredential(t, seen)
			if strings.Contains(log.String(), testCredential) {
				t.Errorf("the build log has the credential: %s", log)
			}
		}
	}
	if used := srv.Used(); !slices.Contains(used, testCredential) {
		t.Errorf("the repository was read with %q", used)
	}
	if data, err := os.ReadFile(stored); !os.IsNotExist(err) {
		t.Errorf("the host's credential helper stored %q, %v", data, err)
	}
}

// 7단위 기준 19·22: 자격 증명을 받지 않는 빌드는 공개 저장소만 받는다. 비공개면 사유 코드가 없어 Liftoff 쪽 문제가 된다.
func TestBuildWithoutCredential(t *testing.T) {
	srv, url, _, head := privateRepo(t)
	recordChildren(t)
	empty := func(context.Context) (string, error) { return "", nil }
	for name, source := range map[string]func(context.Context) (string, error){"token API app or old agent": nil, "old server": empty} {
		req := deploy.BuildRequest{RepoURL: url, Branch: "main", AppName: "blog", DeploymentID: 1, SourceCredential: source}
		srv.SetPassword(testCredential)
		_, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), req)
		var f *deploy.Failure
		if !errors.As(err, &f) || f.Code != "" {
			t.Errorf("%s, private: %v, want a failure without a code", name, err)
		}
		srv.SetPassword("")
		if got, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), req); err != nil || got.CommitSHA != head {
			t.Errorf("%s, public: %+v, %v", name, got, err)
		}
	}
	for _, used := range srv.Used() {
		if used != "" {
			t.Errorf("a build without a credential sent %q", used)
		}
	}
}

// 7단위 기준 8·9: 자격 증명을 받지 못한 까닭이 빌드의 실패 사유가 된다. 받은 뒤에 접근이 끊겨도 저장소 접근 끊김이고,
// 접근은 그대로인데 받지 못했으면 원래 실패다.
func TestBuildSourceFailures(t *testing.T) {
	lost := deploy.Failf("repository access lost").WithCode(deploy.AccessLost)
	unavailable := deploy.Failf("could not reach GitHub").WithCode(deploy.GitHubUnavailable)
	for _, tc := range []struct {
		name    string
		answers []error // 차례로 답하는 오류. nil이면 자격 증명을 준다
		code    deploy.ReasonCode
		branch  string
	}{
		{"lost before fetching", []error{lost}, deploy.AccessLost, "main"},
		{"GitHub unavailable", []error{unavailable}, deploy.GitHubUnavailable, "main"},
		{"lost while fetching", []error{nil, lost}, deploy.AccessLost, "main"},
		{"still connected", []error{nil, nil}, "", "main"},
		{"unknown after a failed fetch", []error{nil, unavailable}, "", "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, url, _, _ := privateRepo(t)
			srv.SetPassword("another-value")
			asked := 0
			log := &recordedLog{}
			_, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: url, Branch: tc.branch, Log: log,
				SourceCredential: func(context.Context) (string, error) {
					asked++
					if err := tc.answers[asked-1]; err != nil {
						return "", err
					}
					return testCredential, nil
				}})
			var f *deploy.Failure
			if !errors.As(err, &f) || f.Code != tc.code || asked != len(tc.answers) {
				t.Errorf("failure = %+v after %d requests, want code %q after %d", f, asked, tc.code, len(tc.answers))
			}
			if err != nil && strings.Contains(err.Error()+log.String(), testCredential) {
				t.Errorf("the failure or the log has the credential: %v\n%s", err, log)
			}
		})
	}
}

// git이 자격 증명을 출력해도 실패 사유에는 가린 값만 남는다.
func TestBuildRedactsCredential(t *testing.T) {
	_, url, _, _ := privateRepo(t)
	stubCommands(t, map[string]string{"git": `echo "fatal: $LIFTOFF_SOURCE_CREDENTIAL $(printf '%s' "x-access-token:$LIFTOFF_SOURCE_CREDENTIAL" | base64 -w 0)"; exit 1`})
	_, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: url, Branch: "main", SourceCredential: fixedCredential})
	if err == nil || !strings.Contains(err.Error(), "fatal: [redacted] [redacted]") {
		t.Errorf("failure = %v, want both forms redacted", err)
	}
}

// 저장소가 다른 호스트로 넘기면 그 호스트에는 자격 증명을 주지 않는다.
func TestBuildKeepsCredentialOnHost(t *testing.T) {
	isolateGit(t)
	elsewhere := gittest.New(t, t.TempDir(), "another-value")
	other := httptest.NewServer(elsewhere)
	t.Cleanup(other.Close)
	redirect := httptest.NewServer(http.RedirectHandler(other.URL+"/o/r/info/refs?service=git-upload-pack", http.StatusFound))
	t.Cleanup(redirect.Close)
	_, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: redirect.URL + "/o/r", Branch: "main", SourceCredential: fixedCredential})
	used := elsewhere.Used()
	if err == nil || len(used) == 0 {
		t.Fatalf("Build = %v, the other host got %d requests; want a failed fetch from it", err, len(used))
	}
	for _, value := range used {
		if value != "" {
			t.Errorf("the other host received %q", value)
		}
	}
}
