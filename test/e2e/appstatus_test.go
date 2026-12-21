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

func checkAppStatus(t *testing.T, s *system, repo *gitRepo, head *atomic.Value, session, app, first string, push func(string) int64, wait func(int64, string, string) record) {
	t.Helper()
	request := func(method, path string, want int) statusResponse {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, s.serverURL+"/api/apps/"+app+path, nil)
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
		var out statusResponse
		if err := json.Unmarshal(raw, &out); err != nil || res.StatusCode != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, res.StatusCode, raw, want)
		}
		return out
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
	repo.write("Dockerfile", "FROM scratch\nCOPY does-not-exist /x\n")
	bad := repo.commit("broken build")
	head.Store(bad)
	wait(push(bad), "failed", first)
	failed := check(first, bad, "push", "failed", "build_failed")
	if !strings.Contains(failed.Last.Reason.Detail.Output, "does-not-exist") {
		t.Fatal("missing build error output")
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
	check(next, next, "push", "succeeded", "")
}
