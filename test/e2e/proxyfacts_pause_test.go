//go:build e2e

package e2e

import (
	"testing"
	"time"
)

// 헬스체크를 기다리는 대상을 일시 정지하면, 헬스체크가 통과할 시간이 지나도 프록시는 그 대상으로 전환하지 않는다.
// 정지된 컨테이너는 풀지 않고 바로 지울 수 있고, 지운 뒤에도 이전 대상이 그대로 응답한다.
func TestProxyFactsPausedTargetIsNotInstalled(t *testing.T) {
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(a)

	execID, cmdID := f.startDeploy(slow, "15s", "2s")
	sampleControl(t, slow, appPort, "checked")
	docker(t, "pause", slow)
	// 정지하지 않았다면 다음 헬스체크에서 통과한다.
	docker(t, "cp", "testdata/sampleapp/Dockerfile", slow+":/ready-now")
	time.Sleep(8 * time.Second)
	f.wantTarget(a)

	docker(t, "rm", "-f", slow)
	f.waitExecDone(execID)
	if rc, out := f.result(cmdID); rc == "" || rc == "0" {
		t.Fatalf("result of the deploy to a removed target = rc %q, out %q, want a failure", rc, out)
	}
	f.wantTarget(a)
	if got := requestApp(t, f.host, "/"); got.SHA != "aaa" {
		t.Fatalf("app answered %+v, want sha aaa", got)
	}
}

// 프록시의 현재 대상을 일시 정지했다가 풀면 대상은 그대로이고 다시 응답한다.
func TestProxyFactsPausedCurrentTargetAnswersAfterUnpause(t *testing.T) {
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
