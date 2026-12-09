//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const deployWait = 90 * time.Second

// deployed는 sha의 push를 보내고 성공할 때까지 기다린 뒤 그 기록의 ID를 돌려준다.
func (s *system) deployed(app string, repo *gitRepo, sha string) int64 {
	s.t.Helper()
	id := s.push(repo, sha)
	s.waitStatus(app, id, "succeeded", deployWait)
	return id
}

// wantAnswer는 앱 주소가 그 커밋과 빌드 표식(이미지를 빌드한 기록 ID)으로 응답하는지 본다.
func wantAnswer(t *testing.T, app, sha string, builtBy int64) {
	t.Helper()
	wantAnswerAt(t, proxyURL, app, sha, builtBy)
}

// wantAnswerAt은 wantAnswer와 같되 요청을 보낼 프록시 주소를 고른다.
func wantAnswerAt(t *testing.T, base, app, sha string, builtBy int64) {
	t.Helper()
	got := requestAppAt(t, base, app+".localhost", "/")
	if got.Status != http.StatusOK || got.SHA != sha || got.Deployment != strconv.FormatInt(builtBy, 10) {
		t.Fatalf("app answered %+v, want sha %s built by deployment %d", got, sha, builtBy)
	}
}

// wantContainers는 앱의 컨테이너가 그 기록들의 것만 남을 때까지 기다린다.
func wantContainers(t *testing.T, app string, deploymentIDs ...int64) {
	t.Helper()
	want := make([]string, 0, len(deploymentIDs))
	for _, id := range deploymentIDs {
		want = append(want, deploy.ContainerName(app, id))
	}
	slices.Sort(want)
	var got []string
	deadline := time.Now().Add(40 * time.Second)
	for {
		got = containers(t, app)
		slices.Sort(got)
		if slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("containers = %v, want %v", got, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// 기준 9: 같은 커밋으로 만든 서로 다른 이미지 A와 B를 차례로 서비스한 뒤 A의 기록으로 롤백하면 빌드 없이 A가 응답한다.
// 기준 7(롤백): 전환을 가로지른 짧은 요청은 모두 성공하고, 이전 대상이 받은 긴 요청은 끝까지 응답하며,
// 드레인 뒤 이전 컨테이너는 종료된다.
func TestRollbackToEarlierImage(t *testing.T) {
	s := newSystem(t, systemOptions{drainTimeout: "10s"})
	repo := newRepo(t)
	sha := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"

	// 같은 after의 웹훅을 전달 ID만 바꿔 두 번 보낸다.
	a := s.deployed(app, repo, sha)
	b := s.deployed(app, repo, sha)
	if ia, ib := s.image(a), s.image(b); ia == "" || ia == ib {
		t.Fatalf("images of the two deployments are %q and %q, want two different images", ia, ib)
	}
	wantAnswer(t, app, sha, b)
	buildsBefore := s.buildCommands(app)

	// 긴 요청은 B가 받은 것을 확인한 뒤에 롤백을 요청한다.
	type slowResult struct {
		body map[string]string
		err  error
	}
	reached := make(chan struct{})
	slow := make(chan slowResult, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, proxyURL+"/slow?ms=5000", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			close(reached)
			slow <- slowResult{err: err}
			return
		}
		defer resp.Body.Close()
		close(reached)
		var res slowResult
		res.err = json.NewDecoder(resp.Body).Decode(&res.body)
		slow <- res
	}()
	<-reached
	smp := startSampler(host, 50*time.Millisecond)

	rb := s.mustRollback(app, a)
	rec := s.waitStatus(app, rb, "succeeded", deployWait)
	long := <-slow
	samples := smp.finish()

	if rec.Kind != "rollback" || !rec.Serving || rec.CommitSHA != sha {
		t.Fatalf("rollback record = %+v", rec)
	}
	// 응답의 빌드 표식이 A다: B가 아니라 A의 이미지가 서비스한다.
	wantAnswer(t, app, sha, a)
	if got := s.buildCommands(app); got != buildsBefore || s.commandCount(rb, "build") != 0 {
		t.Fatalf("build commands went from %d to %d; a rollback must not build", buildsBefore, got)
	}
	if !s.paused(app) {
		t.Fatal("auto deploy is not paused after a rollback")
	}

	if long.err != nil || long.body["end"] != "done" || long.body["deployment"] != strconv.FormatInt(b, 10) {
		t.Fatalf("long request: body %v, error %v; want a complete answer from deployment %d", long.body, long.err, b)
	}
	if len(samples) < 10 {
		t.Fatalf("only %d short requests crossed the rollback", len(samples))
	}
	for _, x := range samples {
		if x.err != nil || x.status != http.StatusOK {
			t.Fatalf("short request at %s failed: status %d, error %v", x.at.Format(time.StampMilli), x.status, x.err)
		}
	}
	wantContainers(t, app, rb)
}

// 기준 10: 롤백 요청을 거절할 때는 오류를 주고 서비스 상태, 자동 배포 설정, 대기 중인 작업, 이력을 바꾸지 않는다.
// 기준 12: 롤백이 끝나기 전의 재개 요청은 거절되고 설정이 바뀌지 않는다.
func TestRollbackRejections(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: "12s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)

	// 실패한 기록: Dockerfile이 없는 커밋.
	repo.remove("Dockerfile")
	broken := repo.commit("no Dockerfile")
	failed := s.push(repo, broken)
	s.waitStatus(app, failed, "failed", deployWait)

	otherRepo := newRepo(t)
	otherSHA := otherRepo.commitApp(sampleConfig{})
	otherApp := s.registerApp(otherRepo, appPort, appHealthPath)
	other := s.deployed(otherApp, otherRepo, otherSHA)

	reject := func(what string, target int64, wantStatus int, wantCode string) {
		t.Helper()
		before := s.state(app)
		status, body := s.rollback(app, target)
		if status != wantStatus || errorCode(body) != wantCode {
			t.Fatalf("rollback to %s: %d %v, want %d %s", what, status, body, wantStatus, wantCode)
		}
		if after := s.state(app); after != before {
			t.Fatalf("rejected rollback to %s changed the app:\n before %s\n after  %s", what, before, after)
		}
	}
	reject("the serving deployment", b, http.StatusConflict, "already_serving")
	reject("a deployment that never served", failed, http.StatusConflict, "never_served")
	reject("a deployment of another app", other, http.StatusNotFound, "deployment_not_found")
	reject("a missing deployment", 987654321, http.StatusNotFound, "deployment_not_found")
	reject("no deployment", 0, http.StatusBadRequest, "invalid_request")

	// 진행 중인 배포가 전환 명령을 보낸 뒤: 헬스체크가 늦게 통과하는 버전으로 전환 중인 구간을 만든다.
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath, HealthDelayMS: 6000})
	v3 := repo.commit("slow health")
	c := s.push(repo, v3)
	eventually(t, deployWait, "the switch command to be sent", func() bool { return s.commandCount(c, "switch") == 1 })
	before := s.state(app)
	status, body := s.rollback(app, a)
	if status != http.StatusConflict || errorCode(body) != "switch_in_progress" {
		t.Fatalf("rollback after the switch command: %d %v, want 409 switch_in_progress", status, body)
	}
	if after := s.state(app); after != before {
		t.Fatalf("rejected rollback changed the app:\n before %s\n after  %s", before, after)
	}
	s.waitStatus(app, c, "succeeded", deployWait)
	wantAnswer(t, app, v3, c)
	if s.paused(app) {
		t.Fatal("a rejected rollback paused auto deploy")
	}

	// 끝나지 않은 롤백이 있을 때: 롤백을 컨테이너 실행 직후에 붙잡아 둔다.
	s.hold("started")
	rb := s.mustRollback(app, a)
	eventually(t, deployWait, "the rollback to start its container", func() bool {
		return s.record(app, rb).Status == "running" && len(containers(t, app)) == 2
	})
	before = s.state(app)
	status, body = s.rollback(app, b)
	if status != http.StatusConflict || errorCode(body) != "rollback_unfinished" {
		t.Fatalf("second rollback: %d %v, want 409 rollback_unfinished", status, body)
	}
	status, body = s.resume(app, true)
	if status != http.StatusConflict || errorCode(body) != "rollback_unfinished" {
		t.Fatalf("resume during a rollback: %d %v, want 409 rollback_unfinished", status, body)
	}
	if after := s.state(app); after != before {
		t.Fatalf("rejected requests changed the app:\n before %s\n after  %s", before, after)
	}
	if !s.paused(app) {
		t.Fatal("auto deploy is not paused while the rollback runs")
	}
	s.release("started")
	s.waitStatus(app, rb, "succeeded", deployWait)
	wantAnswer(t, app, v1, a)
}

// 기준 11: 전환 명령 전인 배포가 진행 중이고 자동 배포 한 건이 대기 중일 때 롤백을 요청하면 진행 중이던 배포는 취소로,
// 대기 중이던 배포는 건너뜀으로 기록된다. 취소된 배포의 빌드가 끝나지 않았어도 롤백 대상이 응답하고,
// 빌드가 끝나도 그 배포의 컨테이너는 생기지 않는다.
// 빌드는 실행 자리와 서버의 허락을 받은 뒤 build 지점에서 붙잡힌다. 허락받은 빌드는 배포가 취소돼도 시작하므로
// 풀면 이미지가 만들어지고, 그 결과만 버려진다(이 이미지는 이미지 정리 대상이 된다).
func TestRollbackCancelsHeldBuild(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	s.deployed(app, repo, v2)

	s.hold("build")
	v3, v4 := repo.commit("third"), repo.commit("fourth")
	running := s.push(repo, v3)
	eventually(t, 30*time.Second, "the agent to hold the build", func() bool { return s.buildHeld(running) })
	waiting := s.push(repo, v4)

	rb := s.mustRollback(app, a)
	if got := s.record(app, running).Status; got != "canceled" {
		t.Fatalf("running deployment is %s right after the rollback was accepted, want canceled", got)
	}
	if got := s.record(app, waiting).Status; got != "skipped" {
		t.Fatalf("queued deployment is %s right after the rollback was accepted, want skipped", got)
	}
	// 빌드는 허락을 받은 채 아직 붙잡혀 있다. 그래도 롤백은 끝난다.
	s.waitStatus(app, rb, "succeeded", deployWait)
	wantAnswer(t, app, v1, a)
	wantContainers(t, app, rb)

	// 빌드를 풀면 이미 허락받은 빌드가 끝까지 돌아 이미지를 만든다. 그 결과는 버려지고 컨테이너는 생기지 않는다.
	s.release("build")
	tag := fmt.Sprintf("liftoff-%s:%d", app, running)
	eventually(t, deployWait, "the canceled build to finish", func() bool {
		out, _ := tryDocker("images", "-q", tag)
		return out != ""
	})
	time.Sleep(3 * time.Second)
	wantContainers(t, app, rb)
	wantAnswer(t, app, v1, a)
	if got := s.record(app, running).Status; got != "canceled" {
		t.Fatalf("canceled deployment became %s after its build finished", got)
	}
	if n := s.commandCount(running, "start") + s.commandCount(running, "switch") + s.commandCount(waiting, "build"); n != 0 {
		t.Fatalf("%d commands were created for the canceled and skipped deployments", n)
	}
	if !s.paused(app) {
		t.Fatal("auto deploy is not paused")
	}
}

// 기준 11: 새 컨테이너가 뜬 뒤 전환 명령 전에 롤백을 요청하면 취소된 배포의 컨테이너가 남지 않는다.
func TestRollbackRemovesStartedContainer(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)

	s.hold("started")
	v3 := repo.commit("third")
	running := s.push(repo, v3)
	newContainer := deploy.ContainerName(app, running)
	eventually(t, deployWait, "the new container to start", func() bool {
		return slices.Contains(containers(t, app), newContainer)
	})
	if n := s.commandCount(running, "switch"); n != 0 {
		t.Fatalf("%d switch commands exist while the start is held", n)
	}

	rb := s.mustRollback(app, a)
	if got := s.record(app, running).Status; got != "canceled" {
		t.Fatalf("running deployment is %s, want canceled", got)
	}
	// 취소된 배포의 컨테이너가 떠 있어도 트래픽은 넘어가지 않았다.
	wantAnswer(t, app, v2, b)
	s.release("started")
	s.waitStatus(app, rb, "succeeded", deployWait)
	wantAnswer(t, app, v1, a)
	wantContainers(t, app, rb)
	if n := s.commandCount(running, "switch"); n != 0 {
		t.Fatalf("%d switch commands were created for the canceled deployment", n)
	}
}

// 기준 11: 접수된 롤백은 실행 전에 서버가 재시작되어도 실행된다.
// 기준 12: 서버를 재시작해도 자동 배포는 멈춘 상태로 남는다.
func TestRollbackSurvivesServerRestart(t *testing.T) {
	s := newSystem(t, systemOptions{servers: 2})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)

	// 롤백이 실행되기 전에 서버를 멈추려고, 에이전트를 멈춰 롤백을 대기로 남긴다.
	s.agent.kill()
	eventually(t, 20*time.Second, "the servers to see the agent as disconnected", func() bool { return !s.agentConnected() })
	rb := s.mustRollback(app, a)
	if got := s.record(app, rb).Status; got != "queued" {
		t.Fatalf("rollback is %s without an agent, want queued", got)
	}

	s.restartServers()
	if got := s.record(app, rb).Status; got != "queued" || !s.paused(app) {
		t.Fatalf("after the restart the rollback is %s and paused is %t; want queued and paused", got, s.paused(app))
	}
	wantAnswer(t, app, v2, b)
	s.agent = s.startAgent("agent-restarted", s.serverURL, s.token)
	s.waitStatus(app, rb, "succeeded", deployWait)
	wantAnswer(t, app, v1, a)
	if !s.paused(app) {
		t.Fatal("auto deploy is not paused after the rollback")
	}
}

// 기준 12: 롤백 대상의 헬스체크가 실패하거나 대상 이미지가 없으면 롤백은 실패로 기록되고, 현재 버전이 계속 응답하고,
// 자동 배포는 멈춘 상태로 남는다. 멈춘 동안의 push는 건너뜀으로 기록되고 빌드가 시작되지 않으며,
// 서버를 재시작해도 멈춘 상태가 유지된다.
func TestPauseStaysAfterFailedRollback(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: "4s"})
	repo := newRepo(t)
	// 첫 버전은 지금은 헬스체크를 통과하지만 failAfter 뒤에는 실패한다.
	failAfter := time.Now().Add(30 * time.Second)
	v1 := repo.commitApp(sampleConfig{HealthFailAfterUnix: failAfter.Unix()})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	if !time.Now().Before(failAfter) {
		t.Fatal("the first deployment took too long for this test")
	}
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)
	v3 := repo.commit("third")
	c := s.deployed(app, repo, v3)
	wantContainers(t, app, c)

	// 대상 이미지가 없는 롤백.
	docker(t, "rmi", "-f", s.image(b))
	noImage := s.mustRollback(app, b)
	rec := s.waitStatus(app, noImage, "failed", deployWait)
	if rec.Failure == nil || rec.Failure.Stage != "start" || rec.Failure.Reason == "" {
		t.Fatalf("failure of the rollback to a missing image = %+v, want stage start with a reason", rec.Failure)
	}
	wantAnswer(t, app, v3, c)
	wantContainers(t, app, c)
	if !s.paused(app) {
		t.Fatal("auto deploy is not paused after a failed rollback")
	}

	// 대상의 헬스체크가 실패하는 롤백.
	if wait := time.Until(failAfter) + time.Second; wait > 0 {
		time.Sleep(wait)
	}
	unhealthy := s.mustRollback(app, a)
	rec = s.waitStatus(app, unhealthy, "failed", deployWait)
	if rec.Failure == nil || rec.Failure.Stage != "switch" || rec.Failure.Reason == "" {
		t.Fatalf("failure of the rollback to an unhealthy image = %+v, want stage switch with a reason", rec.Failure)
	}
	wantAnswer(t, app, v3, c)
	wantContainers(t, app, c)
	if !s.record(app, c).Serving || !s.paused(app) {
		t.Fatalf("after the failed rollbacks: serving flag of %d is %t, paused %t", c, s.record(app, c).Serving, s.paused(app))
	}

	// 멈춘 동안의 push는 건너뜀으로 기록되고 빌드하지 않는다.
	builds := s.buildCommands(app)
	v4 := repo.commit("fourth")
	skipped := s.push(repo, v4)
	if got := s.record(app, skipped).Status; got != "skipped" {
		t.Fatalf("push while paused is %s, want skipped", got)
	}

	// 서버를 재시작해도 멈춰 있다.
	s.restartServers()
	if !s.paused(app) {
		t.Fatal("auto deploy resumed by itself after a server restart")
	}
	v5 := repo.commit("fifth")
	again := s.push(repo, v5)
	time.Sleep(3 * time.Second)
	if got := s.record(app, again).Status; got != "skipped" {
		t.Fatalf("push after the restart is %s, want skipped", got)
	}
	if got := s.buildCommands(app); got != builds {
		t.Fatalf("build commands went from %d to %d while auto deploy was paused", builds, got)
	}
	wantAnswer(t, app, v3, c)
}

// 기준 13: 재개한 뒤의 push는 배포된다. 마지막 커밋 배포를 지정하면 멈춘 동안 건너뛴 자동 배포 가운데
// push를 가장 나중에 받은 커밋이 배포되고, 지정하지 않으면 재개만으로는 배포가 시작되지 않는다.
// 재개와 동시에 보낸 push는 건너뜀이나 배포 중 하나로 한 번만 기록된다.
func TestResumeDeploysLastHeldCommit(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)
	s.waitStatus(app, s.mustRollback(app, a), "succeeded", deployWait)

	// 멈춘 동안 push 두 건.
	v3, v4 := repo.commit("third"), repo.commit("fourth")
	first, second := s.push(repo, v3), s.push(repo, v4)
	for _, id := range []int64{first, second} {
		if got := s.record(app, id).Status; got != "skipped" {
			t.Fatalf("push %d while paused is %s, want skipped", id, got)
		}
	}
	status, body := s.resume(app, true)
	if status != http.StatusOK || s.paused(app) {
		t.Fatalf("resume: %d %v, paused %t", status, body, s.paused(app))
	}
	resumed := actionID(t, body)
	rec := s.waitStatus(app, resumed, "succeeded", deployWait)
	if rec.CommitSHA != v4 || rec.Kind != "auto" {
		t.Fatalf("resumed deployment = %+v, want the commit %s of the later push", rec, v4)
	}
	wantAnswer(t, app, v4, resumed)
	if n := s.commandCount(first, "build") + s.commandCount(second, "build"); n != 0 {
		t.Fatalf("%d build commands exist for the skipped pushes", n)
	}

	// 재개한 뒤의 push는 배포된다.
	v5 := repo.commit("fifth")
	e := s.deployed(app, repo, v5)
	wantAnswer(t, app, v5, e)

	// 지정하지 않은 재개는 새 기록을 만들지 않는다. 그 뒤의 push는 배포된다.
	s.waitStatus(app, s.mustRollback(app, b), "succeeded", deployWait)
	v6 := repo.commit("sixth")
	s.push(repo, v6)
	records := len(s.history(app))
	status, body = s.resume(app, false)
	if status != http.StatusOK || body["deployment_id"] != nil || s.paused(app) {
		t.Fatalf("plain resume: %d %v, paused %t", status, body, s.paused(app))
	}
	time.Sleep(2 * time.Second)
	if got := len(s.history(app)); got != records {
		t.Fatalf("plain resume changed the history from %d to %d records", records, got)
	}
	wantAnswer(t, app, v2, b)

	// 재개와 동시에 보낸 push: 그 push의 기록은 하나이고, 건너뜀이거나 배포된다.
	s.waitStatus(app, s.mustRollback(app, a), "succeeded", deployWait)
	v7 := repo.commit("seventh")
	var (
		wg           sync.WaitGroup
		pushed       hookResult
		pushErr      error
		resumeStatus int
	)
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		pushed, pushErr = s.pushTo(s.serverURL, repo, v7, uniqueName("delivery"))
	}()
	go func() {
		defer wg.Done()
		<-start
		resumeStatus, _ = s.resume(app, false)
	}()
	close(start)
	wg.Wait()
	if pushErr != nil || pushed.Status != http.StatusAccepted || len(pushed.DeploymentIDs) != 1 || resumeStatus != http.StatusOK {
		t.Fatalf("push %d %s (%v), resume %d", pushed.Status, pushed.Raw, pushErr, resumeStatus)
	}
	count := 0
	for _, r := range s.history(app) {
		if r.CommitSHA == v7 {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d records for the push that raced with the resume, want 1", count)
	}
	switch got := s.record(app, pushed.DeploymentIDs[0]).Status; got {
	case "skipped":
		time.Sleep(2 * time.Second)
		wantAnswer(t, app, v1, a)
	default:
		s.waitStatus(app, pushed.DeploymentIDs[0], "succeeded", deployWait)
		wantAnswer(t, app, v7, pushed.DeploymentIDs[0])
	}
	if s.paused(app) {
		t.Fatal("auto deploy is still paused after the resume")
	}
}

// 기준 13: 롤백 접수 때 취소한 자동 배포가 가장 나중 push면 재개 때 그 커밋이 배포되고,
// 그때 취소된 다시 배포의 커밋은 고르지 않는다.
func TestResumePicksCanceledAutoButNotRedeploy(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)

	// 취소된 자동 배포가 마지막인 경우.
	s.hold("build")
	v3 := repo.commit("third")
	canceled := s.push(repo, v3)
	eventually(t, 30*time.Second, "the agent to hold the build", func() bool { return s.buildHeld(canceled) })
	rb := s.mustRollback(app, a)
	if got := s.record(app, canceled).Status; got != "canceled" {
		t.Fatalf("running deployment is %s, want canceled", got)
	}
	s.waitStatus(app, rb, "succeeded", deployWait)
	s.release("build")
	status, body := s.resume(app, true)
	if status != http.StatusOK {
		t.Fatalf("resume: %d %v", status, body)
	}
	resumed := actionID(t, body)
	rec := s.waitStatus(app, resumed, "succeeded", deployWait)
	if rec.CommitSHA != v3 {
		t.Fatalf("resumed deployment has commit %s, want the canceled commit %s", rec.CommitSHA, v3)
	}
	wantAnswer(t, app, v3, resumed)

	// 취소된 다시 배포만 있는 경우: 실패한 배포를 만들고, 그 다시 배포를 빌드에서 붙잡은 채 롤백한다.
	repo.remove("Dockerfile")
	broken := repo.commit("no Dockerfile")
	failed := s.push(repo, broken)
	s.waitStatus(app, failed, "failed", deployWait)
	s.hold("build")
	status, body = s.redeploy(app, failed)
	if status != http.StatusAccepted {
		t.Fatalf("redeploy: %d %v", status, body)
	}
	redeploy := actionID(t, body)
	eventually(t, 30*time.Second, "the agent to hold the build", func() bool { return s.buildHeld(redeploy) })
	rb = s.mustRollback(app, b)
	if got := s.record(app, redeploy).Status; got != "canceled" {
		t.Fatalf("running redeploy is %s, want canceled", got)
	}
	s.waitStatus(app, rb, "succeeded", deployWait)
	s.release("build")
	records := len(s.history(app))
	status, body = s.resume(app, true)
	if status != http.StatusOK || body["deployment_id"] != nil || s.paused(app) {
		t.Fatalf("resume after only a redeploy was canceled: %d %v, paused %t", status, body, s.paused(app))
	}
	time.Sleep(2 * time.Second)
	if got := len(s.history(app)); got != records {
		t.Fatalf("history went from %d to %d records; the canceled redeploy must not be picked", records, got)
	}
	wantAnswer(t, app, v2, b)
}

// 기준 14: 실패한 배포를 다시 배포하면 새 push 없이 같은 SHA의 새 기록이 생기고, 성공하면 그 SHA가 응답한다.
// 실패한 다시 배포도 다시 배포할 수 있다. 자동 배포가 멈춘 동안에도 실행되고 멈춤은 그대로다.
// 끝나지 않은 작업이 있는 앱에서는 거절되고 이력이 늘지 않는다.
func TestRedeployFailedDeployment(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")

	// 저장소를 잠깐 치워 두면 그동안의 배포는 저장소를 받지 못해 빌드 단계에서 실패한다.
	away := filepath.Join(t.TempDir(), "repo")
	moveAway := func() {
		t.Helper()
		if err := os.Rename(repo.dir, away); err != nil {
			t.Fatal(err)
		}
	}
	moveBack := func() {
		t.Helper()
		if err := os.Rename(away, repo.dir); err != nil {
			t.Fatal(err)
		}
	}
	redeploy := func(source int64) int64 {
		t.Helper()
		status, body := s.redeploy(app, source)
		if status != http.StatusAccepted {
			t.Fatalf("redeploy of %d: %d %v", source, status, body)
		}
		return actionID(t, body)
	}

	moveAway()
	failed := s.push(repo, v2)
	if rec := s.waitStatus(app, failed, "failed", deployWait); rec.Failure == nil || rec.Failure.Stage != "build" {
		t.Fatalf("failure = %+v, want stage build", rec.Failure)
	}
	failedAgain := redeploy(failed)
	rec := s.waitStatus(app, failedAgain, "failed", deployWait)
	if rec.Kind != "redeploy" || rec.CommitSHA != v2 {
		t.Fatalf("redeploy record = %+v, want a redeploy of commit %s", rec, v2)
	}
	wantAnswer(t, app, v1, a)
	moveBack()

	// 실패한 다시 배포를 다시 배포한다. 이번에는 성공한다.
	ok := redeploy(failedAgain)
	rec = s.waitStatus(app, ok, "succeeded", deployWait)
	if rec.Kind != "redeploy" || rec.CommitSHA != v2 || !rec.Serving {
		t.Fatalf("redeploy record = %+v", rec)
	}
	wantAnswer(t, app, v2, ok)

	// 다시 배포할 수 없는 대상.
	for what, c := range map[string]struct {
		source int64
		status int
		code   string
	}{
		"a succeeded deployment": {a, http.StatusConflict, "not_redeployable"},
		"a missing deployment":   {987654321, http.StatusNotFound, "deployment_not_found"},
	} {
		before := s.state(app)
		status, body := s.redeploy(app, c.source)
		if status != c.status || errorCode(body) != c.code {
			t.Fatalf("redeploy of %s: %d %v, want %d %s", what, status, body, c.status, c.code)
		}
		if after := s.state(app); after != before {
			t.Fatalf("rejected redeploy of %s changed the app:\n before %s\n after  %s", what, before, after)
		}
	}

	// 끝나지 않은 작업이 있으면 거절하고 이력이 늘지 않는다.
	s.hold("build")
	v3 := repo.commit("third")
	running := s.push(repo, v3)
	eventually(t, 30*time.Second, "the agent to hold the build", func() bool { return s.buildHeld(running) })
	before := s.state(app)
	status, body := s.redeploy(app, failed)
	if status != http.StatusConflict || errorCode(body) != "unfinished_work" {
		t.Fatalf("redeploy while a deployment runs: %d %v, want 409 unfinished_work", status, body)
	}
	if after := s.state(app); after != before {
		t.Fatalf("rejected redeploy changed the app:\n before %s\n after  %s", before, after)
	}
	s.release("build")
	s.waitStatus(app, running, "succeeded", deployWait)

	// 자동 배포가 멈춘 동안에도 다시 배포는 실행되고, 끝난 뒤에도 멈춰 있다.
	s.waitStatus(app, s.mustRollback(app, a), "succeeded", deployWait)
	wantAnswer(t, app, v1, a)
	whilePaused := redeploy(failed)
	s.waitStatus(app, whilePaused, "succeeded", deployWait)
	wantAnswer(t, app, v2, whilePaused)
	if !s.paused(app) {
		t.Fatal("a redeploy resumed auto deploy")
	}
}
