//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// 기준 4: 같은 전달 ID의 웹훅을 서버 두 대에 동시에 보내도 이력 한 건, 빌드 한 번, 전환 한 번만 생긴다.
func TestTwoServersSameDelivery(t *testing.T) {
	s := newSystem(t, systemOptions{servers: 2})
	repo := newRepo(t)
	sha := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)

	const requests = 6
	delivery := uniqueName("delivery")
	results := make([]hookResult, requests)
	errs := make([]error, requests)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = s.pushTo(s.servers[i%2].url, repo, sha, delivery)
		}()
	}
	close(start)
	wg.Wait()

	var id int64
	accepted := 0
	for i, res := range results {
		switch {
		case errs[i] != nil:
			t.Fatalf("request %d: %v", i, errs[i])
		case res.Status == http.StatusAccepted && len(res.DeploymentIDs) == 1:
			accepted++
			id = res.DeploymentIDs[0]
		case res.Status == http.StatusOK && res.Result == "ignored":
		default:
			t.Fatalf("request %d answered %d %s", i, res.Status, res.Raw)
		}
	}
	if accepted != 1 {
		t.Fatalf("%d requests were accepted, want 1", accepted)
	}

	s.waitStatus(app, id, "succeeded", 90*time.Second)
	if got := requestApp(t, app+".localhost", "/"); got.SHA != sha {
		t.Fatalf("app answered %+v, want sha %s", got, sha)
	}
	if h := s.history(app); len(h) != 1 {
		t.Fatalf("history has %d records, want 1: %+v", len(h), h)
	}
	if b, sw := s.commandCount(id, "build"), s.commandCount(id, "switch"); b != 1 || sw != 1 {
		t.Fatalf("%d build and %d switch commands, want 1 and 1", b, sw)
	}
}

// 기준 17: 에이전트가 서버 A에만 연결된 상태에서 서버 B에 웹훅을 보내도 배포되고,
// 같은 머신의 다른 앱은 그동안 기존 버전으로 응답한다.
func TestTwoServersAgentOnOne(t *testing.T) {
	s := newSystem(t, systemOptions{servers: 2}) // 에이전트는 첫 서버에만 연결한다
	serverB := s.servers[1].url

	otherRepo := newRepo(t)
	otherSHA := otherRepo.commitApp(sampleConfig{})
	other := s.registerApp(otherRepo, appPort, appHealthPath)
	s.waitStatus(other, s.push(otherRepo, otherSHA), "succeeded", 90*time.Second)

	repo := newRepo(t)
	sha := repo.commitApp(sampleConfig{HealthDelayMS: 2000})
	app := s.registerApp(repo, appPort, appHealthPath)

	s.hold("switch")
	smp := startSampler(t, other+".localhost", 100*time.Millisecond)
	id := s.pushVia(serverB, repo, sha)
	smp.waitSamples(t, time.Now(), 10, "")
	s.release("switch")
	s.waitStatus(app, id, "succeeded", 90*time.Second)
	samples := smp.finish()

	if got := requestApp(t, app+".localhost", "/"); got.SHA != sha {
		t.Fatalf("app answered %+v, want sha %s", got, sha)
	}
	if len(samples) < 10 {
		t.Fatalf("only %d samples of the other app", len(samples))
	}
	for _, x := range samples {
		if x.err != nil || x.status != http.StatusOK || x.sha != otherSHA {
			t.Fatalf("other app at %s: status %d, sha %q, error %v", x.at.Format(time.StampMilli), x.status, x.sha, x.err)
		}
	}
}

// 기준 17: 에이전트 둘을 서로 다른 머신으로 등록하면 앱의 명령은 그 앱이 배치된 머신의 에이전트만 받는다.
func TestTwoServersRouteCommandsByMachine(t *testing.T) {
	s := newSystem(t, systemOptions{servers: 2})
	ctx := context.Background()
	// 두 번째 머신의 에이전트도 중계기를 거치게 해, 어느 에이전트가 어떤 명령을 받았는지 중계기 기록으로 본다.
	secondRelay := s.newRelay(s.servers[1].url)
	s.startAgent("agent-second", secondRelay.url, s.machineToken("second"))

	repo1, repo2 := newRepo(t), newRepo(t)
	sha1, sha2 := repo1.commitApp(sampleConfig{}), repo2.commitApp(sampleConfig{})
	app1 := s.registerApp(repo1, appPort, appHealthPath)
	app2 := s.registerApp(repo2, appPort, appHealthPath)
	// 배치 대상 지정은 이번 범위 밖이라 시험이 직접 기록한다.
	if _, err := s.st.Pool().Exec(ctx, `
		UPDATE apps SET machine_id = (SELECT id FROM machines WHERE name = 'second') WHERE name = $1`, app2); err != nil {
		t.Fatal(err)
	}

	id1, id2 := s.push(repo1, sha1), s.pushVia(s.servers[1].url, repo2, sha2)
	s.waitStatus(app1, id1, "succeeded", 90*time.Second)
	s.waitStatus(app2, id2, "succeeded", 90*time.Second)
	for app, sha := range map[string]string{app1: sha1, app2: sha2} {
		if got := requestApp(t, app+".localhost", "/"); got.SHA != sha {
			t.Fatalf("%s answered %+v, want sha %s", app, got, sha)
		}
	}

	check := func(app string, deploymentID int64, receiver, stranger *relay) {
		t.Helper()
		of := func(c relayed) bool { return c.Deployment == deploymentID }
		if len(receiver.sent(of)) == 0 {
			t.Fatalf("the agent of the machine of %s received no commands of deployment %d", app, deploymentID)
		}
		if got := stranger.sent(func(c relayed) bool { return c.App == app }); len(got) != 0 {
			t.Fatalf("the agent of another machine received commands of %s: %+v", app, got)
		}
	}
	check(app1, id1, s.relay, secondRelay)
	check(app2, id2, secondRelay, s.relay)
}

// 같은 DB를 쓰는 서버 두 대가 한 앱의 배포 중에 들어온 요청을 나눠 받아도 앱의 실행은 겹치지 않고 대기 기록은 하나만 남는다.
// 기준 5: 배포 중에 push 세 건을 두 서버에 차례로 나눠 보내면 마지막 커밋만 이어서 배포되고 앞의 둘은 건너뜀으로 기록된다.
// 차례를 잡은 서버는 임대를 갱신하므로, 임대 시간보다 오래 붙잡힌 배포도 진행 중으로 남는다.
// 다시 배포 요구 5: 다시 배포와 다른 커밋의 push를 두 서버에 동시에 보내면 둘 다 접수되지만, 어느 쪽이 먼저 잠그든 대기
// 기록은 하나만 남고 다른 하나는 건너뜀이 된다. 앞선 배포가 끝난 뒤 대기 기록만 실행된다.
func TestTwoServersRedeployAndPushKeepOneQueued(t *testing.T) {
	s := newSystem(t, systemOptions{servers: 2, lease: "3s"})
	serverA, serverB := s.servers[0].url, s.servers[1].url
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	source := s.deployed(app, repo, v1)

	// 차례로 온 push: 빌드를 붙잡은 배포 뒤에 두 서버로 push 세 건을 나눠 보낸다.
	s.hold("build")
	holding := s.push(repo, repo.commit("second"))
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(holding) })
	pushA1, pushB, pushA2 := repo.commit("third"), repo.commit("fourth"), repo.commit("fifth")
	early1 := s.pushVia(serverA, repo, pushA1)
	early2 := s.pushVia(serverB, repo, pushB)
	latest := s.pushVia(serverA, repo, pushA2)
	// 임대 시간(3초)보다 오래 지켜보는 동안 붙잡힌 배포는 진행 중, 앞의 두 push는 건너뜀, 마지막 push만 대기로 남는다.
	holdsFor(t, 5*time.Second, "while the build is held past the lease", func() error {
		for id, want := range map[int64]string{holding: "running", early1: "skipped", early2: "skipped", latest: "queued"} {
			if got := s.record(app, id).Status; got != want {
				return fmt.Errorf("deployment %d is %s, want %s", id, got, want)
			}
		}
		return nil
	})
	s.release("build")
	held := s.waitStatus(app, holding, "succeeded", deployWait)
	next := s.waitStatus(app, latest, "succeeded", deployWait)
	if held.FinishedAt == nil || next.StartedAt == nil || next.StartedAt.Before(*held.FinishedAt) {
		t.Fatalf("the latest push started at %v, before the held deployment finished at %v", next.StartedAt, held.FinishedAt)
	}
	wantAnswer(t, app, pushA2, latest)
	for _, id := range []int64{early1, early2} {
		if got := s.record(app, id).Status; got != "skipped" || s.commandCount(id, "build") != 0 {
			t.Fatalf("skipped deployment %d is %s with %d build commands", id, got, s.commandCount(id, "build"))
		}
	}

	// 동시에 온 다시 배포와 push: 빌드를 붙잡은 배포 뒤에 두 서버로 동시에 보낸다.
	s.hold("build")
	running := s.push(repo, repo.commit("sixth"))
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(running) })

	v3 := repo.commit("seventh")
	var (
		redeployStatus int
		redeployBody   map[string]any
		redeployErr    error
		pushed         hookResult
		pushErr        error
	)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		redeployStatus, redeployBody, redeployErr = s.postTo(serverA, fmt.Sprintf("/apps/%s/deployments/%d/redeploy", app, source))
	})
	wg.Go(func() {
		<-start
		pushed, pushErr = s.pushTo(serverB, repo, v3, uniqueName("delivery"))
	})
	close(start)
	wg.Wait()
	if redeployErr != nil || redeployStatus != http.StatusAccepted {
		t.Fatalf("redeploy via server A: %d %v %v, want 202", redeployStatus, redeployBody, redeployErr)
	}
	if pushErr != nil || pushed.Status != http.StatusAccepted || len(pushed.DeploymentIDs) != 1 {
		t.Fatalf("push via server B: %+v %v, want 202 with one deployment", pushed, pushErr)
	}
	redeployID, pushID := actionID(t, redeployBody), pushed.DeploymentIDs[0]

	statuses := map[int64]string{running: s.record(app, running).Status, redeployID: s.record(app, redeployID).Status, pushID: s.record(app, pushID).Status}
	waiting, waitingSHA, skipped := redeployID, v1, pushID
	if statuses[pushID] == "queued" {
		waiting, waitingSHA, skipped = pushID, v3, redeployID
	}
	if statuses[running] != "running" || statuses[waiting] != "queued" || statuses[skipped] != "skipped" {
		t.Fatalf("while the build is held: %v (running %d, redeploy %d, push %d), want one queued and one skipped",
			statuses, running, redeployID, pushID)
	}

	s.release("build")
	first := s.waitStatus(app, running, "succeeded", deployWait)
	last := s.waitStatus(app, waiting, "succeeded", deployWait)
	if first.FinishedAt == nil || last.StartedAt == nil || last.StartedAt.Before(*first.FinishedAt) {
		t.Fatalf("the queued deployment started at %v, before the running one finished at %v", last.StartedAt, first.FinishedAt)
	}
	wantAnswer(t, app, waitingSHA, waiting)
	if got := s.record(app, skipped).Status; got != "skipped" || s.commandCount(skipped, "build") != 0 {
		t.Fatalf("skipped deployment %d is %s with %d build commands", skipped, got, s.commandCount(skipped, "build"))
	}
}

// holdsFor는 d 동안 check가 계속 nil을 돌려주는지 지켜본다. 시간이 지나도 상태가 유지되는지(임대 갱신 등) 볼 때 쓰고,
// 어떤 일이 일어나기를 기다리는 데는 쓰지 않는다.
func holdsFor(t *testing.T, d time.Duration, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		if err := check(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// postTo는 serverURL의 서버에 운영 토큰으로 본문 없는 POST를 보낸다. 고루틴에서 부를 수 있게 오류를 돌려준다.
func (s *system) postTo(serverURL, path string) (int, map[string]any, error) {
	req, err := http.NewRequest(http.MethodPost, serverURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.operatorToken)
	resp, err := appClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

// 기준 16: Liftoff 서버를 모두 멈춰도 앱은 계속 응답한다. 다시 켜면 그 전에 대기 중이던 작업이 실행되고
// 다음 배포도 성공한다.
// 기준 17: 에이전트가 연결되지 않은 머신의 앱에 온 push는 사유와 함께 대기로 남고, 에이전트가 연결되면 배포된다.
// (대기 중에는 마지막 push만 남는 것은 TestTwoServersRedeployAndPushKeepOneQueued가 확인한다.)
func TestServersDownAppKeepsServing(t *testing.T) {
	s := newSystem(t, systemOptions{servers: 2})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"
	s.waitStatus(app, s.push(repo, v1), "succeeded", 90*time.Second)

	// 작업을 대기로 남기려고 에이전트를 먼저 멈춘다. 서버가 연결이 끊긴 것을 안 뒤에 push해야 대기로 남는다.
	s.agent.kill()
	s.waitAgentTimeout()
	v2 := repo.commit("second")
	id2 := s.push(repo, v2)
	eventually(t, 15*time.Second, "the deployment to wait for the agent", func() bool { return s.waitsForAgent(app, id2) })

	smp := startSampler(t, host, 100*time.Millisecond)
	for _, srv := range s.servers {
		srv.proc.kill()
	}
	down := time.Now()
	smp.waitSamples(t, down, 20, "")
	smp.waitSamples(t, down.Add(4*time.Second), 1, "")
	samples := smp.finish()
	if len(samples) < 20 {
		t.Fatalf("only %d samples while the servers were down", len(samples))
	}
	for _, x := range samples {
		if x.err != nil || x.status != http.StatusOK || x.sha != v1 {
			t.Fatalf("app at %s with the servers down: status %d, sha %q, error %v", x.at.Format(time.StampMilli), x.status, x.sha, x.err)
		}
	}

	s.startServers()
	s.agent = s.startAgent("agent-restarted", s.agentURL, s.token)
	if rec := s.waitStatus(app, id2, "succeeded", 90*time.Second); rec.WaitingReason != nil {
		t.Fatalf("waiting reason %q remains on a finished deployment", *rec.WaitingReason)
	}
	if got := requestApp(t, host, "/"); got.SHA != v2 {
		t.Fatalf("app answered %+v after the servers came back, want %s", got, v2)
	}
	v3 := repo.commit("third")
	s.waitStatus(app, s.push(repo, v3), "succeeded", 90*time.Second)
	if got := requestApp(t, host, "/"); got.SHA != v3 {
		t.Fatalf("app answered %+v, want %s", got, v3)
	}
}

// listeningPorts는 프로세스가 열고 있는 TCP 수신 포트를 lsof로 본다. 없으면 빈 값이다.
func listeningPorts(t *testing.T, p *process) string {
	t.Helper()
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof is required to check listening ports")
	}
	// lsof는 맞는 것이 없으면 종료 코드 1을 주므로 출력만 본다.
	out, _ := exec.Command("lsof", "-a", "-nP", "-p", strconv.Itoa(p.cmd.Process.Pid), "-iTCP", "-sTCP:LISTEN").Output()
	return strings.TrimSpace(string(out))
}

// 기준 26: 에이전트는 수신 포트를 열지 않고(서버가 에이전트 머신으로 연결하지 않고) 배포된다.
// 인증 정보가 틀린 에이전트는 명령을 받지 못한다.
func TestAgentAuth(t *testing.T) {
	s := newSystem(t, systemOptions{})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	host := app + ".localhost"
	s.waitStatus(app, s.push(repo, v1), "succeeded", 90*time.Second)

	// lsof가 없으면 이 하위 시험만 건너뛰고, 아래의 토큰 검증은 그대로 한다.
	t.Run("agent opens no listening port", func(t *testing.T) {
		// 같은 방법으로 서버의 수신 포트는 보이므로, 에이전트에 없다는 결과를 믿을 수 있다.
		if ports := listeningPorts(t, s.servers[0].proc); ports == "" {
			t.Fatal("lsof shows no listening port for the server; the check does not work")
		}
		if ports := listeningPorts(t, s.agent); ports != "" {
			t.Fatalf("the agent listens on a port:\n%s", ports)
		}
	})

	// 토큰이 없거나 틀린 요청은 거절된다.
	for _, token := range []string{"", "wrong-token", s.token + "0"} {
		for _, path := range []string{"/agent/v1/poll", "/agent/v1/commands/00000000-0000-0000-0000-000000000000/grant",
			"/agent/v1/commands/00000000-0000-0000-0000-000000000000/result"} {
			req, _ := http.NewRequest(http.MethodPost, s.serverURL+path, strings.NewReader(`{"instance_id":"intruder"}`))
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := appClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s with token %q answered %d, want 401", path, token, resp.StatusCode)
			}
		}
	}

	// 틀린 토큰의 에이전트만 남기면 서버는 에이전트가 연결되지 않은 것으로 보고, 명령을 만들지도 주지도 않는다.
	s.agent.kill()
	badRelay := s.newRelay(s.serverURL)
	s.startAgent("agent-bad-token", badRelay.url, "wrong-token")
	s.waitAgentTimeout()
	v2 := repo.commit("second")
	id2 := s.push(repo, v2)
	eventually(t, 15*time.Second, "the deployment to wait for the agent", func() bool { return s.waitsForAgent(app, id2) })
	// 틀린 토큰의 에이전트는 그 뒤에도 폴링하지만 거절만 받는다.
	rejected := badRelay.pollsAnswered(http.StatusUnauthorized)
	eventually(t, 30*time.Second, "the wrongly authenticated agent to be rejected again", func() bool {
		return badRelay.pollsAnswered(http.StatusUnauthorized) >= rejected+3
	})
	// 그 에이전트는 연결된 것으로 세지 않아 기록은 같은 사유로 대기하고, 명령은 하나도 가지 않았다.
	if !s.waitsForAgent(app, id2) {
		t.Fatalf("deployment with only a wrongly authenticated agent = %+v, want queued waiting for the agent", s.record(app, id2))
	}
	if got := badRelay.sent(nil); len(got) != 0 || badRelay.pollsAnswered(http.StatusOK) != 0 {
		t.Fatalf("the wrongly authenticated agent received %+v and %d accepted polls, want none", got, badRelay.pollsAnswered(http.StatusOK))
	}
	if n := s.commandCount(id2, "build"); n != 0 {
		t.Fatalf("%d build commands went to the stopped agent", n)
	}
	if got := requestApp(t, host, "/"); got.SHA != v1 {
		t.Fatalf("app answered %+v, want the serving version %s", got, v1)
	}
}
