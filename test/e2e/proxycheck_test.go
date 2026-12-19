//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 이 파일의 시험은 프록시를 재시작하거나 멈추므로 공용 프록시가 아니라 시험 전용 프록시를 쓴다(newOwnProxy의 주석).

// loseApp은 프록시가 그 앱의 상태를 잃게 한다: 프록시의 상태에서 앱을 지우고 프록시를 다시 시작한다.
func (s *system) loseApp(app string) {
	s.t.Helper()
	docker(s.t, "exec", s.proxyName(), "kamal-proxy", "remove", app)
	s.restartProxy()
	if got := requestAppAt(s.t, s.proxyBase(), s.appHost(app), "/"); got.Status != http.StatusNotFound {
		s.t.Fatalf("app answered %+v after the proxy lost it, want 404", got)
	}
}

// eventuallyAnswers는 앱 주소가 그 버전으로 응답할 때까지 기다린다.
func (s *system) eventuallyAnswers(app, sha string, builtBy int64) {
	s.t.Helper()
	eventuallyAnswersAt(s.t, s.proxyBase(), s.appHost(app), sha, builtBy)
}

// wantAnswer는 앱 주소가 그 커밋과 빌드 표식으로 응답하는지 본다.
func (s *system) wantAnswer(app, sha string, builtBy int64) {
	s.t.Helper()
	got := requestAppAt(s.t, s.proxyBase(), s.appHost(app), "/")
	if !matchesAppAnswer(got, sha, builtBy) {
		s.t.Fatalf("app answered %+v, want sha %s built by deployment %d", got, sha, builtBy)
	}
}

// eventuallyAnswers는 공용 프록시의 앱 주소가 그 버전으로 응답할 때까지 기다린다.
func eventuallyAnswers(t *testing.T, app, sha string, builtBy int64) {
	t.Helper()
	eventuallyAnswersAt(t, proxyURL, app+".localhost", sha, builtBy)
}

func eventuallyAnswersAt(t *testing.T, base, host, sha string, builtBy int64) {
	t.Helper()
	eventually(t, 40*time.Second, "the app to answer with "+sha, func() bool {
		got, err := fetchApp(base, host, "/")
		return err == nil && matchesAppAnswer(got, sha, builtBy)
	})
}

func matchesAppAnswer(got appResponse, sha string, builtBy int64) bool {
	return got.Status == http.StatusOK && got.SHA == sha && got.Deployment == strconv.FormatInt(builtBy, 10)
}

// 기준 21: 진행 중이거나 확인 중인 작업이 없는 앱에서 프록시의 상태를 지우고 프록시를 다시 시작하면
// 사람 손 없이 기록된 버전이 다시 응답한다.
func TestProxyRepairRegistersServingVersion(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "2s", proxy: newOwnProxy(t)})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	records := s.state(app)

	s.loseApp(app)
	s.eventuallyAnswers(app, v1, a)
	// 복구 등록은 배포 이력 항목을 만들지 않고 불일치로 표시되지도 않는다.
	if after := s.state(app); after != records {
		t.Fatalf("repair changed the app's records:\n before %s\n after  %s", records, after)
	}
	if s.proxyMismatch(app) {
		t.Fatal("proxy mismatch is shown after the repair")
	}
	if n := s.appCommands(app, "register"); n != 1 {
		t.Fatalf("%d register commands, want 1", n)
	}
	wantContainers(t, app, a)
}

// 앱 도메인을 정한 서버는 앱을 그 도메인의 호스트로 프록시에 올린다. 재등록도 같은 호스트를 쓰는 것은 remote의
// TestRunnerSwitchAndRegisterUseAppDomain이 확인한다.
func TestDeployWithAppDomain(t *testing.T) {
	const domain = "apps.example.test"
	s := newSystem(t, systemOptions{appDomain: domain})
	repo := newRepo(t)
	sha := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	id := s.deployed(app, repo, sha)

	host := app + "." + domain
	status, body := s.api(http.MethodGet, "/apps/"+app, nil)
	if status != http.StatusOK || body["host"] != host {
		t.Fatalf("get app = %d %v, want 200 with host %q", status, body, host)
	}
	s.wantAnswer(app, sha, id)
}

// 요구 17: 프록시를 조회할 수 없으면 그 앱의 대상이 없는지 알 수 없다. 복구가 대기 중인 작업보다 먼저이므로
// 조회될 때까지 대기 중인 작업을 시작하지 않고, 조회되면 실행한다.
// 기준 21: 프록시 조회에 실패하면 아무것도 바꾸지 않는다(재등록하지 않고 컨테이너를 그대로 둔다).
func TestProxyUnreadableHoldsQueuedWork(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "2s", proxy: newOwnProxy(t)})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)

	docker(t, "stop", s.proxyName())
	t.Cleanup(func() { tryDocker("start", s.proxyName()) })
	v2 := repo.commit("second")
	id := s.push(repo, v2)
	time.Sleep(8 * time.Second) // 점검이 여러 번 돈다
	if got := s.record(app, id); got.Status != "queued" {
		t.Fatalf("deployment is %s while the proxy cannot be read, want queued", got.Status)
	}
	if n := s.commandTotal(id); n != 0 {
		t.Fatalf("%d commands were created for the deployment while the proxy cannot be read", n)
	}
	wantContainers(t, app, a)

	s.startStoppedProxy()
	s.waitStatus(app, id, "succeeded", deployWait)
	s.wantAnswer(app, v2, id)
	if n := s.appCommands(app, "register"); n != 0 || s.proxyMismatch(app) {
		t.Fatalf("%d register commands and mismatch %t after the proxy came back with its state; want 0 and false", n, s.proxyMismatch(app))
	}
}

// 기준 21: 대기 중인 작업이 있으면 그 작업보다 먼저 복구되고, 복구가 뒤이은 배포의 대상을 덮어쓰지 않는다.
// 복구 등록을 실행한 뒤 결과를 알리기 전에 그 서버가 죽어도, 대기 중이던 배포는 그 등록의 결과가 받아들여진 뒤에 시작하고
// 대상은 그 배포의 것이 된다. 허락과 실행 사이에 서버가 죽는 경우는 에이전트의 허락 기한(5초) 안에서만 생겨 여기서 만들지 않는다.
func TestProxyRepairSurvivesServerKill(t *testing.T) {
	// 서버 한 대로 시작해, 등록을 허락한 서버가 그 서버로 정해지게 한다. failOver가 한 대를 더 띄운 뒤 그 서버를 멈춘다.
	// 임대는 붙잡아 둔 결과가 새 서버에 닿기 전에 만료되지 않을 만큼 길게 둔다.
	s := newSystem(t, systemOptions{lease: "15s", checkInterval: "60s", proxy: newOwnProxy(t)})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)

	s.agent.kill()
	s.waitAgentTimeout()
	v2 := repo.commit("second")
	id := s.push(repo, v2)
	eventually(t, 15*time.Second, "the deployment to wait for the agent", func() bool { return s.waitsForAgent(app, id) })
	s.loseApp(app)

	// 등록 호출이 끝난 뒤 결과를 보고하기 전에 에이전트를 붙잡고, 허락한 서버를 죽인 뒤 푼다.
	// 허락 기한(5초) 검사를 지난 지점이라 서버를 바꾸는 데 걸린 시간이 등록의 결과를 바꾸지 않는다.
	s.hold("switched")
	s.agent = s.startAgent("agent-restarted", s.agentURL, s.token)
	eventually(t, deployWait, "the registration to be granted", func() bool {
		registers := s.appSent(app, "register")
		return len(registers) == 1 && registers[0].granted()
	})
	s.eventuallyAnswers(app, v1, a)
	s.failOver()
	s.release("switched")

	// 대기 중이던 배포는 확인 중이나 실패가 되지 않고, 넘겨받은 서버가 실행해 성공한다.
	deadline := time.Now().Add(deployWait)
	for {
		rec := s.record(app, id)
		if rec.Status == "succeeded" {
			break
		}
		if rec.Status != "queued" && rec.Status != "running" {
			t.Fatalf("the queued deployment became %s (failure %+v)", rec.Status, rec.Failure)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the queued deployment is still %s", rec.Status)
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.wantAnswer(app, v2, id)
	time.Sleep(4 * time.Second)
	s.wantAnswer(app, v2, id)
	wantContainers(t, app, id)
	// 넘겨받은 서버가 등록의 결과를 받아들인 뒤에야 에이전트가 그 배포의 빌드 명령을 받았다.
	registers, builds := s.appSent(app, "register"), s.sent(id, "build")
	if len(registers) != 1 || !registers[0].Accepted || len(builds) != 1 || builds[0].deliveredAt < registers[0].acceptedAt {
		t.Fatalf("register commands = %+v and build commands = %+v, want one accepted registration result before the build", registers, builds)
	}
}

// 기준 22: 프록시의 상태를 이전 버전의 대상으로 바꾸고 프록시를 다시 시작하면, 대상은 자동으로 바뀌지 않고
// 이력 API가 불일치를 표시한다. 그동안 기록상 서비스 중인 버전으로 롤백할 수 있고, 롤백이 끝나면 불일치가 사라진다.
func TestProxyMismatchIsShownNotFixed(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "2s", proxy: newOwnProxy(t)})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := s.appHost(app)
	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	b := s.deployed(app, repo, v2)
	wantContainers(t, app, b)
	if s.proxyMismatch(app) {
		t.Fatal("proxy mismatch is shown before anything was changed")
	}

	// 이전 버전의 컨테이너를 그 이름으로 다시 띄우고, 프록시의 대상을 그쪽으로 바꾼 뒤 프록시를 다시 시작한다.
	old := deploy.ContainerName(app, a)
	runContainer(t, old, s.image(a))
	docker(t, "exec", s.proxyName(), "kamal-proxy", "deploy", app,
		"--target", old+":"+strconv.Itoa(appPort), "--host", host, "--health-check-path", appHealthPath)
	s.restartProxy()

	eventually(t, 30*time.Second, "the history to show the proxy mismatch", func() bool { return s.proxyMismatch(app) })
	records := s.history(app)
	time.Sleep(5 * time.Second) // 점검이 여러 번 돈다
	s.wantAnswer(app, v1, a)    // 대상은 자동으로 바뀌지 않는다
	if !s.proxyMismatch(app) || !s.record(app, b).Serving || len(s.history(app)) != len(records) {
		t.Fatalf("while mismatched: mismatch %t, recorded serving %t, %d records (were %d)",
			s.proxyMismatch(app), s.record(app, b).Serving, len(s.history(app)), len(records))
	}
	// 불일치인 동안에는 남은 컨테이너를 정리하지 않는다.
	if got := containers(t, app); !slices.Contains(got, deploy.ContainerName(app, b)) {
		t.Fatalf("the recorded serving container was removed during the mismatch: %v", got)
	}
	if n := s.appCommands(app, "register"); n != 0 {
		t.Fatalf("%d register commands were created although the proxy has a target", n)
	}

	// 기록상 서비스 중인 버전으로 롤백할 수 있다.
	rb := s.mustRollback(app, b)
	s.waitStatus(app, rb, "succeeded", deployWait)
	s.wantAnswer(app, v2, b)
	if s.proxyMismatch(app) {
		t.Fatal("proxy mismatch is still shown after the rollback")
	}
	time.Sleep(4 * time.Second)
	if s.proxyMismatch(app) {
		t.Fatal("proxy mismatch came back after the rollback")
	}
	s.wantAnswer(app, v2, b)
}
