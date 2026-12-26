package dockerrt

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// memoryLog는 빌드 로그에 온 원문을 모은다.
type memoryLog struct{ bytes.Buffer }

func (*memoryLog) Stage(deploy.LogStage) {}

// stubRailpack은 자동 빌드의 세 단계(감지, 이미지, 라벨)와 이미지 지우기를 흉내 내는 docker를 두고, 부른 순서를 읽는 함수를
// 돌려준다. detect는 감지가 결과 폴더($out)에 할 일, image는 이미지 만들기가 할 일이다.
func stubRailpack(t *testing.T, detect, image string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	stubCommands(t, map[string]string{"docker": `dir='` + dir + `'; all="$*"
if [ "$1" = image ]; then
  [ "$2" = ls ] && { exit 0; }
  echo "remove $4" >> "$dir/calls"; exit 0
fi
printf '%s\n' "$all" >> "$dir/args"
for a; do case "$a" in type=local,dest=*) out=${a#type=local,dest=} ;; esac; done
while [ $# -gt 0 ]; do [ "$1" = --iidfile ] && printf 'sha256:labelled\n' > "$2"; context=$1; shift; done
case "$all" in
*RAILPACK_IMAGE=*) echo detect >> "$dir/calls"; mkdir -p "$out"; echo 0 > "$out/code"; echo '{}' > "$out/plan.json"
  echo '{"resolvedPackages":{"node":{"resolvedVersion":"26.15.0"}}}' > "$out/info.json"; echo 'Detected Node' > "$out/output"
  ` + detect + ` ;;
*BUILDKIT_SYNTAX=*) echo image >> "$dir/calls"
  ` + image + ` ;;
*) echo label >> "$dir/calls"; cat "$context/Dockerfile" >> "$dir/calls" ;;
esac`})
	return func() string {
		data, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return string(data)
	}
}

func emptyRepo(t *testing.T) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	git(t, "", "init", "--quiet", "--initial-branch=main", dir)
	return dir, commit(t, dir, "empty")
}

// 기준 1·8·10·16: Dockerfile이 없으면 감지해 이미지를 만들고 라벨을 붙인다. 로그에 감지 결과와 실행한 명령이 보이고 비밀값은
// 이유에서 가려진다. 끝나면 중간 이미지를 지운다.
func TestBuildWithoutDockerfile(t *testing.T) {
	isolateGit(t)
	repo, sha := emptyRepo(t)
	calls := stubRailpack(t, "", `ls -A "$context"; echo "RUN npm start"`)
	log := &memoryLog{}
	b := &Builder{WorkDir: t.TempDir(), Scope: "server"}
	req := deploy.BuildRequest{RepoURL: repo, Branch: "main", AppName: "blog", AppID: 3, DeploymentID: 7, Log: log, Env: fixedEnv(testEnv)}
	got, err := b.Build(t.Context(), req)
	if err != nil || got.Image != "sha256:labelled" || got.CommitSHA != sha || got.Packages["node"] != "26.15.0" {
		t.Fatalf("Build = %+v, %v", got, err)
	}
	lines := strings.Split(strings.TrimSpace(calls()), "\n")
	if len(lines) != 5 || strings.Join(lines[:3], " ") != "detect image label" ||
		lines[3] != "FROM "+strings.TrimPrefix(lines[4], "remove ") || !strings.HasPrefix(lines[4], "remove "+b.intermediatePrefix()+"7-") {
		t.Errorf("docker calls = %q", lines)
	}
	if text := log.String(); !strings.Contains(text, "Detected Node") || !strings.Contains(text, "RUN npm start") {
		t.Errorf("log = %q", text)
	}
	if strings.Contains(log.String(), ".git") {
		t.Errorf("the image is built from the repository history: %q", log)
	}
	if left, _ := os.ReadDir(b.WorkDir); len(left) != 0 {
		t.Errorf("left after the build: %v", left)
	}

	stubRailpack(t, "", `echo "key env-secret-0123 ERROR: did not complete successfully: exit code: 1"; exit 1`)
	got, err = b.Build(t.Context(), req)
	var f *deploy.Failure
	if !errors.As(err, &f) || f.Code != deploy.BuildFailed || f.Detail == nil || got.CommitSHA != sha || got.Image != "" || got.Packages != nil ||
		f.Detail.Output != "key [redacted] ERROR: did not complete successfully: exit code: 1" {
		t.Errorf("failed Build = %+v, %+v", got, err)
	}
}

// 기준 4: Dockerfile이 깨진 링크면 자동 빌드로 넘어가지 않고 사용자 코드의 실패로 끝난다.
func TestBuildWithBrokenDockerfileLink(t *testing.T) {
	isolateGit(t)
	repo, _ := emptyRepo(t)
	if err := os.Symlink("absent", filepath.Join(repo, "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "Dockerfile")
	commit(t, repo, "link")
	_, err := (&Builder{WorkDir: t.TempDir()}).Build(t.Context(), deploy.BuildRequest{RepoURL: repo, Branch: "main", AppName: "blog", DeploymentID: 1})
	var f *deploy.Failure
	if !errors.As(err, &f) || f.Code != deploy.BuildFailed || !strings.Contains(f.Reason, "Dockerfile") {
		t.Fatalf("Build = %+v, want %s", err, deploy.BuildFailed)
	}
}

// 기준 16: 취소된 빌드는 중간 이미지를 지우고, 다시 시작한 에이전트는 자기 서버의 것만 지운다.
func TestIntermediateImagesAreRemoved(t *testing.T) {
	isolateGit(t)
	repo, _ := emptyRepo(t)
	started := filepath.Join(t.TempDir(), "started")
	calls := stubRailpack(t, "", "touch '"+started+"'; exec tail -f /dev/null")
	b := &Builder{WorkDir: t.TempDir(), Scope: "server"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	_, err := b.Build(ctx, deploy.BuildRequest{RepoURL: repo, Branch: "main", AppName: "blog", DeploymentID: 7})
	if !errors.Is(err, context.Canceled) || !strings.Contains(calls(), "remove "+b.intermediatePrefix()+"7-") {
		t.Fatalf("canceled Build = %v, calls = %q", err, calls())
	}

	mine, other := b.intermediateImage(8, "aa"), (&Builder{Scope: "other"}).intermediateImage(9, "bb")
	dir := t.TempDir()
	stubCommands(t, map[string]string{"docker": `if [ "$2" = ls ]; then printf '%s\n' '` + mine + `' '` + other + `'; else echo "$4" >> '` + dir + `/removed'; fi`})
	if err := b.RemoveIntermediateImages(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dir, "removed"); got != mine+"\n" {
		t.Errorf("removed %q, want only %q", got, mine)
	}
}

// 기준 16: 다시 시작한 에이전트는 지우지 못한 중간 이미지가 있어도 나머지를 지우고 오류를 모두 알린다.
func TestRemoveIntermediateImagesContinues(t *testing.T) {
	b := &Builder{Scope: "server"}
	first, second, third := b.intermediateImage(1, "aa"), b.intermediateImage(2, "bb"), b.intermediateImage(3, "cc")
	dir := t.TempDir()
	stubCommands(t, map[string]string{"docker": `if [ "$2" = ls ]; then printf '%s\n' '` + first + `' '` + second + `' '` + third + `'; exit; fi
echo "$4" >> '` + dir + `/tried'; [ "$4" = '` + second + `' ] || { echo "$4 is in use" >&2; exit 1; }`})
	err := b.RemoveIntermediateImages(t.Context())
	if err == nil || strings.Count(err.Error(), "remove an intermediate image") != 2 {
		t.Errorf("RemoveIntermediateImages = %v, want both failures", err)
	}
	if got := readFile(t, dir, "tried"); got != first+"\n"+second+"\n"+third+"\n" {
		t.Errorf("tried to remove %q, want all three images", got)
	}
}

// 기준 15: 앱마다 캐시 폴더의 이름이 다르고, 앱 ID로 짐작할 수 없다.
func TestCacheKeyDiffersByApp(t *testing.T) {
	b := &Builder{SecretEnv: map[string]string{"LIFTOFF_AGENT_TOKEN": "token-0123456789"}}
	other := &Builder{SecretEnv: map[string]string{"LIFTOFF_AGENT_TOKEN": "token-9876543210"}}
	if b.cacheKey(1) == b.cacheKey(2) || b.cacheKey(1) == other.cacheKey(1) {
		t.Errorf("cache keys = %q %q %q", b.cacheKey(1), b.cacheKey(2), other.cacheKey(1))
	}
}
