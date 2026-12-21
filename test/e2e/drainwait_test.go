//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 기준 7·19: 새 버전이 대상이 된 뒤 드레인을 기다리는 전환 명령 프로세스만 죽이면, 전환은 일어났지만 드레인이 끝났다는
// 근거가 남지 않는다. 기한을 기다리지 않고 성공으로 기록하고, 이전 컨테이너는 드레인 유예 뒤의 점검이 지운다.
// 성공으로 기록된 뒤에도 이전 컨테이너가 긴 요청을 끝까지 응답하는지 먼저 보고, 그 뒤에 지워지는지 본다.
// 유예 길이 자체는 queue·deploy 단위 시험이 본다.
func TestSwitchWithoutResultKeepsPreviousContainerUntilDrained(t *testing.T) {
	// 드레인 시간은 시험이 전환을 확인하고 호출을 죽이는 동안 끝나지 않게 길게 둔다. 이전 컨테이너는 그 뒤에 지워진다.
	const drain = time.Minute
	s := newSystem(t, systemOptions{deployTimeout: heldLimit.String(), drainTimeout: drain.String(), checkInterval: "2s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	// 종료 대기를 짧게 두어, 이전 컨테이너를 멈췄다면 아래에서 긴 요청을 끝내기 전에 컨테이너가 사라지게 한다.
	// (샘플 앱은 종료 신호를 무시하므로 멈추면 종료 대기 뒤에 강제로 끝난다.)
	const stopTimeout = time.Second
	app := s.registerAppWith(repo, map[string]any{"stop_timeout_seconds": int(stopTimeout.Seconds())})
	oldID := s.deployed(app, repo, v1)

	// 이전 버전에 긴 요청을 걸어 두어, 전환 뒤에도 프록시가 드레인 시간 동안 호출을 돌려주지 않게 한다.
	// 시험이 finish-slow로 끝낼 때까지 응답 본문은 오지 않는다.
	slow := holdSlowRequest(t, proxyURL, app+".localhost")

	v2 := repo.commit("next version")
	id := s.push(repo, v2)
	eventuallyAnswers(t, app, v2, id)
	// 새 버전이 응답하므로 전환 명령은 이미 에이전트에 갔다.
	switches := s.sent(id, "switch")
	if len(switches) != 1 {
		t.Fatalf("%d switch commands, want 1", len(switches))
	}
	commandID := switches[0].ID
	// 호출은 드레인을 기다리는 중이다.
	docker(t, "exec", proxyContainer, "sh", "-c", killDeployScript, "sh", commandID, app)

	// 기한을 기다리지 않고 성공으로 기록되고, 이전 컨테이너는 드레인 유예(드레인 시간 + 여유 10초) 뒤에 지워진다.
	s.waitStatus(app, id, "succeeded", deployWait)
	wantAnswer(t, app, v2, id)
	// 성공으로 기록된 뒤에도 이전 컨테이너는 살아 있어, 받았던 긴 요청을 끝까지 응답한다. 종료 대기보다 길게 기다려
	// 그 사이 이전 컨테이너를 멈췄다면 요청이 끊기게 한다. 드레인 시간(1분)은 그보다 충분히 길다.
	time.Sleep(stopTimeout + 2*time.Second)
	previous := deploy.ContainerName(app, oldID)
	if got := containers(t, app); !slices.Contains(got, previous) {
		t.Fatalf("previous container %s was removed before the drain ended (containers %v)", previous, got)
	}
	sampleControl(t, previous, appPort, "finish-slow")
	var body map[string]string
	if err := json.NewDecoder(slow.Body).Decode(&body); err != nil || body["end"] != "done" || body["sha"] != v1 {
		t.Fatalf("long request on the previous version: body %v, error %v, want a complete answer from %s", body, err, v1)
	}
	eventually(t, drain+deployWait, "the previous container to be removed after the drain grace", func() bool {
		return slices.Equal(containers(t, app), []string{deploy.ContainerName(app, id)})
	})
	wantAnswer(t, app, v2, id)
}

// /slow는 헤더를 즉시 내보낸다. 헤더를 받으면 이전 대상에 요청이 도착했다.
func holdSlowRequest(t *testing.T, base, host string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(testContext(t), http.MethodGet, base+"/slow?hold", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("slow request: %s", resp.Status)
	}
	return resp
}
