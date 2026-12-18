//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"syscall"
	"testing"
	"time"
)

// 기준 23: 작업 중인 서버에 종료 신호를 보내면 그 서버는 새 작업을 가져가지 않는다. 한도 안에 끝나면 그 작업의
// 실제 결과(성공 또는 실패)를 기록한 뒤 종료하고, 한도를 넘기면 확인 중으로 두고 종료한다(그 뒤는 18·19와 같다).
// 확인 중인 작업만 있는 서버는 기다리지 않고 종료한다.
func TestShutdownFinishesOrHandsOver(t *testing.T) {
	s := newSystem(t, systemOptions{grace: "60s", checkInterval: "60s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	srv := s.servers[0]
	// restart는 멈춘 서버를 같은 주소에 다시 띄운다. 에이전트는 그대로 다시 연결한다.
	restart := func(grace string) {
		t.Helper()
		s.opts.grace = grace
		s.starts++
		srv.id = "server-restarted-" + string(rune('a'+s.starts))
		srv.proc, _ = s.startServerAt(srv.id, srv.addr)
	}

	// 1. 한도 안에 성공으로 끝나는 작업: 결과를 기록한 뒤 종료하고, 그 뒤에 받은 작업은 가져가지 않는다.
	s.hold("build")
	v2 := repo.commit("second")
	running := s.push(repo, v2)
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(running) })
	srv.proc.signal(syscall.SIGTERM)
	time.Sleep(time.Second)
	// 종료를 기다리는 동안에도 API는 열려 있어 새 push를 접수한다. 다만 그 작업은 시작하지 않는다.
	v3 := repo.commit("third")
	later := s.push(repo, v3)
	s.release("build")
	srv.proc.waitExit(t, 60*time.Second)
	if got := s.dbStatus(running); got != "succeeded" {
		t.Fatalf("the deployment in progress is %s after the server exited, want succeeded", got)
	}
	if got := s.dbStatus(later); got != "queued" {
		t.Fatalf("the deployment received during shutdown is %s, want queued", got)
	}
	wantAnswer(t, app, v2, running)
	restart("60s")
	s.waitStatus(app, later, "succeeded", deployWait)
	wantAnswer(t, app, v3, later)

	// 2. 한도 안에 실패로 끝나는 작업: 실패를 기록한 뒤 종료한다.
	s.hold("build")
	repo.remove("Dockerfile")
	broken := repo.commit("no Dockerfile")
	failing := s.push(repo, broken)
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(failing) })
	srv.proc.signal(syscall.SIGTERM)
	time.Sleep(time.Second)
	s.release("build")
	srv.proc.waitExit(t, 60*time.Second)
	if got := s.dbStatus(failing); got != "failed" {
		t.Fatalf("the failing deployment is %s after the server exited, want failed", got)
	}
	wantAnswer(t, app, v3, later)

	// 3. 한도를 넘기는 작업: 멈추고 확인 중으로 둔 채 종료한다.
	restart("3s")
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	v5 := repo.commit("fifth")
	s.hold("build")
	stuck := s.push(repo, v5)
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(stuck) })
	srv.proc.signal(syscall.SIGTERM)
	if took := srv.proc.waitExit(t, 30*time.Second); took < 2*time.Second {
		t.Fatalf("the server exited %s after the signal; it must wait for its work up to the limit", took)
	}
	if got := s.dbStatus(stuck); got != "verifying" {
		t.Fatalf("the deployment that exceeded the limit is %s, want verifying", got)
	}
	wantAnswer(t, app, v3, later)

	// 4. 확인 중인 작업만 있는 서버: 확정을 붙잡아 둔 채 종료 신호를 보내면 기다리지 않고 종료한다.
	s.hold("observe")
	restart("60s")
	eventually(t, 30*time.Second, "the server to start settling", func() bool {
		return slices.Contains(s.appCommandStatuses(app, "observe"), "delivered")
	})
	srv.proc.signal(syscall.SIGTERM)
	if took := srv.proc.waitExit(t, 30*time.Second); took > 15*time.Second {
		t.Fatalf("the server took %s to exit with only a verifying deployment; it must not wait for it", took)
	}
	if got := s.dbStatus(stuck); got != "verifying" {
		t.Fatalf("the verifying deployment is %s after the server exited, want still verifying", got)
	}

	// 다시 켠 서버가 확정한다: 전환되지 않았으므로 실패다.
	restart("60s")
	s.releaseAll()
	s.waitStatus(app, stuck, "failed", deployWait)
	wantAnswer(t, app, v3, later)
	wantContainers(t, app, later)
	if status, _ := s.api(http.MethodGet, "/apps/"+app, nil); status != http.StatusOK {
		t.Fatalf("get app answered %d", status)
	}
	_ = a
}
