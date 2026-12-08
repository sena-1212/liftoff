//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 기준 24: 이력 API가 기록 ID, 커밋, 종류, 상태, 시각, 지금 서비스 중인지, 프록시 불일치 여부를 주고,
// 대기·진행 중·확인 중·성공·실패·건너뜀·취소 상태가 각각 관찰된다.
func TestHistoryShowsEveryState(t *testing.T) {
	s := newSystem(t, systemOptions{silence: "4s", checkInterval: "60s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)

	statuses, kinds := map[string]bool{}, map[string]bool{}
	see := func() {
		t.Helper()
		for _, r := range s.history(app) {
			statuses[r.Status], kinds[r.Kind] = true, true
		}
	}

	a := s.deployed(app, repo, v1)
	v2 := repo.commit("second")
	s.deployed(app, repo, v2)

	// 실패한 자동 배포와, 그것의 실패한 다시 배포.
	repo.remove("Dockerfile")
	broken := repo.commit("no Dockerfile")
	failed := s.push(repo, broken)
	s.waitStatus(app, failed, "failed", deployWait)
	status, body := s.redeploy(app, failed)
	if status != http.StatusAccepted {
		t.Fatalf("redeploy: %d %v", status, body)
	}
	s.waitStatus(app, actionID(t, body), "failed", deployWait)
	see()

	// 진행 중, 대기, 건너뜀.
	writeSampleApp(t, repo.dir, sampleConfig{Port: appPort, HealthPath: appHealthPath})
	s.hold("build")
	running := s.push(repo, repo.commit("fourth"))
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(running) })
	s.push(repo, repo.commit("fifth"))
	s.push(repo, repo.commit("sixth"))
	see()

	// 롤백 접수로 취소. 그 롤백을 컨테이너 실행 직후에 붙잡고 에이전트를 재시작해 확인 중으로 만든다.
	s.hold("started")
	rb := s.mustRollback(app, a)
	eventually(t, deployWait, "the rollback to start its container", func() bool {
		return slices.Contains(containers(t, app), deploy.ContainerName(app, rb))
	})
	see()
	s.hold("observe")
	s.restartAgent()
	eventually(t, 40*time.Second, "the rollback to be shown as verifying", func() bool {
		return s.record(app, rb).Status == "verifying"
	})
	see()
	s.releaseAll()
	s.waitStatus(app, rb, "failed", deployWait)
	see()

	for _, want := range []string{"queued", "running", "verifying", "succeeded", "failed", "skipped", "canceled"} {
		if !statuses[want] {
			t.Errorf("status %s was never shown in the history", want)
		}
	}
	for _, want := range []string{"auto", "rollback", "redeploy"} {
		if !kinds[want] {
			t.Errorf("kind %s was never shown in the history", want)
		}
	}

	// 항목마다 요구 20의 값이 있다.
	code, raw := s.api(http.MethodGet, "/apps/"+app+"/deployments", nil)
	if code != http.StatusOK {
		t.Fatalf("history: %d %v", code, raw)
	}
	if _, ok := raw["proxy_mismatch"].(bool); !ok || raw["app"] != app {
		t.Fatalf("history lacks app or proxy_mismatch: %v", raw)
	}
	items, _ := raw["deployments"].([]any)
	// 성공 2, 실패한 자동 배포와 다시 배포, push 3, 롤백.
	if len(items) != 8 {
		t.Fatalf("history has %d records, want 8", len(items))
	}
	serving := 0
	for _, item := range items {
		rec, _ := item.(map[string]any)
		for _, key := range []string{"id", "commit_sha", "kind", "status", "serving", "created_at", "started_at", "finished_at"} {
			if _, ok := rec[key]; !ok {
				t.Fatalf("record %v lacks %s", rec, key)
			}
		}
		if _, err := time.Parse(time.RFC3339Nano, rec["created_at"].(string)); err != nil {
			t.Fatalf("created_at of %v: %v", rec, err)
		}
		if rec["serving"] == true {
			serving++
			if rec["status"] != "succeeded" {
				t.Fatalf("serving record is %v", rec["status"])
			}
		}
		if rec["status"] == "failed" {
			failure, _ := rec["failure"].(map[string]any)
			if failure["stage"] == "" || failure["stage"] == nil || failure["reason"] == "" || failure["reason"] == nil {
				t.Fatalf("failed record %v has no stage and reason", rec)
			}
		}
		for _, status := range []string{"succeeded", "failed", "skipped", "canceled"} {
			if rec["status"] == status && rec["finished_at"] == nil {
				t.Fatalf("finished record %v has no finished_at", rec)
			}
		}
	}
	if serving != 1 {
		t.Fatalf("%d records are marked as serving, want 1", serving)
	}
}
