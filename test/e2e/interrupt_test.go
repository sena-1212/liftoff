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

// 기준 18: 배포와 롤백의 전환 명령 전과 뒤에서 그 작업을 맡은 서버를 강제로 멈추거나, 에이전트를 재시작하거나,
// 둘의 연결을 끊어도 앱이 계속 응답한다. 그 작업은 다시 실행되지 않고, 확정될 때까지 확인 중으로 보이며,
// 그 앱의 컨테이너가 지워지지 않고, 다음 작업이 시작되지 않는다.
// 기준 19: 확정되면 실제로 전환됐으면 성공으로 아니면 실패로 한 번 기록되고, 서비스 중 표시가 실제 응답과 일치하며,
// 한 작업에 전환이 둘 이상 없고, 서비스 중이 아닌 그 작업의 컨테이너는 남지 않는다.
// 기준 10: 확인 중일 때의 롤백 요청은 거절되고 아무것도 바꾸지 않는다.
// 기준 21: 전환 직후 이력 반영 전에 에이전트를 재시작해도 새 버전이 계속 응답한다.
func TestInterruptedWorkIsSettledNotRerun(t *testing.T) {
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
	if got := s.record(app, id).Status; got != "running" {
		t.Fatalf("deployment is %s at the interruption point, want running", got)
	}
	containersBefore := containers(t, app)
	slices.Sort(containersBefore)
	commandsBefore := s.commandTotal(id)

	// 장애 직전부터 확정 뒤까지 앱 주소를 계속 요청해, 장애와 복구 사이에 잠깐이라도 응답이 끊기거나 다른 버전이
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
		t.Fatalf("commands of the interrupted deployment went from %d to %d; it must not run again", commandsBefore, got)
	}
	wantServing()

	// 붙잡은 것을 풀고 연결을 되돌리면 확정된다: 전환됐으면 성공, 아니면 실패.
	releasedAt := time.Now()
	s.releaseAll()
	if fault == faultConnectionCut {
		s.relay.reconnect()
	}
	want := "failed"
	if point.switched {
		want = "succeeded"
	}
	rec := s.waitStatus(app, id, want, 90*time.Second)
	settledAt := time.Now()
	smp.waitSamples(t, settledAt, 1, "")
	servingSHA := v2
	if point.switched {
		servingSHA = newSHA
	}
	wantSteadyAnswers(t, smp.finish(), faultAt, releasedAt, settledAt, first, servingSHA, last)
	if rec.Serving != point.switched {
		t.Fatalf("serving flag of the settled deployment is %t, want %t", rec.Serving, point.switched)
	}
	if !point.switched && (rec.Failure == nil || rec.Failure.Stage == "" || rec.Failure.Reason == "") {
		t.Fatalf("settled failure = %+v, want a stage and a reason", rec.Failure)
	}
	for _, kind := range []string{"build", "start", "switch"} {
		if n := s.commandCount(id, kind); n > 1 {
			t.Fatalf("%d %s commands for one deployment", n, kind)
		}
	}
	if point.rollback && !s.paused(app) {
		t.Fatal("auto deploy resumed by itself after an interrupted rollback")
	}

	// 확정 뒤: 대기하던 마지막 push가 있으면 실행되고, 서비스 중이 아닌 컨테이너는 남지 않는다.
	finishedAt := rec.FinishedAt
	switch {
	case point.rollback:
		wantServing()
		if point.switched {
			wantContainers(t, app, id)
		} else {
			wantContainers(t, app, b)
		}
	default:
		s.waitStatus(app, lastID, "succeeded", deployWait)
		wantAnswer(t, app, last, lastID)
		wantContainers(t, app, lastID)
		if got := s.record(app, supersededID).Status; got != "skipped" {
			t.Fatalf("superseded push is %s, want skipped", got)
		}
	}
	// 결과는 한 번만 기록된다.
	time.Sleep(2 * time.Second)
	again := s.record(app, id)
	if again.Status != want || again.FinishedAt == nil || finishedAt == nil || !again.FinishedAt.Equal(*finishedAt) {
		t.Fatalf("settled record changed afterwards: %+v", again)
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

// wantSteadyAnswers는 장애부터 확정까지의 표본이 모두 서비스 중이던 버전의 응답인지 본다(첫 배포면 모두 404).
// 확정 뒤에는 대기하던 마지막 push(last)가 이어서 배포될 수 있으므로 그 응답도 받아들인다.
func wantSteadyAnswers(t *testing.T, samples []sample, faultAt, releasedAt, settledAt time.Time, first bool, servingSHA, last string) {
	t.Helper()
	duringFault := 0
	for _, x := range samples {
		if x.at.After(faultAt) && x.at.Before(releasedAt) {
			duringFault++
		}
		afterSettle := x.at.After(settledAt)
		switch {
		case afterSettle && x.err == nil && x.status == http.StatusOK && x.sha == last:
		case first && x.err == nil && x.status == http.StatusNotFound:
		case !first && x.err == nil && x.status == http.StatusOK && x.sha == servingSHA:
		default:
			want := "200 from " + servingSHA
			if first {
				want = "404"
			}
			t.Fatalf("request at %s (fault at %s, settled at %s): status %d, sha %q, error %v; want %s",
				x.at.Format(time.StampMilli), faultAt.Format(time.StampMilli), settledAt.Format(time.StampMilli),
				x.status, x.sha, x.err, want)
		}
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

// 기준 19: 새 버전의 전환 명령 프로세스만 죽여 결과 파일이 남지 않으면 호출이 끝났다는 근거가 없다. 기한을 기다리지 않고
// 새 컨테이너를 일시 정지해 더는 전환될 수 없게 한 뒤, 프록시의 대상이 그대로면 지우고 실패로 기록한다.
// 정지 뒤에 헬스체크가 통과해도 전환되지 않는다는 것은 agent의 abort 단위 시험이 본다.
func TestSwitchWithoutResultIsSettledByStoppingTheNewContainer(t *testing.T) {
	// 전환 호출은 시험이 죽일 때까지 끝나지 않아야 하므로 헬스체크 대기를 길게 둔다. 판정 기한(허락 + 10초 +
	// 이 값 + 2초 + 여유 10초)도 그만큼 길어서, deployWait 안에 실패로 정해지면 기한을 기다리지 않은 것이다.
	s := newSystem(t, systemOptions{deployTimeout: heldLimit.String(), drainTimeout: "2s", checkInterval: "2s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)

	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath, HealthFail: true})
	v2 := repo.commit("switch call is lost")
	id := s.push(repo, v2)
	var commandID string
	eventually(t, deployWait, "the switch call to start", func() bool {
		switches := s.sent(id, "switch")
		if len(switches) != 1 || !switches[0].granted() {
			return false
		}
		commandID = switches[0].ID
		return true
	})
	sampleControl(t, deploy.ContainerName(app, id), appPort, "checked")
	docker(t, "exec", proxyContainer, "sh", "-c", killDeployScript, "sh", commandID, app)

	rec := s.waitStatus(app, id, "failed", deployWait)
	if rec.Failure == nil || rec.Failure.Stage != "switch" {
		t.Fatalf("failure = %+v, want stage switch", rec.Failure)
	}
	wantContainers(t, app, a)
	wantAnswer(t, app, v1, a)

	// 다음 작업은 바로 실행된다.
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	v3 := repo.commit("healthy again")
	c := s.deployed(app, repo, v3)
	wantAnswer(t, app, v3, c)
	wantContainers(t, app, c)
}
