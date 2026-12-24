// Package release는 출시 스크립트(.github/scripts/release.sh)를 가짜 클라우드 명령으로 끝까지 돌려 본다.
package release

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	oldCommit  = "1111111111111111111111111111111111111111"
	newCommit  = "2222222222222222222222222222222222222222"
	repository = "asia-docker.pkg.dev/project/repo/liftoff-server"
)

var (
	oldDigest = "sha256:" + strings.Repeat("a", 64)
	newDigest = "sha256:" + strings.Repeat("b", 64)
)

// cloud는 testdata/fake.sh가 읽고 쓰는 상태다. 이전 버전이 출시된 상태로 시작한다.
type cloud struct {
	t   *testing.T
	dir string
	bin string
}

// newCloud는 health의 순서대로 켜진 서버 VM a, b, …를 둔다. 값은 ok이거나 bad다.
func newCloud(t *testing.T, health ...string) *cloud {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatal(err)
			}
			t.Skip(err)
		}
	}
	c := &cloud{t: t, dir: t.TempDir(), bin: t.TempDir()}
	fake, err := filepath.Abs("testdata/fake.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gcloud", "gh", "curl", "sudo", "docker", "sleep"} {
		if err := os.Symlink(fake, filepath.Join(c.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	vms := ""
	for i, state := range health {
		name := string(rune('a' + i))
		vms += name + " zone-" + name + "\n"
		c.write("vm/"+name+"/health", state)
		c.write("vm/"+name+"/version", oldDigest)
	}
	c.write("vms", vms)
	// 자식 프로세스만 읽는 파일이라, 여기서 읽어야 Go가 바뀐 것을 알고 캐시된 결과를 쓰지 않는다.
	for _, script := range []string{"../../.github/scripts/release.sh", "testdata/fake.sh"} {
		if _, err := os.ReadFile(script); err != nil {
			t.Fatal(err)
		}
	}
	c.write("value", oldDigest)
	c.write("tag/"+oldCommit, oldDigest)
	c.write("tag/"+newCommit, newDigest)
	c.write("tag/production", oldDigest)
	return c
}

func (c *cloud) write(name, content string) {
	c.t.Helper()
	path := filepath.Join(c.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cloud) read(name string) string {
	c.t.Helper()
	data, err := os.ReadFile(filepath.Join(c.dir, name))
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

// release는 commit의 서버를 출시하고, 이번 실행에서 한 일을 순서대로 돌려준다.
func (c *cloud) release(commit string, wantSuccess bool) []string {
	c.t.Helper()
	c.write("log", "")
	cmd := exec.Command("bash", "../../.github/scripts/release.sh")
	cmd.Env = append(os.Environ(), "PATH="+c.bin+":"+os.Getenv("PATH"), "FAKE_STATE="+c.dir,
		"COMPONENT=server", "COMMIT="+commit, "REPOSITORY="+repository,
		"GH_TOKEN=token", "GH_REPO=owner/repo", "RUN_ID=1", "RUN_ATTEMPT=1", "SERVER_URL=https://github.example",
		"GITHUB_STEP_SUMMARY="+filepath.Join(c.dir, "summary"))
	out, err := cmd.CombinedOutput()
	if (err == nil) != wantSuccess {
		c.t.Fatalf("release.sh: %v, want success %t\n%s", err, wantSuccess, out)
	}
	steps := strings.Split(c.read("log"), "\n")
	wantStatus := "status failure"
	if wantSuccess {
		wantStatus = "status success"
	}
	if steps[len(steps)-1] != wantStatus {
		c.t.Fatalf("steps = %v, want %q at the end\n%s", steps, wantStatus, out)
	}
	return steps
}

func (c *cloud) wantRestarts(steps []string, vms ...string) {
	c.t.Helper()
	var got []string
	for _, step := range steps {
		if vm, ok := strings.CutPrefix(step, "restart "); ok {
			got = append(got, vm)
		}
	}
	if !slices.Equal(got, vms) {
		c.t.Fatalf("restarted %v, want %v (steps %v)", got, vms, steps)
	}
}

func (c *cloud) want(values map[string]string) {
	c.t.Helper()
	for name, want := range values {
		if got := c.read(name); got != want {
			c.t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
}

// 기준 10: 둘 다 정상이면 한 대씩 바꾸고, 첫 대가 정상임을 확인한 뒤에만 둘째 대를 바꾼다. 모두에서 이미지를 먼저 받고 저장소 값을 바꾼다.
func TestHealthyServersAreReplacedOneByOne(t *testing.T) {
	c := newCloud(t, "ok", "ok")
	steps := c.release(newCommit, true)
	c.wantRestarts(steps, "a", "b")
	first, second := slices.Index(steps, "restart a"), slices.Index(steps, "restart b")
	if !slices.Contains(steps[first:second], "check a") {
		t.Fatalf("server b was replaced without checking server a: %v", steps)
	}
	order := []int{slices.Index(steps, "pull a"), slices.Index(steps, "pull b"), slices.Index(steps, "value"), first}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Fatalf("steps = %v, want both pulls, the stored value, then the restarts", steps)
	}
	c.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest, "value": newDigest,
		"tag/production": newDigest, "tag/previous": oldDigest})
}

// 기준 11: 비정상인 서버를 먼저 바꾸고, 그 서버가 정상이 되지 않으면 정상인 서버는 그대로 둔다.
func TestUnhealthyServerIsReplacedFirst(t *testing.T) {
	c := newCloud(t, "ok", "bad")
	c.wantRestarts(c.release(newCommit, true), "b", "a")
	c.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest})

	c = newCloud(t, "ok", "bad")
	c.write("vm/b/broken", "")
	c.wantRestarts(c.release(newCommit, false), "b")
	c.want(map[string]string{"vm/a/version": oldDigest, "vm/a/health": "ok", "tag/production": oldDigest})
}

// 기준 12: 첫 대가 다시 비정상이 되면 마지막 정상 서버는 재시작하지 않는다.
func TestLastHealthyServerIsNotRestarted(t *testing.T) {
	c := newCloud(t, "ok", "ok")
	c.write("vm/a/flaps", "")
	c.wantRestarts(c.release(newCommit, false), "a")
	c.want(map[string]string{"vm/b/version": oldDigest, "vm/b/health": "ok", "tag/production": oldDigest})
}

// 기준 13: 실패한 출시 뒤 이전 커밋으로 실행하면 두 대 모두 돌아온다. 둘 다 비정상이어도 한 대씩 바꾼다.
func TestPreviousCommitRestoresEveryServer(t *testing.T) {
	c := newCloud(t, "ok", "ok")
	c.write("bad-digest", newDigest)
	c.wantRestarts(c.release(newCommit, false), "a")
	c.want(map[string]string{"vm/a/health": "bad", "vm/b/version": oldDigest, "value": newDigest})

	c.wantRestarts(c.release(oldCommit, true), "a", "b")
	c.want(map[string]string{"vm/a/version": oldDigest, "vm/a/health": "ok", "vm/b/version": oldDigest, "vm/b/health": "ok",
		"value": oldDigest, "tag/production": oldDigest})

	c = newCloud(t, "bad", "bad")
	c.wantRestarts(c.release(oldCommit, true), "a", "b")
	c.want(map[string]string{"vm/a/health": "ok", "vm/b/health": "ok"})
}

// 기준 14: 한 대뿐이면 정상이든 아니든 재시작하고, 켜진 VM이 없으면 저장소 값과 태그만 바꾼다.
func TestSingleOrNoServer(t *testing.T) {
	for _, health := range []string{"ok", "bad"} {
		c := newCloud(t, health)
		c.wantRestarts(c.release(newCommit, true), "a")
		c.want(map[string]string{"vm/a/version": newDigest, "tag/production": newDigest})
	}
	c := newCloud(t)
	c.wantRestarts(c.release(newCommit, true))
	c.want(map[string]string{"value": newDigest, "tag/production": newDigest, "tag/previous": oldDigest})
}
