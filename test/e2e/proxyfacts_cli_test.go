//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

// CLI만 죽으면 셸이 종료 코드 137을 결과 파일에 남기고 exec는 0으로 끝나지만, 프록시 안의 전환은 끝까지 진행된다.
// 그래서 0이 아닌 종료 코드가 모두 "프록시가 전환을 버렸다"는 뜻은 아니다.
func TestProxyFactsKilledCLILeavesResultFile(t *testing.T) {
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(a)

	// 헬스체크는 시험이 허용할 때까지 통과하지 않으므로, CLI를 죽이고 결과를 확인하는 동안 전환이 끝나지 않는다.
	execID, cmdID := f.startDeploy(slow, heldLimit.String(), "2s")
	sampleControl(t, slow, appPort, "checked") // 프록시가 헬스체크를 시작했으면 전환 요청을 받은 것이다
	docker(t, "exec", f.proxy, "sh", "-c", killCLIScript, "sh", f.service)

	res := f.waitExecDone(execID)
	rc, out := f.result(cmdID)
	if res.ExitCode != 0 || rc != "137" || strings.Contains(out, "Error:") {
		t.Fatalf("exec = %+v, result file = rc %q, out %q, want exec exit code 0, rc 137 and no proxy error", res, rc, out)
	}
	f.wantTarget(a) // 아직 헬스체크 대기 중이다
	sampleControl(t, slow, appPort, "ready-now")
	f.waitTarget(slow, deployWait)
	if got := requestApp(t, f.host, "/"); got.SHA != "slow" {
		t.Fatalf("app answered %+v after the switch, want sha slow", got)
	}
}

// 프록시는 deploy-timeout을 자기 안에서 센다. CLI와 셸이 죽은 뒤에도, 새 대상이 같은 시점에 정상이 될 때
// 그보다 긴 제한 시간이면 전환하고, 짧은 제한 시간이면 전환을 버려 새 대상이 나중에 정상이 되어도 전환하지 않는다.
func TestProxyFactsDeployTimeoutSurvivesKilledCLI(t *testing.T) {
	// 프록시가 요청을 받은 것을 본 뒤 새 대상 컨테이너를 띄우기까지의 시간. 컨테이너가 없는 동안은
	// 이름이 풀리지 않아 헬스체크가 실패하고, 띄우면 다음 헬스체크(1초 간격)에서 통과한다.
	const healthyAfter = 4 * time.Second
	tests := []struct {
		name          string
		deployTimeout time.Duration
		wantSwitch    bool
	}{
		{"timeout before the target is healthy", 3 * time.Second, false},
		{"timeout after the target is healthy", 30 * time.Second, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newProxyFacts(t)
			a := f.container("aaa", sampleConfig{})
			lateImage := sampleImage(t, "late", sampleConfig{})
			late := uniqueName(f.service + "-late")
			f.deployNow(a)

			execID, cmdID := f.startDeploy(late, tt.deployTimeout.String(), "2s")
			f.waitDeploying(late)
			// 로그를 본 시각은 프록시가 요청을 받은 시각보다 늦다. 그래서 짧은 제한 시간은 새 대상이 생기기 전에
			// 반드시 지나고, 긴 제한 시간 쪽은 컨테이너 시작과 다음 헬스체크까지(약 1초)를 더해 전환된다.
			seen := time.Now()
			docker(t, "exec", f.proxy, "sh", "-c", killDeployScript, "sh", cmdID, f.service)
			if res := f.waitExecDone(execID); res.ExitCode != 137 {
				t.Fatalf("exec after kill = %+v, want exit code 137", res)
			}
			if rc, _ := f.result(cmdID); rc != "" {
				t.Fatalf("result file exists (rc %q) although the shell was killed", rc)
			}

			time.Sleep(time.Until(seen.Add(healthyAfter)))
			runContainer(t, late, lateImage)
			if tt.wantSwitch {
				f.waitTarget(late, tt.deployTimeout)
				return
			}
			time.Sleep(4 * time.Second) // 헬스체크가 몇 번 통과할 시간
			f.wantTarget(a)
			// 새 대상이 실제로 정상이 됐는지 확인한다: 이제 전환하면 바로 성공한다.
			f.deployNow(late)
			f.wantTarget(late)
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
