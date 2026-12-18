//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// 전환 명령을 죽여도 프록시 안의 전환은 끝까지 진행된다. CLI만 죽으면 셸이 종료 코드 137을 결과 파일에 남기고 exec는 0으로
// 끝나므로, 0이 아닌 종료 코드가 모두 "프록시가 전환을 버렸다"는 뜻은 아니다. 셸까지 죽으면 결과 파일이 남지 않는다.
func TestProxyFactsKilledCLILeavesResultFile(t *testing.T) {
	for _, tt := range []struct {
		name     string
		killAll  bool   // 셸까지 죽인다(killDeployScript). 아니면 CLI만 죽인다(killCLIScript)
		exitCode int    // exec의 종료 코드
		rc       string // 결과 파일의 종료 코드. 비면 결과 파일이 없다
	}{
		{"CLI only", false, 0, "137"},
		{"shell and CLI", true, 137, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newProxyFacts(t)
			a := f.container("aaa", sampleConfig{})
			slow := f.container("slow", sampleConfig{HealthHeld: true})
			f.deployNow(a)

			// 헬스체크는 시험이 허용할 때까지 통과하지 않으므로, 명령을 죽이고 결과를 확인하는 동안 전환이 끝나지 않는다.
			execID, cmdID := f.startDeploy(slow, heldLimit.String(), "2s")
			sampleControl(t, slow, appPort, "checked") // 프록시가 헬스체크를 시작했으면 전환 요청을 받은 것이다
			if tt.killAll {
				docker(t, "exec", f.proxy, "sh", "-c", killDeployScript, "sh", cmdID, f.service)
			} else {
				docker(t, "exec", f.proxy, "sh", "-c", killCLIScript, "sh", f.service)
			}

			res := f.waitExecDone(execID)
			rc, out := f.result(cmdID)
			if res.ExitCode != tt.exitCode || rc != tt.rc || strings.Contains(out, "Error:") {
				t.Fatalf("exec = %+v, result file = rc %q, out %q, want exec exit code %d, rc %q and no proxy error",
					res, rc, out, tt.exitCode, tt.rc)
			}
			f.wantTarget(a) // 아직 헬스체크 대기 중이다
			sampleControl(t, slow, appPort, "ready-now")
			f.waitTarget(slow, deployWait)
			if got := requestApp(t, f.host, "/"); got.SHA != "slow" {
				t.Fatalf("app answered %+v after the switch, want sha slow", got)
			}
		})
	}
}

// 전환은 분리(detach)해 시작하므로 시작한 쪽의 Docker 연결이 끊겨도 끝까지 진행되고,
// 다른 연결에서 exec를 조회할 수 있다.
func TestProxyFactsSwitchSurvivesClosedDockerConnection(t *testing.T) {
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthDelayMS: 6000})
	f.deployNow(a)

	starter, watcher := dockerClient(t), f.cli
	f.cli = starter // 전환은 곧 닫을 연결로 시작한다
	execID, cmdID := f.startDeploy(slow, "30s", "2s")
	f.cli = watcher
	f.waitDeploying(slow)
	if err := starter.Close(); err != nil {
		t.Fatalf("close the starting docker client: %v", err)
	}

	if res := f.waitExecDone(execID); res.ExitCode != 0 {
		t.Fatalf("exec after the starting connection closed = %+v, want exit code 0", res)
	}
	if rc, out := f.result(cmdID); rc != "0" || out != "" {
		t.Fatalf("result file = rc %q, out %q, want rc 0 and no output", rc, out)
	}
	f.wantTarget(slow)
}
