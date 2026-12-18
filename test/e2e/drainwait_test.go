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
// 근거가 남지 않는다. 바로 성공으로 기록하고, 드레인 중일 수 있는 이전 컨테이너는 드레인 시간이 지난 뒤에 지운다.
func TestSwitchWithoutResultKeepsPreviousContainerUntilDrained(t *testing.T) {
	const drain = 6 * time.Second
	s := newSystem(t, systemOptions{deployTimeout: heldLimit.String(), drainTimeout: drain.String(), checkInterval: "2s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)

	// 이전 버전에 긴 요청을 걸어 두어, 전환 뒤에도 프록시가 드레인 시간 동안 호출을 돌려주지 않게 한다.
	// 드레인 시간이 지나면 끊기므로 응답과 오류는 보지 않는다.
	holdSlowRequest(t, proxyURL, app+".localhost")

	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath, HealthHeld: true})
	v2 := repo.commit("next version")
	id := s.push(repo, v2)
	newContainer := deploy.ContainerName(app, id)
	// 프록시가 새 컨테이너의 헬스체크를 시작했으면 전환 호출이 도는 중이다. 호출을 멈춰 두면 드레인이 언제 끝나든
	// 결과를 남기지 못하므로, 그 뒤 시험이 늦어져도 결과 없이 죽은 호출이 된다.
	sampleControl(t, newContainer, appPort, "checked")
	var commandID string
	if err := s.st.Pool().QueryRow(testContext(t),
		`SELECT id::text FROM commands WHERE deployment_id = $1 AND kind = 'switch'`, id).Scan(&commandID); err != nil {
		t.Fatal(err)
	}
	docker(t, "exec", proxyContainer, "sh", "-c", stopDeployScript, "sh", commandID, app)
	sampleControl(t, newContainer, appPort, "ready-now")
	eventuallyAnswers(t, app, v2, id)
	docker(t, "exec", proxyContainer, "sh", "-c", killDeployScript, "sh", commandID, app)

	// 기한을 기다리지 않고 성공으로 기록된다.
	rec := s.waitStatus(app, id, "succeeded", deployWait)
	if rec.FinishedAt == nil {
		t.Fatalf("succeeded deployment has no finished time: %+v", rec)
	}

	// 이전 컨테이너는 기록한 때부터 드레인 시간이 지나기 전에는 남아 있고, 그 뒤의 점검이 지운다.
	// 시험이 늦게 본 목록은 드레인 시간 뒤의 것일 수 있으므로, 드레인 시간 안에 보기 시작한 목록만 남아 있는지 본다.
	keepUntil := rec.FinishedAt.Add(drain)
	previous := deploy.ContainerName(app, a)
	eventually(t, deployWait, "the previous container to be removed after the drain time", func() bool {
		lookedAt := time.Now()
		got := containers(t, app)
		if lookedAt.Before(keepUntil) && !slices.Contains(got, previous) {
			t.Fatalf("containers %s after the deployment settled = %v, want the previous one kept while it may be draining",
				lookedAt.Sub(*rec.FinishedAt), got)
		}
		return slices.Equal(got, []string{newContainer})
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
