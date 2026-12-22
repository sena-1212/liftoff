package dockerrt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 웹훅을 받은 뒤 배포 브랜치가 강제 푸시되어, 배포할 커밋이 다른 브랜치에만 남은 경우.
func TestBuildGetsCommitNoLongerOnBranch(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	work, _ := dockerfileRepo(t)
	wanted := commit(t, work, "pushed first")
	git(t, work, "branch", "keep")
	git(t, work, "reset", "--quiet", "--hard", "HEAD~1")
	commit(t, work, "force-pushed")
	origin := filepath.Join(dir, "origin.git")
	git(t, "", "clone", "--quiet", "--bare", work, origin)
	builtFrom := stubDockerRecordingContext(t)

	// 로컬 경로는 clone이 객체를 통째로 복사해 커밋이 이미 있고, file://은 전송을 거쳐 브랜치의 커밋만 받는다.
	for name, repoURL := range map[string]string{"local path": origin, "file URL": "file://" + origin} {
		t.Run(name, func(t *testing.T) {
			req := deploy.BuildRequest{RepoURL: repoURL, Branch: "main", CommitSHA: wanted, AppName: "blog", DeploymentID: 1}
			got, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), req)
			if err != nil || got.CommitSHA != wanted {
				t.Fatalf("Build() = %+v, %v; want commit %s", got, err, wanted)
			}
			if head := builtFrom(); head != wanted {
				t.Fatalf("build context is at %s, want %s", head, wanted)
			}

			missing := strings.Repeat("0", 39) + "1"
			req.CommitSHA = missing
			_, err = (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), req)
			var failure *deploy.Failure
			if !errors.As(err, &failure) || !strings.Contains(failure.Reason, "fetch commit "+missing) {
				t.Fatalf("commit the remote does not have: err = %v, want a build failure from fetching the commit", err)
			}
		})
	}
}

// 커밋을 정하지 않으면 브랜치의 HEAD를 빌드한다. 같은 이름의 태그는 브랜치로 치지 않는다.
func TestBuildLatestRequiresBranch(t *testing.T) {
	isolateGit(t)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "clone.defaultRemoteName")
	t.Setenv("GIT_CONFIG_VALUE_0", "upstream")
	repo, sha := dockerfileRepo(t)
	git(t, repo, "tag", "deleted-branch")
	git(t, repo, "checkout", "--quiet", "-b", "other")
	commit(t, repo, "other")
	builtFrom := stubDockerRecordingContext(t)

	builder := &Builder{WorkDir: t.TempDir()}
	req := deploy.BuildRequest{RepoURL: repo, Branch: "main", AppName: "blog", DeploymentID: 1}
	got, err := builder.Build(t.Context(), req)
	if err != nil || got.CommitSHA != sha {
		t.Fatalf("Build(main) = %+v, %v; want commit %s", got, err, sha)
	}
	if head := builtFrom(); head != sha {
		t.Fatalf("build context is at %s, want %s", head, sha)
	}

	req.Branch = "deleted-branch"
	_, err = builder.Build(t.Context(), req)
	var failure *deploy.Failure
	if !errors.As(err, &failure) || !strings.Contains(failure.Reason, `branch "deleted-branch" not found on remote`) {
		t.Fatalf("build a tag without the branch = %v, want a build failure", err)
	}
}

// Dockerfile이 없으면 빌드 단계 실패이고, 실패 기록에 남길 커밋을 함께 돌려준다.
func TestBuildWithoutDockerfileReportsCommit(t *testing.T) {
	isolateGit(t)
	repo := filepath.Join(t.TempDir(), "repo")
	git(t, "", "init", "--quiet", "--initial-branch=main", repo)
	sha := commit(t, repo, "empty")

	got, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main", AppName: "blog", DeploymentID: 1})
	var failure *deploy.Failure
	if !errors.As(err, &failure) || failure.Code != deploy.DockerfileMissing || got.CommitSHA != sha || got.Image != "" {
		t.Fatalf("build without Dockerfile = %+v, %v; want failure with commit %s", got, err, sha)
	}
}

// stubDockerRecordingContext는 build가 받은 문맥 폴더의 커밋을 적는 시험용 docker를 두고, 그 커밋을 읽는 함수를 돌려준다.
func stubDockerRecordingContext(t *testing.T) (head func() string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "head")
	stubCommands(t, map[string]string{"docker": `[ "$1" = build ] || exit 1
for context; do :; done
git -C "$context" rev-parse HEAD > '` + path + `' || exit 1
while [ $# -gt 0 ]; do [ "$1" = --iidfile ] && printf '%s\n' 'sha256:test' > "$2"; shift; done`})
	return func() string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
}

// 빌드 안의 조회(커밋 확인)가 돌아오지 않아도 제한 시간에서 멈추고, 빌드 단계 실패가 아닌 오류로 알린다.
// 커밋 확인이 넘긴 것을 커밋이 없는 것으로 읽어 더 받지 않는다. Docker 대신 PATH 앞에 둔 시험용 명령을 쓴다.
func TestBuildQueriesStopAtTimeout(t *testing.T) {
	isolateGit(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	work, sha := dockerfileRepo(t)

	for _, tc := range []struct {
		name, hang, want string
	}{
		{"commit check", "cat-file", "check commit " + sha},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 시험용 git과 docker: 인자에 tc.hang이 있으면 응답하지 않고, 나머지는 진짜 git으로 넘기거나(docker는) 성공한다.
			hang := `for a in "$@"; do [ "$a" = ` + tc.hang + ` ] && exec sleep 30; done` + "\n"
			stubCommands(t, map[string]string{"git": hang + `exec "` + realGit + `" "$@"`, "docker": hang + "exit 0"})

			started := time.Now()
			_, err := (&Builder{WorkDir: t.TempDir(), QueryTimeout: 200 * time.Millisecond}).Build(context.Background(), deploy.BuildRequest{
				RepoURL: work, Branch: "main", CommitSHA: sha, AppName: "blog", DeploymentID: 1,
			})
			var failure *deploy.Failure
			if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &failure) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Build = %v; want a timeout from %q that is not a build failure", err, tc.want)
			}
			if waited := time.Since(started); waited > 10*time.Second {
				t.Fatalf("Build returned after %s; the query must stop at its timeout", waited)
			}
		})
	}
}

// 앱 ID 라벨은 서버가 보낸 때만 붙인다. 태그는 같은 배포라도 빌드마다 다르다(저장소 부분은 liftoff-<앱> 그대로).
func TestBuildAppIDLabel(t *testing.T) {
	isolateGit(t)
	work, sha := dockerfileRepo(t)
	stubCommands(t, map[string]string{"docker": `case "$1" in
  build)
    printf '%s\n' "$@" > "$LIFTOFF_TEST_BUILD_ARGS"
    while [ $# -gt 0 ]; do [ "$1" = --iidfile ] && printf '%s\n' 'sha256:test' > "$2"; shift; done ;;
  *) exit 1 ;;
esac`})
	tagPattern := regexp.MustCompile(`^liftoff-blog:1-[0-9a-f]{8}$`)
	var tags []string
	for _, id := range []int64{0, 42} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			argsPath := filepath.Join(t.TempDir(), "args")
			t.Setenv("LIFTOFF_TEST_BUILD_ARGS", argsPath)
			got, err := (&Builder{}).Build(t.Context(), deploy.BuildRequest{
				RepoURL: work, Branch: "main", CommitSHA: sha, AppName: "blog", AppID: id, DeploymentID: 1,
			})
			if err != nil || got.Image != "sha256:test" || got.CommitSHA != sha {
				t.Fatalf("Build() = %+v, %v", got, err)
			}
			data, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			var labels []string
			args := strings.Split(string(data), "\n")
			for i := 1; i < len(args); i++ {
				if args[i-1] == "--label" && strings.HasPrefix(args[i], LabelAppID+"=") {
					labels = append(labels, args[i])
				}
				if args[i-1] == "--tag" {
					if !tagPattern.MatchString(args[i]) {
						t.Fatalf("build tag = %q, want liftoff-blog:1-<8 hex digits>", args[i])
					}
					tags = append(tags, args[i])
				}
			}
			if id == 0 && len(labels) != 0 || id != 0 && (len(labels) != 1 || labels[0] != LabelAppID+"=42") {
				t.Fatalf("build app ID labels for ID %d = %v", id, labels)
			}
		})
	}
	if len(tags) != 2 || tags[0] == tags[1] {
		t.Fatalf("tags of two builds of the same deployment = %v, want two different tags", tags)
	}
}

// 이미지 ID는 docker build가 --iidfile로 적은 파일에서 읽는다. 같은 태그가 다른 빌드의 이미지를 가리켜도(같은 배포의
// 빌드가 둘 돈 경우) 그 이미지를 돌려주지 않는다. 파일이 없거나 비었으면 빌드 단계 실패가 아닌 오류다.
func TestBuildReadsImageIDFromIIDFile(t *testing.T) {
	isolateGit(t)
	work, sha := dockerfileRepo(t)

	for _, tc := range []struct {
		name, write, want, wantErr string
	}{
		{"written", `printf '%s\n' 'sha256:built' > "$2"`, "sha256:built", ""},
		{"missing", `:`, "", "read built image ID"},
		{"empty", `: > "$2"`, "", "is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 시험용 docker: build는 --iidfile 뒤의 경로에 tc.write를 하고, 태그 조회에는 다른 이미지를 답한다.
			stubCommands(t, map[string]string{"docker": `case "$1" in
  build) while [ $# -gt 0 ]; do if [ "$1" = --iidfile ]; then ` + tc.write + `; fi; shift; done ;;
  image) printf '%s\n' 'sha256:other' ;;
  *) exit 1 ;;
esac`})

			got, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{
				RepoURL: work, Branch: "main", CommitSHA: sha, AppName: "blog", DeploymentID: 1,
			})
			if tc.wantErr == "" {
				if err != nil || got.Image != tc.want || got.CommitSHA != sha {
					t.Fatalf("Build() = %+v, %v; want %q", got, err, tc.want)
				}
				return
			}
			var failure *deploy.Failure
			if err == nil || errors.As(err, &failure) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Build() = %+v, %v; want an error with %q that is not a build failure", got, err, tc.wantErr)
			}
		})
	}
}

// isolateGit은 사용자와 시스템의 git 설정이 시험에 끼어들지 않게 한다.
func isolateGit(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// dockerfileRepo는 Dockerfile 하나를 커밋한 저장소를 만들고 그 경로와 커밋을 돌려준다.
func dockerfileRepo(t *testing.T) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	git(t, "", "init", "--quiet", "--initial-branch=main", dir)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "Dockerfile")
	return dir, commit(t, dir, "app")
}

// stubCommands는 PATH 앞에 시험용 명령을 둔다. scripts는 명령 이름과 그 셸 스크립트 본문이다.
func stubCommands(t *testing.T, scripts map[string]string) {
	t.Helper()
	bin := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func commit(t *testing.T, dir, message string) string {
	t.Helper()
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", message)
	return git(t, dir, "rev-parse", "HEAD")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBuildFailureDetail(t *testing.T) {
	isolateGit(t)
	repo, sha := dockerfileRepo(t)
	stubCommands(t, map[string]string{"docker": "echo 'syntax error 123456789012.dkr.ecr.us-east-1.amazonaws.com AKIAAAAAAAAAAAAAAAAA 123456789012'; exit 1"})
	_, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main", CommitSHA: sha})
	var f *deploy.Failure
	if !errors.As(err, &f) || f.Code != deploy.BuildFailed || f.Detail == nil || f.Detail.Output != "syntax error [registry] [redacted] [redacted]" || strings.Contains(f.Reason, "123456789012") {
		t.Fatalf("build failure = %+v", f)
	}
}

func TestBuildClassifiesOriginalOutput(t *testing.T) {
	isolateGit(t)
	repo, _ := dockerfileRepo(t)
	for _, tc := range []struct {
		command, output string
		code            deploy.ReasonCode
	}{
		{"git", "token=Remote branch main not found", deploy.BranchMissing},
		{"docker", "token=connection refused", ""},
		{"docker", "connection refused token=returned a non-zero code 1", deploy.BuildFailed},
	} {
		t.Run(tc.output, func(t *testing.T) {
			stubCommands(t, map[string]string{tc.command: "echo '" + tc.output + "'\nexit 1"})
			_, err := (&Builder{}).Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main"})
			var f *deploy.Failure
			if !errors.As(err, &f) || f.Code != tc.code || !strings.Contains(f.Reason, "[redacted]") {
				t.Errorf("failure = %+v, want %q", f, tc.code)
			}
		})
	}
}

func TestBuildSecretEnvironment(t *testing.T) {
	isolateGit(t)
	repo, _ := dockerfileRepo(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	const value = "fake-agent-value"
	t.Setenv("LIFTOFF_AGENT_TOKEN", value)
	t.Setenv("LIFTOFF_OTHER", "keep")
	t.Setenv("OTHER_SETTING", "also-keep")
	violations := filepath.Join(t.TempDir(), "violations")
	check := `if [ "${LIFTOFF_AGENT_TOKEN+x}" ] || [ "$LIFTOFF_OTHER" != keep ] || [ "$OTHER_SETTING" != also-keep ]; then
echo "$0 $*" >> '` + violations + `'
fi
`
	stubCommands(t, map[string]string{
		"git":    check + "exec \"" + realGit + "\" \"$@\"",
		"docker": check + "echo '" + value + "'\necho 'last error'\nexit 1",
	})
	b := Builder{SecretEnv: map[string]string{"LIFTOFF_AGENT_TOKEN": value}}
	_, err = b.Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main"})
	var f *deploy.Failure
	if !errors.As(err, &f) || strings.Contains(f.Reason, value) || f.Detail == nil || f.Detail.Output != "[redacted]\nlast error" {
		t.Errorf("build failure = %v", err)
	}
	if data, err := os.ReadFile(violations); !os.IsNotExist(err) {
		t.Errorf("wrong child environment: %s (%v)", data, err)
	}
}
