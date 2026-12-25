package release

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// github는 fake.sh의 가짜 gh가 읽고 쓰는 상태다. run은 지금 도는 워크플로 실행의 ID다.
type github struct {
	t   *testing.T
	dir string
	run int
}

type deployment struct {
	ID          int
	Environment string
	Description string
	SHA         string
	Statuses    []struct{ State, Description string } // 새 것부터
}

type issue struct {
	Number      int
	Title, Body string
	State       string
	Comments    []string
}

func newGitHub(t *testing.T) *github {
	t.Helper()
	g := &github{t: t, dir: t.TempDir(), run: 1}
	g.write("deployments.json", []deployment{})
	g.write("issues.json", []issue{})
	return g
}

func (g *github) write(name string, value any) {
	g.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		g.t.Fatal(err)
	}
	path := filepath.Join(g.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *github) read(name string, value any) {
	g.t.Helper()
	data, err := os.ReadFile(filepath.Join(g.dir, name))
	if err != nil {
		g.t.Fatal(err)
	}
	if err := json.Unmarshal(data, value); err != nil {
		g.t.Fatal(err)
	}
}

// deployments는 environment의 Deployment를 새 것부터 낸다.
func (g *github) deployments(environment string) []deployment {
	g.t.Helper()
	var all []deployment
	g.read("deployments.json", &all)
	return slices.DeleteFunc(all, func(d deployment) bool { return d.Environment != environment })
}

func (g *github) issues() []issue {
	g.t.Helper()
	var all []issue
	g.read("issues.json", &all)
	return all
}

// pipeline은 auto-release 워크플로가 다루는 운영 전체다. 서버 두 대, 앱 VM 두 대, 화면이 이전 버전으로 시작한다.
type pipeline struct {
	t             *testing.T
	server, agent *cloud
	github        *github
}

func newPipeline(t *testing.T) *pipeline {
	t.Helper()
	p := &pipeline{t: t, server: newCloud(t, "ok", "ok"), agent: newAgentCloud(t)}
	p.server.balance(2, "a", "b")
	p.github = p.server.github
	p.agent.github = p.github
	for _, commit := range []string{oldCommit, newCommit, fixedCommit} {
		for _, file := range []string{"favicon.svg", "index.html", "version.txt"} {
			p.server.write("bucket/releases/"+commit+"/"+file, commit)
		}
	}
	for _, file := range []string{"favicon.svg", "index.html", "version.txt"} {
		p.server.write("bucket/"+file, oldCommit)
	}
	return p
}

// step은 구성 요소 하나의 출시 job(성공하면 이슈 닫기까지)과 그 뒤의 after-failure job을 돌리고 outcome을 낸다. 실패하면 failed다.
func (p *pipeline) step(component, commit string, auto bool) string {
	p.t.Helper()
	c, script := p.server, "release.sh"
	switch component {
	case "agent":
		c = p.agent
	case "web":
		script = "release-web.sh"
	}
	env := []string{"AUTO=" + strconv.FormatBool(auto)}
	out, err := c.run(script, commit, env)
	p.t.Logf("%s %s: %v\n%s", component, commit[:4], err, out)
	if err == nil {
		outcome := strings.TrimPrefix(c.read("output"), "outcome=")
		if outcome == "released" {
			if out, err := c.run("failure-issue.sh", commit, env, "close", "release", component); err != nil {
				p.t.Fatalf("close issue: %v\n%s", err, out)
			}
		}
		return outcome
	}
	if out, err := c.run(script, commit, env, "recover"); err != nil {
		p.t.Logf("recover: %v\n%s", err, out)
	}
	if out, err := c.run("failure-issue.sh", commit, env, "open", "release", component); err != nil {
		p.t.Fatalf("notify: %v\n%s", err, out)
	}
	return "failed"
}

// auto는 auto-release.yml처럼 앞 단계가 운영 중(released, current)일 때만 다음 단계로 간다. 돌린 단계의 outcome을 낸다.
func (p *pipeline) auto(image, web string) []string {
	p.t.Helper()
	p.github.run++
	var outcomes []string
	for _, component := range []string{"server", "agent", "web"} {
		commit := image
		if component == "web" {
			commit = web
		}
		outcome := p.step(component, commit, true)
		outcomes = append(outcomes, outcome)
		if outcome != "released" && outcome != "current" {
			break
		}
	}
	return outcomes
}

func (p *pipeline) manual(component, commit string) string {
	p.t.Helper()
	p.github.run++
	return p.step(component, commit, false)
}

func (p *pipeline) wantOutcomes(got []string, want ...string) {
	p.t.Helper()
	if !slices.Equal(got, want) {
		p.t.Fatalf("outcomes = %v, want %v", got, want)
	}
}

// wantRunning은 구성 요소마다 실제로 도는 것과 운영 버전 기록이 모두 이 버전인지 본다.
func (p *pipeline) wantRunning(server, agent, web string) {
	p.t.Helper()
	p.server.want(map[string]string{"vm/a/version": server, "vm/b/version": server, "value": server, "tag/production": server})
	p.agent.want(map[string]string{"vm/a/version": agent, "vm/b/version": agent, "value": agent, "tag/production": agent})
	p.wantWeb(web)
}

func (p *pipeline) wantWeb(commit string) {
	p.t.Helper()
	p.server.want(map[string]string{"bucket/favicon.svg": commit, "bucket/index.html": commit, "bucket/version.txt": commit})
}

// wantStatus는 environment의 마지막 Deployment가 이 커밋과 상태인지 본다.
func (p *pipeline) wantStatus(environment, commit, state string) deployment {
	p.t.Helper()
	all := p.github.deployments(environment)
	if len(all) == 0 || all[0].SHA != commit || len(all[0].Statuses) == 0 || all[0].Statuses[0].State != state {
		p.t.Fatalf("%s deployments = %+v, want %s of %s", environment, all, state, commit)
	}
	return all[0]
}

// wantIssue는 이 제목의 이슈 하나가 열려 있고 커밋, 되돌린 결과, 실행 주소를 담았는지 본다.
func (p *pipeline) wantIssue(title, commit, result string) {
	p.t.Helper()
	issues := p.github.issues()
	url := "https://github.example/owner/repo/actions/runs/" + strconv.Itoa(p.github.run)
	if len(issues) != 1 || issues[0].Title != title || issues[0].State != "open" {
		p.t.Fatalf("issues = %+v, want one open issue titled %q", issues, title)
	}
	for _, part := range []string{commit, result, url} {
		if !strings.Contains(issues[0].Body, part) {
			p.t.Fatalf("issue body = %q, want %q", issues[0].Body, part)
		}
	}
}

func (p *pipeline) wantNoIssue() {
	p.t.Helper()
	if issues := p.github.issues(); len(issues) != 0 {
		p.t.Fatalf("issues = %+v, want none", issues)
	}
}

// 기준 1·2: 모두 바뀌면 셋 다 바꾸고, 화면만 바뀌면 화면만, 바뀐 것이 없으면 아무것도 하지 않는다.
func TestAutoReleaseDoesOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.wantOutcomes(p.auto(newCommit, newCommit), "released", "released", "released")
	p.wantRunning(newDigest, newDigest, newCommit)
	for _, environment := range []string{"production-server", "production-agent", "production-web"} {
		p.wantStatus(environment, newCommit, "success")
	}

	p.wantOutcomes(p.auto(newCommit, fixedCommit), "current", "current", "released")
	p.wantRunning(newDigest, newDigest, fixedCommit)

	p.wantOutcomes(p.auto(newCommit, fixedCommit), "current", "current", "current")
	p.wantRunning(newDigest, newDigest, fixedCommit)
	if s, a, w := len(p.github.deployments("production-server")), len(p.github.deployments("production-agent")), len(p.github.deployments("production-web")); s != 1 || a != 1 || w != 2 {
		t.Fatalf("deployments: server %d, agent %d, web %d, want 1, 1, 2", s, a, w)
	}
	p.wantNoIssue()
}

// 기준 3·4: 어느 서버에서 실패해도 두 대 모두 돌아오고, 실패로 남고, 알리고, 에이전트와 화면은 출시하지 않는다.
func TestFailedServerIsRolledBack(t *testing.T) {
	t.Parallel()
	for _, vm := range []string{"a", "b"} {
		t.Run(vm, func(t *testing.T) {
			t.Parallel()
			p := newPipeline(t)
			p.server.write("vm/"+vm+"/bad-digest", newDigest)
			p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
			p.wantRunning(oldDigest, oldDigest, oldCommit)
			p.server.want(map[string]string{"vm/a/health": "ok", "vm/b/health": "ok"})
			p.wantStatus("production-server", newCommit, "failure")
			p.wantIssue("서버 출시 실패", newCommit, "이전 버전으로 되돌림")
		})
	}
}

// 기준 3: 첫 서버가 확인에 실패하면 둘째 서버는 한 번도 새 버전으로 바뀌지 않는다.
func TestSecondServerNeverRunsFailedVersion(t *testing.T) {
	t.Parallel()
	c := newCloud(t, "ok", "ok")
	c.write("bad-digest", newDigest)
	steps := c.release(newCommit, false)
	if back := lastIndex(steps, "value"); slices.Contains(steps[:back], "restart b") {
		t.Fatalf("server b was restarted before the stored value went back: %v", steps)
	}
}

// 기준 5: 에이전트가 실패하면 에이전트만 돌아오고 화면은 공개하지 않는다.
func TestFailedAgentKeepsNewServer(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.agent.write("silent-digests", newDigest+"\n")
	p.wantOutcomes(p.auto(newCommit, newCommit), "released", "failed")
	p.wantRunning(newDigest, oldDigest, oldCommit)
	p.wantStatus("production-agent", newCommit, "failure")
	p.wantIssue("에이전트 출시 실패", newCommit, "이전 버전으로 되돌림")
}

// 기준 6: 값을 바꾸기 전에 실패하면 운영이 그대로이고, 다음 자동 출시가 같은 버전을 다시 한다.
func TestFailureBeforeChangeIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]func(p *pipeline) (repair func()){
		"pull fails": func(p *pipeline) func() {
			p.server.write("vm/b/no-pull", "")
			return func() { p.server.remove("vm/b/no-pull") }
		},
		"only one of two servers is on": func(p *pipeline) func() {
			vms := p.server.read("vms")
			p.server.write("vms", "a zone-a\n")
			return func() { p.server.write("vms", vms+"\n") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPipeline(t)
			repair := broken(p)
			p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
			p.wantRunning(oldDigest, oldDigest, oldCommit)
			if steps := p.server.read("log"); strings.Contains(steps, "restart") {
				t.Fatalf("steps = %s, want no restart", steps)
			}
			p.wantIssue("서버 출시 실패", newCommit, "그대로")

			repair()
			p.wantOutcomes(p.auto(newCommit, newCommit), "released", "released", "released")
			p.wantRunning(newDigest, newDigest, newCommit)
		})
	}
}

// 기준 7: 되돌린 버전은 다음 머지가 다시 올리지 않고, 고친 커밋이 밀린 화면까지 출시한다.
func TestFailedVersionWaitsForFix(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.server.write("bad-digest", newDigest)
	p.wantOutcomes(p.auto(newCommit, newCommit), "failed")

	p.wantOutcomes(p.auto(newCommit, newCommit), "attempted")
	p.wantRunning(oldDigest, oldDigest, oldCommit)

	p.wantOutcomes(p.auto(fixedCommit, newCommit), "released", "released", "released")
	p.wantRunning(fixedDigest, fixedDigest, newCommit)
}

// 기준 8: 사람이 되돌린 버전을 자동 출시가 다시 올리지 않는다.
func TestManualRollbackStays(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.auto(newCommit, newCommit)
	for _, component := range []string{"web", "agent", "server"} {
		if got := p.manual(component, oldCommit); got != "released" {
			t.Fatalf("%s rollback = %s", component, got)
		}
	}
	p.wantOutcomes(p.auto(newCommit, newCommit), "attempted")
	p.wantRunning(oldDigest, oldDigest, oldCommit)

	// 화면만 되돌린 때도 같다.
	p = newPipeline(t)
	p.auto(newCommit, newCommit)
	p.manual("web", oldCommit)
	p.wantOutcomes(p.auto(newCommit, newCommit), "current", "current", "attempted")
	p.wantRunning(newDigest, newDigest, oldCommit)
}

// 기준 9: 화면을 복사하는 어느 때 실패하거나 공개 확인에 실패해도 공개 전의 화면으로 돌아온다.
func TestFailedWebReleaseIsRolledBack(t *testing.T) {
	t.Parallel()
	for name, file := range map[string][2]string{
		"first copy fails":  {"fail-copy-at", newCommit + " 1"},
		"second copy fails": {"fail-copy-at", newCommit + " 2"},
		"last copy fails":   {"fail-copy-at", newCommit + " 3"},
		"stays unseen":      {"unseen", newCommit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPipeline(t)
			p.server.write(file[0], file[1])
			if got := p.manual("web", newCommit); got != "failed" {
				t.Fatalf("outcome = %s, want failed", got)
			}
			p.wantWeb(oldCommit)
			p.wantStatus("production-web", newCommit, "failure")
			p.wantIssue("화면 출시 실패", newCommit, "되돌림")
		})
	}
}

// 올라가지 않은 커밋은 공개 중인 화면을 건드리지 않는다.
func TestUnknownWebCommitChangesNothing(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	if got := p.manual("web", strings.Repeat("4", 40)); got != "failed" {
		t.Fatalf("outcome = %s, want failed", got)
	}
	p.wantWeb(oldCommit)
}

// 기준 10: 되돌리기까지 실패하거나 되돌릴 버전이 없으면 더 시도하지 않고 실패로 끝나고 알린다.
func TestFailedRollbackStops(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.server.write("vm/a/broken", "")
	p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
	p.wantIssue("서버 출시 실패", newCommit, "되돌리기도 실패")
	p.wantStatus("production-server", newCommit, "failure")
	p.server.want(map[string]string{"vm/b/version": oldDigest, "vm/b/health": "ok"})

	p = newPipeline(t)
	p.server.write("bad-digest", newDigest)
	p.server.remove("tag/production")
	p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
	p.wantIssue("서버 출시 실패", newCommit, "되돌릴 이전 버전이 없음")
	p.server.want(map[string]string{"vm/b/version": oldDigest, "vm/b/health": "ok"})

	p = newPipeline(t)
	p.server.write("fail-copy-at", newCommit+" 2")
	p.server.remove("bucket/releases/" + oldCommit)
	p.manual("web", newCommit)
	p.wantIssue("화면 출시 실패", newCommit, "되돌리기도 실패")
}

// 기준 11: VM이 모두 정상인데 태그나 기록만 실패하면 새 버전 그대로이고 실패로 남는다.
func TestRecordFailureKeepsNewVersion(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(p *pipeline){
		"production tag": func(p *pipeline) { p.server.write("fail-tag", "production") },
		"success status": func(p *pipeline) {
			if err := os.WriteFile(filepath.Join(p.github.dir, "fail"), []byte("statuses success$"), 0o600); err != nil {
				p.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPipeline(t)
			fail(p)
			p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
			p.server.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest, "value": newDigest})
			p.wantStatus("production-server", newCommit, "failure")
			p.wantIssue("서버 출시 실패", newCommit, "새 ")
		})
	}
}

// 기준 11: 모든 VM이 정상인 것을 확인한 뒤 태그를 옮기다 끊겨도 새 버전 그대로다.
func TestInterruptedAfterChecksKeepsNewVersion(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.server.write("tag/previous", fixedDigest)
	p.server.write("cut", "KILL tag previous\n")
	p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
	p.server.want(map[string]string{"vm/a/version": newDigest, "vm/b/version": newDigest, "value": newDigest})
	p.wantStatus("production-server", newCommit, "failure")
	p.wantIssue("서버 출시 실패", newCommit, "정상")
}

// 다시 실행한 시도가 운영을 바꾸기 전에 실패하면 앞 시도의 결과를 알리지 않는다.
func TestRerunReportsItsOwnResult(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.server.write("bad-digest", newDigest)
	p.manual("server", newCommit)

	p.server.remove("tag/" + newCommit)
	env := []string{"RUN_ATTEMPT=2"}
	for _, step := range [][]string{{"release.sh"}, {"release.sh", "recover"}, {"failure-issue.sh", "open", "release", "server"}} {
		if out, err := p.server.run(step[0], newCommit, env, step[1:]...); (err == nil) != (len(step) > 1) {
			t.Fatalf("%v: %v\n%s", step, err, out)
		}
	}
	comments := p.github.issues()[0].Comments
	if len(comments) != 1 || strings.Contains(comments[0], "되돌림") || !strings.Contains(comments[0], "바꾸기 전에 실패") {
		t.Fatalf("comments = %q, want the second attempt's own result", comments)
	}
}

// 기준 12: 값을 바꾼 뒤 어느 때 끊겨도 이전 버전으로 돌아오고 알린다. TERM은 취소, KILL은 러너가 강제로 끝낸 때다.
func TestInterruptedReleaseIsRolledBack(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"KILL value", "TERM value", "KILL restart a", "TERM restart a", "KILL restart b"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			p := newPipeline(t)
			p.server.write("cut", cut+"\n")
			p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
			p.wantRunning(oldDigest, oldDigest, oldCommit)
			p.wantStatus("production-server", newCommit, "failure")
			p.wantIssue("서버 출시 실패", newCommit, "이전 버전으로 되돌림")
			p.wantOutcomes(p.auto(newCommit, newCommit), "attempted")
		})
	}
	for _, cut := range []string{"KILL copy 1", "TERM copy 1", "KILL copy 2"} {
		t.Run("web "+cut, func(t *testing.T) {
			t.Parallel()
			p := newPipeline(t)
			p.server.write("cut", cut+"\n")
			p.manual("web", newCommit)
			p.wantWeb(oldCommit)
			p.wantStatus("production-web", newCommit, "failure")
			p.wantIssue("화면 출시 실패", newCommit, "되돌림")
		})
	}
}

// 기준 6·12: 값을 바꾸기 전에 끊긴 것은 시도로 세지 않는다.
func TestInterruptedBeforeChangeIsTriedAgain(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.server.write("cut", "KILL pull a\n")
	p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
	p.wantRunning(oldDigest, oldDigest, oldCommit)
	p.wantOutcomes(p.auto(newCommit, newCommit), "released", "released", "released")
}

// 기준 13: 손으로 실행한 출시는 실행한 사람을 남기고, 실패하면 되돌린다. 한 번 시도한 버전도 다시 할 수 있다.
func TestManualRelease(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.server.write("bad-digest", newDigest)
	if got := p.manual("server", newCommit); got != "failed" {
		t.Fatalf("outcome = %s, want failed", got)
	}
	p.wantRunning(oldDigest, oldDigest, oldCommit)

	p.server.remove("bad-digest")
	if got := p.manual("server", newCommit); got != "released" {
		t.Fatalf("outcome = %s, want released", got)
	}
	if d := p.wantStatus("production-server", newCommit, "success"); !strings.Contains(d.Description, "someone") {
		t.Fatalf("deployment description = %q, want the person who ran it", d.Description)
	}
}

// 기준 15: 켜진 서버가 없으면 아무것도 바꾸지 않고 알리지 않는다. 켠 뒤 다시 실행하면 출시한다.
func TestAutoReleaseWaitsForServers(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	vms := p.server.read("vms")
	p.server.write("vms", "")
	p.wantOutcomes(p.auto(newCommit, newCommit), "off")
	p.wantRunning(oldDigest, oldDigest, oldCommit)
	p.wantNoIssue()

	p.server.write("vms", vms+"\n")
	p.wantOutcomes(p.auto(newCommit, newCommit), "released", "released", "released")
	p.wantRunning(newDigest, newDigest, newCommit)
}

// 기준 16: 같은 제목의 이슈가 열려 있으면 댓글을 달고, 닫혔으면 새로 연다. 한 번 실패한 호출은 다시 한다.
func TestFailureNotice(t *testing.T) {
	t.Parallel()
	c := newCloud(t)
	notify := func(run int, title string) {
		t.Helper()
		c.github.run = run
		if out, err := c.run("failure-issue.sh", newCommit, nil, "open", title, "- 커밋: "+newCommit); err != nil {
			t.Fatalf("notify: %v\n%s", err, out)
		}
	}
	notify(1, "main-ci 실패")
	notify(2, "main-ci 실패")
	issues := c.github.issues()
	if len(issues) != 1 || len(issues[0].Comments) != 1 || !strings.Contains(issues[0].Body, "/runs/1") || !strings.Contains(issues[0].Comments[0], "/runs/2") {
		t.Fatalf("issues = %+v, want one issue of run 1 with a comment of run 2", issues)
	}
	notify(3, "자동 출시 실패")
	if issues = c.github.issues(); len(issues) != 2 {
		t.Fatalf("issues = %+v, want a separate issue for another kind", issues)
	}
	for i := range issues {
		issues[i].State = "closed"
	}
	c.github.write("issues.json", issues)
	notify(4, "main-ci 실패")
	if issues = c.github.issues(); len(issues) != 3 {
		t.Fatalf("issues = %+v, want a new issue after the first was closed", issues)
	}
}

// 기준 16: 다시 성공하면 그 종류의 이슈만 실행 주소를 남기고 닫는다. 닫을 이슈가 없으면 아무것도 만들지 않는다.
func TestIssueClosesAfterSuccess(t *testing.T) {
	t.Parallel()
	c := newCloud(t)
	run := func(id int, args ...string) {
		t.Helper()
		c.github.run = id
		if out, err := c.run("failure-issue.sh", newCommit, nil, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	run(1, "close", "main-ci 실패")
	if issues := c.github.issues(); len(issues) != 0 {
		t.Fatalf("issues = %+v, want none", issues)
	}
	run(2, "open", "main-ci 주간 검사 실패", "- 커밋: "+newCommit)
	run(3, "open", "main-ci 실패", "- 커밋: "+newCommit)
	run(4, "close", "main-ci 실패")
	issues := c.github.issues()
	if len(issues) != 2 {
		t.Fatalf("issues = %+v, want two", issues)
	}
	closed, other := issues[0], issues[1]
	if closed.State != "closed" || len(closed.Comments) != 1 || !strings.Contains(closed.Comments[0], "/runs/4") {
		t.Fatalf("issue = %+v, want it closed with a comment of run 4", closed)
	}
	if other.State != "open" || len(other.Comments) != 0 {
		t.Fatalf("issue = %+v, want the other kind untouched", other)
	}
}

// 기준 16: 출시 실패 이슈는 그 구성 요소가 다시 출시될 때 닫힌다. 다른 구성 요소의 출시나 건너뛴 출시로는 닫히지 않는다.
func TestReleaseIssueClosesOnceReleased(t *testing.T) {
	t.Parallel()
	p := newPipeline(t)
	p.server.write("bad-digest", newDigest)
	p.wantOutcomes(p.auto(newCommit, newCommit), "failed")
	p.wantOutcomes(p.auto(newCommit, newCommit), "attempted")
	if got := p.manual("web", newCommit); got != "released" {
		t.Fatalf("web outcome = %s, want released", got)
	}
	if issues := p.github.issues(); len(issues) != 1 || issues[0].State != "open" {
		t.Fatalf("issues = %+v, want the server issue still open", issues)
	}
	p.wantOutcomes(p.auto(fixedCommit, newCommit), "released", "released", "current")
	if issues := p.github.issues(); len(issues) != 1 || issues[0].State != "closed" {
		t.Fatalf("issues = %+v, want the server issue closed", issues)
	}
}

// 기준 14: main에서 가장 뒤 커밋의 기록을 고른다. 앞 커밋의 main-ci가 나중에 성공해도 돌아가지 않고, 같은 커밋이면 나중 실행을 쓴다.
func TestReleaseTarget(t *testing.T) {
	t.Parallel()
	c := newCloud(t)
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(message string) string {
		t.Helper()
		git("commit", "-q", "--allow-empty", "-m", message)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	first, second := commit("first"), commit("second")
	git("switch", "-q", "-c", "side", first)
	side := commit("side")
	git("switch", "-q", "main")
	git("merge", "-q", "--no-ff", "-m", "merge", side)
	merged := git("rev-parse", "HEAD")
	commit("not published yet")

	type run struct {
		ID         int    `json:"id"`
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
	}
	type artifact struct {
		CreatedAt string `json:"created_at"`
		Expired   bool   `json:"expired"`
		Run       run    `json:"workflow_run"`
	}
	// 실행마다 게시 기록의 이미지 커밋은 실행 ID를 40자리로 늘린 것이다.
	image := func(id int) string { return strings.Repeat("0", 39) + strconv.Itoa(id) }
	target := func(artifacts ...artifact) (string, bool) {
		t.Helper()
		c.github.write("artifacts.json", map[string]any{"artifacts": artifacts})
		for _, a := range artifacts {
			c.github.write("records/"+strconv.Itoa(a.Run.ID)+".json", map[string]string{"image_source": image(a.Run.ID), "web_source": newCommit})
		}
		script, err := filepath.Abs(scripts + "release-target.sh")
		if err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(t.TempDir(), "output")
		cmd := exec.Command("bash", script)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "PATH="+c.bin+":"+os.Getenv("PATH"), "FAKE_STATE="+c.dir, "FAKE_GH="+c.github.dir,
			"GH_REPO=owner/repo", "GITHUB_OUTPUT="+output, "GITHUB_STEP_SUMMARY=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("release-target.sh: %v\n%s", err, out)
			return "", false
		}
		data, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		return string(data), true
	}
	at := func(minute int, id int, sha string) artifact {
		return artifact{CreatedAt: "2026-01-01T00:0" + strconv.Itoa(minute) + ":00Z", Run: run{ID: id, HeadBranch: "main", HeadSHA: sha}}
	}
	expired := at(5, 5, merged)
	expired.Expired = true
	other := at(6, 6, merged)
	other.Run.HeadBranch = "side"

	for name, test := range map[string]struct {
		artifacts []artifact
		want      int // 0이면 실패
	}{
		"latest commit":                       {[]artifact{at(2, 2, merged), at(1, 1, first)}, 2},
		"earlier commit published later":      {[]artifact{at(3, 3, second), at(2, 2, merged), at(1, 1, first)}, 2},
		"later run of the same commit":        {[]artifact{at(1, 1, merged), at(4, 4, merged)}, 4},
		"expired and other branch are unread": {[]artifact{other, expired, at(1, 1, second)}, 1},
		"commit that left main is unread":     {[]artifact{at(9, 9, strings.Repeat("9", 40)), at(1, 1, first)}, 1},
		"nothing published":                   {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := target(test.artifacts...)
			if want := "image_commit=" + image(test.want) + "\nweb_commit=" + newCommit + "\n"; ok != (test.want != 0) || ok && got != want {
				t.Fatalf("target = %q (success %t), want %q", got, ok, want)
			}
		})
	}
}
