package queue_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// reporter는 기본 머신의 에이전트처럼 폴링하고 상태를 보고한다.
type reporter struct {
	f        *fixture
	q        *queue.Queue
	instance string
	proxy    string
	seq      int64
	since    time.Time
}

func (f *fixture) reporter() *reporter {
	f.t.Helper()
	r := &reporter{f: f, q: f.q, instance: "agent-1", proxy: "proxy-1"}
	r.poll()
	return r
}

// poll은 폴링해 다음 보고에 실을 DB 시각을 받는다.
func (r *reporter) poll() {
	r.f.t.Helper()
	_, held, err := r.q.OpenPoll(r.f.t.Context(), r.f.machine(), r.instance, nil, nil)
	if err != nil {
		r.f.t.Fatal(err)
	}
	r.since = held.SeenAt()
}

// next는 apps를 읽은 보고를 만든다. 번호는 읽기 전에 매긴다.
func (r *reporter) next(apps ...protocol.AppState) protocol.StateReport {
	r.seq++
	return protocol.StateReport{InstanceID: r.instance, Seq: r.seq, Since: r.since, Interval: 10 * time.Second, ProxyInstance: r.proxy, Apps: apps}
}

func (r *reporter) send(report protocol.StateReport) bool {
	r.f.t.Helper()
	accepted, err := r.q.Report(r.f.t.Context(), r.f.machine(), report)
	if err != nil {
		r.f.t.Fatal(err)
	}
	return accepted
}

// report는 after가 지난 뒤 폴링하고 그때의 상태를 보고한다.
func (r *reporter) report(after time.Duration, apps ...protocol.AppState) {
	r.f.t.Helper()
	r.f.clock.Advance(after)
	r.poll()
	if !r.send(r.next(apps...)) {
		r.f.t.Fatal("a fresh report was not used")
	}
}

// busy는 after가 지난 뒤 잠긴 앱이 든 상태를 보고한다. 나머지에는 쓰이지만 곧 다시 보고하라고 답해야 한다.
func (r *reporter) busy(after time.Duration, apps ...protocol.AppState) {
	r.f.t.Helper()
	r.f.clock.Advance(after)
	r.poll()
	if accepted, err := r.q.Report(r.f.t.Context(), r.f.machine(), r.next(apps...)); !accepted || !errors.Is(err, queue.ErrAppsBusy) {
		r.f.t.Fatalf("a report with a locked app = %t, %v; want it used and ErrAppsBusy", accepted, err)
	}
}

// running은 app의 기록 id가 서비스 중인 정상 상태다.
func running(app store.App, id int64) protocol.AppState {
	return seen(app, id, protocol.ContainerRunning)
}

func seen(app store.App, id int64, state string) protocol.AppState {
	name := deploy.ContainerName(app.Name, id)
	return protocol.AppState{ID: app.ID, Name: app.Name, Targets: []string{name},
		Containers: []protocol.ContainerState{{Name: name, State: state}}}
}

// checked는 밀린 점검과 이미지 정리를 모두 마치고, 같은 앱을 다시 점검할 수 있을 때까지 시계를 민다.
func (f *fixture) checked() {
	f.t.Helper()
	f.connectAgent()
	for turn := f.turn(); turn != nil; turn = f.turn() {
		f.finishCheck(*turn)
	}
	f.clock.Advance(f.q.CheckInterval)
	f.connectAgent()
}

func (f *fixture) finishCheck(turn queue.Turn) {
	f.t.Helper()
	if turn.Purpose != queue.PurposeOffline {
		if err := f.q.MarkPruned(f.t.Context(), turn); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.q.ReleaseChecked(f.t.Context(), turn, f.q.CheckInterval, false); err != nil {
		f.t.Fatal(err)
	}
}

// rowVersion은 앱 행이 마지막으로 쓰이거나 잠긴 자리다. 그 뒤로 같으면 아무도 쓰지 않았다.
func (f *fixture) rowVersion(app store.App) string {
	f.t.Helper()
	var version string
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT ctid::text || xmin::text || xmax::text FROM apps WHERE id = $1`, app.ID).Scan(&version); err != nil {
		f.t.Fatal(err)
	}
	return version
}

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.st.Pool().Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) container(app store.App) store.ContainerCheck {
	f.t.Helper()
	got, err := f.st.AppByName(f.t.Context(), app.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	if got.Container == nil {
		return store.ContainerCheck{}
	}
	return *got.Container
}

// wantCheck는 app이 지금 점검할 앱인지 차례를 잡아 본다. 잡은 차례는 점검을 마친 것으로 놓는다.
func (f *fixture) wantCheck(app store.App, purpose queue.Purpose) {
	f.t.Helper()
	turn := f.turn()
	switch {
	case purpose == "" && turn != nil:
		f.t.Errorf("claimed %+v, want nothing to do", turn)
	case purpose != "" && (turn == nil || turn.AppID != app.ID || turn.Purpose != purpose):
		f.t.Errorf("turn = %+v, want a %s turn of %s", turn, purpose, app.Name)
	}
	if turn != nil {
		f.finishCheck(*turn)
	}
}

// 요구 2와 기준 3·4: 서비스 중인 앱의 상태는 차례 없이 적고, 고치거나 불일치를 적을 것이 있는 앱만 점검한다.
func TestReportComparesServingApp(t *testing.T) {
	const elsewhere = "liftoff-blog-999"
	for _, tc := range []struct {
		name string
		// change는 정상 상태를 바꾼다.
		change    func(*protocol.AppState)
		absent    bool // 보고에 앱이 없다
		mismatch  bool // 대상이 다르다고 이미 적혀 있다
		noRestart bool // 자동 재시작이 꺼져 있다
		state     string
		check     bool
	}{
		{name: "healthy", state: "running"},
		{name: "stopped", change: state("stopped"), state: "stopped", check: true},
		{name: "stopped without automatic restarts", change: state("stopped"), noRestart: true, state: "stopped"},
		{name: "dead", change: state("dead"), state: "dead"},
		{name: "paused", change: state("paused"), state: "paused"},
		{name: "restarting", change: state("restarting"), state: "restarting"},
		{name: "container removed", change: func(a *protocol.AppState) { a.Containers = nil }, state: "missing"},
		{name: "only the proxy knows the app", change: func(a *protocol.AppState) { a.ID, a.Containers = 0, nil }, state: "missing"},
		{name: "not in the report", absent: true, state: "missing", check: true},
		{name: "no target", change: func(a *protocol.AppState) { a.Targets = nil }, state: "running", check: true},
		{name: "proxy detached", change: func(a *protocol.AppState) { a.ProxyDetached = true }, state: "running", check: true},
		{name: "another target", change: func(a *protocol.AppState) { a.Targets = []string{elsewhere} }, state: "running", check: true},
		{name: "another target, already recorded", change: func(a *protocol.AppState) { a.Targets = []string{elsewhere} }, mismatch: true, state: "running"},
		{name: "stopped with another target", change: func(a *protocol.AppState) {
			a.Targets = []string{elsewhere}
			state("stopped")(a)
		}, mismatch: true, state: "stopped"},
		{name: "the target is back", mismatch: true, state: "running", check: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			f.q.RestartEnabled = !tc.noRestart
			app := f.app("blog")
			dep := f.serve(app)
			f.exec(`UPDATE apps SET proxy_mismatch = $2 WHERE id = $1`, app.ID, tc.mismatch)
			f.checked()
			r := f.reporter()
			got := running(app, dep.ID)
			if tc.change != nil {
				tc.change(&got)
			}
			if tc.absent {
				r.report(0)
			} else {
				r.report(0, got)
			}
			want := store.ContainerCheck{Name: deploy.ContainerName("blog", dep.ID), State: tc.state}
			if c := f.container(app); c.Name != want.Name || c.State != want.State {
				t.Errorf("recorded container = %+v, want %+v", c, want)
			}
			if tc.check {
				f.wantCheck(app, queue.PurposeCheck)
			} else {
				f.wantCheck(app, "")
			}
		})
	}
}

func state(s string) func(*protocol.AppState) {
	return func(a *protocol.AppState) { a.Containers[0].State = s }
}

// 요구 2·6과 기준 2: 바뀐 것이 없는 보고는 앱 행을 쓰지도 잠그지도 않고 알리지 않는다. 이미 표시한 앱도 다시 쓰지 않는다.
func TestReportWritesOnlyChanges(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	app := f.app("blog")
	dep := f.serve(app)
	f.checked()
	r := f.reporter()
	r.report(0, running(app, dep.ID))
	signals := f.record()
	version := f.rowVersion(app)
	for range 5 {
		r.report(10*time.Second, running(app, dep.ID))
	}
	signals.want("unchanged reports")
	if got := f.rowVersion(app); got != version {
		t.Errorf("unchanged reports wrote the app row")
	}
	r.report(10*time.Second, seen(app, dep.ID, "paused"))
	signals.want("a state to record")
	if got := f.container(app).State; got != "paused" {
		t.Errorf("recorded %q, want paused", got)
	}
	r.report(10*time.Second, seen(app, dep.ID, "stopped"))
	signals.want("an app to check", store.SignalWork)
	version = f.rowVersion(app)
	r.report(10*time.Second, seen(app, dep.ID, "stopped"))
	signals.want("the same app again")
	if got := f.rowVersion(app); got != version {
		t.Errorf("a report of an app that is already to be checked wrote its row")
	}
	f.wantCheck(app, queue.PurposeCheck)
}

// 요구 2와 기준 3: 지금 지울 수 있는 남은 컨테이너가 있는 앱만 점검한다.
func TestReportFindsLeftoverContainers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup string // $1은 앱, $2는 남은 컨테이너의 기록이다
		state string
		other string // 있으면 남은 컨테이너의 이름이다
		check bool
	}{
		{name: "running", state: "running", check: true},
		{name: "stopped", state: "stopped", check: true},
		{name: "of a failed deployment", setup: `UPDATE deployments SET status = 'failed' WHERE id = $2 AND app_id = $1`, state: "running", check: true},
		{name: "recorded as removed", setup: `UPDATE deployments SET container_removed = true WHERE id = $2 AND app_id = $1`, state: "running"},
		{name: "draining", setup: `UPDATE apps SET sweep_after = 'infinity' WHERE id = $1 AND $2::bigint > 0`, state: "running"},
		{name: "drained", setup: `UPDATE apps SET sweep_after = '2000-01-01' WHERE id = $1 AND $2::bigint > 0`, state: "running", check: true},
		{name: "kept for the running proxy", setup: `WITH d AS (UPDATE deployments SET keep_container = true WHERE id = $2 RETURNING id)
			INSERT INTO commands (app_id, machine_id, deployment_id, generation, kind, payload, status, granted_at, grant_info)
			SELECT $1, a.machine_id, $2, 1, 'switch', '{}', 'finished', now(), '{"proxy_instance":"proxy-1"}' FROM apps a WHERE a.id = $1`, state: "running"},
		{name: "kept for a proxy that is gone", setup: `WITH d AS (UPDATE deployments SET keep_container = true WHERE id = $2 RETURNING id)
			INSERT INTO commands (app_id, machine_id, deployment_id, generation, kind, payload, status, granted_at, grant_info)
			SELECT $1, a.machine_id, $2, 1, 'switch', '{}', 'finished', now(), '{"proxy_instance":"proxy-0"}' FROM apps a WHERE a.id = $1`, state: "running", check: true},
		{name: "of an unknown deployment", state: "running", other: "liftoff-blog-999"},
		{name: "with a foreign name", state: "running", other: "blog-debug"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			app := f.app("blog")
			old, dep := f.serve(app), f.serve(app)
			f.checked()
			if tc.setup != "" {
				f.exec(tc.setup, app.ID, old.ID)
			}
			r := f.reporter()
			got := running(app, dep.ID)
			name := deploy.ContainerName("blog", old.ID)
			if tc.other != "" {
				name = tc.other
			}
			got.Containers = append(got.Containers, protocol.ContainerState{Name: name, State: tc.state})
			r.report(0, got)
			if tc.check {
				f.wantCheck(app, queue.PurposeCheck)
			} else {
				f.wantCheck(app, "")
			}
		})
	}
}

// 요구 2·4와 기준 3: 일시 중지를 마친 앱은 컨테이너나 대상이 되살아났을 때만 다시 지운다.
func TestReportFindsRevivedApp(t *testing.T) {
	f := newTimedFixture(t)
	admin, owner := f.people()
	app, dep := f.servingUserApp("blog", owner)
	f.takeDown(app, admin)
	f.goOffline(app)
	f.clock.Advance(time.Hour)
	r := f.reporter()
	r.report(0)
	version := f.rowVersion(app)
	for range 5 {
		r.report(10 * time.Second)
		f.wantCheck(app, "")
	}
	if got := f.rowVersion(app); got != version {
		t.Error("reports of an offline app wrote its row")
	}
	name := deploy.ContainerName("blog", dep)
	r.report(10*time.Second, protocol.AppState{ID: app.ID, Name: "blog", Containers: []protocol.ContainerState{{Name: name, State: "stopped"}}})
	f.wantCheck(app, queue.PurposeOffline)
	f.clock.Advance(f.q.CheckInterval)
	r.report(0, protocol.AppState{Name: "blog", Targets: []string{name}})
	f.wantCheck(app, queue.PurposeOffline)
}

// 요구 5와 기준 7: 낡은 보고는 성공으로 끝나지만 앱에 아무것도 하지 않는다. 같은 내용의 새 보고는 반영된다.
func TestStaleReportChangesNothing(t *testing.T) {
	type stale struct {
		f   *fixture
		r   *reporter
		app store.App
		dep int64
	}
	for _, tc := range []struct {
		name string
		// send는 앱이 멈췄다는 낡은 보고를 보낸다.
		send func(s stale, stopped protocol.AppState)
	}{
		{"another instance", func(s stale, stopped protocol.AppState) {
			report := s.r.next(stopped)
			report.InstanceID = "agent-0"
			s.r.send(report)
		}},
		{"an earlier number", func(s stale, stopped protocol.AppState) {
			early := s.r.next(stopped)
			s.r.send(s.r.next(running(s.app, s.dep)))
			s.r.send(early)
		}},
		{"no DB time", func(s stale, stopped protocol.AppState) {
			report := s.r.next(stopped)
			report.Since = time.Time{}
			s.r.send(report)
		}},
		{"a turn held by another server", func(s stale, stopped protocol.AppState) {
			s.f.push(s.app)
			other := queue.New(s.f.st, "server-2")
			turn, err := other.ClaimTurn(s.f.t.Context(), workOnly)
			if err != nil || turn == nil {
				s.f.t.Fatal(turn, err)
			}
			s.r.send(s.r.next(stopped))
			if err := other.ReleaseTurn(s.f.t.Context(), *turn, -1, 0, ""); err != nil {
				s.f.t.Fatal(err)
			}
			s.f.exec(`UPDATE deployments SET status = 'skipped', finished_at = '2000-01-01' WHERE status = 'queued'`)
		}},
		{"a restart granted after reading started", func(s stale, stopped protocol.AppState) {
			report := s.r.next(stopped)
			s.f.clock.Advance(time.Second)
			s.f.exec(`UPDATE apps SET check_wanted = true WHERE id = $1`, s.app.ID)
			turn := s.f.turn()
			s.f.grantRestart(s.f.restartCommand(s.f.q, *turn))
			s.f.exec(`UPDATE commands SET status = 'finished', finished_at = '2000-01-01' WHERE status = 'started'`)
			s.f.finishCheck(*turn)
			s.f.clock.Advance(s.f.q.CheckInterval)
			s.f.connectAgent()
			s.r.send(report)
		}},
		{"a restart that ended after reading started", func(s stale, stopped protocol.AppState) {
			s.f.exec(`UPDATE apps SET check_wanted = true WHERE id = $1`, s.app.ID)
			turn := s.f.turn()
			id := s.f.restartCommand(s.f.q, *turn)
			s.f.grantRestart(id)
			s.f.clock.Advance(time.Second)
			s.r.poll() // 허락한 뒤이지만 컨테이너가 아직 시작되지 않았다
			report := s.r.next(stopped)
			s.f.clock.Advance(time.Second)
			s.f.finishRestart(id, queue.OutcomeOK)
			s.f.finishCheck(*turn)
			s.f.clock.Advance(s.f.q.CheckInterval)
			s.f.connectAgent()
			s.r.send(report)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			f.q.RestartEnabled = true
			app := f.app("blog")
			dep := f.serve(app)
			f.checked()
			r := f.reporter()
			r.report(0, running(app, dep.ID))
			f.clock.Advance(time.Second)
			r.poll()
			stopped := seen(app, dep.ID, "stopped")
			tc.send(stale{f, r, app, dep.ID}, stopped)
			if got := f.container(app).State; got != "running" {
				t.Errorf("a stale report recorded %q", got)
			}
			f.wantCheck(app, "")
			r.report(time.Second, stopped)
			if got := f.container(app).State; got != "stopped" {
				t.Errorf("recorded %q after a fresh report, want stopped", got)
			}
		})
	}
}

// 요구 5와 기준 7·8: 배포나 일시 중지가 끝나기 전에 읽은 보고는 늦게 도착해도 새 상태를 덮거나 앱을 점검하게 하지 않는다.
func TestReportReadBeforeChangeIsStale(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	admin, owner := f.people()
	app, old := f.servingUserApp("blog", owner)
	f.checked()
	r := f.reporter()
	r.report(0, running(app, old))

	// 새 버전이 뜨기 전에 읽었다. 새 컨테이너는 없고 대상은 이전 버전이다.
	f.clock.Advance(time.Second)
	r.poll()
	before := r.next(running(app, old))
	dep := f.serveUser(app)
	late := r.next(running(app, old))
	f.checked()
	version := f.rowVersion(app)
	r.send(before)
	r.send(late)
	if got := f.rowVersion(app); got != version {
		t.Errorf("a report read before the deployment ended wrote the app row: %+v", f.container(app))
	}
	f.wantCheck(app, "")

	// 새 버전을 본 보고는 적는다(기준 4: 배포 직후).
	r.report(0, running(app, dep))
	if got := f.container(app); got.Name != deploy.ContainerName("blog", dep) || got.State != "running" {
		t.Errorf("recorded %+v after the deployment, want the new container", got)
	}

	// 지우기 전에 읽은 보고가 일시 중지를 마친 뒤 도착했다.
	r.poll()
	before = r.next(running(app, dep))
	f.clock.Advance(time.Second)
	f.takeDown(app, admin)
	f.goOffline(app)
	f.clock.Advance(time.Hour)
	f.connectAgent()
	r.send(before)
	f.wantCheck(app, "")
}

// 기준 8: 배포하는 동안의 보고는 배포에도 기록에도 영향을 주지 않는다. 중단돼 차례가 풀린 확인 중에도 같다.
func TestReportDuringDeployment(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	app := f.app("blog")
	old := f.serve(app)
	f.checked()
	r := f.reporter()
	r.report(0, running(app, old.ID))

	f.push(app)
	job := f.claim()
	switched := running(app, job.DeploymentID) // 전환을 마쳐 이전 컨테이너는 없다
	version := f.rowVersion(app)
	r.report(time.Second, switched)
	if got := f.rowVersion(app); got != version {
		t.Error("a report wrote the row of an app that is being deployed")
	}
	f.built(*job)
	if err := f.q.MarkVerifying(t.Context(), *job, "the agent restarted"); err != nil {
		t.Fatal(err)
	}
	version = f.rowVersion(app)
	r.report(time.Second, switched)
	if got := f.rowVersion(app); got != version {
		t.Error("a report wrote the row of an app whose deployment is being verified")
	}
	if got := f.container(app); got.State != "running" {
		t.Errorf("recorded %+v while deploying, want the last state of the old version", got)
	}
}

// 기준 7: 다른 머신에 배치된 앱과 이름만 같은 앱은 보고에 있어도 바뀌지 않는다.
func TestReportOfAnotherMachinesApp(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	mine, other := f.app("mine"), f.app("other")
	mineDep, otherDep := f.serve(mine), f.serve(other)
	f.checked()
	if _, err := f.st.IssueMachineToken(t.Context(), "edge"); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE apps SET machine_id = (SELECT id FROM machines WHERE name = 'edge') WHERE id = $1`, other.ID)
	r := f.reporter()
	r.report(0, running(mine, mineDep.ID))
	versions := []string{f.rowVersion(mine), f.rowVersion(other)}
	namesake := seen(mine, mineDep.ID, "stopped")
	namesake.ID = other.ID
	r.report(time.Second, running(mine, mineDep.ID), seen(other, otherDep.ID, "stopped"), namesake)
	if got := []string{f.rowVersion(mine), f.rowVersion(other)}; !slices.Equal(got, versions) {
		t.Errorf("rows changed from %v to %v", versions, got)
	}
}

// 요구 4와 기준 9: 최근에 보고한 머신의 앱은 앱마다 점검하지 않는다. 보고만 멈추면 25초 뒤부터, 끊겼다가 돌아오면 돌아온 때부터
// 25초 뒤에 점검한다. 할 일 찾기는 그때를 예정 시각으로 안다.
func TestChecksEachAppOnlyWithoutReports(t *testing.T) {
	f := newTimedFixture(t)
	admin, owner := f.people()
	app, dep := f.servingUserApp("blog", owner)
	down, _ := f.servingUserApp("down", owner)
	f.takeDown(down, admin)
	f.goOffline(down)
	f.checked()
	f.clock.Advance(time.Hour)
	names := func() []string {
		t.Helper()
		f.connectAgent()
		var got []string
		for turn := f.turn(); turn != nil; turn = f.turn() {
			got = append(got, turn.AppName)
			f.finishCheck(*turn)
		}
		slices.Sort(got)
		return got
	}
	wantDue := func(want time.Duration) {
		t.Helper()
		got, err := f.q.NextDue(t.Context(), time.Now(), everything, time.Minute)
		if err != nil || got != want {
			t.Errorf("next due in %s, %v, want %s", got, err, want)
		}
	}
	both := []string{"blog", "down"}
	if got := names(); !slices.Equal(got, both) {
		t.Fatalf("a machine that never reported: checked %v, want %v", got, both)
	}
	f.clock.Advance(f.q.CheckInterval)
	r := f.reporter()
	r.report(0, running(app, dep))
	if got := names(); len(got) != 0 {
		t.Errorf("a machine that just reported: checked %v", got)
	}
	f.clock.Advance(10 * time.Second)
	f.connectAgent()
	wantDue(15 * time.Second)
	f.clock.Advance(15*time.Second - time.Millisecond)
	if got := names(); len(got) != 0 {
		t.Errorf("24.999s after the last report: checked %v", got)
	}
	f.clock.Advance(time.Millisecond)
	if got := names(); !slices.Equal(got, both) {
		t.Errorf("25s after the last report: checked %v, want %v", got, both)
	}
	f.clock.Advance(f.q.CheckInterval)
	r.report(0, running(app, dep))
	if got := names(); len(got) != 0 {
		t.Errorf("after reports came back: checked %v", got)
	}

	// 에이전트가 끊겼다가 돌아왔다.
	f.clock.Advance(10 * time.Minute)
	if got := names(); len(got) != 0 {
		t.Errorf("just after reconnecting: checked %v", got)
	}
	f.clock.Advance(24 * time.Second / 2)
	f.connectAgent()
	f.clock.Advance(24 * time.Second / 2)
	if got := names(); len(got) != 0 {
		t.Errorf("24s after reconnecting: checked %v", got)
	}
	f.clock.Advance(time.Second)
	if got := names(); !slices.Equal(got, both) {
		t.Errorf("25s after reconnecting without a report: checked %v, want %v", got, both)
	}
}

// 요구 4: 최근으로 보는 시간은 보고 간격의 2.5배이고 점검 간격을 넘지 않는다.
func TestReportWindow(t *testing.T) {
	for interval, want := range map[time.Duration]time.Duration{4 * time.Second: 10 * time.Second, 10 * time.Second: 25 * time.Second, time.Minute: 30 * time.Second} {
		t.Run(interval.String(), func(t *testing.T) {
			f := newTimedFixture(t)
			app := f.app("blog")
			dep := f.serve(app)
			f.checked()
			f.clock.Advance(time.Minute)
			r := f.reporter()
			report := r.next(running(app, dep.ID))
			report.Interval = interval
			r.send(report)
			f.clock.Advance(want / 2)
			f.connectAgent()
			f.clock.Advance(want/2 - time.Millisecond)
			f.connectAgent()
			f.wantCheck(app, "")
			f.clock.Advance(time.Millisecond)
			f.wantCheck(app, queue.PurposeCheck)
		})
	}
}

// 요구 3과 기준 3·5: 점검한 앱은 30초가 지나야 다시 점검하고, 그때를 예정 시각으로 안다. 고쳐지지 않으면 보고가 다시 표시한다.
func TestSameAppIsCheckedAfterInterval(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	app := f.app("blog")
	dep := f.serve(app)
	f.checked()
	r := f.reporter()
	stopped := seen(app, dep.ID, "stopped")
	r.report(0, stopped)
	f.wantCheck(app, queue.PurposeCheck)
	for range 3 {
		r.report(10*time.Second, stopped)
		f.wantCheck(app, "")
		r.report(10*time.Second, stopped)
		f.wantCheck(app, "")
		if got, err := f.q.NextDue(t.Context(), time.Now(), everything, time.Minute); err != nil || got != 10*time.Second {
			t.Errorf("next due in %s, %v, want 10s", got, err)
		}
		r.report(10*time.Second-time.Millisecond, stopped)
		f.wantCheck(app, "")
		f.clock.Advance(time.Millisecond)
		f.wantCheck(app, queue.PurposeCheck)
	}
	r.report(30*time.Second, running(app, dep.ID))
	f.wantCheck(app, "")
}

// 요구 3과 기준 3: 배포가 끝났거나 중단된 배포를 확정한 앱은 보고를 기다리지 않고 정해진 때에 점검하고, 그 뒤에는 하지 않는다.
// 서버가 배포를 끝내고 죽어 차례를 넘겨받은 앱은 바로 점검한다.
func TestDeploymentEndIsCheckedWithoutReport(t *testing.T) {
	f := newTimedFixture(t)
	app := f.app("blog")
	f.serve(app)
	f.checked()
	r := f.reporter()
	f.push(app)
	turn := f.turn()
	job, err := f.q.StartNext(t.Context(), *turn)
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	if err := f.q.Finish(t.Context(), *job, deploy.Result{Outcome: deploy.Succeeded, Containers: job.Containers}); err != nil {
		t.Fatal(err)
	}
	if err := f.q.ReleaseChecked(t.Context(), *turn, 20*time.Second, true); err != nil {
		t.Fatal(err)
	}
	healthy := running(app, job.DeploymentID)
	r.report(10*time.Second, healthy)
	f.wantCheck(app, "")
	r.report(10*time.Second, healthy)
	f.wantCheck(app, queue.PurposeCheck)
	r.report(30*time.Second, healthy)
	f.wantCheck(app, "")

	f.push(app)
	job = f.claim()
	if err := f.q.Finish(t.Context(), *job, deploy.Result{Outcome: deploy.Succeeded, Containers: job.Containers}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(f.q.Lease + time.Second)
	r.report(0, running(app, job.DeploymentID))
	if took, err := f.q.TakeOverExpired(t.Context()); err != nil || !took {
		t.Fatal(took, err)
	}
	f.wantCheck(app, queue.PurposeCheck)
}

// 요구 3·4: 새로 끝난 기록의 이미지를 정리하지 못했으면 다음 점검에서 다시 하고, 정리한 뒤에는 정리 주기마다 한다.
func TestReportingMachineKeepsPruneSchedule(t *testing.T) {
	f := newTimedFixture(t)
	app := f.app("blog")
	dep := f.serve(app)
	r := f.reporter()
	r.report(0, running(app, dep.ID))
	for range 2 {
		turn := f.turn()
		if turn == nil || !turn.PruneDue {
			t.Fatalf("turn = %+v, want one to prune the images of the finished deployment", turn)
		}
		if err := f.q.ReleaseChecked(t.Context(), *turn, f.q.CheckInterval, false); err != nil {
			t.Fatal(err)
		}
		r.report(f.q.CheckInterval, running(app, dep.ID))
	}
	f.wantCheck(app, queue.PurposeCheck) // 이번에는 정리했다고 적는다
	pruned := time.Duration(0)
	for ; pruned < f.q.PruneInterval; pruned += f.q.CheckInterval {
		r.report(f.q.CheckInterval, running(app, dep.ID))
		f.wantCheck(app, "")
	}
	r.report(f.q.CheckInterval, running(app, dep.ID))
	turn := f.turn()
	if turn == nil || !turn.PruneDue {
		t.Fatalf("turn = %+v after the prune interval, want one to prune", turn)
	}
}

// 요구 3: 배포할 앱, 점검할 앱, 앱마다 하는 점검의 순서로 잡는다.
func TestMarkedAppsComeBeforePeriodicChecks(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	admin, owner := f.people()
	if _, err := f.st.IssueMachineToken(t.Context(), "silent"); err != nil {
		t.Fatal(err)
	}
	silent := []store.App{f.app("silent-1"), f.app("silent-2")}
	for _, app := range silent {
		f.serve(app)
	}
	down, _ := f.servingUserApp("silent-down", owner)
	f.takeDown(down, admin)
	f.goOffline(down)
	stopped, ready := f.app("stopped"), f.app("ready")
	dep := f.serve(stopped)
	f.checked()
	f.clock.Advance(f.q.PruneInterval) // 이미지를 정리할 때도 됐다
	f.exec(`UPDATE machines SET agent_seen_at = $1, agent_instance_id = 'agent-2' WHERE name = 'silent'`, *f.clock.Now())
	f.exec(`UPDATE apps SET machine_id = (SELECT id FROM machines WHERE name = 'silent') WHERE name LIKE 'silent-%'`)
	r := f.reporter()
	r.report(0, seen(stopped, dep.ID, "stopped"))
	f.exec(`UPDATE apps SET next_check_at = $2 WHERE id = $1`, stopped.ID, f.clock.Now().Add(-time.Second)) // 가장 최근에 점검했다
	f.push(ready)
	var got []string
	for turn := f.turn(); turn != nil && len(got) < 2; turn = f.turn() {
		got = append(got, turn.AppName)
	}
	if want := []string{"ready", "stopped"}; !slices.Equal(got, want) {
		t.Errorf("first turns = %v, want %v", got, want)
	}
}

// 요구 6과 기준 11: 잠긴 앱은 기다리지 않고 건너뛰고, 나머지 앱은 반영한다.
func TestReportSkipsLockedApp(t *testing.T) {
	f := newTimedFixture(t)
	locked, free := f.app("locked"), f.app("free")
	a, b := f.serve(locked), f.serve(free)
	f.checked()
	r := f.reporter()
	_, release := f.lockApp(locked)
	defer release()
	r.busy(0, running(locked, a.ID), running(free, b.ID))
	if got := f.container(free).State; got != "running" {
		t.Errorf("recorded %q for the free app, want running", got)
	}
	release()
	if got := f.container(locked); got != (store.ContainerCheck{}) {
		t.Errorf("recorded %+v for the locked app", got)
	}
	r.report(0, running(locked, a.ID), running(free, b.ID))
	if got := f.container(locked).State; got != "running" {
		t.Errorf("recorded %q for the app after its lock was released", got)
	}
}

// 요구 6·7과 기준 10: 멈춘 앱을 잠겨서 건너뛴 보고는 그 앱의 옛 상태를 방금 확인한 것으로 보이게 하지 않고, 같은 머신의 다른 앱에는 쓰인다.
// 바뀐 것이 없는 앱은 잠겨 있어도 건너뛴 것이 아니다. 잠금이 풀린 뒤의 보고가 상태와 점검을 맞춘다.
func TestReportOfLockedAppDoesNotFreshenIt(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	app, other := f.app("blog"), f.app("shop")
	dep, otherDep := f.serve(app).ID, f.serve(other).ID
	f.checked()
	r := f.reporter()
	r.report(0, running(app, dep), running(other, otherDep))
	_, release := f.lockApp(app)
	defer release()
	r.report(10*time.Second, running(app, dep), running(other, otherDep))
	healthy := f.container(app)
	if !healthy.CheckedAt.Equal(*f.clock.Now()) {
		t.Errorf("a healthy locked app was checked at %s, want %s", healthy.CheckedAt, *f.clock.Now())
	}

	r.busy(10*time.Second, seen(app, dep, "stopped"), running(other, otherDep))
	if got := f.container(app); got.State != "running" || got.CheckedAt.Equal(*f.clock.Now()) {
		t.Errorf("the skipped app shows %+v, want its old state not to look fresh", got)
	}
	if got := f.container(other); got.State != "running" || !got.CheckedAt.Equal(*f.clock.Now()) {
		t.Errorf("the other app shows %+v, want it checked at %s", got, *f.clock.Now())
	}
	if !f.query(`SELECT reports_until > $1 AND report_seq = $2 FROM machines WHERE id = $3`, f.clock.Now().Add(20*time.Second), r.seq, f.machine()) {
		t.Error("the machine does not count as reporting")
	}
	release()
	r.report(2*time.Second, seen(app, dep, "stopped"), running(other, otherDep))
	if got := f.container(app); got.State != "stopped" || !got.CheckedAt.Equal(*f.clock.Now()) {
		t.Errorf("recorded %+v after the lock was released, want stopped at %s", got, *f.clock.Now())
	}
	f.wantCheck(app, queue.PurposeCheck)
}

// 요구 7과 기준 10: 점검이나 배포를 하는 동안 온 보고가 기록과 다르면 앱에 적지 않는다. 차례가 풀린 뒤에도 옛 상태가 그 보고로 확인된 것으로
// 보이지 않고, 다음 보고가 맞춘다.
func TestSkippedStaleReportDoesNotFreshen(t *testing.T) {
	for name, during := range map[string]func(f *fixture, r *reporter, app store.App, dep int64, report func()){
		"a check": func(f *fixture, r *reporter, app store.App, dep int64, report func()) {
			detached := running(app, dep)
			detached.ProxyDetached = true
			r.report(0, detached)
			turn := f.turn()
			if turn == nil {
				f.t.Fatal("no check for the app")
			}
			report()
			f.finishCheck(*turn)
		},
		"a deployment being verified": func(f *fixture, _ *reporter, app store.App, _ int64, report func()) {
			f.push(app)
			job := f.claim()
			f.built(*job)
			if err := f.q.MarkVerifying(f.t.Context(), *job, "the agent restarted"); err != nil {
				f.t.Fatal(err)
			}
			report()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTimedFixture(t)
			app := f.app("blog")
			dep := f.serve(app).ID
			f.checked()
			r := f.reporter()
			r.report(0, running(app, dep))
			recorded := f.container(app)
			during(f, r, app, dep, func() { r.report(time.Second, seen(app, dep, "stopped")) })
			if !f.query(`SELECT turn_holder IS NULL AND NOT check_wanted FROM apps WHERE id = $1`, app.ID) {
				t.Fatal("the turn is not over")
			}
			if got := f.container(app); got != recorded {
				t.Errorf("the app shows %+v, want %+v", got, recorded)
			}
			if name == "a check" {
				r.report(time.Second, seen(app, dep, "stopped"))
				if got := f.container(app); got.State != "stopped" || !got.CheckedAt.Equal(*f.clock.Now()) {
					t.Errorf("recorded %+v by the next report, want stopped at %s", got, *f.clock.Now())
				}
			}
		})
	}
}

// 기준 11: 보고와 다른 일이 서버 두 대에서 겹쳐도 교착이 없고, 둘 다 제 결과를 남긴다. 머신 행을 잡아 두고 둘을 차례로 줄 세워
// 순서를 정한다.
func TestReportsDoNotDeadlock(t *testing.T) {
	type racing struct {
		f        *fixture
		r        *reporter
		app      store.App
		dep      int64
		admin    store.User
		previous int64
		other    *queue.Queue
		before   store.ContainerCheck // 겹치기 전에 적혀 있던 상태
	}
	marked := func(s racing) bool {
		s.f.t.Helper()
		return s.f.query(`SELECT check_wanted FROM apps WHERE id = $1`, s.app.ID)
	}
	wantState := func(s racing, state string) {
		s.f.t.Helper()
		if got := s.f.container(s.app); got.Name != s.before.Name || got.State != state {
			s.f.t.Errorf("recorded %+v, want %s %s", got, s.before.Name, state)
		}
	}
	for name, prepare := range map[string]func(s racing) (race func() error, check func(reportFirst, accepted bool)){ // 머신 행을 쓰지 않는 일은 이름 뒤에 *를 붙인다
		// 번호가 큰 보고가 먼저 들어가면 작은 쪽은 버린다(요구 5). 작은 쪽이 앱을 잠근 동안 온 큰 쪽은 그 앱을 건너뛰고 곧 다시
		// 보고하라고 답하며(요구 6), 다음 보고가 맞춘다.
		"another report": func(s racing) (func() error, func(bool, bool)) {
			later := s.r.next(seen(s.app, s.dep, "paused"))
			var laterAccepted, busy bool
			return func() (err error) {
					laterAccepted, err = s.other.Report(s.f.t.Context(), s.f.machine(), later)
					if busy = errors.Is(err, queue.ErrAppsBusy); busy {
						return nil
					}
					return err
				}, func(reportFirst, accepted bool) {
					if busy != reportFirst {
						s.f.t.Errorf("the later report was told to report again: %t, want %t", busy, reportFirst)
					}
					if accepted != reportFirst || !laterAccepted {
						s.f.t.Errorf("accepted = %t and %t for the later number, want %t and true", accepted, laterAccepted, reportFirst)
					}
					if !s.f.query(`SELECT report_seq = $1 FROM machines WHERE id = $2`, later.Seq, s.f.machine()) {
						s.f.t.Error("the machine does not keep the larger number")
					}
					if !reportFirst {
						wantState(s, "paused")
						s.f.wantCheck(s.app, "")
						return
					}
					wantState(s, "stopped")
					s.f.wantCheck(s.app, queue.PurposeCheck)
					s.r.report(time.Second, seen(s.app, s.dep, "paused"))
					wantState(s, "paused")
				}
		},
		"a poll": func(s racing) (func() error, func(bool, bool)) {
			return func() error {
					_, err := s.other.Poll(s.f.t.Context(), s.f.machine(), "agent-1", nil, &queue.Capacity{Commands: 4, Builds: 1})
					return err
				}, func(_, accepted bool) {
					if !accepted {
						s.f.t.Error("the report of the polling agent was not used")
					}
					if !s.f.query(`SELECT agent_seen_at = $1 AND free_commands = 4 FROM machines WHERE id = $2`, *s.f.clock.Now(), s.f.machine()) {
						s.f.t.Error("the poll was not recorded")
					}
					wantState(s, "stopped")
					s.f.wantCheck(s.app, queue.PurposeCheck)
				}
		},
		// 보고가 먼저여도 다른 서버가 이미 차례를 쥐고 있어 그 앱에는 낡은 보고다(요구 5).
		"a deployment": func(s racing) (func() error, func(bool, bool)) {
			id := s.f.pushUser(s.app)[0].ID
			turn, err := s.other.ClaimTurn(s.f.t.Context(), workOnly)
			if err != nil || turn == nil {
				s.f.t.Fatal(turn, err)
			}
			var job *queue.Job
			return func() (err error) {
					job, err = s.other.StartNext(s.f.t.Context(), *turn)
					return err
				}, func(_, accepted bool) {
					if !accepted {
						s.f.t.Error("the report was not used for the machine")
					}
					if job == nil || job.DeploymentID != id {
						s.f.t.Fatalf("started %+v, want deployment %d", job, id)
					}
					if !s.f.query(`SELECT turn_holder = 'server-2' AND generation = $2 FROM apps WHERE id = $1`, s.app.ID, turn.Generation) {
						s.f.t.Error("the deployment lost its turn")
					}
					if err := s.other.Renew(s.f.t.Context(), *job); err != nil {
						s.f.t.Errorf("renewing the turn of the deployment: %v", err)
					}
					if got := s.f.status(id); got != store.StatusRunning {
						s.f.t.Errorf("the deployment is %s, want running", got)
					}
					if got := s.f.container(s.app); got != s.before || marked(s) {
						s.f.t.Errorf("recorded %+v, to check %t; want %+v and no mark", got, marked(s), s.before)
					}
				}
		},
		// 보고가 먼저면 아직 서비스 중인 앱의 상태다. 접수된 뒤에는 서비스 중인 앱이 아니라 적지도 표시하지도 않는다(요구 2).
		"a takedown*": func(s racing) (func() error, func(bool, bool)) {
			version := s.f.removal(s.app).Version
			return func() error {
					return s.other.TakeDown(s.f.t.Context(), s.app.ID, "abuse", s.admin.ID, version)
				}, func(reportFirst, accepted bool) {
					if !accepted {
						s.f.t.Error("the report was not used for the machine")
					}
					if got := s.f.removal(s.app); !got.Down || got.Offline || got.Version != version+1 || got.RestoreID != s.dep {
						s.f.t.Errorf("removal = %+v, want an accepted takedown of deployment %d", got, s.dep)
					}
					if reportFirst {
						wantState(s, "stopped")
					} else {
						wantState(s, "running")
					}
					if marked(s) != reportFirst {
						s.f.t.Errorf("marked to check = %t, want %t", marked(s), reportFirst)
					}
					s.f.wantCheck(s.app, queue.PurposeOffline)
				}
		},
		// 대기 중인 롤백은 앱을 아직 바꾸지 않아, 어느 순서든 보고는 서비스 중인 버전의 지금 상태다.
		"a rollback*": func(s racing) (func() error, func(bool, bool)) {
			var id int64
			return func() (err error) {
					id, err = s.other.RequestRollback(s.f.t.Context(), s.app.ID, s.previous)
					return err
				}, func(_, accepted bool) {
					if !accepted {
						s.f.t.Error("the report was not used for the machine")
					}
					if got := s.f.deployment(s.app, id); got.Kind != store.KindRollback || got.Status != store.StatusQueued {
						s.f.t.Errorf("the rollback is %s %s, want queued", got.Kind, got.Status)
					}
					if got := s.f.serving(s.app); got != s.dep {
						s.f.t.Errorf("deployment %d is serving, want %d", got, s.dep)
					}
					wantState(s, "stopped")
					if !marked(s) {
						s.f.t.Error("the stopped app is not marked to check")
					}
					s.f.runRollback(id, deploy.Succeeded)
					if got := s.f.serving(s.app); got != id {
						s.f.t.Errorf("deployment %d is serving after the rollback, want %d", got, id)
					}
				}
		},
	} {
		for _, reportFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/report first %t", name, reportFirst), func(t *testing.T) {
				f := newTimedFixture(t)
				f.q.RestartEnabled = true
				admin, owner := f.people()
				app, previous := f.servingUserApp("blog", owner)
				dep := f.serveUser(app)
				f.checked()
				s := racing{f: f, r: f.reporter(), app: app, dep: dep, admin: admin, previous: previous, other: queue.New(f.st, "server-2")}
				s.other.RestartEnabled = true
				s.r.report(0, running(app, dep))
				s.before = f.container(app)
				s.f.clock.Advance(time.Second)
				s.r.poll()
				stopped := s.r.next(seen(app, dep, "stopped"))
				var accepted bool
				first := func() (err error) {
					accepted, err = f.q.Report(t.Context(), f.machine(), stopped)
					return err
				}
				second, check := prepare(s)
				if !reportFirst {
					first, second = second, first
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				tx, err := f.st.Pool().Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.WithoutCancel(ctx))
				var pid int
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM machines WHERE id = $1 FOR NO KEY UPDATE`, f.machine()).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 2)
				waiting, left := 1, 2
				go func() { done <- first() }()
				if !reportFirst && strings.HasSuffix(name, "*") {
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					waiting, left = 0, 1
				}
				f.waitBlocked(pid, waiting)
				go func() { done <- second() }()
				f.waitBlocked(pid, waiting+1)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				for range left {
					select {
					case err := <-done:
						if err != nil {
							t.Fatalf("one of the two failed: %v", err)
						}
					case <-ctx.Done():
						t.Fatal("the two did not finish")
					}
				}
				check(reportFirst, accepted)
			})
		}
	}
}

// 요구 6: 쉬는 서버는 뒷정리할 것이 있을 때만 뒷정리를 부른다. 만료된 차례나 끊긴 빌드 하나만 있어도 알아보고, 정리하면 할 것이 없다.
func TestHousekeepingDue(t *testing.T) {
	due := func(f *fixture, what string, want bool) {
		f.t.Helper()
		if got, err := f.q.HousekeepingDue(f.t.Context()); err != nil || got != want {
			f.t.Errorf("%s: due = %t, %v; want %t", what, got, err, want)
		}
	}
	t.Run("nothing to do", func(t *testing.T) {
		f := newTimedFixture(t)
		due(f, "no apps", false)
		f.serve(f.app("blog"))
		due(f, "a serving app", false)
	})
	t.Run("an expired turn", func(t *testing.T) {
		f := newTimedFixture(t)
		f.serve(f.app("blog"))
		f.connectAgent()
		if turn := f.turn(); turn == nil {
			t.Fatal("no turn to lose")
		}
		due(f, "a held turn", false)
		f.expire()
		due(f, "an expired turn", true)
		if took, err := f.q.TakeOverExpired(t.Context()); err != nil || !took {
			t.Fatalf("TakeOverExpired = %t, %v", took, err)
		}
		due(f, "after taking it over", false)
	})
	t.Run("an interrupted build", func(t *testing.T) {
		f := newTimedFixture(t)
		admin, owner := f.people()
		f.q.SetExternalBuilds(true)
		app := f.userApp("blog", owner)
		job := f.claim()
		if err := f.q.ReserveBuild(t.Context(), *job, time.Minute); err != nil {
			t.Fatal(err)
		}
		due(f, "a running build", false)
		f.takeDown(app, admin) // 배포는 취소되지만 외부 빌드는 끝난 것을 모른다
		if err := f.q.Release(t.Context(), *job); err != nil && !errors.Is(err, queue.ErrLost) {
			t.Fatal(err)
		}
		f.clock.Advance(time.Minute)
		if took, err := f.q.TakeOverExpired(t.Context()); err != nil || took {
			t.Fatalf("TakeOverExpired = %t, %v; want only the build left", took, err)
		}
		open := func() bool {
			return f.query(`SELECT build_started_at IS NOT NULL AND build_finished_at IS NULL FROM deployments WHERE id = $1`, job.DeploymentID)
		}
		if !open() {
			t.Fatal("the interrupted build is not open")
		}
		due(f, "an interrupted build", true)
		if err := f.q.UpdateWaitingReasons(t.Context()); err != nil {
			t.Fatal(err)
		}
		if open() {
			t.Error("the interrupted build is still open after the cleanup")
		}
		due(f, "after the cleanup", false)
	})
}

// serveUser는 사용자 앱에 새 버전을 배포해 서비스 중으로 만든다.
func (f *fixture) serveUser(app store.App) int64 {
	f.t.Helper()
	f.pushUser(app)
	job := f.claim()
	if job == nil || job.AppID != app.ID {
		f.t.Fatalf("claim = %+v, want a deployment of %s", job, app.Name)
	}
	f.finish(*job, deploy.Succeeded)
	return job.DeploymentID
}

// 요구 7과 기준 10: 확인 시각은 보고가 그 앱의 지금 상태를 확인한 때만 보고 시각을 따라간다.
func TestReportFreshensCheckedAt(t *testing.T) {
	f := newTimedFixture(t)
	f.q.RestartEnabled = true
	admin, owner := f.people()
	app, dep := f.servingUserApp("blog", owner)
	f.checked()
	r := f.reporter()
	r.report(0, running(app, dep))
	own := *f.clock.Now()
	want := func(what string, at time.Time) {
		t.Helper()
		if got := f.container(app).CheckedAt; !got.Equal(at) {
			t.Errorf("%s: checked at %s, want %s", what, got, at)
		}
	}
	want("a new state", own)
	r.report(10*time.Second, running(app, dep))
	want("a healthy app", *f.clock.Now())
	fresh := *f.clock.Now()
	f.clock.Advance(5 * time.Second)
	want("between reports", fresh)

	broken := running(app, dep)
	broken.ProxyDetached = true
	r.report(5*time.Second, broken)
	want("an app to check", own)
	turn := f.turn()
	if turn == nil {
		t.Fatal("no check for the app")
	}
	r.report(10*time.Second, broken)
	want("an app in a turn", own)
	f.finishCheck(*turn)
	want("after the check", *f.clock.Now())

	next := f.serveUser(app)
	f.checked()
	stale := r.next(running(app, dep))
	r.send(stale) // 배포가 끝나기 전의 DB 시각이라 앱에는 쓰지 않지만 머신의 보고 시각은 바뀐다
	want("a new version whose state is not recorded", own)
	r.report(time.Second, running(app, next))
	want("the new version", *f.clock.Now())
	last := *f.clock.Now()

	f.takeDown(app, admin)
	r.report(time.Second, seen(app, next, "stopped"))
	want("an app to pause", last)
	f.goOffline(app)
	r.report(time.Minute)
	want("a paused app", last)
}

// 요구 4와 기준 2: 보고하는 머신 100대의 정상 앱 1만 개에서 빈손으로 끝나는 찾기는 배포 이력을 앱마다 읽지 않고,
// 보고 하나는 다른 머신의 앱도, 앱이 모두 바뀌었을 때 그 앱들의 지난 배포도 읽지 않는다. 이력에는 빌드한 배포와 빌드 없이 건너뛴 배포가 섞여 있다.
func TestSearchAndReportReadLittle(t *testing.T) {
	const apps, machines, history = 10_000, 100, 5
	f := newFixture(t)
	f.exec(`INSERT INTO machines (name) SELECT 'machine-' || n FROM generate_series(2, $1::int) n`, machines)
	f.exec(`
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id, next_check_at, pruned_at)
		SELECT 'app-' || n, '/r', '/r/' || n, 'main', '/up', 80, (SELECT id FROM machines ORDER BY id OFFSET n % $1::int LIMIT 1),
		       now() - interval '1 minute', now() - interval '1 minute' FROM generate_series(1, $2::int) n`, machines, apps)
	f.exec(`
		INSERT INTO deployments (app_id, commit_sha, kind, status, container, image, build_started_at, build_finished_at, finished_at)
		SELECT a.id, 'sha', 'redeploy', 'succeeded', 'liftoff-' || a.name || '-' || n, 'sha256:' || n,
		       now() - interval '2 hours', now() - interval '2 hours', now() - interval '1 hour' FROM generate_series(1, $1::int) n, apps a`, history)
	f.exec(`UPDATE apps a SET serving_deployment_id = (SELECT max(id) FROM deployments d WHERE d.app_id = a.id)`)
	f.exec(`INSERT INTO deployments (app_id, commit_sha, kind, status, finished_at) SELECT a.id, 'sha', 'redeploy', 'skipped', now() - interval '1 hour' FROM apps a`)
	f.exec(`UPDATE machines SET reports_until = now() + interval '1 hour', agent_seen_at = now()`)
	f.exec(`ANALYZE`)
	if turn := f.turn(); turn != nil {
		t.Fatalf("claimed %+v, want an empty search", turn)
	}
	plans, err := f.q.SearchPlans(t.Context(), everything)
	if err != nil {
		t.Fatal(err)
	}
	parse := func(raw []byte, table string) (read, ms float64) {
		var plan []struct {
			Plan planNode
			Time float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		return plan[0].Plan.rowsRead(table), plan[0].Time
	}
	for _, raw := range plans {
		read, ms := parse(raw, "deployments")
		if !bytes.Contains(raw, []byte(`"deployments"`)) {
			t.Errorf("the plan does not look at deployments: %s", raw)
		}
		t.Logf("%.0f deployments read in %.0fms", read, ms)
		if read > apps/10 {
			t.Errorf("an empty search read %.0f rows of deployment history for %d healthy apps:\n%s", read, apps, raw)
		}
	}

	raw, current, err := f.q.ReportPlans(t.Context(), f.machine(), time.Now().Add(-5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	read, ms := parse(raw, "apps")
	t.Logf("%.0f apps read in %.1fms for a report", read, ms)
	if want := float64(apps / machines); read != want {
		t.Errorf("a report read %.0f apps, want the %.0f of its machine:\n%s", read, want, raw)
	}
	read, ms = parse(current, "deployments")
	t.Logf("%.0f deployments read in %.1fms for a report that changes every app", read, ms)
	if read != 0 {
		t.Errorf("a report read %.0f old deployments of the changed apps, want none:\n%s", read, current)
	}
}

// planNode는 실행 계획의 한 단계다.
type planNode struct {
	Relation string     `json:"Relation Name"`
	Rows     float64    `json:"Actual Rows"`
	Loops    float64    `json:"Actual Loops"`
	Filtered float64    `json:"Rows Removed by Filter"`
	Plans    []planNode `json:"Plans"`
}

// rowsRead는 이 단계와 그 아래에서 table의 행을 읽은 수다.
func (n planNode) rowsRead(table string) float64 {
	total := 0.0
	if n.Relation == table {
		total = (n.Rows + n.Filtered) * n.Loops
	}
	for _, child := range n.Plans {
		total += child.rowsRead(table)
	}
	return total
}
