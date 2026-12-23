//go:build e2e

package e2e

import (
	"net/http"
	"syscall"
	"testing"
	"time"
)

// 기준 23: 작업 중인 서버에 종료 신호를 보내면 그 서버는 새 작업을 가져가지 않는다. 한도 안에 끝나면 그 작업의
// 실제 결과(성공 또는 실패)를 기록한 뒤 종료하고, 한도를 넘기면 확인 중으로 두고 종료한다(그 뒤는 18·19와 같다).
// 확인 중인 작업만 있는 서버는 기다리지 않고 종료한다.
func TestShutdownFinishesOrHandsOver(t *testing.T) {
	s := newSystem(t, systemOptions{grace: heldLimit.String(), checkInterval: "60s", deployTimeout: "10s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	srv := s.servers[0]
	// restart는 멈춘 서버를 다시 띄운다. 에이전트는 그대로 중계기를 거쳐 다시 연결한다.
	restart := func(grace string) {
		t.Helper()
		s.opts.grace = grace
		s.starts++
		s.restartServer(srv, "server-restarted-"+string(rune('a'+s.starts)))
	}

	// startShutdown은 전환을 붙잡은 동안 종료 신호를 보낸다. 토큰 API에서 진행 중인 배포를 조회할 수 있다.
	switchHeld := func(id int64) {
		t.Helper()
		eventually(t, deployWait, "the switch command to reach the agent", func() bool {
			switches := s.sent(id, "switch")
			return len(switches) == 1 && switches[0].Granted == nil
		})
	}
	startShutdown := func(id int64) {
		t.Helper()
		srv.proc.signal(syscall.SIGTERM)
		if got := s.record(app, id).Status; got != "running" {
			t.Fatalf("deployment during shutdown = %s, want running", got)
		}
	}

	// 1. 빌드를 기다리는 작업: 한도를 기다리지 않고 넘긴다. 다시 켠 서버가 같은 빌드로 끝낸다.
	s.hold("build")
	v2 := repo.commit("second")
	built := s.push(repo, v2)
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(built) })
	srv.proc.signal(syscall.SIGTERM)
	srv.proc.waitExit(t, 10*time.Second)
	if got := s.storedStatus(app, built); got != "running" {
		t.Fatalf("the deployment handed off is %s, want running", got)
	}
	wantAnswer(t, app, v1, a)
	restart(heldLimit.String())
	s.release("build")
	s.waitStatus(app, built, "succeeded", deployWait)
	if n := s.commandCount(built, "build"); n != 1 {
		t.Fatalf("%d builds for the deployment handed off, want 1", n)
	}
	wantAnswer(t, app, v2, built)

	// 2. 한도 안에 전환을 끝내는 작업: 결과를 기록한 뒤 종료하고, 그 뒤에 받은 작업은 가져가지 않는다.
	s.hold("switch")
	v3 := repo.commit("third")
	running := s.push(repo, v3)
	switchHeld(running)
	startShutdown(running)
	// 종료를 기다리는 동안에도 API는 열려 있어 새 push를 접수한다. 다만 그 작업은 시작하지 않는다.
	v4 := repo.commit("fourth")
	later := s.push(repo, v4)
	s.release("switch")
	srv.proc.waitExit(t, deployWait)
	if got := s.storedStatus(app, running); got != "succeeded" {
		t.Fatalf("the deployment in progress is %s after the server exited, want succeeded", got)
	}
	if got := s.storedStatus(app, later); got != "queued" {
		t.Fatalf("the deployment received during shutdown is %s, want queued", got)
	}
	wantAnswer(t, app, v3, running)
	restart(heldLimit.String())
	s.waitStatus(app, later, "succeeded", deployWait)
	wantAnswer(t, app, v4, later)

	// 3. 한도 안에 실패로 끝나는 작업: 실패를 기록한 뒤 종료한다.
	s.hold("switch")
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath, HealthFail: true})
	failing := s.push(repo, repo.commit("unhealthy"))
	switchHeld(failing)
	startShutdown(failing)
	s.release("switch")
	srv.proc.waitExit(t, deployWait)
	if got := s.storedStatus(app, failing); got != "failed" {
		t.Fatalf("the failing deployment is %s after the server exited, want failed", got)
	}
	wantAnswer(t, app, v4, later)

	// 4. 한도를 넘기는 전환: 멈추고 확인 중으로 둔 채 종료한다.
	restart("3s")
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	s.hold("switch")
	stuck := s.push(repo, repo.commit("sixth"))
	switchHeld(stuck)
	srv.proc.signal(syscall.SIGTERM)
	srv.proc.waitExit(t, deployWait)
	if got := s.storedStatus(app, stuck); got != "verifying" {
		t.Fatalf("the deployment that exceeded the limit is %s, want verifying", got)
	}
	wantAnswer(t, app, v4, later)

	// 5. 확인 중인 작업만 있는 서버: 확정을 붙잡아 둔 채 종료 신호를 보내면 기다리지 않고 종료한다.
	s.hold("observe")
	observed := s.appCommands(app, "observe")
	restart(heldLimit.String())
	eventually(t, 30*time.Second, "the server to start settling", func() bool {
		return s.appCommands(app, "observe") > observed
	})
	srv.proc.signal(syscall.SIGTERM)
	srv.proc.waitExit(t, deployWait)
	if got := s.storedStatus(app, stuck); got != "verifying" {
		t.Fatalf("the verifying deployment is %s after the server exited, want still verifying", got)
	}

	// 다시 켠 서버가 확정한다: 전환되지 않았으므로 실패다.
	restart(heldLimit.String())
	s.releaseAll()
	s.waitStatus(app, stuck, "failed", deployWait)
	wantAnswer(t, app, v4, later)
	wantContainers(t, app, later)
	if status, _ := s.api(http.MethodGet, "/apps/"+app, nil); status != http.StatusOK {
		t.Fatalf("get app answered %d", status)
	}
}
