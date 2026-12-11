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
func TestFetchSourceGetsCommitNoLongerOnBranch(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	git(t, "", "init", "--quiet", "--initial-branch=main", work)
	commit(t, work, "base")
	wanted := commit(t, work, "pushed first")
	git(t, work, "branch", "keep")
	git(t, work, "reset", "--quiet", "--hard", "HEAD~1")
	commit(t, work, "force-pushed")
	origin := filepath.Join(dir, "origin.git")
	git(t, "", "clone", "--quiet", "--bare", work, origin)

	// 로컬 경로는 clone이 객체를 통째로 복사해 커밋이 이미 있고, file://은 전송을 거쳐 브랜치의 커밋만 받는다.
	for name, repoURL := range map[string]string{"local path": origin, "file URL": "file://" + origin} {
		t.Run(name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "src")
			req := deploy.BuildRequest{RepoURL: repoURL, Branch: "main", CommitSHA: wanted}
			if _, err := (&Builder{}).fetchSource(context.Background(), req, src); err != nil {
				t.Fatalf("fetchSource: %v", err)
			}
			if head := git(t, src, "rev-parse", "HEAD"); head != wanted {
				t.Fatalf("HEAD = %s, want %s", head, wanted)
			}

			missing := strings.Repeat("0", 39) + "1"
			req.CommitSHA = missing
			_, err := (&Builder{}).fetchSource(context.Background(), req, filepath.Join(t.TempDir(), "src"))
			var failure *deploy.Failure
			if !errors.As(err, &failure) || !strings.Contains(failure.Reason, "fetch commit "+missing) {
				t.Fatalf("commit the remote does not have: err = %v, want a build failure from fetching the commit", err)
			}
		})
	}
}

func TestFetchSourceLatestRequiresBranch(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "clone.defaultRemoteName")
	t.Setenv("GIT_CONFIG_VALUE_0", "upstream")
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	git(t, "", "init", "--quiet", "--initial-branch=main", repo)
	sha := commit(t, repo, "main")
	git(t, repo, "tag", "deleted-branch")
	git(t, repo, "checkout", "--quiet", "-b", "other")
	commit(t, repo, "other")

	builder := &Builder{}
	req := deploy.BuildRequest{RepoURL: repo, Branch: "main"}
	src := filepath.Join(dir, "src")
	got, err := builder.fetchSource(t.Context(), req, src)
	if err != nil || got != sha || git(t, src, "rev-parse", "HEAD") != sha {
		t.Fatalf("fetch main = %q, %v; want %s checked out", got, err, sha)
	}

	var failure *deploy.Failure
	built, err := builder.Build(t.Context(), req)
	if !errors.As(err, &failure) || built.CommitSHA != sha || built.Image != "" {
		t.Fatalf("build without Dockerfile = %+v, %v; want failure with commit %s", built, err, sha)
	}

	req.Branch = "deleted-branch"
	_, err = builder.fetchSource(t.Context(), req, filepath.Join(dir, "tag"))
	if !errors.As(err, &failure) || !strings.Contains(failure.Reason, `branch "deleted-branch" not found on remote`) {
		t.Fatalf("fetch a tag without the branch = %v, want a build failure", err)
	}
}

// 빌드 안의 조회(커밋 확인)가 돌아오지 않아도 제한 시간에서 멈추고, 빌드 단계 실패가 아닌 오류로 알린다.
// 커밋 확인이 넘긴 것을 커밋이 없는 것으로 읽어 더 받지 않는다. Docker 대신 PATH 앞에 둔 시험용 명령을 쓴다.
func TestBuildQueriesStopAtTimeout(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	old := queryTimeout
	queryTimeout = 200 * time.Millisecond
	t.Cleanup(func() { queryTimeout = old })

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	git(t, "", "init", "--quiet", "--initial-branch=main", work)
	if err := os.WriteFile(filepath.Join(work, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "Dockerfile")
	sha := commit(t, work, "app")

	for _, tc := range []struct {
		name, hang, want string
	}{
		{"commit check", "cat-file", "check commit " + sha},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 시험용 git과 docker: 인자에 tc.hang이 있으면 응답하지 않고, 나머지는 진짜 git으로 넘기거나(docker는) 성공한다.
			bin := t.TempDir()
			hang := `for a in "$@"; do [ "$a" = ` + tc.hang + ` ] && exec sleep 30; done` + "\n"
			stubs := map[string]string{"git": hang + `exec "` + realGit + `" "$@"`, "docker": hang + "exit 0"}
			for name, body := range stubs {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			started := time.Now()
			_, err := (&Builder{WorkDir: t.TempDir()}).Build(context.Background(), deploy.BuildRequest{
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
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	work := t.TempDir()
	git(t, "", "init", "--quiet", "--initial-branch=main", work)
	if err := os.WriteFile(filepath.Join(work, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "Dockerfile")
	sha := commit(t, work, "app")
	bin := t.TempDir()
	stub := `#!/bin/sh
case "$1" in
  build)
    printf '%s\n' "$@" > "$LIFTOFF_TEST_BUILD_ARGS"
    while [ $# -gt 0 ]; do [ "$1" = --iidfile ] && printf '%s\n' 'sha256:test' > "$2"; shift; done ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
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
				t.Fatalf("Build() = %q, %v", got, err)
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
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	work := t.TempDir()
	git(t, "", "init", "--quiet", "--initial-branch=main", work)
	if err := os.WriteFile(filepath.Join(work, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "Dockerfile")
	sha := commit(t, work, "app")

	for _, tc := range []struct {
		name, write, want, wantErr string
	}{
		{"written", `printf '%s\n' 'sha256:built' > "$2"`, "sha256:built", ""},
		{"missing", `:`, "", "read built image ID"},
		{"empty", `: > "$2"`, "", "is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 시험용 docker: build는 --iidfile 뒤의 경로에 tc.write를 하고, 태그 조회에는 다른 이미지를 답한다.
			bin := t.TempDir()
			stub := `#!/bin/sh
case "$1" in
  build) while [ $# -gt 0 ]; do if [ "$1" = --iidfile ]; then ` + tc.write + `; fi; shift; done ;;
  image) printf '%s\n' 'sha256:other' ;;
  *) exit 1 ;;
esac
`
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			got, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{
				RepoURL: work, Branch: "main", CommitSHA: sha, AppName: "blog", DeploymentID: 1,
			})
			if tc.wantErr == "" {
				if err != nil || got.Image != tc.want || got.CommitSHA != sha {
					t.Fatalf("Build() = %q, %v; want %q", got, err, tc.want)
				}
				return
			}
			var failure *deploy.Failure
			if err == nil || errors.As(err, &failure) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Build() = %q, %v; want an error with %q that is not a build failure", got, err, tc.wantErr)
			}
		})
	}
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
