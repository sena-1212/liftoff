//go:build e2e

package e2e

import (
	"strings"
	"syscall"
	"testing"
	"time"
)

// 기준 20: 작업을 넘겨주기 전의 서버가 보낸 컨테이너 실행·전환·삭제 명령이 뒤늦게 도착하면, 그 사이 에이전트가
// 재시작됐더라도, 그 명령으로 인한 실행·전환·삭제가 일어나지 않는다.
//
// 명령의 전달 응답을 중계기가 붙잡고 → 그 작업의 서버를 멈춰 다른 서버가 넘겨받게 하고 → 에이전트를 재시작해
// → 새 에이전트의 첫 요청에 붙잡은 응답을 돌려준다.
func TestLateCommandsAreRefused(t *testing.T) {
	for _, kind := range []string{"start", "switch", "remove"} {
		t.Run(kind, func(t *testing.T) {
			// 점검 주기를 짧게 둔다. 삭제 명령만 남은 차례는 넘겨받은 뒤 확정할 것이 없어, 다음 점검의 조회가 넘겨받았다는 표시다.
			s := newSystem(t, systemOptions{lease: "3s", checkInterval: "2s"})
			repo := newRepo(t)
			v1 := repo.commitApp(sampleConfig{})
			app := s.registerApp(repo, appPort, appHealthPath)
			a := s.deployed(app, repo, v1)
			wantContainers(t, app, a)

			s.relay.captureNext(kind)
			v2 := repo.commit("second")
			id := s.push(repo, v2)
			eventually(t, deployWait, "the relay to capture the "+kind+" command", s.relay.hasCaptured)
			late := s.relay.capturedCommand().ID
			// 삭제 명령은 전환에 성공해 결과를 기록한 뒤에 나온다. 그때 프록시의 대상은 새 버전이다.
			wantNow := func() {
				t.Helper()
				if kind == "remove" {
					wantAnswer(t, app, v2, id)
				} else {
					wantAnswer(t, app, v1, a)
				}
			}
			wantNow()
			containersBefore := containers(t, app)

			// 확정의 조회를 붙잡아, 넘겨받은 뒤에도 컨테이너가 그대로인 동안을 본다.
			// 멈춘 서버가 쥐던 차례는 다른 서버가 넘겨받아야 풀리므로, 그 뒤에 온 조회 명령(확정이나 점검)은 넘겨받은 서버의 것이다.
			s.hold("observe")
			observed := s.appCommands(app, "observe")
			s.failOver()
			eventually(t, 30*time.Second, "the other server to take over and start settling", func() bool {
				return s.appCommands(app, "observe") > observed
			})

			// 에이전트를 재시작하고, 새 에이전트의 첫 요청에 붙잡은 응답을 돌려준다.
			s.agent.kill()
			s.relay.replayNext()
			s.agent = s.startAgent("agent-after-takeover", s.agentURL, s.token)
			// 새 에이전트가 늦은 명령의 실행을 물었고 서버가 거절했다.
			eventually(t, 30*time.Second, "the server to refuse the late command", func() bool {
				return s.relay.replayed() && s.relay.capturedCommand().refused()
			})
			time.Sleep(2 * time.Second)

			// 거절된 명령은 실행되지 않는다. 프록시의 대상과 컨테이너는 그대로다.
			if c := s.relay.capturedCommand(); c.ID != late || !c.refused() || c.Outcome == "ok" {
				t.Fatalf("late %s command = %+v after it reached the agent, want refused and not run", kind, c)
			}
			if got := containers(t, app); !sameSet(got, containersBefore) {
				t.Fatalf("containers changed after the late %s command: %v, were %v", kind, got, containersBefore)
			}
			wantNow()

			// 확인이 끝나면 넘겨받은 서버가 새 명령으로 그 배포를 끝낸다.
			s.releaseAll()
			s.waitStatus(app, id, "succeeded", deployWait)
			wantAnswer(t, app, v2, id)
			wantContainers(t, app, id)
		})
	}
}

// 실행 시작을 허락받은 직후 에이전트가 멈췄다가 허락 제한 시간 뒤에 다시 돌면 그 명령을 실행하지 않는다.
// 중단 때문에 시작하지 못한 것이므로 다시 시도해 성공한다.
func TestGrantExpiresWhileAgentIsStopped(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "60s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	s.deployed(app, repo, v1)

	// 배포 뒤의 이미지 정리도 같은 지점을 지나므로, 정리가 끝난 뒤에 붙잡는다.
	eventually(t, deployWait, "the image prune of the first deployment", func() bool {
		prunes := s.appSent(app, "prune")
		return len(prunes) == 1 && prunes[0].answered()
	})
	// 허락을 받은 직후에 붙잡는다. 빌드도 허락을 받지만 빌드의 시험 지점(build)은 허락 안의 granted 지점과 다르고,
	// 허락받은 빌드는 제한 시간 뒤에도 시작하므로, 이 지점에서 처음 붙잡히는 것은 컨테이너 실행이다.
	s.hold("granted")
	v2 := repo.commit("second")
	id := s.push(repo, v2)
	eventually(t, deployWait, "the start command to be granted", func() bool {
		starts := s.sent(id, "start")
		return len(starts) == 1 && starts[0].granted()
	})
	s.agent.signal(syscall.SIGSTOP)
	s.release("granted")
	time.Sleep(6 * time.Second) // 에이전트의 허락 제한 시간(5초)보다 길다
	s.agent.signal(syscall.SIGCONT)

	s.waitStatus(app, id, "succeeded", deployWait)
	starts := s.sent(id, "start")
	if len(starts) != 2 || starts[0].Outcome != "failed" || !strings.Contains(starts[0].Reason, "not started") || starts[1].Outcome != "ok" {
		t.Fatalf("start commands = %+v, want the first one not started and the second one ok", starts)
	}
	if n := s.commandCount(id, "switch"); n != 1 {
		t.Fatalf("%d switch commands were created, want 1", n)
	}
	wantAnswer(t, app, v2, id)
	wantContainers(t, app, id)
}
