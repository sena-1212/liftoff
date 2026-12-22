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
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const deployWait = 90 * time.Second

// heldLimit은 시험이 신호(ready-now, finish-slow, hold, 프로세스 정지)로 끝내는 단계에 주는 제품 쪽 제한 시간이다.
// 시험이 늦어져도 그 단계가 제한 시간으로 먼저 끝나지 않게 길게 둔다. 신호를 주면 바로 끝나므로 시험 시간은 늘지 않는다.
const heldLimit = 5 * time.Minute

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
	s := newSystem(t, systemOptions{drainTimeout: heldLimit.String()})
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
	buildsBefore := s.appCommands(app, "build")

	// 긴 요청은 B가 받은 것을 확인한 뒤에 롤백을 요청한다.
	resp := holdSlowRequest(t, proxyURL, host)
	smp := startSampler(t, host, 50*time.Millisecond)
	s.hold("switch")
	rb := s.mustRollback(app, a)
	smp.waitSamples(t, time.Now(), 10, "")
	s.release("switch")
	eventuallyAnswers(t, app, sha, a)
	sampleControl(t, deploy.ContainerName(app, b), appPort, "finish-slow")
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	rec := s.waitStatus(app, rb, "succeeded", deployWait)
	samples := smp.finish()

	if rec.Kind != "rollback" || !rec.Serving || rec.CommitSHA != sha {
		t.Fatalf("rollback record = %+v", rec)
	}
	// 응답의 빌드 표식이 A다: B가 아니라 A의 이미지가 서비스한다.
	wantAnswer(t, app, sha, a)
	if got := s.appCommands(app, "build"); got != buildsBefore || s.commandCount(rb, "build") != 0 {
		t.Fatalf("build commands went from %d to %d; a rollback must not build", buildsBefore, got)
	}
	if !s.paused(app) {
		t.Fatal("auto deploy is not paused after a rollback")
	}

	if body["end"] != "done" || body["deployment"] != strconv.FormatInt(b, 10) {
		t.Fatalf("long request: body %v, want a complete answer from deployment %d", body, b)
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
// 기준 12: 서버를 재시작해도 자동 배포는 멈춘 상태로 남고, 멈춘 동안의 push는 건너뜀으로 기록되며 빌드하지 않는다.
// 기준 13: 마지막 커밋 배포를 지정해 재개하면 멈춘 동안 건너뛴 자동 배포 가운데 push를 가장 나중에 받은 커밋이 배포되고,
// 재개한 뒤의 push는 배포된다. 지정하지 않은 재개, 재개와 동시에 온 push, 롤백이 취소한 배포를 고르는 규칙은
// queue의 TestResumeAutoDeploy와 TestResumeAndPushConcurrently가 확인한다.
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
	s.waitAgentTimeout()
	rb := s.mustRollback(app, a)
	eventually(t, 15*time.Second, "the rollback to wait for the agent", func() bool { return s.waitsForAgent(app, rb) })

	s.restartServers()
	if got := s.record(app, rb).Status; got != "queued" || !s.paused(app) {
		t.Fatalf("after the restart the rollback is %s and paused is %t; want queued and paused", got, s.paused(app))
	}
	wantAnswer(t, app, v2, b)
	s.agent = s.startAgent("agent-restarted", s.agentURL, s.token)
	s.waitStatus(app, rb, "succeeded", deployWait)
	wantAnswer(t, app, v1, a)
	if !s.paused(app) {
		t.Fatal("auto deploy is not paused after the rollback")
	}

	// 재시작한 서버에서 멈춘 동안 push 두 건이 건너뜀으로 기록된다.
	v3, v4 := repo.commit("third"), repo.commit("fourth")
	first, second := s.push(repo, v3), s.push(repo, v4)
	for _, id := range []int64{first, second} {
		if got := s.record(app, id).Status; got != "skipped" {
			t.Fatalf("push %d while paused is %s, want skipped", id, got)
		}
	}
	// 마지막 커밋 배포를 지정해 재개하면 나중에 받은 push의 커밋이 응답의 배포 ID로 배포된다.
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
}

// 기준 12: 롤백 대상의 헬스체크가 실패하거나 대상 이미지가 없으면 롤백은 실패로 기록되고, 현재 버전이 계속 응답하고,
// 자동 배포는 멈춘 상태로 남는다. 멈춘 동안의 push는 건너뜀으로 기록되고 빌드가 시작되지 않으며,
// 롤백이 실패한 뒤 서버를 재시작해도 멈춘 상태가 유지된다.
func TestPauseStaysAfterFailedRollback(t *testing.T) {
	// 재시작한 서버가 이 앱을 점검했는지 보려고 점검 주기를 짧게 둔다.
	s := newSystem(t, systemOptions{deployTimeout: "4s", checkInterval: "2s"})
	repo := newRepo(t)
	// 첫 컨테이너만 헬스체크를 허용한다. 같은 이미지로 롤백하면 다시 대기 상태로 시작한다.
	// 첫 배포는 시험이 허용할 때까지 기다리도록 앱의 헬스체크 대기를 길게 두고, 롤백 전에 기본값(4초)으로 되돌린다.
	v1 := repo.commitApp(sampleConfig{HealthHeld: true})
	app := s.registerAppWith(repo, map[string]any{"deploy_timeout_seconds": int(heldLimit.Seconds())})
	a := s.push(repo, v1)
	sampleControl(t, deploy.ContainerName(app, a), appPort, "ready-now")
	s.waitStatus(app, a, "succeeded", deployWait)
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)
	v3 := repo.commit("third")
	c := s.deployed(app, repo, v3)
	wantContainers(t, app, c)

	if status, body := s.api(http.MethodPatch, "/apps/"+app, map[string]any{"deploy_timeout_seconds": 0}); status != http.StatusOK {
		t.Fatalf("reset the deploy timeout of the app: %d %v", status, body)
	}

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
	builds := s.appCommands(app, "build")
	v4 := repo.commit("fourth")
	skipped := s.push(repo, v4)
	if got := s.record(app, skipped).Status; got != "skipped" {
		t.Fatalf("push while paused is %s, want skipped", got)
	}
	if got := s.appCommands(app, "build"); got != builds {
		t.Fatalf("build commands went from %d to %d while auto deploy was paused", builds, got)
	}
	wantAnswer(t, app, v3, c)

	// 롤백이 실패한 뒤 서버를 재시작해도 멈춰 있다. 재시작한 서버가 이 앱을 두 번 더 점검하는 동안에도 멈춘 동안의 push는
	// 빌드하지 않는다(점검 차례는 대기 중인 기록이 있으면 시작한다).
	s.restartServers()
	if !s.paused(app) {
		t.Fatal("auto deploy resumed by itself after a server restart")
	}
	again := s.push(repo, repo.commit("fifth"))
	if got := s.record(app, again).Status; got != "skipped" {
		t.Fatalf("push after the restart is %s, want skipped", got)
	}
	s.waitChecks(app, 2)
	if got := s.appCommands(app, "build"); got != builds {
		t.Fatalf("build commands went from %d to %d while auto deploy was paused across the restart", builds, got)
	}
	if got := s.record(app, again).Status; got != "skipped" || !s.paused(app) {
		t.Fatalf("after the restarted server checked the app: push is %s, paused %t; want skipped and paused", got, s.paused(app))
	}
	wantAnswer(t, app, v3, c)
}

// redeployAfterRunning은 진행 중인 배포의 전환을 붙잡은 채 source를 다시 배포해 202로 대기하는지 보고, 전환을 풀면
// 앞선 배포가 끝난 뒤에야 다시 배포의 빌드가 시작되는지 본다. 다시 배포의 기록 ID를 돌려준다(빌드는 풀어 둔다).
func (s *system) redeployAfterRunning(app string, repo *gitRepo, source int64) int64 {
	t := s.t
	t.Helper()
	s.hold("switch")
	running := s.push(repo, repo.commit(fmt.Sprintf("running-%d", source)))
	eventually(t, deployWait, "the switch command to reach the agent", func() bool {
		switches := s.sent(running, "switch")
		return len(switches) == 1 && switches[0].Granted == nil
	})
	status, body := s.redeploy(app, source)
	if status != http.StatusAccepted {
		t.Fatalf("redeploy of %d while a deployment runs: %d %v, want 202", source, status, body)
	}
	id := actionID(t, body)
	if rec := s.record(app, id); rec.Status != "queued" || rec.Kind != "redeploy" || rec.CommitSHA != s.record(app, source).CommitSHA {
		t.Fatalf("redeploy record = %+v, want a queued redeploy of %d", rec, source)
	}
	s.hold("build")
	s.release("switch")
	eventually(t, deployWait, "the agent to hold the build of the redeploy", func() bool { return s.buildHeld(id) })
	if got := s.record(app, running).Status; got != "succeeded" {
		t.Fatalf("the redeploy started building while the earlier deployment was %s", got)
	}
	s.release("build")
	return id
}

// 다시 배포 요구 1·2·4: 지금 서비스 중인 성공한 자동 배포를 다시 배포해 성공하면 새 기록이 서비스한다. 같은 커밋이어도
// 새로 빌드하고, 헬스체크에 실패하면 전환하지 않고 기존 컨테이너가 계속 서비스한다. 진행 중인 배포가 있으면 받아 대기했다가
// 그 배포가 끝난 뒤 실행한다. 롤백 기록에서 만든 다시 배포도 빌드 단계를 거친다.
func TestRedeploySucceededDeployment(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: "4s"})
	repo := newRepo(t)
	// 시험이 ready-now를 보낸 컨테이너만 헬스체크를 통과한다. 앱의 헬스체크 대기를 길게 두고 시작한다.
	v1 := repo.commitApp(sampleConfig{HealthHeld: true})
	app := s.registerAppWith(repo, map[string]any{"deploy_timeout_seconds": int(heldLimit.Seconds())})
	a := s.push(repo, v1)
	sampleControl(t, deploy.ContainerName(app, a), appPort, "ready-now")
	s.waitStatus(app, a, "succeeded", deployWait)

	// 서비스 중인 성공한 자동 배포를 다시 배포한다.
	status, body := s.redeploy(app, a)
	if status != http.StatusAccepted {
		t.Fatalf("redeploy of the serving deployment: %d %v", status, body)
	}
	serving := actionID(t, body)
	sampleControl(t, deploy.ContainerName(app, serving), appPort, "ready-now")
	if rec := s.waitStatus(app, serving, "succeeded", deployWait); rec.Kind != "redeploy" || rec.CommitSHA != v1 || !rec.Serving {
		t.Fatalf("redeploy record = %+v, want the serving redeploy of %s", rec, v1)
	}
	// 응답의 빌드 표식이 새 기록이므로 서비스 중이던 이미지를 쓰지 않고 새로 빌드했다.
	wantAnswer(t, app, v1, serving)

	// 같은 커밋을 다시 배포해 헬스체크에 실패하면 기존 컨테이너가 계속 서비스한다. 헬스체크 대기는 기본값으로 되돌린다.
	if status, body := s.api(http.MethodPatch, "/apps/"+app, map[string]any{"deploy_timeout_seconds": 0}); status != http.StatusOK {
		t.Fatalf("reset the deploy timeout of the app: %d %v", status, body)
	}
	status, body = s.redeploy(app, a)
	if status != http.StatusAccepted {
		t.Fatalf("redeploy of the serving commit: %d %v", status, body)
	}
	unhealthy := actionID(t, body)
	if rec := s.waitStatus(app, unhealthy, "failed", deployWait); rec.Failure == nil || rec.Failure.Stage != "switch" {
		t.Fatalf("failure of the unhealthy redeploy = %+v, want stage switch", rec.Failure)
	}
	wantAnswer(t, app, v1, serving)
	if !s.record(app, serving).Serving {
		t.Fatalf("serving record changed after the failed redeploy: %+v", s.record(app, serving))
	}

	// 진행 중인 배포가 있는 동안 성공한 기록을 다시 배포하면 대기했다가 그 배포가 끝난 뒤 실행한다.
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)
	waited := s.redeployAfterRunning(app, repo, b)
	if rec := s.waitStatus(app, waited, "succeeded", deployWait); !rec.Serving {
		t.Fatalf("redeploy after the running deployment = %+v", rec)
	}
	wantAnswer(t, app, v2, waited)

	// 롤백 기록에서 만든 다시 배포는 새로 빌드한다. 롤백이 멈춘 자동 배포는 그대로 멈춰 있다.
	rollback := s.mustRollback(app, b)
	s.waitStatus(app, rollback, "succeeded", deployWait)
	wantAnswer(t, app, v2, b)
	status, body = s.redeploy(app, rollback)
	if status != http.StatusAccepted {
		t.Fatalf("redeploy of a rollback: %d %v", status, body)
	}
	fromRollback := actionID(t, body)
	if rec := s.waitStatus(app, fromRollback, "succeeded", deployWait); rec.CommitSHA != v2 || !rec.Serving {
		t.Fatalf("redeploy of the rollback = %+v", rec)
	}
	// 응답의 빌드 표식이 새 기록이므로 롤백 대상의 이미지를 쓰지 않고 새로 빌드했다.
	wantAnswer(t, app, v2, fromRollback)
	if !s.paused(app) {
		t.Fatal("a redeploy resumed auto deploy")
	}
}

// 기준 14: 실패한 배포를 다시 배포하면 새 push 없이 같은 SHA의 새 기록이 생기고, 실패해도 서비스 중인 버전이 계속 응답한다.
// 실패한 다시 배포도 다시 배포할 수 있고, 원인을 고친 뒤 성공하면 그 SHA가 응답한다. 진행 중이거나 자동 배포가 멈춘 동안의
// 다시 배포는 원본의 결과와 상관없이 같은 규칙이라 TestRedeploySucceededDeployment와 queue의 TestRedeployWaitsForUnfinishedWork,
// TestRedeployWhilePausedAndResume이 확인하고, 다시 배포할 수 없는 대상은 queue의 TestRedeployRejectsSources와 api의
// TestRedeployResponses가 확인한다.
func TestRedeployFailedDeployment(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	redeploy := func(source int64) int64 {
		t.Helper()
		status, body := s.redeploy(app, source)
		if status != http.StatusAccepted {
			t.Fatalf("redeploy of %d: %d %v", source, status, body)
		}
		return actionID(t, body)
	}

	// 저장소를 잠깐 치워 두면 그동안의 배포는 저장소를 받지 못해 빌드 단계에서 실패한다.
	away := filepath.Join(t.TempDir(), "repo")
	if err := os.Rename(repo.dir, away); err != nil {
		t.Fatal(err)
	}
	failed := s.push(repo, v2)
	if rec := s.waitStatus(app, failed, "failed", deployWait); rec.Failure == nil || rec.Failure.Stage != "build" {
		t.Fatalf("failure while the repository is away = %+v, want stage build", rec.Failure)
	}
	failedAgain := redeploy(failed)
	if rec := s.waitStatus(app, failedAgain, "failed", deployWait); rec.Kind != "redeploy" || rec.CommitSHA != v2 {
		t.Fatalf("redeploy record = %+v, want a failed redeploy of commit %s", rec, v2)
	}
	wantAnswer(t, app, v1, a)
	if err := os.Rename(away, repo.dir); err != nil {
		t.Fatal(err)
	}

	// 실패한 다시 배포를 다시 배포한다. 이번에는 성공한다.
	fixed := redeploy(failedAgain)
	if rec := s.waitStatus(app, fixed, "succeeded", deployWait); rec.Kind != "redeploy" || rec.CommitSHA != v2 || !rec.Serving {
		t.Fatalf("redeploy record = %+v, want the serving redeploy of %s", rec, v2)
	}
	wantAnswer(t, app, v2, fixed)
}

// releaseCanceledBuild는 취소된 배포의 붙잡은 빌드를 풀고, 서버가 그 빌드의 결과를 받을 때까지 기다린다.
// 에이전트가 빌드를 멈췄는지 끝까지 돌렸는지, 서버가 어떤 상태 코드로 답했는지는 보지 않는다.
func (s *system) releaseCanceledBuild(deployment int64) {
	t := s.t
	t.Helper()
	s.release("build")
	eventually(t, deployWait, "the server to answer the result of the canceled build", func() bool {
		return s.relay.buildResultAnswered(deployment)
	})
}
