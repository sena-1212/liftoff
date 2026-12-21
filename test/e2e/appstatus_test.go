//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAppStatus(t *testing.T) { testUserApp(t, true, true) }

type statusResponse struct {
	ID           int64  `json:"id"`
	DeploymentID int64  `json:"deployment_id"`
	ServiceState string `json:"service_state"`
	Serving      struct {
		SHA     string    `json:"commit_sha"`
		Message string    `json:"commit_message"`
		Started time.Time `json:"started_at"`
	} `json:"serving_version"`
	Last struct {
		ID           int64      `json:"id"`
		Trigger      string     `json:"trigger"`
		Status       string     `json:"status"`
		SHA          string     `json:"commit_sha"`
		Message      string     `json:"commit_message"`
		Redeployable bool       `json:"redeployable"`
		FinishedAt   *time.Time `json:"finished_at"`
		Reason       struct {
			Code   string `json:"code"`
			Detail struct {
				Output string `json:"output"`
				Port   int    `json:"port"`
				Path   string `json:"path"`
			} `json:"detail"`
		} `json:"reason"`
	} `json:"last_deployment"`
	Usage struct {
		Used int `json:"used_minutes"`
	} `json:"usage"`
}

type historyDeployment struct {
	ID      int64  `json:"id"`
	Serving bool   `json:"serving"`
	Latest  bool   `json:"latest"`
	Status  string `json:"status"`
	Reason  struct {
		Code   string `json:"code"`
		Detail struct {
			Output string `json:"output"`
		} `json:"detail"`
	} `json:"reason"`
	ServingVersion struct {
		SHA string `json:"commit_sha"`
	} `json:"serving_version"`
}

func checkAppStatus(t *testing.T, s *system, repo *gitRepo, head *atomic.Value, session, app, first string, push func(string) int64, wait func(int64, string, string) record) {
	t.Helper()
	const key = "AKIAIOSFODNN7EXAMPLE"
	const address = "10.0.3.7"
	call := func(method, path string, want int, out any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, s.serverURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: "liftoff_session", Value: session})
		res, err := appClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), key) || strings.Contains(string(raw), address) || strings.Contains(string(raw), "failure_reason") {
			t.Fatalf("%s 응답에 가리지 않은 값이 있음", path)
		}
		if err := json.Unmarshal(raw, out); err != nil || res.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, res.StatusCode, raw, want)
		}
	}
	request := func(method, path string, want int) statusResponse {
		t.Helper()
		var out statusResponse
		call(method, "/api/apps/"+app+path, want, &out)
		return out
	}
	history := func() []historyDeployment {
		t.Helper()
		var page struct {
			Deployments []historyDeployment `json:"deployments"`
		}
		call("GET", "/api/deployments", 200, &page)
		return page.Deployments
	}
	check := func(serving, sha, trigger, status, reason string) statusResponse {
		t.Helper()
		got := request("GET", "", 200)
		if got.ServiceState != "serving" || got.Serving.SHA != serving || got.Serving.Message != "title "+serving || got.Serving.Started.IsZero() ||
			got.Last.Trigger != trigger || got.Last.SHA != sha || got.Last.Message != "title "+sha || got.Last.Status != status || got.Last.Reason.Code != reason || !got.Last.Redeployable || got.Last.FinishedAt == nil {
			t.Fatalf("app status = %+v, want serving %s and %s %s %s %s", got, serving, sha, trigger, status, reason)
		}
		return got
	}
	initial := check(first, first, "app_create", "succeeded", "")
	latest := fmt.Sprintf("/deployments?id=%d", initial.ID)
	redeploy := func(id int64) int64 {
		return request("POST", fmt.Sprintf("/deployments/%d/redeploy?id=%d", id, initial.ID), 202).DeploymentID
	}
	repo.write("Dockerfile", "FROM scratch\nCOPY does-not-exist-"+key+"-"+address+" /x\n")
	bad := repo.commit("broken build")
	head.Store(bad)
	wait(push(bad), "failed", first)
	failed := check(first, bad, "push", "failed", "build_failed")
	if !strings.Contains(failed.Last.Reason.Detail.Output, "does-not-exist") {
		t.Fatal("missing build error output")
	}
	page := history()
	if len(page) < 2 || page[0].ID != failed.Last.ID || page[0].Reason.Code != "build_failed" || page[0].Reason.Detail.Output != "" || page[0].Serving || page[1].ID != initial.Last.ID || !page[1].Serving {
		t.Fatalf("실패 직후 배포 이력 = %+v", page)
	}
	var detail historyDeployment
	call("GET", fmt.Sprintf("/api/deployments/%d", failed.Last.ID), 200, &detail)
	if detail.ID != failed.Last.ID || !detail.Latest || detail.Status != "failed" || detail.Reason.Code != "build_failed" || detail.ServingVersion.SHA != first || detail.Reason.Detail.Output != failed.Last.Reason.Detail.Output || !strings.Contains(detail.Reason.Detail.Output, "does-not-exist-[redacted]-[redacted]") {
		t.Fatalf("실패 상세 = %+v", detail)
	}
	unhealthy := repo.commitApp(sampleConfig{HealthFail: true})
	head.Store(unhealthy)
	wait(redeploy(failed.Last.ID), "failed", first)
	check(first, bad, "redeploy", "failed", "build_failed")
	wait(request("POST", latest, 202).DeploymentID, "failed", first)
	health := check(first, unhealthy, "deploy_latest", "failed", "health_failed")
	if health.Last.Reason.Detail.Port != 8123 || health.Last.Reason.Detail.Path != "/healthz" {
		t.Fatal(health.Last.Reason)
	}
	fixed := repo.commitApp(sampleConfig{Redirect: true})
	head.Store(fixed)
	wait(request("POST", latest, 202).DeploymentID, "succeeded", fixed)
	before := check(fixed, fixed, "deploy_latest", "succeeded", "")
	wait(request("POST", latest, 202).DeploymentID, "skipped", fixed)
	skipped := check(fixed, fixed, "deploy_latest", "skipped", "already_serving")
	if skipped.Usage.Used != before.Usage.Used || before.Usage.Used < 5 {
		t.Fatal("unexpected usage", before.Usage, skipped.Usage)
	}
	id := redeploy(skipped.Last.ID)
	wait(id, "succeeded", fixed)
	check(fixed, fixed, "redeploy", "succeeded", "")
	if got := requestApp(t, app+".localhost", "/version"); got.Deployment != fmt.Sprint(id) {
		t.Fatalf("redeployment did not serve: %+v", got)
	}
	next := repo.commit("automatic")
	head.Store(next)
	wait(push(next), "succeeded", next)
	success := check(next, next, "push", "succeeded", "")
	page = history()
	if len(page) == 0 || page[0].ID != success.Last.ID || page[0].Status != "succeeded" || !page[0].Serving {
		t.Fatalf("수정 후 배포 이력 = %+v", page)
	}
	for _, d := range page[1:] {
		if d.Serving {
			t.Fatalf("이전 배포에 서비스 중 표시 = %+v", d)
		}
	}
}
