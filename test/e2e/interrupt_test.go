//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// interruption은 작업을 중단시키는 시점이다. hold는 에이전트의 중단 지점 이름이다.
type interruption struct {
	name     string
	hold     string
	rollback bool // 중단되는 작업이 롤백인지
	switched bool // 그 시점에 프록시의 전환이 이미 일어났는지
}

var interruptions = []interruption{
	{name: "deploy before the switch command", hold: "started"},
	{name: "deploy right after the switch command", hold: "switch"},
	{name: "deploy after the switch before the record", hold: "switched", switched: true},
	{name: "rollback before the switch command", hold: "started", rollback: true},
	{name: "rollback right after the switch command", hold: "switch", rollback: true},
	{name: "rollback after the switch before the record", hold: "switched", rollback: true, switched: true},
}

const (
	faultServerKilled   = "server killed"
	faultAgentRestarted = "agent restarted"
	faultAgentStopped   = "agent stopped"
	faultConnectionCut  = "connection cut"
)

// 배포와 롤백의 전환 명령 전과 뒤에서 그 작업을 맡은 서버를 강제로 멈추거나, 에이전트를 재시작하거나, 둘의 연결을 끊어도
// 앱이 계속 응답하고, 사용자가 다시 누르지 않아도 같은 배포가 성공한다. 실제로 전환됐는지 확인할 때까지는 확인 중으로 보이고,
// 그동안 그 앱의 컨테이너가 바뀌지 않으며, 새 명령을 보내지 않고, 다음 작업을 시작하지 않고, 롤백 요청을 거절한다.
// 이미 전환됐으면 다시 전환하지 않는다. 끝나면 서비스 중 표시가 실제 응답과 일치하고, 서비스 중이 아닌 컨테이너는 남지 않는다.
func TestInterruptedWorkIsContinued(t *testing.T) {
	// 시험마다 서버 두 대와 에이전트를 띄우므로 동시에 도는 수를 묶는다.
	slots := make(chan struct{}, 4)
	for _, point := range interruptions {
		for _, fault := range []string{faultServerKilled, faultAgentRestarted, faultConnectionCut} {
			t.Run(point.name+"/"+fault, func(t *testing.T) {
				t.Parallel()
				slots <- struct{}{}
				defer func() { <-slots }()
				runInterruption(t, point, fault, false)
			})
		}
	}
	// 첫 배포면 전환 전까지 새 컨테이너가 트래픽을 받지 않는다.
	t.Run("first deployment before the switch command/"+faultServerKilled, func(t *testing.T) {
		t.Parallel()
		slots <- struct{}{}
		defer func() { <-slots }()
		runInterruption(t, interruptions[0], faultServerKilled, true)
	})
}

func runInterruption(t *testing.T, point interruption, fault string, first bool) {
	// 서버를 멈추는 시험은 서버 한 대로 시작한다. 중단 지점에서 작업 차례를 쥔 서버가 그 서버로 정해지고,
	// failOver가 그때 한 대를 더 띄운 뒤 그 서버를 멈춘다.
	servers := 2
	if fault == faultServerKilled {
		servers = 1
	}
	s := newSystem(t, systemOptions{
		servers: servers, lease: "3s", silence: "4s", checkInterval: "2s",
		deployTimeout: "10s", drainTimeout: "2s",
	})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"

	// 중단 전의 서비스 상태. 첫 배포 시험이면 서비스 중인 버전이 없다.
	var a, b int64
	var v2 string
	if !first {
		a = s.deployed(app, repo, v1)
		v2 = repo.commit("second")
		b = s.deployed(app, repo, v2)
	}
	wantOld := func() {
		t.Helper()
		if first {
			if got := requestApp(t, host, "/"); got.Status != http.StatusNotFound {
				t.Fatalf("app answered %+v before its first deployment switched, want 404", got)
			}
			return
		}
		wantAnswer(t, app, v2, b)
	}

	// 중단될 작업을 시작해 정해진 시점에서 붙잡는다.
	s.hold(point.hold)
	var (
		id      int64
		newSHA  string
		builtBy int64
	)
	switch {
	case point.rollback:
		id, newSHA, builtBy = s.mustRollback(app, a), v1, a
	case first:
		id, newSHA = s.push(repo, v1), v1
		builtBy = id
	default:
		newSHA = repo.commit("third")
		id = s.push(repo, newSHA)
		builtBy = id
	}
	newContainer := deploy.ContainerName(app, id)
	wantNew := func() {
		t.Helper()
		wantAnswer(t, app, newSHA, builtBy)
	}
	switch point.hold {
	case "started":
		eventually(t, deployWait, "the new container to start", func() bool {
			starts := s.sent(id, "start")
			return slices.Contains(containers(t, app), newContainer) && len(starts) == 1 && starts[0].granted()
		})
	case "switch":
		eventually(t, deployWait, "the switch command to reach the agent", func() bool {
			switches := s.sent(id, "switch")
			return len(switches) == 1 && switches[0].Granted == nil
		})
	case "switched":
		eventually(t, deployWait, "the proxy to switch", func() bool {
			got := requestApp(t, host, "/")
			return got.SHA == newSHA && got.Deployment == strconv.FormatInt(builtBy, 10)
		})
	}
	before := s.record(app, id)
	if before.Status != "running" {
		t.Fatalf("deployment is %s at the interruption point, want running", before.Status)
	}
	containersBefore := containers(t, app)
	slices.Sort(containersBefore)
	commandsBefore := s.commandTotal(id)

	// 장애 직전부터 배포가 끝난 뒤까지 앱 주소를 계속 요청해, 장애와 복구 사이에 잠깐이라도 응답이 끊기거나 다른 버전이
	// 응답하지 않았는지 본다.
	smp := startSampler(t, host, 100*time.Millisecond)
	faultAt := time.Now()

	// 확정에 쓰는 조회를 붙잡아, 확인 중인 동안을 볼 수 있게 한다.
	// (작업 전의 프록시 점검도 같은 조회를 쓰므로 작업이 시작된 뒤에 건다.)
	s.hold("observe")
	switch fault {
	case faultServerKilled:
		s.failOver()
	case faultAgentRestarted:
		s.restartAgent()
	case faultConnectionCut:
		s.relay.disconnect()
	}

	// 확정될 때까지 확인 중이다.
	eventually(t, 40*time.Second, "the deployment to be shown as verifying", func() bool {
		return s.record(app, id).Status == "verifying"
	})
	wantServing := wantOld
	if point.switched {
		wantServing = wantNew
	}
	wantServing()

	// 확인 중에 받은 push: 자동 배포가 멈춰 있으면(롤백) 건너뜀, 아니면 마지막 한 건만 대기한다.
	superseded, last := repo.commit("while verifying 1"), repo.commit("while verifying 2")
	supersededID, lastID := s.push(repo, superseded), s.push(repo, last)
	wantPushes := map[int64]string{supersededID: "skipped", lastID: "queued"}
	if point.rollback {
		wantPushes[lastID] = "skipped"
	}
	// 확인 중의 롤백 요청은 거절되고 아무것도 바꾸지 않는다.
	if !first {
		before := s.state(app)
		status, body := s.rollback(app, a)
		wantCode := "verifying"
		if point.rollback {
			wantCode = "rollback_unfinished"
		}
		if status != http.StatusConflict || errorCode(body) != wantCode {
			t.Fatalf("rollback while verifying: %d %v, want 409 %s", status, body, wantCode)
		}
		if after := s.state(app); after != before {
			t.Fatalf("rejected rollback changed the app:\n before %s\n after  %s", before, after)
		}
	}

	time.Sleep(3 * time.Second)
	if rec := s.record(app, id); rec.Status != "verifying" || rec.WaitingReason == nil {
		t.Fatalf("record while unsettled = %+v, want verifying with a reason", rec)
	}
	for push, want := range wantPushes {
		if got := s.record(app, push).Status; got != want {
			t.Fatalf("push %d received while verifying is %s, want %s", push, got, want)
		}
	}
	if got := containers(t, app); !sameSet(got, containersBefore) {
		t.Fatalf("containers changed while verifying: %v, were %v", got, containersBefore)
	}
	if got := s.commandTotal(id); got != commandsBefore {
		t.Fatalf("commands of the interrupted deployment went from %d to %d; nothing may run before the traffic is checked", commandsBefore, got)
	}
	wantServing()

	// 붙잡은 것을 풀고 연결을 되돌리면 같은 배포가 끝까지 진행된다. 연결이 끊긴 동안 에이전트가 허락을 물으면
	// 시작하지 못했다고 보고하므로, 연결을 먼저 되돌린다.
	releasedAt := time.Now()
	if fault == faultConnectionCut {
		s.relay.reconnect()
	}
	s.releaseAll()
	rec := s.waitStatus(app, id, "succeeded", 90*time.Second)
	succeededAt := time.Now()
	if rec.CommitSHA != before.CommitSHA || rec.StartedAt == nil || !rec.StartedAt.Equal(*before.StartedAt) {
		t.Fatalf("continued record = %+v, want the commit and the start time of %+v", rec, before)
	}
	// 컨테이너가 떠 있었으므로 다시 띄우지 않고, 트래픽은 한 번만 넘긴다. 앞 차례의 전환 명령은 허락받지 못한다.
	builds := 1
	if point.rollback {
		builds = 0
	}
	switches := 0
	for _, c := range s.sent(id, "switch") {
		if c.granted() {
			switches++
		}
	}
	if b, n := s.commandCount(id, "build"), s.commandCount(id, "start"); b != builds || n != 1 || switches != 1 {
		t.Fatalf("%d builds, %d starts and %d granted switches, want %d, 1 and 1", b, n, switches, builds)
	}
	if point.rollback && !s.paused(app) {
		t.Fatal("auto deploy resumed by itself after an interrupted rollback")
	}

	// 그 뒤: 대기하던 마지막 push가 있으면 실행되고, 서비스 중이 아닌 컨테이너는 남지 않는다.
	versions := []string{v2, newSHA}
	if first {
		versions[0] = ""
	}
	if point.switched {
		versions = versions[1:]
	}
	if point.rollback {
		wantNew()
		wantContainers(t, app, id)
		smp.waitSamples(t, succeededAt, 1, newSHA)
	} else {
		s.waitStatus(app, lastID, "succeeded", deployWait)
		wantAnswer(t, app, last, lastID)
		wantContainers(t, app, lastID)
		if got := s.record(app, supersededID).Status; got != "skipped" {
			t.Fatalf("superseded push is %s, want skipped", got)
		}
		versions = append(versions, last)
		smp.waitSamples(t, succeededAt, 1, last)
	}
	wantSteadyAnswers(t, smp.finish(), faultAt, releasedAt, versions)
	// 결과는 한 번만 기록된다.
	time.Sleep(2 * time.Second)
	again := s.record(app, id)
	if again.Status != "succeeded" || again.FinishedAt == nil || rec.FinishedAt == nil || !again.FinishedAt.Equal(*rec.FinishedAt) {
		t.Fatalf("finished record changed afterwards: %+v", again)
	}
	serving := 0
	for _, r := range s.history(app) {
		if r.Serving {
			serving++
		}
	}
	if serving != 1 {
		t.Fatalf("%d records are marked as serving, want 1", serving)
	}
}

// 빌드 중에 서버나 에이전트가 멈추거나 둘의 연결이 끊겨도 같은 배포가 이어져 성공하고, 전환될 때까지 앞 버전이 계속 응답한다.
// 에이전트가 살아 있으면 하던 빌드를 이어 쓰고, 에이전트와 함께 사라졌으면 새로 빌드한다. 그 앱의 다음 push는 그 뒤에 배포한다.
func TestInterruptedBuildIsResumed(t *testing.T) {
	for fault, builds := range map[string]int{faultServerKilled: 1, faultConnectionCut: 1, faultAgentRestarted: 2, faultAgentStopped: 2} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			s := newSystem(t, systemOptions{servers: 1, lease: "3s", silence: "4s", checkInterval: "2s", drainTimeout: "2s"})
			repo := newRepo(t)
			v1 := repo.commitApp(sampleConfig{})
			app := s.registerApp(repo, appPort, appHealthPath)
			a := s.deployed(app, repo, v1)

			s.hold("build")
			v2 := repo.commit("second")
			id := s.push(repo, v2)
			eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(id) })
			before := s.record(app, id)
			smp := startSampler(t, app+".localhost", 100*time.Millisecond)
			faultAt := time.Now()
			switch fault {
			case faultServerKilled:
				s.failOver()
			case faultAgentRestarted:
				s.restartAgent()
			case faultAgentStopped:
				s.agent.signal(syscall.SIGTERM)
				s.agent.waitExit(t, deployWait)
				s.restartAgent()
			case faultConnectionCut:
				s.relay.disconnect()
			}
			next := repo.commit("third")
			nextID := s.push(repo, next)
			time.Sleep(6 * time.Second) // 임대와 침묵 한도가 지난다
			if got := s.record(app, id); got.Status != "running" {
				t.Fatalf("the interrupted deployment is %s, want running", got.Status)
			}
			if got := s.record(app, nextID).Status; got != "queued" {
				t.Fatalf("the next push is %s before the interrupted deployment ends, want queued", got)
			}
			wantAnswer(t, app, v1, a)
			releasedAt := time.Now()
			if fault == faultConnectionCut {
				s.relay.reconnect()
			}
			s.releaseAll()
			rec := s.waitStatus(app, id, "succeeded", 90*time.Second)
			if rec.CommitSHA != before.CommitSHA || rec.StartedAt == nil || !rec.StartedAt.Equal(*before.StartedAt) {
				t.Fatalf("resumed record = %+v, want the commit and the start time of %+v", rec, before)
			}
			for kind, want := range map[string]int{"build": builds, "start": 1, "switch": 1} {
				if n := s.commandCount(id, kind); n != want {
					t.Fatalf("%d %s commands, want %d", n, kind, want)
				}
			}
			s.waitStatus(app, nextID, "succeeded", deployWait)
			wantAnswer(t, app, next, nextID)
			wantContainers(t, app, nextID)
			during := 0
			for _, x := range smp.finish() {
				if x.err != nil || x.status != http.StatusOK || x.at.Before(releasedAt) && x.sha != v1 {
					t.Fatalf("request at %s: status %d, sha %q, error %v; want an answer from the serving version", x.at.Format(time.StampMilli), x.status, x.sha, x.err)
				}
				if x.at.After(faultAt) && x.at.Before(releasedAt) {
					during++
				}
			}
			if during == 0 {
				t.Fatal("no request reached the app during the interruption")
			}
		})
	}
}

// wantSteadyAnswers는 모든 요청에 versions의 버전이 순서대로만 답하고 앞 버전으로 되돌아가지 않았는지 본다. 빈 버전은 404다.
// releasedAt 전에는 첫 버전만 답해야 한다.
func wantSteadyAnswers(t *testing.T, samples []sample, faultAt, releasedAt time.Time, versions []string) {
	t.Helper()
	duringFault, current := 0, 0
	for _, x := range samples {
		if x.at.After(faultAt) && x.gotAt.Before(releasedAt) {
			duringFault++
		}
		next := slices.IndexFunc(versions, func(sha string) bool {
			if sha == "" {
				return x.err == nil && x.status == http.StatusNotFound
			}
			return x.err == nil && x.status == http.StatusOK && x.sha == sha
		})
		if next < current || next > 0 && x.gotAt.Before(releasedAt) {
			t.Fatalf("request at %s (fault at %s, released at %s): status %d, sha %q, error %v; want the versions %q in order from number %d",
				x.at.Format(time.StampMilli), faultAt.Format(time.StampMilli), releasedAt.Format(time.StampMilli),
				x.status, x.sha, x.err, versions, current)
		}
		current = next
	}
	if duringFault == 0 {
		t.Fatal("no request reached the app between the fault and its recovery")
	}
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// lostSwitch는 새 버전의 전환 호출이 헬스체크를 기다리는 동안, 결과 파일을 쓰는 셸과 CLI를 죽여 끝났다는 근거를 없앤다.
// 프록시 안의 전환은 계속된다. 새 버전은 시험이 ready-now를 부를 때까지 건강해지지 않는다. grantedBy는 전환을 허락한 뒤의 시각이다.
func lostSwitch(t *testing.T, s *system, repo *gitRepo, app string) (sha string, id int64, grantedBy time.Time) {
	t.Helper()
	sha = repo.commitApp(sampleConfig{HealthHeld: true})
	id = s.push(repo, sha)
	var commandID string
	eventually(t, deployWait, "the switch call to start", func() bool {
		switches := s.sent(id, "switch")
		if len(switches) != 1 || !switches[0].granted() {
			return false
		}
		commandID, grantedBy = switches[0].ID, time.Now()
		return true
	})
	sampleControl(t, deploy.ContainerName(app, id), appPort, "checked")
	docker(t, "exec", proxyContainer, "sh", "-c", killDeployScript, "sh", commandID, app)
	return sha, id, grantedBy
}

// waitRelaunched는 그 배포의 컨테이너가 다시 뜰 때까지 기다린다.
func waitRelaunched(t *testing.T, s *system, id int64) {
	t.Helper()
	eventually(t, deployWait, "the container to be started again", func() bool {
		starts := s.sent(id, "start")
		return len(starts) == 2 && starts[1].Outcome == "ok"
	})
}

// 전환 명령만 죽으면 프록시 안의 전환이 뒤늦게 트래픽을 넘길 수 있다. 판정 기한까지 새 컨테이너를 멈추지 않고 확인 중으로 둔다.
// 그사이 전환되면 그대로 성공하고, 전환되지 않으면 기한 뒤에 컨테이너를 다시 띄워 성공한다.
func TestSwitchWithoutResultIsContinued(t *testing.T) {
	const deployTimeout, drainTimeout = 15 * time.Second, 2 * time.Second
	setup := func(t *testing.T) (*system, *gitRepo, string, string, int64) {
		t.Parallel()
		s := newSystem(t, systemOptions{deployTimeout: deployTimeout.String(), drainTimeout: drainTimeout.String(), checkInterval: "2s"})
		repo := newRepo(t)
		v1 := repo.commitApp(sampleConfig{})
		app := s.registerApp(repo, appPort, appHealthPath)
		return s, repo, app, v1, s.deployed(app, repo, v1)
	}
	t.Run("the proxy finishes the switch", func(t *testing.T) {
		s, repo, app, _, _ := setup(t)
		v2, id, _ := lostSwitch(t, s, repo, app)
		sampleControl(t, deploy.ContainerName(app, id), appPort, "ready-now")
		s.waitStatus(app, id, "succeeded", deployWait)
		wantAnswer(t, app, v2, id)
		if starts, switches := s.commandCount(id, "start"), s.commandCount(id, "switch"); starts != 1 || switches != 1 {
			t.Fatalf("%d starts and %d switches, want 1 and 1", starts, switches)
		}
		wantContainers(t, app, id)
	})
	t.Run("the proxy gives up", func(t *testing.T) {
		s, repo, app, v1, a := setup(t)
		v2, id, grantedBy := lostSwitch(t, s, repo, app)
		// 허락한 시각을 조회 간격만큼 늦게 알 수 있어 1초를 뺀다.
		deadline := deploy.SwitchDeadline(grantedBy, deployTimeout, drainTimeout).Add(-time.Second)
		for s.commandCount(id, "start") == 1 {
			now := time.Now()
			if got := s.record(app, id).Status; now.Before(deadline) && got != "verifying" && got != "running" {
				t.Fatalf("the deployment is %s before the switch deadline", got)
			}
			if now.After(deadline.Add(deployWait)) {
				t.Fatal("the container was not started again after the switch deadline")
			}
			wantAnswer(t, app, v1, a)
			time.Sleep(200 * time.Millisecond)
		}
		if now := time.Now(); now.Before(deadline) {
			t.Fatalf("the container was started again %s before the switch deadline", deadline.Sub(now))
		}
		waitRelaunched(t, s, id)
		wantAnswer(t, app, v1, a)
		sampleControl(t, deploy.ContainerName(app, id), appPort, "ready-now")
		s.waitStatus(app, id, "succeeded", deployWait)
		wantAnswer(t, app, v2, id)
		wantContainers(t, app, id)

		// 다음 작업은 바로 실행된다.
		v3 := repo.commitApp(sampleConfig{})
		c := s.deployed(app, repo, v3)
		wantAnswer(t, app, v3, c)
		wantContainers(t, app, c)
	})
}

// 전환을 준비하거나 전환하는 중에 프록시가 재시작되면 그 전환은 일어날 수 없다. 판정 기한을 기다리지 않고 컨테이너를 다시 띄워
// 성공하고, 서비스 중이던 버전도 프록시가 뜨는 대로 다시 응답한다.
func TestProxyRestartDuringSwitchIsContinued(t *testing.T) {
	for _, preparing := range []bool{true, false} {
		name := "switching"
		if preparing {
			name = "preparing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// 판정 기한이 heldLimit보다 길어서, deployWait 안에 다시 띄우면 기한을 기다리지 않은 것이다.
			s := newSystem(t, systemOptions{deployTimeout: heldLimit.String(), drainTimeout: "2s", checkInterval: "2s", proxy: newOwnProxy(t)})
			repo := newRepo(t)
			v1 := repo.commitApp(sampleConfig{})
			app := s.registerApp(repo, appPort, appHealthPath)
			a := s.deployed(app, repo, v1)

			if preparing {
				s.hold("switch")
			}
			v2 := repo.commitApp(sampleConfig{HealthHeld: true})
			id := s.push(repo, v2)
			eventually(t, deployWait, "the switch command to reach the agent", func() bool {
				switches := s.sent(id, "switch")
				return len(switches) == 1 && switches[0].granted() == !preparing
			})
			if preparing {
				docker(t, "stop", s.proxyName())
				s.releaseAll()
				eventually(t, deployWait, "the agent to report that it could not prepare the switch", func() bool {
					return s.sent(id, "switch")[0].Outcome == "failed"
				})
				s.startStoppedProxy()
			} else {
				sampleControl(t, deploy.ContainerName(app, id), appPort, "checked")
				s.restartProxy()
			}
			s.eventuallyAnswers(app, v1, a)

			waitRelaunched(t, s, id)
			s.wantAnswer(app, v1, a)
			sampleControl(t, deploy.ContainerName(app, id), appPort, "ready-now")
			s.waitStatus(app, id, "succeeded", deployWait)
			s.wantAnswer(app, v2, id)
			wantContainers(t, app, id)
		})
	}
}
