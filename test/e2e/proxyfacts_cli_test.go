//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// 전환 명령을 죽여도 프록시 안의 전환은 끝까지 진행된다. CLI만 죽으면 셸이 종료 코드 137을 결과 파일에 남기고 exec는 0으로
// 끝나므로, 0이 아닌 종료 코드가 모두 "프록시가 전환을 버렸다"는 뜻은 아니다. 셸까지 죽으면 결과 파일이 남지 않는다.
func TestProxyFactsKilledCLILeavesResultFile(t *testing.T) {
	skipUnlessProxyFacts(t)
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
	skipUnlessProxyFacts(t)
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
	skipUnlessProxyFacts(t)
	const timeout = 30 * time.Second
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(a)

	execID, cmdID := f.startDeploy(slow, timeout.String(), "2s")
	sampleControl(t, slow, appPort, "checked")
	// 제한 시간(30초)보다 훨씬 먼저 CLI를 죽인다. 프록시가 판정하기 전에 CLI가 죽었다는 증거로 종료 코드 137을 요구한다.
	killOut, killErr := tryDocker("exec", f.proxy, "sh", "-c", killCLIScript, "sh", f.service)
	f.waitExecDone(execID)
	if rc, out := f.result(cmdID); killErr != nil || rc != "137" {
		t.Fatalf("kill = %v (%s), result file = rc %q, out %q, want the CLI killed before the proxy decided", killErr, killOut, rc, out)
	}

	// CLI가 죽은 뒤에도 프록시는 헬스체크를 이어 가다가 제한 시간에 멈춘다. 멈췄으면 프록시가 그 호출을 시간 초과로 끝낸 것이다.
	deployingAt, lastCheck := f.waitHealthChecksStop(slow, timeout+20*time.Second)
	if ran := lastCheck.Sub(deployingAt); ran < timeout-3*time.Second || ran > timeout+3*time.Second {
		t.Fatalf("proxy health-checked %s for %s after the deploy began, want about the %s deploy timeout", slow, ran, timeout)
	}
	f.wantTarget(a)
	// 끝난 호출은 대상이 건강해져도 다시 헬스체크하거나 전환하지 않는다.
	sampleControl(t, slow, appPort, "ready-now")
	readyAt := time.Now()
	time.Sleep(3 * time.Second) // 헬스체크 간격(1초)의 몇 배
	if _, last := f.healthChecks(slow); last.After(lastCheck) {
		t.Fatalf("proxy health-checked %s again at %s after it timed out (ready at %s)", slow, last, readyAt)
	}
	f.wantTarget(a)
	f.deployNow(slow)
	f.wantTarget(slow)
}

// healthChecks는 프록시 로그에서 이 대상의 전환이 시작된 시각과 마지막 헬스체크 시각을 읽는다(프록시의 시계).
func (f *proxyFacts) healthChecks(target string) (deployingAt, last time.Time) {
	f.t.Helper()
	logs, err := tryDocker("logs", "--since", f.started.Format(time.RFC3339Nano), f.proxy)
	if err != nil {
		f.t.Fatalf("proxy logs: %v", err)
	}
	want := fmt.Sprintf("%s:%d", target, appPort)
	for _, line := range strings.Split(logs, "\n") {
		var entry struct {
			Time    time.Time `json:"time"`
			Msg     string    `json:"msg"`
			Targets []string  `json:"targets"`
			URL     string    `json:"url"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		switch {
		case entry.Msg == "Deploying" && slices.Equal(entry.Targets, []string{want}):
			deployingAt = entry.Time
		case strings.HasPrefix(entry.Msg, "Healthcheck") && strings.Contains(entry.URL, "//"+want+"/"):
			last = entry.Time
		}
	}
	return deployingAt, last
}

// waitHealthChecksStop은 이 대상의 헬스체크 로그가 3초 동안 더 늘지 않을 때까지 기다린다.
func (f *proxyFacts) waitHealthChecksStop(target string, limit time.Duration) (deployingAt, last time.Time) {
	f.t.Helper()
	var seen time.Time
	var stableSince time.Time
	eventually(f.t, limit, "proxy to stop health-checking "+target, func() bool {
		deployingAt, last = f.healthChecks(target)
		if deployingAt.IsZero() || last.IsZero() {
			return false
		}
		if !last.Equal(seen) {
			seen, stableSince = last, time.Now()
			return false
		}
		return time.Since(stableSince) >= 3*time.Second
	})
	return deployingAt, last
}
