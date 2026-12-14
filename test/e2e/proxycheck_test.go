//go:build e2e

package e2e

import (
	"context"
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
	restartProxyContainer(s.t, s.proxyName())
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
// 사람 손 없이 기록된 버전이 다시 응답한다. 프록시 조회에 실패하면 아무것도 바꾸지 않는다.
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

	// 프록시를 조회할 수 없는 동안에는 아무것도 바꾸지 않는다.
	docker(t, "stop", s.proxyName())
	t.Cleanup(func() { tryDocker("start", s.proxyName()) })
	time.Sleep(7 * time.Second) // 점검이 여러 번 돈다
	if n := s.appCommands(app, "register"); n != 1 {
		t.Fatalf("%d register commands while the proxy could not be read, want still 1", n)
	}
	wantContainers(t, app, a)
	docker(t, "start", s.proxyName())
	eventually(t, 20*time.Second, "proxy to answer after start", func() bool {
		_, err := tryDocker("exec", s.proxyName(), "kamal-proxy", "list", "--json")
		return err == nil
	})
	s.eventuallyAnswers(app, v1, a)
	time.Sleep(5 * time.Second)
	if after := s.state(app); after != records {
		t.Fatalf("the app's records changed while the proxy was down:\n before %s\n after  %s", records, after)
	}
	if n := s.appCommands(app, "register"); n != 1 || s.proxyMismatch(app) {
		t.Fatalf("%d register commands and mismatch %t after the proxy came back with its state; want 1 and false", n, s.proxyMismatch(app))
	}
}

func TestProxyRepairWithAppDomain(t *testing.T) {
	const domain = "apps.example.test"
	s := newSystem(t, systemOptions{appDomain: domain, checkInterval: "5s", proxy: newOwnProxy(t)})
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
	before := s.state(app)

	s.loseApp(app)
	s.eventuallyAnswers(app, sha, id)
	if after := s.state(app); after != before {
		t.Fatalf("repair changed the app's records:\n before %s\n after  %s", before, after)
	}
}

// 요구 17: 프록시를 조회할 수 없으면 그 앱의 대상이 없는지 알 수 없다. 복구가 대기 중인 작업보다 먼저이므로
// 조회될 때까지 대기 중인 작업을 시작하지 않고, 조회되면 실행한다.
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

	docker(t, "start", s.proxyName())
	s.waitStatus(app, id, "succeeded", deployWait)
	s.wantAnswer(app, v2, id)
	if n := s.appCommands(app, "register"); n != 0 || s.proxyMismatch(app) {
		t.Fatalf("%d register commands and mismatch %t after the proxy came back with its state; want 0 and false", n, s.proxyMismatch(app))
	}
}

// 기준 21: 대기 중인 작업이 있으면 그 작업보다 먼저 복구되고, 복구가 뒤이은 배포의 대상을 덮어쓰지 않는다.
func TestProxyRepairRunsBeforeQueuedWork(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "60s", proxy: newOwnProxy(t)})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)

	// 에이전트를 멈춰 작업을 대기로 남긴 뒤 프록시가 앱을 잃게 한다.
	s.agent.kill()
	eventually(t, 20*time.Second, "the server to see the agent as disconnected", func() bool { return !s.agentConnected() })
	v2 := repo.commit("second")
	id := s.push(repo, v2)
	s.loseApp(app)

	// 에이전트가 돌아오면 대기하던 배포를 시작하기 전에 기록된 버전을 다시 등록한다. 빌드를 붙잡아 그 순서를 본다.
	s.hold("build")
	s.agent = s.startAgent("agent-restarted", s.agentURL, s.token)
	s.eventuallyAnswers(app, v1, a)
	eventually(t, deployWait, "the queued deployment to reach its build", func() bool { return s.buildHeld(id) })
	s.wantAnswer(app, v1, a)
	var registeredFirst bool
	if err := s.st.Pool().QueryRow(context.Background(), `
		SELECT (SELECT max(finished_at) FROM commands WHERE app_id = b.app_id AND kind = 'register') <= b.created_at
		FROM commands b WHERE b.deployment_id = $1 AND b.kind = 'build'`, id).Scan(&registeredFirst); err != nil || !registeredFirst {
		t.Fatalf("the registration did not finish before the build command was created (%v)", err)
	}

	s.release("build")
	s.waitStatus(app, id, "succeeded", deployWait)
	s.wantAnswer(app, v2, id)
	time.Sleep(4 * time.Second)
	s.wantAnswer(app, v2, id)
	wantContainers(t, app, id)
	if n := s.appCommands(app, "register"); n != 1 {
		t.Fatalf("%d register commands, want 1", n)
	}
}

// 기준 21: 복구 등록을 허락받은 직후 그 서버가 죽어도, 대기 중이던 배포는 그 등록이 끝난 뒤에 전환하고
// 대상은 그 배포의 것이 된다.
func TestProxyRepairSurvivesServerKill(t *testing.T) {
	s := newSystem(t, systemOptions{servers: 2, relay: true, lease: "3s", checkInterval: "60s", proxy: newOwnProxy(t)})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)

	s.agent.kill()
	eventually(t, 20*time.Second, "the servers to see the agent as disconnected", func() bool { return !s.agentConnected() })
	v2 := repo.commit("second")
	id := s.push(repo, v2)
	s.loseApp(app)

	// 등록을 허락받은 직후에 붙잡고, 그 서버를 죽인 뒤 바로 푼다.
	s.hold("granted")
	s.agent = s.startAgent("agent-restarted", s.agentURL, s.token)
	eventually(t, deployWait, "the registration to be granted", func() bool {
		return slices.Equal(s.appCommandStatuses(app, "register"), []string{"started"})
	})
	s.killHolder(app)
	s.release("granted")
	s.eventuallyAnswers(app, v1, a)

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
	var registeredFirst bool
	if err := s.st.Pool().QueryRow(context.Background(), `
		SELECT (SELECT max(finished_at) FROM commands WHERE app_id = sw.app_id AND kind = 'register') <= sw.created_at
		FROM commands sw WHERE sw.deployment_id = $1 AND sw.kind = 'switch'`, id).Scan(&registeredFirst); err != nil || !registeredFirst {
		t.Fatalf("the deployment switched before the registration had finished (%v)", err)
	}
	if got := s.appCommandStatuses(app, "register"); !slices.Equal(got, []string{"finished"}) {
		t.Fatalf("register commands = %v, want one finished", got)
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
