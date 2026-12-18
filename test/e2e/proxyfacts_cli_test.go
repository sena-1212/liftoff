//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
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
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(a)

	starter, watcher := dockerClient(t), f.cli
	f.cli = starter // 전환은 곧 닫을 연결로 시작한다
	execID, cmdID := f.startDeploy(slow, heldLimit.String(), "2s")
	f.cli = watcher
	f.waitDeploying(slow)
	if err := starter.Close(); err != nil {
		t.Fatalf("close the starting docker client: %v", err)
	}

	if !f.inspectExec(execID).Running {
		t.Fatal("deploy finished before the health check was released")
	}
	sampleControl(t, slow, appPort, "ready-now")
	if res := f.waitExecDone(execID); res.ExitCode != 0 {
		t.Fatalf("exec after the starting connection closed = %+v, want exit code 0", res)
	}
	if rc, out := f.result(cmdID); rc != "0" || out != "" {
		t.Fatalf("result file = rc %q, out %q, want rc 0 and no output", rc, out)
	}
	f.wantTarget(slow)
}

// CLI가 없어도 프록시가 배포 제한 시간을 적용한다. 제한 시간이 지난 뒤 건강해져도 새 명령 없이는 전환되지 않는다.
func TestProxyFactsDeployTimeoutSurvivesKilledCLI(t *testing.T) {
	const timeout = 30 * time.Second
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(a)

	execID, cmdID := f.startDeploy(slow, timeout.String(), "2s")
	sampleControl(t, slow, appPort, "checked")
	// kill이 늦으면 CLI가 이미 프록시의 시간 초과를 받아 끝났을 수도 있다.
	killOut, killErr := tryDocker("exec", f.proxy, "sh", "-c", killCLIScript, "sh", f.service)
	f.waitExecDone(execID)
	rc, out := f.result(cmdID)
	killed := killErr == nil && rc == "137"
	expired := rc == "1" && strings.Contains(out, "target failed to become healthy")
	if !killed && !expired {
		t.Fatalf("kill = %v (%s), result file = rc %q, out %q, want killed CLI or deploy timeout", killErr, killOut, rc, out)
	}

	if expired {
		t.Log("proxy already reported the timeout before the CLI could be killed")
	}
	time.Sleep(timeout + 10*time.Second)
	f.wantTarget(a)
	sampleControl(t, slow, appPort, "ready-now")
	time.Sleep(5 * time.Second) // 전환이 남아 있다면 헬스체크가 여러 번 통과할 시간
	f.wantTarget(a)
	f.deployNow(slow)
	f.wantTarget(slow)
}
