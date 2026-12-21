//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// registerAppWith는 registerApp과 같되 요청 본문에 필드를 더한다.
func (s *system) registerAppWith(repo *gitRepo, extra map[string]any) string {
	s.t.Helper()
	name := uniqueName("e2e")
	body := map[string]any{"name": name, "repo_url": repo.dir, "branch": "main", "port": appPort, "health_path": appHealthPath}
	for k, v := range extra {
		body[k] = v
	}
	status, resp := s.api(http.MethodPost, "/apps", body)
	if status != http.StatusCreated {
		s.t.Fatalf("register app: %d %v", status, resp)
	}
	s.apps = append(s.apps, name)
	return name
}

// 헬스체크에 늦게 응답하는 앱은 기본 대기(에이전트의 설정, 여기서는 4초)에서는 배포가 실패하고 기존 버전이 계속 응답한다.
// 앱의 대기를 늘리면(등록된 앱을 수정한다) 같은 커밋이 성공한다.
func TestAppDeployTimeoutIsPerApp(t *testing.T) {
	s := newSystem(t, systemOptions{deployTimeout: "4s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"
	s.waitStatus(app, s.push(repo, v1), "succeeded", 90*time.Second)

	// 첫 시도에서는 헬스체크를 끝까지 통과시키지 않는다.
	v2 := repo.commitApp(sampleConfig{HealthHeld: true})
	failed := s.push(repo, v2)
	rec := s.waitStatus(app, failed, "failed", 90*time.Second)
	if rec.Failure == nil || rec.Failure.Stage != "switch" || !strings.Contains(rec.Failure.Reason, "healthy") {
		t.Fatalf("failure = %+v, want a switch failure about the health check", rec.Failure)
	}
	if got := requestApp(t, host, "/"); got.Status != http.StatusOK || got.SHA != v1 {
		t.Fatalf("app answered %+v after the failed deployment, want the previous version %s", got, v1)
	}

	// 앱의 대기를 늘린다. 바뀐 값은 다음 배포부터 쓴다.
	seconds := int(heldLimit.Seconds())
	status, body := s.api(http.MethodPatch, "/apps/"+app, map[string]any{"deploy_timeout_seconds": seconds})
	if status != http.StatusOK || body["deploy_timeout_seconds"] != float64(seconds) {
		t.Fatalf("update app: %d %v", status, body)
	}
	status, body = s.redeploy(app, failed)
	if status != http.StatusAccepted {
		t.Fatalf("redeploy: %d %v", status, body)
	}
	id := actionID(t, body)
	container := deploy.ContainerName(app, id)
	sampleControl(t, container, appPort, "checked")
	time.Sleep(10 * time.Second) // 기본 대기 4초를 충분히 넘긴 뒤에만 통과시킨다.
	if got := s.record(app, id).Status; got != "running" {
		t.Fatalf("redeploy while health is held = %s, want running", got)
	}
	sampleControl(t, container, appPort, "ready-now")
	s.waitStatus(app, id, "succeeded", 90*time.Second)
	if got := requestApp(t, host, "/"); got.Status != http.StatusOK || got.SHA != v2 {
		t.Fatalf("app answered %+v after the redeploy, want %s", got, v2)
	}
}

// exitCode는 컨테이너가 끝났을 때 Docker가 남긴 종료 코드다(die 이벤트). 컨테이너를 지운 뒤에도 since 이후의 이벤트로 읽는다.
// 시간을 재지 않고 어떻게 끝났는지로 확인한다: 종료 신호에 스스로 끝났으면 0, 종료 대기가 지나 강제로 끝났으면 137이다.
func exitCode(t *testing.T, container string, since time.Time) string {
	t.Helper()
	out := docker(t, "events", "--since", fmt.Sprint(since.Unix()), "--until", fmt.Sprint(time.Now().Add(time.Second).Unix()),
		"--filter", "type=container", "--filter", "event=die", "--filter", "container="+container,
		"--format", "{{.Actor.Attributes.exitCode}}")
	codes := strings.Fields(out)
	if len(codes) != 1 {
		t.Fatalf("die events of %s = %q, want exactly one", container, out)
	}
	return codes[0]
}

// 이전 컨테이너를 멈출 때 종료 신호 뒤에 기다리는 시간은 앱마다 정한다. 종료에 6초 걸리는 앱에서, 종료 대기를 2초로
// 정한 앱의 이전 컨테이너는 강제로 끝나고(137), 정하지 않은 앱(기본 10초)은 앱이 스스로 끝날 때까지 기다린다(0).
// 컨테이너는 그것을 만든 배포가 시작할 때 정한 값으로 멈춘다. 이전 컨테이너를 만든 뒤 앱의 값을 20초로 늘려도 그 컨테이너는
// 만들 때의 2초로 멈추고, 늘린 값은 그 뒤에 시작하는 배포가 만드는 컨테이너에 쓴다.
func TestAppStopTimeoutIsPerApp(t *testing.T) {
	s := newSystem(t, systemOptions{})
	type app struct {
		name, previous string
		repo           *gitRepo
	}
	var apps []*app
	for _, extra := range []map[string]any{{"stop_timeout_seconds": 2}, nil} {
		repo := newRepo(t)
		repo.commitApp(sampleConfig{ShutdownDelayMS: 6000})
		apps = append(apps, &app{name: s.registerAppWith(repo, extra), repo: repo})
	}
	hasty, patient := apps[0], apps[1]
	if status, body := s.api(http.MethodGet, "/apps/"+patient.name, nil); status != http.StatusOK || body["stop_timeout_seconds"] != float64(10) {
		t.Fatalf("app without a stop timeout = %d %v, want the default 10", status, body)
	}

	// 두 앱은 따로 배포하되 함께 진행한다.
	deployAll := func() {
		ids := map[*app]int64{}
		for _, a := range apps {
			ids[a] = s.push(a.repo, a.repo.git("rev-parse", "HEAD"))
		}
		for a, id := range ids {
			s.waitStatus(a.name, id, "succeeded", 90*time.Second)
		}
	}
	started := time.Now().Add(-2 * time.Second)
	deployAll()
	for _, a := range apps {
		a.previous = containers(t, a.name)[0]
		a.repo.commit("next version")
	}
	// 앱의 값을 늘린다. 이미 만든 컨테이너를 멈추는 값은 바뀌지 않는다.
	if status, body := s.api(http.MethodPatch, "/apps/"+hasty.name, map[string]any{"stop_timeout_seconds": 20}); status != http.StatusOK {
		t.Fatalf("update app: %d %v", status, body)
	}
	deployAll()

	for _, a := range apps {
		eventually(t, 60*time.Second, "the previous container of "+a.name+" to be removed", func() bool {
			return !slices.Contains(containers(t, a.name), a.previous)
		})
	}
	// 2초 대기는 6초 걸리는 종료를 기다리지 않고 강제로 끝낸다(137). 기본 대기는 앱이 스스로 끝날 때까지 기다린다(0).
	if got := exitCode(t, hasty.previous, started); got != "137" {
		t.Errorf("the previous container of the app with a 2s stop timeout exited with %s, want 137 (killed)", got)
	}
	if got := exitCode(t, patient.previous, started); got != "0" {
		t.Errorf("the previous container of the app with the default stop timeout exited with %s, want 0 (it ended by itself)", got)
	}
}

// 프록시 등록 복구는 서비스 중인 배포가 시작할 때 정한 헬스체크 대기(25초)를 쓴다. 앱의 지금 값(1초)이나 에이전트의
// 기본값(4초)을 쓰면, 복구하는 동안 그보다 오래 준비되지 않는 앱의 등록은 실패한다.
func TestProxyRepairUsesServingDeploymentTimeout(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "2s", deployTimeout: "4s", proxy: newOwnProxy(t)})
	repo := newRepo(t)
	sha := repo.commitApp(sampleConfig{HealthHeld: true})
	app := s.registerAppWith(repo, map[string]any{"deploy_timeout_seconds": 25})
	id := s.push(repo, sha)
	container := deploy.ContainerName(app, id)
	sampleControl(t, container, appPort, "checked")
	sampleControl(t, container, appPort, "ready-now")
	s.waitStatus(app, id, "succeeded", deployWait)
	status, body := s.api(http.MethodPatch, "/apps/"+app, map[string]any{"deploy_timeout_seconds": 1})
	if status != http.StatusOK {
		t.Fatalf("update app: %d %v", status, body)
	}

	// 준비 상태를 다시 닫고 프록시가 등록을 잃게 한다. 복구 등록의 헬스체크가 시작된 뒤, 1초와 4초가 모두 지나고
	// 25초 안에만 준비를 연다.
	sampleControl(t, container, appPort, "not-ready")
	s.loseApp(app)
	sampleControl(t, container, appPort, "checked")
	time.Sleep(6 * time.Second)
	sampleControl(t, container, appPort, "ready-now")
	s.eventuallyAnswers(app, sha, id)
	// 준비가 닫혀 있는 동안 시작한 첫 복구 등록이 실패하지 않고 끝났다(결과는 앱이 응답한 뒤에 올 수 있다).
	var registers []relayed
	eventually(t, deployWait, "the result of the first register command", func() bool {
		registers = s.appSent(app, "register")
		return len(registers) > 0 && registers[0].Outcome != ""
	})
	var res protocol.SwitchResult
	if registers[0].Outcome != protocol.OutcomeOK || json.Unmarshal(registers[0].Result, &res) != nil || res.Call != deploy.CallSucceeded {
		t.Fatalf("first register command: outcome %q, result %s; want the proxy call to succeed", registers[0].Outcome, registers[0].Result)
	}
	var sent protocol.SwitchPayload
	if err := json.Unmarshal(registers[0].Payload, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.DeployTimeout != 25*time.Second {
		t.Fatalf("proxy repair timeout = %s, want serving deployment timeout of 25s", sent.DeployTimeout)
	}
}
