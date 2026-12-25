package remote

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// holdBuilds는 그 앱들의 빌드를 끝내지 않고 붙잡는다. 돌려준 함수가 놓는다(시험이 끝날 때도 놓는다).
func (f *userFixture) holdBuilds(names ...string) (release func()) {
	gates := map[string]chan struct{}{}
	f.agent.set(func(a *fakeAgent) {
		for _, name := range names {
			gates[name] = make(chan struct{})
			a.hold[name] = gates[name]
		}
	})
	var once sync.Once
	release = func() {
		once.Do(func() {
			f.agent.set(func(a *fakeAgent) {
				for name, gate := range gates {
					close(gate)
					delete(a.hold, name)
				}
			})
		})
	}
	f.t.Cleanup(release)
	return release
}

// deploymentID는 접수 응답의 배포 ID다.
func deploymentID(t *testing.T, got apiResponse) int64 {
	t.Helper()
	id, ok := field(got.body, "deployment_id").(float64)
	if got.status != 202 || !ok {
		t.Fatalf("request = %d %s, want 202", got.status, got.raw)
	}
	return int64(id)
}

// buildsOf는 에이전트가 받은 그 앱의 빌드 명령 수다.
func (f *userFixture) buildsOf(name string) int {
	return len(f.agent.commandsOf(queue.CommandBuild, name))
}

// 기준 22: 관리자 재개 중인 앱의 최신 커밋 배포 요청은 접수되고, 재개(복원)가 끝난 뒤에 빌드한다.
func TestUserDeployDuringRestoreRunsAfterIt(t *testing.T) {
	f := startUserRunner(t, false, func(*Runner) {})
	ctx := t.Context()
	owner, browser := f.user(1, "owner")
	created := f.userApp(owner, "site")
	app := store.App{ID: created.ID, Name: "site"}
	f.eventually("serving", func() bool { return f.servingID(app) == created.Last.ID })
	h := f.apiServer("api-1", f.st, nil)
	admin := queue.New(f.st, "admin")
	if err := admin.TakeDown(ctx, created.ID, "maintenance", f.admin, 0); err != nil {
		t.Fatal(err)
	}
	f.waitState(app, store.AppDown)
	// 복원의 컨테이너 시작을 붙잡아 재개 중인 동안 요청한다.
	resume := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(release)
	f.agent.set(func(a *fakeAgent) {
		a.beforeGrant = func(cmd queue.Command) {
			if cmd.Kind == queue.CommandStart && commandApp(cmd) == "site" {
				<-resume
			}
		}
	})
	down, err := f.st.AdminAppByID(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := admin.Restore(ctx, created.ID, down.Version)
	if err != nil || restore == nil {
		t.Fatal(restore, err)
	}
	f.eventually("the restore is starting", func() bool { return len(f.agent.commandsOf(queue.CommandStart, "site")) > 1 })
	if state := field(browser.app(h, "site").body, "state"); state != string(store.AppRestoring) {
		t.Fatalf("state = %v, want restoring", state)
	}
	f.gh.set("site", githubAdvanced)
	requested := deploymentID(t, browser.do(h, "POST", fmt.Sprintf("/api/apps/site/deployments?id=%d", created.ID), ""))
	if d := f.deployment(requested); d.Status != store.StatusQueued || f.buildsOf("site") != 1 {
		t.Fatalf("while restoring: %+v, %d builds", d, f.buildsOf("site"))
	}
	release()
	f.eventually("the request is deployed", func() bool { return f.servingID(app) == requested })
	r, d := f.deployment(*restore), f.deployment(requested)
	if r.Status != store.StatusSucceeded || r.FinishedAt == nil || d.StartedAt == nil || d.StartedAt.Before(*r.FinishedAt) {
		t.Fatalf("restore %+v, request %+v: the request must start after the restore", r, d)
	}
	if got := browser.app(h, "site"); field(got.body, "serving_version", "commit_sha") != advancedHead {
		t.Fatalf("serving = %s", got.raw)
	}
}

// 기준 25: 저장소 접근이 끊긴 것으로 표시된 앱의 요청도 접수된다. 빌드 전 확인에서 접근이 그대로면 접근 끊김으로 실패하고,
// 돌아왔으면 배포된다.
func TestUserDeployWhileAccessLost(t *testing.T) {
	f := startUserRunner(t, false, func(*Runner) {})
	owner, browser := f.user(1, "owner")
	f.gh.repo("site")
	f.gh.set("site", githubRemoved)
	created := f.userApp(owner, "site")
	app := store.App{ID: created.ID, Name: "site"}
	h := f.apiServer("api-1", f.st, nil)
	f.eventually("access is marked lost", func() bool { return field(browser.app(h, "site").body, "access", "lost") == true })
	path := fmt.Sprintf("/api/apps/site/deployments?id=%d", created.ID)
	still := deploymentID(t, browser.do(h, "POST", path, ""))
	f.eventually("the request is checked", func() bool { return f.status(still) == string(store.StatusFailed) })
	if last := field(browser.app(h, "site").body, "last_deployment"); field(last, "id") != float64(still) || field(last, "reason", "code") != "access_lost" {
		t.Fatalf("access still lost: %v", last)
	}
	f.gh.set("site", githubOK)
	back := deploymentID(t, browser.do(h, "POST", path, ""))
	f.eventually("deployed after access came back", func() bool { return f.servingID(app) == back })
	got := browser.app(h, "site")
	if field(got.body, "access", "lost") != false || field(got.body, "last_deployment", "status") != "succeeded" {
		t.Fatalf("access back: %s", got.raw)
	}
}

// 기준 28: 동시 빌드 자리를 다른 앱의 빌드가 쓰고 있어도 빌드가 없는 롤백과 관리자 재개는 기다리지 않는다.
func TestRollbackAndRestoreSkipBuildSlot(t *testing.T) {
	f := startUserRunner(t, false, func(r *Runner) { r.ImageRetain = DefaultImageRetain })
	ctx := t.Context()
	owner, browser := f.user(1, "owner")
	created := f.userApp(owner, "site")
	app := store.App{ID: created.ID, Name: "site"}
	f.eventually("first serving", func() bool { return f.servingID(app) == created.Last.ID })
	h := f.apiServer("api-1", f.st, nil)
	f.gh.set("site", githubAdvanced)
	second := deploymentID(t, browser.do(h, "POST", fmt.Sprintf("/api/apps/site/deployments?id=%d", created.ID), ""))
	f.eventually("second serving", func() bool { return f.servingID(app) == second })

	f.holdBuilds("busy")
	busy := f.userApp(owner, "busy")
	f.eventually("the other app holds the only build slot", func() bool { return f.agent.building(busy.Last.ID) })
	waiting := f.userApp(owner, "waiting")
	f.eventually("a build waits for the slot", func() bool { return f.deployment(waiting.Last.ID).ReasonCode == deploy.WaitBuildSlot })

	operator := &client{t: t}
	rollback := deploymentID(t, operator.do(h, "POST", "/apps/site/rollbacks", fmt.Sprintf(`{"deployment_id":%d}`, created.Last.ID)))
	f.eventually("the rollback serves", func() bool { return f.servingID(app) == rollback })
	if d := f.deployment(rollback); d.Status != store.StatusSucceeded || f.buildsOf("site") != 2 {
		t.Fatalf("rollback %+v, %d builds", d, f.buildsOf("site"))
	}

	admin := queue.New(f.st, "admin")
	if err := admin.TakeDown(ctx, created.ID, "maintenance", f.admin, 0); err != nil {
		t.Fatal(err)
	}
	f.waitState(app, store.AppDown)
	down, err := f.st.AdminAppByID(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := admin.Restore(ctx, created.ID, down.Version)
	if err != nil || restore == nil {
		t.Fatal(restore, err)
	}
	f.eventually("the restore serves", func() bool { return f.servingID(app) == *restore })
	if !f.agent.building(busy.Last.ID) || f.status(busy.Last.ID) != string(store.StatusRunning) || f.deployment(waiting.Last.ID).Status != store.StatusQueued {
		t.Fatal("the build slot was released while the rollback and restore ran")
	}
	for _, id := range []int64{rollback, *restore} {
		if code := f.deployment(id).ReasonCode; code != "" {
			t.Errorf("deployment %d has reason %q", id, code)
		}
	}
}

// 기준 30: 빌드를 시작할 때 남은 빌드 시간이 없으면 빌드하지 않고 초기화 시각과 함께 건너뛴다. 초기화된 뒤에도 다시 시작하지 않는다.
func TestExhaustedPushIsNotRestartedNextPeriod(t *testing.T) {
	f := startUserRunner(t, true, func(*Runner) {})
	ctx := t.Context()
	f.agent.set(func(a *fakeAgent) {
		a.buildTiming = func() *deploy.BuildTiming {
			now := *f.clock.Now()
			return &deploy.BuildTiming{StartedAt: now.Add(-61 * time.Second), FinishedAt: now}
		}
	})
	owner, browser := f.user(1, "owner")
	if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET monthly_build_minutes = 1, created_at = '2025-12-10 12:00+09' WHERE id = $1`, owner); err != nil {
		t.Fatal(err)
	}
	created := f.userApp(owner, "site")
	app := store.App{ID: created.ID, Name: "site"}
	f.eventually("serving", func() bool { return f.servingID(app) == created.Last.ID })
	h := f.apiServer("api-1", f.st, nil)
	f.gh.set("site", githubAdvanced)
	pushed := f.pushTo("site", advancedHead)
	f.eventually("the push ends", func() bool { return f.status(pushed) != string(store.StatusQueued) })
	got := browser.app(h, "site")
	last := field(got.body, "last_deployment")
	// 시험 시계는 2026-01-01 00:00 UTC(한국 1월 1일 9시)에서 시작한다. 12월 10일에 가입했으므로 초기화는 한국 1월 10일 0시다.
	if field(last, "id") != float64(pushed) || field(last, "status") != "skipped" || field(last, "reason", "code") != "build_minutes_exhausted" ||
		!sameTime(field(last, "reason", "detail", "reset_at"), "2026-01-09T15:00:00Z") || field(last, "started_at") != nil {
		t.Fatalf("exhausted push: %v", last)
	}
	if field(got.body, "usage", "used_minutes") != float64(2) || field(got.body, "usage", "limit_minutes") != float64(1) || f.buildsOf("site") != 1 {
		t.Fatalf("usage %v, %d builds", field(got.body, "usage"), f.buildsOf("site"))
	}

	f.waitReleased(app)
	f.clock.Set(time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC))
	for range 2 {
		ended := f.turnsEnded(app)
		f.eventually("the app is checked in the next period", func() bool { return f.turnsEnded(app) > ended })
		f.checkNow(app)
	}
	// 세션도 DB 시계로 만료되므로 다시 로그인한다.
	session, err := f.st.CreateSession(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	browser.session = session
	got = browser.app(h, "site")
	if field(got.body, "last_deployment", "id") != float64(pushed) || f.status(pushed) != string(store.StatusSkipped) || f.buildsOf("site") != 1 {
		t.Fatalf("next period: %s, %d builds", got.raw, f.buildsOf("site"))
	}
	if field(got.body, "usage", "used_minutes") != float64(0) || !sameTime(field(got.body, "usage", "reset_at"), "2026-02-09T15:00:00Z") {
		t.Fatalf("next period usage: %v", field(got.body, "usage"))
	}
}

// 기준 33: 토큰 API로 시작한 빌드는 동시 빌드 자리를 쓰고 있어도, 빌드 시간을 다 썼어도 막히지 않고, 주인의 빌드 시간에 세지 않는다.
func TestTokenBuildsIgnoreUserLimits(t *testing.T) {
	f := startUserRunner(t, false, func(*Runner) {})
	ctx := t.Context()
	f.agent.set(func(a *fakeAgent) { a.buildTiming = minuteBuild })
	owner, browser := f.user(1, "owner")
	h := f.apiServer("api-1", f.st, nil)
	operator := &client{t: t}
	release := f.holdBuilds("busy")
	busy := f.userApp(owner, "busy")
	f.eventually("the other app holds the only build slot", func() bool { return f.agent.building(busy.Last.ID) })
	created := f.userApp(owner, "site")
	app := store.App{ID: created.ID, Name: "site"}
	f.eventually("the user build waits", func() bool { return f.deployment(created.Last.ID).ReasonCode == deploy.WaitBuildSlot })
	token := deploymentID(t, operator.do(h, "POST", "/apps/site/deployments", ""))
	f.eventually("the token build serves", func() bool { return f.servingID(app) == token })
	if !f.agent.building(busy.Last.ID) || field(browser.do(h, "GET", "/api/apps", "").body, "usage", "used_minutes") != float64(0) {
		t.Fatal("the token build took the slot or was counted")
	}
	release()
	f.eventually("the user build is counted", func() bool {
		return field(browser.do(h, "GET", "/api/apps", "").body, "usage", "used_minutes") == float64(2)
	})
	if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET monthly_build_minutes = 1 WHERE id = $1`, owner); err != nil {
		t.Fatal(err)
	}
	if got := browser.do(h, "POST", fmt.Sprintf("/api/apps/site/deployments?id=%d", created.ID), ""); got.status != 429 {
		t.Fatalf("user request when exhausted = %d %s", got.status, got.raw)
	}
	f.gh.set("site", githubAdvanced)
	again := deploymentID(t, operator.do(h, "POST", "/apps/site/deployments", ""))
	f.eventually("the token build serves when exhausted", func() bool { return f.servingID(app) == again })
	if used := field(browser.do(h, "GET", "/api/apps", "").body, "usage", "used_minutes"); used != float64(2) {
		t.Fatalf("used minutes = %v after token builds, want 2", used)
	}
}

// 기준 35: 같은 DB를 쓰는 서버 두 대(API와 Runner)에 앱 생성·push·배포 요청을 동시에 보낸다. 남은 빌드 시간이 1분일 때
// 동시 빌드 상한 2만큼 함께 시작하고, 그 빌드가 끝나 시간을 다 쓰면 기다리던 배포는 빌드 없이 건너뛴다. 같은 앱의 대기는 하나이고,
// 두 서버의 조회 결과가 같다.
func TestTwoServersKeepUserLimits(t *testing.T) {
	f := startUserRunner(t, false, func(*Runner) {})
	ctx := t.Context()
	f.agent.set(func(a *fakeAgent) { a.buildTiming = minuteBuild })
	owner, browser := f.user(1, "owner")
	first, second := f.userApp(owner, "p1"), f.userApp(owner, "p2")
	f.eventually("both apps serve", func() bool {
		return f.servingID(store.App{ID: first.ID, Name: "p1"}) == first.Last.ID && f.servingID(store.App{ID: second.ID, Name: "p2"}) == second.Last.ID
	})
	stop, done := f.startServer(&Runner{Gate: f.gate, Queue: queue.New(f.st, "server-2"), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval: 50 * time.Millisecond, CheckInterval: f.checkInterval})
	defer func() { stop(); <-done }()
	other, err := store.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	servers := []http.Handler{f.apiServer("api-1", f.st, nil), f.apiServer("api-2", other, nil)}
	// 지금까지 4분을 썼다. 남은 시간은 1분이다.
	if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET app_limit = 4, build_concurrency = 2, monthly_build_minutes = 5 WHERE id = $1`, owner); err != nil {
		t.Fatal(err)
	}
	release := f.holdBuilds("p1", "p2", "c1", "c2")
	for _, name := range []string{"p1", "p2", "c1", "c2"} {
		f.gh.repo(name)
		f.gh.set(name, githubAdvanced)
	}
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i, name := range []string{"c1", "c2"} {
		wg.Go(func() {
			statuses[i] = browser.do(servers[i], "POST", "/api/apps", fmt.Sprintf(`{"name":%q,"owner":"o","repo":%q,"branch":"main"}`, name, name)).status
		})
	}
	wg.Go(func() { f.pushTo("p1", advancedHead) })
	wg.Go(func() { f.pushTo("p2", advancedHead) })
	wg.Go(func() { f.pushTo("p1", "0f4c2a1b9d8e7f60514233241506978a9bcdef01") })
	wg.Go(func() { browser.do(servers[1], "POST", fmt.Sprintf("/api/apps/p1/deployments?id=%d", first.ID), "") })
	wg.Wait()
	if statuses[0] != 201 || statuses[1] != 201 {
		t.Fatalf("create = %v", statuses)
	}
	names := []string{"p1", "p2", "c1", "c2"}
	building := func() []string {
		var out []string
		for _, name := range names {
			if f.buildsOf(name) > map[string]int{"p1": 1, "p2": 1}[name] {
				out = append(out, name)
			}
		}
		return out
	}
	f.eventually("two builds run and the rest wait for a slot", func() bool {
		if len(building()) != 2 {
			return false
		}
		for _, name := range names {
			last := field(browser.app(servers[0], name).body, "last_deployment")
			if !slices.Contains(building(), name) && field(last, "reason", "code") != "wait_build_slot" {
				return false
			}
		}
		return true
	})
	var queued []struct {
		app string
		n   int
	}
	rows, err := f.st.Pool().Query(ctx, `SELECT a.name, count(*) FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.status = 'queued' GROUP BY a.name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var q struct {
			app string
			n   int
		}
		if err := rows.Scan(&q.app, &q.n); err != nil {
			t.Fatal(err)
		}
		queued = append(queued, q)
	}
	rows.Close()
	for _, q := range queued {
		if q.n > 1 {
			t.Errorf("app %s has %d queued deployments", q.app, q.n)
		}
	}
	sameOnBoth(t, browser, servers)

	running := building()
	release()
	// 진행 중인 배포가 남으면 두 서버의 화면을 읽는 사이에 상태가 바뀔 수 있다.
	f.eventually("every deployment ends", func() bool {
		for _, name := range names {
			if status := field(browser.app(servers[1], name).body, "last_deployment", "status"); status == "queued" || status == "running" {
				return false
			}
		}
		return true
	})
	for _, name := range names {
		last := field(browser.app(servers[0], name).body, "last_deployment")
		if slices.Contains(running, name) {
			continue
		}
		if field(last, "status") != "skipped" || field(last, "reason", "code") != "build_minutes_exhausted" {
			t.Errorf("%s: %v, want skipped because the build minutes ran out", name, last)
		}
	}
	if got := building(); !slices.Equal(got, running) {
		t.Fatalf("builds after the minutes ran out: %v, want only %v", got, running)
	}
	sameOnBoth(t, browser, servers)
}

// sameOnBoth는 두 서버의 목록과 앱 화면이 같은 상태를 보이는지 본다.
func sameOnBoth(t *testing.T, browser *client, servers []http.Handler) {
	t.Helper()
	a, b := browser.do(servers[0], "GET", "/api/apps", ""), browser.do(servers[1], "GET", "/api/apps", "")
	if a.status != 200 || a.raw != b.raw {
		t.Fatalf("the two servers differ:\n%s\n%s", a.raw, b.raw)
	}
}

// sameTime은 JSON의 시각 got이 want(RFC 3339)와 같은 순간인지다. 응답은 DB의 시간대로 적힌다.
func sameTime(got any, want string) bool {
	text, _ := got.(string)
	g, err1 := time.Parse(time.RFC3339Nano, text)
	w, err2 := time.Parse(time.RFC3339, want)
	return err1 == nil && err2 == nil && g.Equal(w)
}
