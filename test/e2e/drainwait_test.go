//go:build e2e

package e2e

import (
	"net/http"
	"testing"
	"time"
)

// 기준 7·19: 새 버전이 대상이 된 뒤 드레인을 기다리는 전환 명령 프로세스만 죽이면, 전환은 일어났지만 드레인이 끝났다는
// 근거가 남지 않는다. 바로 성공으로 기록하고, 드레인 중일 수 있는 이전 컨테이너는 드레인 시간이 지난 뒤에 지운다.
func TestSwitchWithoutResultKeepsPreviousContainerUntilDrained(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: "8s", drainTimeout: "6s", checkInterval: "2s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)

	// 이전 버전에 긴 요청을 걸어 두어, 전환 뒤에도 프록시가 드레인 시간 동안 호출을 돌려주지 않게 한다.
	// 드레인 시간보다 일부러 길게 잡아 드레인이 끝나면 끊기므로, 응답과 오류는 보지 않는다.
	holdSlowRequest(t, proxyURL, app+".localhost")

	v2 := repo.commit("next version")
	id := s.push(repo, v2)
	eventuallyAnswers(t, app, v2, id)
	var commandID string
	if err := s.st.Pool().QueryRow(testContext(t),
		`SELECT id::text FROM commands WHERE deployment_id = $1 AND kind = 'switch'`, id).Scan(&commandID); err != nil {
		t.Fatal(err)
	}
	// 호출은 드레인을 기다리는 중이다. 죽일 프로세스가 없으면(드레인이 이미 끝났으면) 이 명령이 실패한다.
	docker(t, "exec", proxyContainer, "sh", "-c", killDeployScript, "sh", commandID, app)

	// 기한을 기다리지 않고 성공으로 기록된다.
	s.waitStatus(app, id, "succeeded", 30*time.Second)
	settled := time.Now()

	// 이전 컨테이너는 드레인 시간(6초 + 여유 10초)이 지나기 전에는 남아 있고, 그 뒤의 점검이 지운다.
	time.Sleep(5 * time.Second)
	if got := containers(t, app); len(got) != 2 {
		t.Fatalf("containers %s after the deployment settled = %v, want the previous one kept while it may be draining", time.Since(settled), got)
	}
	wantContainers(t, app, a, id)
	wantContainers(t, app, id)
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
