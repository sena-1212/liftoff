//go:build e2e

package e2e

import (
	"testing"
	"time"
)

// 헬스체크를 기다리는 대상을 일시 정지하면, 헬스체크가 통과할 수 있게 돼도 프록시는 그 대상으로 전환하지 않는다.
// 정지된 컨테이너는 풀지 않고 바로 지울 수 있고, 지운 뒤에도 이전 대상이 그대로 응답한다.
func TestProxyFactsPausedTargetIsNotInstalled(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(a)

	// 헬스체크 대기를 길게 두어, 아래 확인 동안 전환이 제한 시간으로 끝나지 않고 진행 중이게 한다.
	execID, cmdID := f.startDeploy(slow, heldLimit.String(), "2s")
	sampleControl(t, slow, appPort, "checked")
	docker(t, "pause", slow)
	// 정지하지 않았다면 다음 헬스체크(1초 간격)에서 통과한다.
	docker(t, "cp", "testdata/sampleapp/Dockerfile", slow+":/ready-now")
	time.Sleep(8 * time.Second)
	f.wantTarget(a)
	// 전환이 실패나 제한 시간으로 끝난 것이 아니라 아직 진행 중이어야 정지의 효과를 본 것이다.
	if res := f.inspectExec(execID); !res.Running {
		t.Fatalf("exec = %+v, want the switch still waiting for the paused target", res)
	}
	if rc, out := f.result(cmdID); rc != "" {
		t.Fatalf("result file = rc %q, out %q while the switch should still be waiting", rc, out)
	}

	// 정지된 컨테이너를 풀지 않고 지운다. 지운 대상의 헬스체크는 제한 시간까지 실패하므로 시험이 전환 명령을 끝낸다.
	docker(t, "rm", "-f", slow)
	docker(t, "exec", f.proxy, "sh", "-c", killDeployScript, "sh", cmdID, f.service)
	f.waitExecDone(execID)
	f.wantTarget(a)
	if got := requestApp(t, f.host, "/"); got.SHA != "aaa" {
		t.Fatalf("app answered %+v, want sha aaa", got)
	}
}

// 프록시의 현재 대상을 일시 정지했다가 풀면 대상은 그대로이고 다시 응답한다.
func TestProxyFactsPausedCurrentTargetAnswersAfterUnpause(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	f.deployNow(a)

	docker(t, "pause", a)
	time.Sleep(2 * time.Second)
	f.wantTarget(a)
	docker(t, "unpause", a)
	if got := requestApp(t, f.host, "/"); got.SHA != "aaa" {
		t.Fatalf("app answered %+v after unpause, want sha aaa", got)
	}
	f.wantTarget(a)
}
