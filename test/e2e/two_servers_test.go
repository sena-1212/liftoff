//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

// liveApp은 배포하는 동안 계속 요청을 보내 보는 앱이다.
type liveApp struct {
	s        *system
	name     string
	repo     *gitRepo
	versions []string // 지금까지 push한 커밋
	ids      []int64
	smp      *sampler
}

// liveApps는 앱 n개를 배포해 서비스 중으로 만들고, 응답을 계속 지켜보기 시작한다.
func (s *system) liveApps(n int) []*liveApp {
	s.t.Helper()
	apps := make([]*liveApp, n)
	for i := range apps {
		repo := newRepo(s.t)
		sha := repo.commitApp(sampleConfig{})
		apps[i] = &liveApp{s: s, repo: repo, name: s.registerApp(repo, appPort, appHealthPath)}
		apps[i].versions = []string{sha}
		apps[i].ids = []int64{s.push(repo, sha)}
	}
	for _, a := range apps {
		a.wait(a.ids[0], "succeeded")
		a.smp = startSampler(s.t, a.name+".localhost", 100*time.Millisecond)
	}
	return apps
}

// push는 새 커밋을 push하고 그 배포의 ID를 돌려준다.
func (a *liveApp) push() int64 {
	a.s.t.Helper()
	sha := a.repo.commit(fmt.Sprintf("version %d", len(a.versions)+1))
	id := a.s.push(a.repo, sha)
	a.versions, a.ids = append(a.versions, sha), append(a.ids, id)
	return id
}

// deployments는 서버를 거치지 않고 읽은 이 앱의 배포 기록이다.
func (a *liveApp) deployments() map[int64]store.Deployment {
	a.s.t.Helper()
	ctx := context.Background()
	app, err := a.s.st.AppByName(ctx, a.name)
	if err != nil {
		a.s.t.Fatal(err)
	}
	list, err := a.s.st.ListDeployments(ctx, app.ID, a.ids[len(a.ids)-1]+1, 100)
	if err != nil {
		a.s.t.Fatal(err)
	}
	out := map[int64]store.Deployment{}
	for _, d := range list {
		out[d.ID] = d
	}
	return out
}

// wait은 배포가 want가 될 때까지 기다린다. 다른 상태로 끝나면 실패한다.
func (a *liveApp) wait(id int64, want string) {
	a.s.t.Helper()
	eventually(a.s.t, deployWait, fmt.Sprintf("deployment %d of %s to become %s", id, a.name, want), func() bool {
		d := a.deployments()[id]
		switch got := string(d.Status); got {
		case want:
			return true
		case "succeeded", "failed", "skipped", "canceled":
			reason := ""
			if d.FailureReason != nil {
				reason = *d.FailureReason
			}
			a.s.t.Fatalf("deployment %d of %s became %s (%s), want %s", id, a.name, got, reason, want)
		}
		return false
	})
}

// wantUndisturbed는 모든 배포가 끝난 뒤에 부른다. 앱이 끊김 없이 답했고 옛 버전으로 돌아가지 않았으며, 배포가 겹치지 않았고,
// 마지막 버전이 서비스 중이고 다른 컨테이너는 남지 않았는지 본다. 배포는 성공했거나 더 새 커밋 때문에 건너뛴 것이어야 한다.
func (a *liveApp) wantUndisturbed() {
	t := a.s.t
	t.Helper()
	last := len(a.ids) - 1
	wantAnswer(t, a.name, a.versions[last], a.ids[last])
	wantContainers(t, a.name, a.ids[last])
	a.smp.waitSamples(t, time.Now(), 1, a.versions[last])
	current := 0
	for _, x := range a.smp.finish() {
		next := -1
		for i, sha := range a.versions {
			if x.err == nil && x.status == http.StatusOK && x.sha == sha {
				next = i
			}
		}
		if next < current {
			t.Fatalf("%s at %s: status %d, sha %q, error %v; want version %d or newer of %q",
				a.name, x.at.Format(time.StampMilli), x.status, x.sha, x.err, current+1, a.versions)
		}
		current = next
	}
	deployments := a.deployments()
	var finished time.Time
	for i, id := range a.ids {
		d := deployments[id]
		switch {
		case d.Status == "succeeded":
			if d.StartedAt == nil || d.FinishedAt == nil || d.StartedAt.Before(finished) {
				t.Fatalf("deployment %d of %s ran from %v to %v, the one before finished at %v", id, a.name, d.StartedAt, d.FinishedAt, finished)
			}
			finished = *d.FinishedAt
		case d.Status == "skipped" && i < last:
		default:
			t.Fatalf("deployment %d of %s is %s, want succeeded, or skipped for a newer commit", id, a.name, d.Status)
		}
	}
}

// holder는 그 앱의 작업 차례를 쥔, 떠 있는 서버다. 없으면 nil이다. 죽은 서버는 replaceKilled로 바꾼 뒤부터 빠진다.
func (s *system) holder(app string) *server {
	s.t.Helper()
	var id string
	if err := s.st.Pool().QueryRow(context.Background(), `SELECT coalesce(turn_holder, '') FROM apps WHERE name = $1 AND turn_expires_at > now()`, app).Scan(&id); err != nil {
		return nil
	}
	for _, srv := range s.servers {
		if srv.id == id {
			return srv
		}
	}
	return nil
}

func (s *system) waitHolder(app string) (srv *server) {
	s.t.Helper()
	eventually(s.t, 30*time.Second, "a server to work on "+app, func() bool {
		srv = s.holder(app)
		return srv != nil
	})
	return srv
}

// replaceKilled는 강제로 멈춘 서버 자리에 새 서버를 띄운다.
func (s *system) replaceKilled(b *balancer, srv *server) {
	s.t.Helper()
	s.starts++
	s.restartServer(srv, fmt.Sprintf("server-%d", s.starts+1000))
	b.setServers(s.servers)
}

// waitHeld는 그 배포가 에이전트의 중단 지점 point에 멈출 때까지 기다린다.
func (a *liveApp) waitHeld(id int64, point string) {
	a.s.t.Helper()
	eventually(a.s.t, deployWait, fmt.Sprintf("deployment %d to be held at %s", id, point), func() bool {
		last := func(kind string) (relayed, bool) {
			sent := a.s.sent(id, kind)
			if len(sent) == 0 {
				return relayed{}, false
			}
			return sent[len(sent)-1], true
		}
		switch point {
		case "build":
			c, ok := last("build")
			return ok && c.granted()
		case "started":
			c, ok := last("start")
			return ok && c.granted() && sameSet(containers(a.s.t, a.name), []string{deploy.ContainerName(a.name, a.serving()), deploy.ContainerName(a.name, id)})
		case "switch":
			c, ok := last("switch")
			return ok && c.Granted == nil
		case "switched":
			got := requestApp(a.s.t, a.name+".localhost", "/")
			return got.Deployment == fmt.Sprint(id)
		}
		a.s.t.Fatalf("unknown hold point %q", point)
		return false
	})
}

// serving은 지금 서비스 중으로 기록된 배포다.
func (a *liveApp) serving() int64 {
	a.s.t.Helper()
	app, err := a.s.st.AppByName(context.Background(), a.name)
	if err != nil || app.ServingDeploymentID == nil {
		a.s.t.Fatalf("serving deployment of %s: %v, %v", a.name, app.ServingDeploymentID, err)
	}
	return *app.ServingDeploymentID
}

// twoServerOptions는 서버가 죽거나 끊긴 뒤 다른 서버가 이어받는 것을 빨리 볼 수 있는 설정이다.
var twoServerOptions = systemOptions{servers: 2, lease: "3s", silence: "4s", checkInterval: "2s", deployTimeout: "10s", drainTimeout: "2s"}

// 기준 15: 중단된 배포를 이어받은 서버가 전환 여부를 확인하는 중이나 전환을 다시 하는 중에 또 죽어도, 다음 서버가 같은 배포를 끝낸다.
func TestTwoServersContinuingServerDies(t *testing.T) {
	for _, second := range []string{"while checking the traffic", "while switching again"} {
		t.Run(second, func(t *testing.T) {
			t.Parallel()
			s := newSystem(t, twoServerOptions)
			b := s.balance()
			app := s.liveApps(1)[0]
			s.hold("switch")
			id := app.push()
			app.waitHeld(id, "switch")
			s.hold("observe")

			first := s.waitHolder(app.name)
			first.proc.kill()
			s.replaceKilled(b, first)
			next := s.waitHolder(app.name)
			if second == "while switching again" {
				s.release("observe")
				eventually(t, deployWait, "the second server to switch again", func() bool { return len(s.sent(id, "switch")) == 2 })
				next = s.waitHolder(app.name)
			}
			next.proc.kill()
			s.replaceKilled(b, next)
			s.waitHolder(app.name)
			s.releaseAll()
			app.wait(id, "succeeded")
			app.wantUndisturbed()
		})
	}
}

// 기준 15: 에이전트의 명령 받기, 허락, 결과가 서로 다른 서버로 나뉘어도 배포가 성공한다.
func TestTwoServersShareAgentRequests(t *testing.T) {
	s := newSystem(t, twoServerOptions)
	b := s.balance()
	app := s.liveApps(1)[0]
	for range 3 {
		app.wait(app.push(), "succeeded")
	}
	app.wantUndisturbed()

	answered := map[string][]string{} // 명령 ID → 허락과 결과를 받은 서버
	polls := map[string]int{}
	for _, r := range b.requests() {
		if id, _ := commandRequest(r.path); id != "" {
			answered[id] = append(answered[id], r.server)
		} else if path.Base(r.path) == "poll" {
			polls[r.server]++
		}
	}
	split := 0
	for _, servers := range answered {
		if len(servers) == 2 && servers[0] != servers[1] {
			split++
		}
	}
	// 배포마다 빌드, 실행, 전환을 허락받고 결과를 알린다.
	if want := 3 * len(app.ids); split < want || len(polls) != 2 {
		t.Fatalf("%d commands had the grant and the result on different servers and polls went to %v, want at least %d and both servers", split, polls, want)
	}
	if failures := b.failures(); len(failures) != 0 {
		t.Fatalf("failed requests: %v", failures)
	}
}

// 기준 15: 여러 앱을 함께 배포하는 중에 서버 한 대가 죽어도, 남은 서버가 모두 끝낸다.
func TestTwoServersOneDiesDuringManyDeployments(t *testing.T) {
	s := newSystem(t, twoServerOptions)
	b := s.balance()
	apps := s.liveApps(4)
	s.hold("switch")
	for _, a := range apps {
		a.push()
	}
	owned := map[*server]int{}
	for _, a := range apps {
		a.waitHeld(a.ids[1], "switch")
		owned[s.waitHolder(a.name)]++
	}
	dying := s.servers[0]
	if owned[s.servers[1]] > owned[dying] {
		dying = s.servers[1]
	}
	dying.proc.kill()
	s.replaceKilled(b, dying)
	s.releaseAll()
	for _, a := range apps {
		a.wait(a.ids[1], "succeeded")
		a.wantUndisturbed()
	}
}

// steadyClient는 로드 밸런서로 요청을 쉬지 않고 보내며 실패를 모은다.
type steadyClient struct {
	stop, done chan struct{}
	sent       int
	failed     []string
}

func startClient(newRequest func() *http.Request) *steadyClient {
	c := &steadyClient{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(c.done)
		for {
			select {
			case <-c.stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			req := newRequest()
			resp, err := appClient.Do(req)
			c.sent++
			if err != nil {
				c.failed = append(c.failed, err.Error())
				continue
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				c.failed = append(c.failed, fmt.Sprintf("%s %s: %d", req.Method, req.URL.Path, resp.StatusCode))
			}
		}
	}()
	return c
}

// 기준 6: 두 서버를 한 대씩 종료하고 다시 띄우는 동안 API, 웹훅, 에이전트의 요청이 하나도 실패하지 않고 진행 중이던 배포가 성공한다.
func TestRollingRestartKeepsServing(t *testing.T) {
	opts := twoServerOptions
	opts.drain, opts.grace = "2s", "30s"
	s := newSystem(t, opts)
	b := s.balance()
	app := s.liveApps(1)[0]

	api := startClient(func() *http.Request {
		req, _ := http.NewRequest(http.MethodGet, b.url+"/apps/"+app.name, nil)
		req.Header.Set("Authorization", "Bearer "+s.operatorToken)
		return req
	})
	hooks := startClient(func() *http.Request {
		const body = `{"zen":"ok"}`
		req, _ := http.NewRequest(http.MethodPost, b.url+"/webhooks/github", strings.NewReader(body))
		req.Header.Set(webhook.HeaderEvent, "ping")
		req.Header.Set(webhook.HeaderSignature, webhook.Sign([]byte(webhookSecret), []byte(body)))
		return req
	})
	var once sync.Once
	finish := func() {
		once.Do(func() {
			for _, c := range []*steadyClient{api, hooks} {
				close(c.stop)
				<-c.done
			}
		})
	}
	defer finish()

	// 종료 신호를 보내고 1초 뒤 붙잡은 배포를 놓아준다. 그동안에도 요청을 받았는지 본다.
	stop := func(srv *server, point string) {
		signaled := time.Now()
		srv.proc.signal(syscall.SIGTERM)
		time.Sleep(time.Second)
		s.release(point)
		srv.proc.waitExit(t, 30*time.Second)
		if took := time.Since(signaled); took < 2*time.Second {
			t.Fatalf("%s exited after %s, want it to answer for 2s", srv.id, took)
		}
		if !slices.ContainsFunc(b.requests(), func(r routed) bool { return r.server == srv.url && r.at.After(signaled) }) {
			t.Fatalf("no request reached %s after its stop signal", srv.id)
		}
	}
	start := func(srv *server, id string) {
		s.restartServer(srv, id)
		b.setServers(s.servers)
	}

	// 첫 서버는 빌드를 기다리는 배포를 넘긴다.
	s.hold("build")
	id := app.push()
	app.waitHeld(id, "build")
	first := s.waitHolder(app.name)
	stop(first, "build")
	app.wait(id, "succeeded")

	// 첫 서버가 없는 동안 시작한 배포는 둘째 서버가 맡는다. 첫 서버를 다시 띄운 뒤, 둘째 서버는 전환 중인 그 배포를 끝내고 종료한다.
	s.hold("switch")
	id = app.push()
	app.waitHeld(id, "switch")
	second := s.waitHolder(app.name)
	if second == first {
		t.Fatalf("%s works on the deployment after it stopped", first.id)
	}
	start(first, "server-replaced-1")
	stop(second, "switch")
	start(second, "server-replaced-2")
	app.wait(id, "succeeded")

	finish()
	if len(api.failed)+len(hooks.failed) != 0 || api.sent < 100 || hooks.sent < 100 {
		t.Fatalf("API: %d sent, failed %v; webhooks: %d sent, failed %v", api.sent, api.failed, hooks.sent, hooks.failed)
	}
	if failures := b.failures(); len(failures) != 0 { // 에이전트의 요청도 여기에 남는다
		t.Fatalf("failed requests: %v", failures)
	}
	app.wantUndisturbed()
}
