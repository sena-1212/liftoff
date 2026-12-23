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

func TestAppStatus(t *testing.T) { testUserApp(t, userAppCase{custom: true, status: true}) }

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

type deploymentDetail struct {
	Status string `json:"status"`
	Stages []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"stages"`
	Logs struct {
		State   string `json:"state"`
		Missing bool   `json:"missing"`
	} `json:"logs"`
}

func (d deploymentDetail) stages() string {
	var out []string
	for _, s := range d.Stages {
		out = append(out, s.Name+":"+s.Status)
	}
	return strings.Join(out, " ")
}

type logPage struct {
	Chunks []struct {
		Seq   int64  `json:"seq"`
		Stage string `json:"stage"`
		Text  string `json:"text"`
	} `json:"chunks"`
	Complete bool `json:"complete"`
}

func (p logPage) text() string {
	var out []string
	for _, c := range p.Chunks {
		out = append(out, c.Text)
	}
	return strings.Join(out, "\n")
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
	// 빌드가 표식 줄을 내고 기다리다 실패한다. 끝나기 전에 그 줄이 가려진 채 로그에 보여야 한다.
	repo.write("Dockerfile", "FROM scratch\nCOPY sampleapp /sampleapp\nRUN [\"/sampleapp\", \"fail-after\", \"20\", \"does-not-exist-"+key+"-"+address+"\"]\n")
	bad := repo.commit("broken build")
	head.Store(bad)
	badID := push(bad)
	marker := "does-not-exist-[redacted]-[redacted]"
	deadline := time.Now().Add(90 * time.Second)
	for {
		var page logPage
		call("GET", fmt.Sprintf("/api/deployments/%d/logs", badID), 200, &page)
		if strings.Contains(page.text(), marker) {
			var running deploymentDetail
			call("GET", fmt.Sprintf("/api/deployments/%d", badID), 200, &running)
			if running.Status != "running" || running.stages() != "source:succeeded build:running deploy:waiting" || running.Logs.State != "stored" {
				t.Fatalf("표식이 보인 때의 배포 = %s %s %+v", running.Status, running.stages(), running.Logs)
			}
			break
		}
		if page.Complete || time.Now().After(deadline) {
			t.Fatalf("빌드가 끝나기 전에 표식 줄이 보이지 않음: %+v", page)
		}
		time.Sleep(500 * time.Millisecond)
	}
	wait(badID, "failed", first)
	failed := check(first, bad, "push", "failed", "build_failed")
	var failedDetail deploymentDetail
	call("GET", fmt.Sprintf("/api/deployments/%d", badID), 200, &failedDetail)
	if failedDetail.stages() != "source:succeeded build:failed deploy:skipped" || failedDetail.Logs.State != "stored" || failedDetail.Logs.Missing {
		t.Fatalf("실패 뒤 단계 = %s %+v", failedDetail.stages(), failedDetail.Logs)
	}
	// 결과 보고가 마지막 로그 조각보다 먼저 도착할 수 있어 끝 표시까지 기다린다.
	var failedLog logPage
	for logDeadline := time.Now().Add(time.Minute); ; time.Sleep(500 * time.Millisecond) {
		failedLog = logPage{}
		call("GET", fmt.Sprintf("/api/deployments/%d/logs", badID), 200, &failedLog)
		if failedLog.Complete || time.Now().After(logDeadline) {
			break
		}
	}
	if !failedLog.Complete || !strings.Contains(failedLog.text(), marker) || !strings.Contains(failedLog.text(), "failing after the wait") ||
		!strings.HasPrefix(failedLog.text(), "==> fetch repository\n") ||
		failedLog.Chunks[0].Stage != "source" || failedLog.Chunks[len(failedLog.Chunks)-1].Stage != "build" {
		t.Fatalf("실패 뒤 로그 = %+v", failedLog)
	}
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
	var succeeded deploymentDetail
	call("GET", fmt.Sprintf("/api/deployments/%d", success.Last.ID), 200, &succeeded)
	if succeeded.stages() != "source:succeeded build:succeeded deploy:succeeded" || succeeded.Logs.State != "stored" {
		t.Fatalf("성공한 배포의 단계 = %s %+v", succeeded.stages(), succeeded.Logs)
	}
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
