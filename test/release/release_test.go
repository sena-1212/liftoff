// Package release는 출시 스크립트(.github/scripts/의 release*.sh, failure-issue.sh)를 가짜 클라우드·GitHub 명령으로 끝까지 돌려 본다.
package release

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const (
	oldCommit   = "1111111111111111111111111111111111111111"
	newCommit   = "2222222222222222222222222222222222222222"
	fixedCommit = "3333333333333333333333333333333333333333"
	repository  = "asia-docker.pkg.dev/project/repo/liftoff-server"
	agentImage  = "123456789012.dkr.ecr.ap-southeast-2.amazonaws.com/liftoff-agent"
	scripts     = "../../.github/scripts/"
)

var (
	oldDigest   = "sha256:" + strings.Repeat("a", 64)
	newDigest   = "sha256:" + strings.Repeat("b", 64)
	fixedDigest = "sha256:" + strings.Repeat("c", 64)
)

// cloud는 testdata/fake.sh가 읽고 쓰는 상태다. 이전 버전이 출시된 상태로 시작한다.
type cloud struct {
	t         *testing.T
	dir       string
	bin       string
	component string
	github    *github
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
	c := &cloud{t: t, dir: t.TempDir(), bin: t.TempDir(), component: "server", github: newGitHub(t)}
	fake, err := filepath.Abs("testdata/fake.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gcloud", "aws", "gh", "curl", "sudo", "docker", "systemctl", "sleep"} {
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
	for _, script := range []string{scripts + "release.sh", scripts + "release-lib.sh", scripts + "release-server.sh",
		scripts + "release-agent.sh", scripts + "release-web.sh", scripts + "release-target.sh", scripts + "failure-issue.sh", "testdata/fake.sh"} {
		if _, err := os.ReadFile(script); err != nil {
			t.Fatal(err)
		}
	}
	c.write("value", oldDigest)
	c.write("tag/"+oldCommit, oldDigest)
	c.write("tag/"+newCommit, newDigest)
	c.write("tag/"+fixedCommit, fixedDigest)
	c.write("tag/production", oldDigest)
	return c
}

// newAgentCloud는 켜진 앱 VM a, b를 둔다.
func newAgentCloud(t *testing.T) *cloud {
	t.Helper()
	c := newCloud(t, "ok", "ok")
	c.component = "agent"
	c.write("clock", "0")
	return c
}

// balance는 로드 밸런서에 그룹마다 하나씩 연결하고, 같은 순서의 VM을 그 그룹에 넣는다. 켜진 VM이 없는 그룹은 비어 있다.
func (c *cloud) balance(groups int, vms ...string) {
	c.t.Helper()
	lb := ""
	for i := range groups {
		zone := "zone-" + string(rune('a'+i))
		lb += zone + "/server\n"
		if i < len(vms) {
			c.write("vm/"+vms[i]+"/group", zone+"/server")
		}
	}
	c.write("lb", lb)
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

func (c *cloud) remove(name string) {
	c.t.Helper()
	if err := os.RemoveAll(filepath.Join(c.dir, name)); err != nil {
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

// release는 commit의 서버나 에이전트를 출시하고, 이번 실행에서 한 일을 순서대로 돌려준다.
func (c *cloud) release(commit string, wantSuccess bool) []string {
	c.t.Helper()
	out, err := c.run("release.sh", commit, nil)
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

// run은 commit의 출시를 다루는 스크립트를 부른다. env는 기본값을 덮는다. 로그와 출력은 이번 실행의 것만 남는다.
func (c *cloud) run(script, commit string, env []string, args ...string) (string, error) {
	c.t.Helper()
	c.write("log", "")
	c.write("output", "")
	image := repository
	if c.component == "agent" {
		image = agentImage
	}
	cmd := exec.Command("bash", append([]string{scripts + script}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+c.bin+":"+os.Getenv("PATH"), "FAKE_STATE="+c.dir, "FAKE_GH="+c.github.dir,
		"COMPONENT="+c.component, "COMMIT="+commit, "REPOSITORY="+image, "AWS_REGION=ap-southeast-2",
		"BUCKET=web", "WEB_URL=https://web.example", "ACTOR=someone", "AUTO=false",
		"GH_TOKEN=token", "GH_REPO=owner/repo", "RUN_ID="+strconv.Itoa(c.github.run), "RUN_ATTEMPT=1", "SERVER_URL=https://github.example",
		"GITHUB_OUTPUT="+filepath.Join(c.dir, "output"), "GITHUB_STEP_SUMMARY="+filepath.Join(c.dir, "summary"))
	cmd.Env = append(cmd.Env, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // fake.sh의 cut이 이 묶음에만 신호를 보낸다
	out, err := cmd.CombinedOutput()
	return string(out), err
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

func (c *cloud) seconds(name string) int {
	c.t.Helper()
	n, err := strconv.Atoi(c.read(name))
	if err != nil {
		c.t.Fatal(err)
	}
	return n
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
	t.Parallel()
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
	t.Parallel()
	c := newCloud(t, "ok", "bad")
	c.wantRestarts(c.release(newCommit, true), "b", "a")
	c.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest})

	c = newCloud(t, "ok", "bad")
	c.write("vm/b/broken", "")
	c.wantRestarts(c.release(newCommit, false), "b", "b") // 새 버전으로 한 번, 되돌리며 한 번
	c.want(map[string]string{"value": oldDigest, "vm/a/version": oldDigest, "vm/a/health": "ok", "tag/production": oldDigest})
}

// 기준 12: 첫 대가 다시 비정상이 되면 마지막 정상 서버는 재시작하지 않는다.
func TestLastHealthyServerIsNotRestarted(t *testing.T) {
	t.Parallel()
	c := newCloud(t, "ok", "ok")
	c.write("vm/a/flaps", "")
	c.wantRestarts(c.release(newCommit, false), "a", "a")
	c.want(map[string]string{"value": oldDigest, "vm/b/version": oldDigest, "vm/b/health": "ok", "tag/production": oldDigest})
}

// 기준 13: 이전 커밋으로 실행하면 두 대 모두 돌아온다. 둘 다 비정상이어도 한 대씩 바꾼다.
func TestPreviousCommitRestoresEveryServer(t *testing.T) {
	t.Parallel()
	c := newCloud(t, "ok", "ok")
	c.release(newCommit, true)
	c.wantRestarts(c.release(oldCommit, true), "a", "b")
	c.want(map[string]string{"vm/a/version": oldDigest, "vm/a/health": "ok", "vm/b/version": oldDigest, "vm/b/health": "ok",
		"value": oldDigest, "tag/production": oldDigest})

	c = newCloud(t, "bad", "bad")
	c.wantRestarts(c.release(oldCommit, true), "a", "b")
	c.want(map[string]string{"vm/a/health": "ok", "vm/b/health": "ok"})
}

// 기준 14: 한 대뿐이면 정상이든 아니든 재시작하고, 켜진 VM이 없으면 저장소 값과 태그만 바꾼다.
func TestSingleOrNoServer(t *testing.T) {
	t.Parallel()
	for _, health := range []string{"ok", "bad"} {
		c := newCloud(t, health)
		c.wantRestarts(c.release(newCommit, true), "a")
		c.want(map[string]string{"vm/a/version": newDigest, "tag/production": newDigest})
	}
	c := newCloud(t)
	c.wantRestarts(c.release(newCommit, true))
	c.want(map[string]string{"value": newDigest, "tag/production": newDigest, "tag/previous": oldDigest})
}

// 2단위 기준 8: 바꾼 서버를 로드 밸런서가 정상으로 본 뒤에만 다음 서버를 바꾼다.
func TestNextServerWaitsForLoadBalancer(t *testing.T) {
	t.Parallel()
	c := newCloud(t, "ok", "ok")
	c.balance(2, "a", "b")
	c.write("vm/a/lb-slow", "3")
	steps := c.release(newCommit, true)
	c.wantRestarts(steps, "a", "b")
	between := steps[slices.Index(steps, "restart a"):slices.Index(steps, "restart b")]
	if !slices.Contains(between, "lb a UNHEALTHY") || !slices.Contains(between, "lb a HEALTHY") {
		t.Fatalf("server b was replaced before the load balancer saw server a healthy: %v", steps)
	}
	c.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest, "tag/production": newDigest})
}

// 2단위 기준 8: 로드 밸런서가 비정상으로 보는 서버는 VM 안에서 정상이어도 먼저 바꾼다.
func TestServerOutOfLoadBalancerIsReplacedFirst(t *testing.T) {
	t.Parallel()
	c := newCloud(t, "ok", "ok")
	c.balance(2, "a", "b")
	c.write("vm/b/lb-out", "")
	c.wantRestarts(c.release(newCommit, true), "b", "a")
}

// 2단위 기준 8: 바꾼 서버가 로드 밸런서에서 정상이 되지 않거나 상태를 읽지 못하면 다음 서버를 재시작하지 않는다.
func TestReleaseStopsWithoutLoadBalancerHealth(t *testing.T) {
	t.Parallel()
	for name, state := range map[string][2]string{
		"never healthy":           {"vm/a/lb-slow", "1000"},
		"unreadable on the way":   {"lb-lost-after", "a"},
		"unreadable at the start": {"lb-unreadable", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCloud(t, "ok", "ok")
			c.balance(2, "a", "b")
			c.write(state[0], state[1])
			steps := c.release(newCommit, false)
			if state[0] == "lb-unreadable" { // 아무것도 바꾸기 전에 실패한다
				c.wantRestarts(steps)
			}
			if slices.Contains(steps, "restart b") {
				t.Fatalf("server b was restarted: %v", steps)
			}
			c.want(map[string]string{"value": oldDigest, "vm/b/version": oldDigest, "vm/b/health": "ok", "tag/production": oldDigest})
		})
	}
}

// 2단위 기준 8: 마지막 서버가 로드 밸런서에서 정상이 되지 않아도 출시는 실패다.
func TestReleaseFailsWhenLastServerStaysOutOfLoadBalancer(t *testing.T) {
	t.Parallel()
	c := newCloud(t, "ok", "ok")
	c.balance(2, "a", "b")
	c.write("vm/b/lb-slow", "1000")
	steps := c.release(newCommit, false)
	c.wantRestarts(steps[:slices.Index(steps, "restart b")+1], "a", "b")
	c.want(map[string]string{"value": oldDigest, "tag/production": oldDigest})
}

// 2단위 기준 8: 로드 밸런서에 다른 정상 서버가 없으면 정상 서버를 재시작하지 않는다. 옛 VM이 정상이어도 대신하지 못한다.
func TestLastHealthyServerInLoadBalancerIsNotRestarted(t *testing.T) {
	t.Parallel()
	for name, health := range map[string][]string{
		"the other VM is off":                       {"ok"},
		"only the VM outside is healthy besides it": {"ok", "ok"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCloud(t, health...)
			c.balance(2, "a")
			c.wantRestarts(c.release(newCommit, false))
			c.want(map[string]string{"value": oldDigest, "vm/a/version": oldDigest, "vm/a/health": "ok", "tag/production": oldDigest})
		})
	}
}

// 2단위 기준 8: 출시 도중 어느 때부터 로드 밸런서의 상태를 읽지 못해도 하나 남은 정상 서버는 재시작하지 않는다.
func TestLastHealthyServerIsKeptWhenLoadBalancerBecomesUnreadable(t *testing.T) {
	t.Parallel()
	for call := 1; call <= 6; call++ {
		t.Run(strconv.Itoa(call), func(t *testing.T) {
			t.Parallel()
			c := newCloud(t, "ok")
			c.balance(2, "a")
			c.write("lb-lost-from", strconv.Itoa(call))
			c.wantRestarts(c.release(newCommit, false))
			c.want(map[string]string{"value": oldDigest, "vm/a/version": oldDigest, "vm/a/health": "ok", "tag/production": oldDigest})
		})
	}
}

// 로드 밸런서의 상태를 한 번 일부만 읽어도 다시 읽어 출시를 마친다.
func TestPartialLoadBalancerHealthIsReadAgain(t *testing.T) {
	t.Parallel()
	for call := 1; call <= 6; call++ {
		t.Run(strconv.Itoa(call), func(t *testing.T) {
			t.Parallel()
			c := newCloud(t, "ok", "ok")
			c.balance(2, "a", "b")
			c.write("lb-partial-at", strconv.Itoa(call))
			c.wantRestarts(c.release(newCommit, true), "a", "b")
			c.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest, "tag/production": newDigest})
		})
	}
}

// 2단위 기준 8: 연결된 그룹이 하나면 그 한 대를 재시작한다. 로드 밸런서에 들지 않은 옛 VM도 함께 출시하고, 로드 밸런서 쪽이 실패하면 그대로 둔다.
func TestServersOutsideLoadBalancerAreReleasedToo(t *testing.T) {
	t.Parallel()
	c := newCloud(t, "ok", "ok")
	c.balance(1, "b")
	c.wantRestarts(c.release(newCommit, true), "b", "a")

	c = newCloud(t, "ok", "ok", "ok")
	c.balance(2, "b", "c")
	c.wantRestarts(c.release(newCommit, true), "b", "c", "a")
	c.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest, "vm/c/version": newDigest})

	c = newCloud(t, "ok", "ok", "ok")
	c.balance(2, "b", "c")
	c.write("bad-digest", newDigest)
	steps := c.release(newCommit, false)
	c.wantRestarts(steps[:lastIndex(steps, "value")], "b") // 되돌리기 전에는 b만 바꿨다
	c.want(map[string]string{"vm/a/version": oldDigest, "vm/b/version": oldDigest, "vm/c/version": oldDigest})
}

// 에이전트도 한 대씩 바꾼다. 새 컨테이너가 15초 동안 그대로 떠 있는 것을 본 뒤에 다음 앱 VM을 바꾼다.
func TestAgentsAreReplacedOneByOne(t *testing.T) {
	t.Parallel()
	c := newAgentCloud(t)
	steps := c.release(newCommit, true)
	c.wantRestarts(steps, "a", "b")
	order := []int{slices.Index(steps, "pull a"), slices.Index(steps, "pull b"), slices.Index(steps, "value"), slices.Index(steps, "restart a")}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Fatalf("steps = %v, want both pulls, the stored value, then the restarts", steps)
	}
	if first, second, end := c.seconds("vm/a/started"), c.seconds("vm/b/started"), c.seconds("clock"); second-first < 15 || end-second < 15 {
		t.Fatalf("agents restarted at %ds and %ds and the release ended at %ds, want each watched for 15s", first, second, end)
	}
	c.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest, "value": newDigest,
		"tag/production": newDigest, "tag/previous": oldDigest})
}

// 자동 출시 기준 5: 새 에이전트가 뜨지 못하거나 떴다가 죽거나 서버의 응답을 받지 못하면 출시는 실패하고, 앱 VM이 모두 이전 버전으로 돌아온다.
func TestFailedAgentReleaseIsRolledBack(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		"never starts":                       {"vm/a/lives": "0"},
		"dies and comes back as a new one":   {"vm/a/lives": "3"},
		"dies just before the end":           {"vm/a/lives": "14"},
		"restarts inside the same container": {"vm/a/lives": "3", "vm/a/same-id": ""},
		"never hears from the server":        {"silent-digests": newDigest + "\n" + oldDigest + "\n"}, // 이전 버전도 이 기록을 남기지 않는다
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newAgentCloud(t)
			c.write("lives-digest", newDigest)
			for file, content := range files {
				c.write(file, content)
			}
			steps := c.release(newCommit, false)
			c.wantRestarts(steps[:lastIndex(steps, "value")], "a") // 되돌리기 전에는 a만 바꿨다
			c.want(map[string]string{"vm/a/version": oldDigest, "vm/b/version": oldDigest, "value": oldDigest, "tag/production": oldDigest})
		})
	}
}

func lastIndex(steps []string, step string) int {
	for i, s := range slices.Backward(steps) {
		if s == step {
			return i
		}
	}
	return -1
}
