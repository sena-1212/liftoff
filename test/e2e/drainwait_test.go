//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 기준 7·19: 새 버전이 대상이 된 뒤 드레인을 기다리는 전환 명령 프로세스만 죽이면, 전환은 일어났지만 드레인이 끝났다는
// 근거가 남지 않는다. 기한을 기다리지 않고 성공으로 기록하고, 이전 컨테이너는 드레인 유예 뒤의 점검이 지운다.
// 유예가 끝나기 전에 남아 있는지는 시험 시계로 판정하지 않는다(유예 계산은 queue·deploy 단위 시험이 본다).
func TestSwitchWithoutResultKeepsPreviousContainerUntilDrained(t *testing.T) {
	// 드레인 시간은 시험이 전환을 확인하고 호출을 죽이는 동안 끝나지 않게 길게 둔다. 이전 컨테이너는 그 뒤에 지워진다.
	const drain = time.Minute
	s := newSystem(t, systemOptions{deployTimeout: heldLimit.String(), drainTimeout: drain.String(), checkInterval: "2s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	s.deployed(app, repo, v1)

	// 이전 버전에 긴 요청을 걸어 두어, 전환 뒤에도 프록시가 드레인 시간 동안 호출을 돌려주지 않게 한다.
	// 드레인 시간이 지나면 끊기므로 응답과 오류는 보지 않는다.
	holdSlowRequest(t, proxyURL, app+".localhost")

	v2 := repo.commit("next version")
	id := s.push(repo, v2)
	eventuallyAnswers(t, app, v2, id)
	var commandID string
	if err := s.st.Pool().QueryRow(testContext(t),
		`SELECT id::text FROM commands WHERE deployment_id = $1 AND kind = 'switch'`, id).Scan(&commandID); err != nil {
		t.Fatal(err)
	}
	// 호출은 드레인을 기다리는 중이다.
	docker(t, "exec", proxyContainer, "sh", "-c", killDeployScript, "sh", commandID, app)

	// 기한을 기다리지 않고 성공으로 기록되고, 이전 컨테이너는 드레인 유예(드레인 시간 + 여유 10초) 뒤에 지워진다.
	s.waitStatus(app, id, "succeeded", deployWait)
	wantAnswer(t, app, v2, id)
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
