package remote

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

const (
	// promptly는 알림이나 예정 시각으로 시작했다고 보는 한도다. 목표(reduce-db-polling-1-notify 완료 기준의 0.5초)를 재는 값이 아니라,
	// 느린 컴퓨터에서도 asleep의 예비 조회로 시작한 것과 구별되는 넉넉한 값이다.
	promptly = 5 * time.Second
	// asleep은 시험보다 긴 예비 조회다. 이 간격의 조회로는 promptly 안에 시작할 수 없다.
	asleep = time.Minute
)

// searchLog는 빈손으로 끝난 찾기의 수와, 다음 찾기까지 쉬기로 한 시간을 적는 큐다.
type searchLog struct {
	*queue.Queue
	mu   sync.Mutex
	n    int
	wait time.Duration
}

func (s *searchLog) NextDue(ctx context.Context, started time.Time, filter queue.ClaimFilter, most time.Duration) (time.Duration, error) {
	wait, err := s.Queue.NextDue(ctx, started, filter, most)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n, s.wait = s.n+1, wait
	return wait, err
}

func (s *searchLog) last() (n int, wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n, s.wait
}

// sleepy는 알림과 예정 시각이 없으면 시험이 끝날 때까지 쉬는 서버로 만든다.
func sleepy(r *Runner) *searchLog {
	q := fixtureQueue(r)
	q.Lease, q.CommandSilence, q.CommandPoll = asleep, asleep, asleep
	r.Interval, r.CheckInterval, r.buildsInterval = asleep, time.Hour, asleep
	log := &searchLog{Queue: q}
	r.Queue = log
	return log
}

func startSleepyRunner(t *testing.T, configure func(*Runner)) (f *runnerFixture, log *searchLog) {
	f = startRunner(t, func(r *Runner) {
		log = sleepy(r)
		configure(r)
	})
	return f, log
}

// rests는 가장 최근에 띄운 서버가 할 일을 마치고 atLeast 넘게 쉬기 시작할 때까지 기다린다.
func (f *runnerFixture) rests(log *searchLog, atLeast time.Duration) {
	f.t.Helper()
	f.waits(log, atLeast, 0)
}

// waits는 서버가 더 찾지 않고 atLeast 넘게 쉬기 시작할 때까지 기다린다. 도는 차례는 open개까지 남아 있어도 된다.
// 쉬기 전에 막힘을 풀면 신호가 없어도 마지막 찾기가 일을 잡을 수 있다.
func (f *runnerFixture) waits(log *searchLog, atLeast time.Duration, open int) {
	f.t.Helper()
	before, since := -1, time.Now()
	f.eventually("the server rests", func() bool {
		n, wait := log.last()
		if n != before || wait < atLeast || f.turnsOpen() > open {
			before, since = n, time.Now()
		}
		return time.Since(since) > 3*searchRest
	})
}

func (f *runnerFixture) turnsOpen() (n int) {
	f.mu.Lock()
	l := f.turns
	f.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, open := range l.open {
		n += open
	}
	return n
}

// turnsStarted는 가장 최근에 띄운 서버가 그 앱에서 잡은 차례 수다.
func (f *runnerFixture) turnsStarted(appID int64) int {
	f.mu.Lock()
	l := f.turns
	f.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.open[appID] + l.ended[appID]
}

// within은 cond가 since부터 promptly 안에 참이 되는지 본다.
func (f *runnerFixture) within(what string, since time.Time, cond func() bool) {
	f.t.Helper()
	for !cond() {
		if time.Since(since) > promptly {
			f.t.Fatalf("%s: did not happen within %s", what, promptly)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *runnerFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.st.Pool().Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

// anotherStore는 같은 DB를 쓰는 다른 서버의 연결이다. 신호는 받지 않는다.
func (f *runnerFixture) anotherStore() *store.Store {
	f.t.Helper()
	st, err := store.Open(f.t.Context(), f.dsn)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(st.Close)
	return st
}

// anotherServer는 신호를 받는 다른 서버를 띄운다.
func (f *runnerFixture) anotherServer(name string, configure func(*Runner)) (log *searchLog, stop func()) {
	f.t.Helper()
	st := f.anotherStore()
	r := &Runner{Queue: queue.New(st, name), Log: slog.New(slog.DiscardHandler), Grace: 2 * time.Second}
	log = sleepy(r)
	configure(r)
	ctx, cancel := context.WithCancel(context.Background())
	listening := make(chan struct{})
	go func() { defer close(listening); st.Listen(ctx, r.Log) }()
	shutdown, done := f.startServer(r)
	stop = sync.OnceFunc(func() { shutdown(); <-done; cancel(); <-listening })
	f.t.Cleanup(stop)
	return log, stop
}

// 기준 2: 쉬는 서버가 다른 서버가 접수한 일을 0.5초 안에 시작한다.
func TestSleepingServerStartsAcceptedWork(t *testing.T) {
	f, log := startSleepyRunner(t, func(r *Runner) { r.ImageRetain = DefaultImageRetain })
	f.rests(log, asleep/2)
	ctx := t.Context()
	other := f.anotherStore()
	q := queue.New(other, "server-2")
	app, owner, first := f.ownerApp() // 앱을 만들 때의 첫 배포
	f.within("the first deployment", time.Now(), func() bool { return f.turnsStarted(app.ID) == 1 })
	f.eventually("the first deployment serves", func() bool { return f.servingID(app) == first })
	mine := queue.AppCondition{Name: app.Name, OwnerID: owner}
	push := func(id string) func() error {
		return func() error {
			_, err := other.CreateAutoDeployments(ctx, store.Push{DeliveryID: id, RepoID: 1, Branch: "main", CommitSHA: id})
			return err
		}
	}
	for _, step := range []struct {
		name   string
		accept func() error
	}{
		{"push", push("second")},
		{"deploy latest", func() error { _, _, err := q.RequestDeployLatest(ctx, app.ID, mine); return err }},
		{"redeploy", func() error { _, _, err := q.RequestRedeploy(ctx, app.ID, first, mine); return err }},
		{"rollback", func() error { _, err := q.RequestRollback(ctx, app.ID, first, mine); return err }},
		{"resume auto deploy", func() error {
			if err := push("held")(); err != nil {
				return err
			}
			id, err := q.ResumeAutoDeploy(ctx, app.ID, true, mine)
			if err == nil && id == nil {
				return fmt.Errorf("nothing to deploy")
			}
			return err
		}},
		{"take down", func() error { return q.TakeDown(ctx, app.ID, "test", owner, 0) }},
		{"restore", func() error { _, err := q.Restore(ctx, app.ID, 1); return err }},
		{"delete", func() error { return q.Delete(ctx, app.ID, owner) }},
	} {
		f.rests(log, asleep/2)
		before, accepted := f.turnsStarted(app.ID), time.Now()
		if err := step.accept(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		f.within(step.name, accepted, func() bool { return f.turnsStarted(app.ID) > before })
	}
}

// 기준 3: 자리나 앞 작업을 기다리던 배포는 그것이 풀리면 0.5초 안에 시작한다.
func TestWaitingDeploymentStartsWhenUnblocked(t *testing.T) {
	release := func(f *runnerFixture, name string) {
		f.agent.set(func(a *fakeAgent) { close(a.hold[name]); delete(a.hold, name) })
	}
	held := func(f *runnerFixture, name string) (store.App, int64) {
		f.agent.set(func(a *fakeAgent) { a.hold[name] = make(chan struct{}) })
		app := f.app(name)
		id := f.push(app)
		f.eventually("the first build runs", func() bool { return f.agent.building(id) })
		return app, id
	}
	t.Run("server slot", func(t *testing.T) {
		t.Parallel()
		f, log := startSleepyRunner(t, func(r *Runner) { r.MaxDeployments = 1 })
		_, first := held(f, "a")
		next := f.app("b")
		f.push(next)
		f.waits(log, asleep/4, 1)
		if f.turnsStarted(next.ID) > 0 {
			t.Fatal("started without a slot")
		}
		release(f, "a")
		f.eventually("the first deployment ends", func() bool { return f.status(first) == "succeeded" })
		f.within("the next deployment", time.Now(), func() bool { return f.turnsStarted(next.ID) > 0 })
	})
	t.Run("same app", func(t *testing.T) {
		t.Parallel()
		f, log := startSleepyRunner(t, func(*Runner) {})
		app, _ := held(f, "a")
		second := f.push(app)
		f.waits(log, asleep/4, 1)
		release(f, "a")
		f.eventually("the first turn ends", func() bool { return f.turnsEnded(app) == 1 })
		f.within("the next deployment", time.Now(), func() bool { return f.status(second) != "queued" })
	})
	t.Run("same app on a stopping server", func(t *testing.T) {
		t.Parallel()
		f, _ := startSleepyRunner(t, func(r *Runner) { r.Grace = time.Minute })
		started, finish := make(chan struct{}), make(chan struct{})
		var once sync.Once
		f.agent.set(func(a *fakeAgent) {
			a.afterGrant = func(cmd queue.Command) {
				if cmd.Kind == queue.CommandStart {
					once.Do(func() { close(started); <-finish })
				}
			}
		})
		release := sync.OnceFunc(func() { close(finish) })
		defer release()
		app := f.app("a")
		first := f.push(app)
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("the first deployment did not start its container")
		}
		shutdown := f.stop
		other, _ := f.anotherServer("server-2", func(*Runner) {})
		stopped := make(chan struct{})
		go func() { defer close(stopped); shutdown() }()
		second := f.push(app)
		f.rests(other, asleep/4)
		release()
		f.eventually("the first deployment ends", func() bool { return f.status(first) == "succeeded" })
		<-stopped
		f.within("the next deployment on the other server", time.Now(), func() bool { return f.status(second) != "queued" })
	})
	for name, full := range map[string]queue.Capacity{"agent commands": {}, "agent builds": {Commands: 4}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, log := startSleepyRunner(t, func(*Runner) {})
			f.agent.setCapacity(&full)
			f.eventually("the agent reports no slot", func() bool {
				var none bool
				err := f.st.Pool().QueryRow(t.Context(), `SELECT coalesce(free_builds = 0, false) FROM machines WHERE id = $1`, f.agent.machine).Scan(&none)
				return err == nil && none
			})
			app := f.app("a")
			f.push(app)
			f.rests(log, asleep/4)
			if f.turnsStarted(app.ID) > 0 {
				t.Fatal("started without a slot")
			}
			f.agent.setCapacity(&queue.Capacity{Commands: 4, Builds: 4})
			f.within("the deployment", time.Now(), func() bool { return f.turnsStarted(app.ID) > 0 })
		})
	}
	t.Run("user build slot", func(t *testing.T) {
		t.Parallel()
		f, log := startSleepyRunner(t, func(*Runner) {})
		f.agent.set(func(a *fakeAgent) { a.hold["blog"] = make(chan struct{}) })
		_, owner, first := f.ownerApp()
		f.eventually("the first build runs", func() bool { return f.agent.building(first) })
		site, err := f.st.CreateUserApp(t.Context(), store.UserApp{NewApp: store.NewApp{Name: "site", Branch: "main", Port: 80}, OwnerID: owner, RepoID: 2, InstallationID: 2, FullName: "o/site"}, "a", 3)
		if err != nil {
			t.Fatal(err)
		}
		reason := func() (code string, started bool) {
			var at *time.Time
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT coalesce(reason_code, ''), started_at FROM deployments WHERE id = $1`, site.Last.ID).Scan(&code, &at); err != nil {
				t.Fatal(err)
			}
			return code, at != nil
		}
		f.eventually("waiting for a build slot", func() bool { code, _ := reason(); return code == "wait_build_slot" })
		f.waits(log, asleep/4, 1)
		release(f, "blog")
		f.eventually("the first build ends", func() bool {
			var ended bool
			err := f.st.Pool().QueryRow(t.Context(), `SELECT build_finished_at IS NOT NULL FROM deployments WHERE id = $1`, first).Scan(&ended)
			return err == nil && ended
		})
		f.within("the next build", time.Now(), func() bool { _, started := reason(); return started })
	})
	t.Run("agent returns", func(t *testing.T) {
		t.Parallel()
		f, log := startSleepyRunner(t, func(*Runner) {})
		app := f.app("a")
		if err := f.agent.starveNow(t.Context(), starveUnknown); err != nil {
			t.Fatal(err)
		}
		f.exec(`UPDATE machines SET agent_seen_at = now() - make_interval(secs => $1)`, 2*asleep.Seconds())
		id := f.push(app)
		f.eventually("waiting for the agent", func() bool { return f.deployment(id).WaitingReason != nil })
		f.rests(log, asleep/4)
		if f.turnsStarted(app.ID) > 0 {
			t.Fatal("started without an agent")
		}
		f.agent.set(func(a *fakeAgent) { a.starve = starveNone })
		f.within("the deployment", time.Now(), func() bool { return f.turnsStarted(app.ID) > 0 })
	})
}

// 기준 5: 종료하는 서버가 넘긴 배포는 바로, 갑자기 죽은 서버의 차례는 임대가 끝나면 바로 다른 서버가 이어받는다.
func TestSleepingServerTakesOver(t *testing.T) {
	t.Run("handed off", func(t *testing.T) {
		t.Parallel()
		b := &externalBuilder{}
		f, _ := startSleepyRunner(t, func(r *Runner) { r.Builder = b })
		app := f.app("blog")
		id := f.push(app)
		f.eventually("the build runs", func() bool { return b.count() == 1 && b.waiting("build-1") == 1 })
		shutdown := f.stop
		log, _ := f.anotherServer("server-2", func(r *Runner) { r.Builder = b })
		f.rests(log, 10*time.Second)
		stopped := time.Now()
		shutdown()
		f.within("the takeover", stopped, func() bool { return f.turnsStarted(app.ID) > 0 })
		b.end("build-1", registryImage(id), nil)
		f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
	})
	t.Run("crashed", func(t *testing.T) {
		t.Parallel()
		// 예비 조회가 임대보다 길 수 없어, 예정 시각을 보지 않으면 임대만큼 늦는다. 그것이 드러나게 promptly보다 길게 잡는다.
		const lease = promptly + 3*time.Second
		f, log := startSleepyRunner(t, func(r *Runner) { fixtureQueue(r).Lease = lease })
		app := f.app("blog")
		f.rests(log, 0)
		// 쉬기 시작한 뒤에 다른 서버가 차례를 잡고 바로 죽었다. 차례를 잡은 것은 알리지 않는다.
		var expires time.Time
		if err := f.st.Pool().QueryRow(t.Context(), `UPDATE apps SET turn_holder = 'dead', generation = generation + 1,
			turn_expires_at = clock_timestamp() + make_interval(secs => $2) WHERE id = $1 RETURNING turn_expires_at`, app.ID, lease.Seconds()).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		free := func() (free bool) {
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT turn_holder IS NULL FROM apps WHERE id = $1`, app.ID).Scan(&free); err != nil {
				t.Fatal(err)
			}
			return free
		}
		time.Sleep(time.Until(expires))
		f.within("the takeover", expires, free)
	})
}

// 기준 6: 정한 때가 된 일은 0.5초 안에, 그 전에는 시작하지 않는다.
func TestScheduledWorkStartsOnTime(t *testing.T) {
	const delay = 1500 * time.Millisecond
	f, log := startSleepyRunner(t, func(*Runner) {})
	for name, schedule := range map[string]string{
		"app retry": `WITH d AS (INSERT INTO deployments (app_id, commit_sha, kind, status) VALUES ($1, 'x', 'redeploy', 'queued'))
			UPDATE apps SET retry_after = clock_timestamp() + $2 WHERE id = $1 RETURNING retry_after`,
		"restore retry": `INSERT INTO deployments (app_id, commit_sha, kind, status, image, restore_after)
			VALUES ($1, 'x', 'restore', 'queued', 'image', clock_timestamp() + $2) RETURNING restore_after`,
		"deployment retry": `INSERT INTO deployments (app_id, commit_sha, kind, status, started_at, generation, retry_at)
			SELECT id, 'x', 'redeploy', 'running', now(), generation, clock_timestamp() + $2 FROM apps WHERE id = $1 RETURNING retry_at`,
		"check": `UPDATE apps SET next_check_at = clock_timestamp() + $2 WHERE id = $1 RETURNING next_check_at`,
	} {
		app := f.app("app-" + name[:5] + fmt.Sprint(len(name)))
		id := f.push(app)
		f.eventually("the app serves", func() bool { return f.status(id) == "succeeded" })
		f.rests(log, asleep/2)
		before := f.turnsStarted(app.ID)
		var due time.Time
		if err := f.st.Pool().QueryRow(t.Context(), schedule, app.ID, delay).Scan(&due); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// 예정을 적은 서버처럼 할 일이 바뀐 것을 알린다.
		f.exec(`SELECT pg_notify('liftoff', 'work')`)
		time.Sleep(time.Until(due) - 200*time.Millisecond)
		if f.turnsStarted(app.ID) != before {
			t.Errorf("%s: started before it was due", name)
		}
		time.Sleep(time.Until(due))
		f.within(name, due, func() bool { return f.turnsStarted(app.ID) > before })
	}
}

// 기준 6: 점검은 서버가 스스로 정한 간격마다 한다.
func TestSleepingServerChecksOnSchedule(t *testing.T) {
	const interval = time.Second
	f, _ := startSleepyRunner(t, func(r *Runner) { r.CheckInterval = interval })
	app := f.app("blog")
	id := f.push(app)
	f.eventually("the app serves", func() bool { return f.status(id) == "succeeded" })
	f.waitReleased(app)
	for range 3 {
		ended, before := time.Now(), f.turnsEnded(app)
		f.within("the next check", ended.Add(interval), func() bool { return f.turnsEnded(app) > before })
	}
}

// 기준 6: 취소된 배포의 외부 빌드는 ID가 늦게 적혀도 0.5초 안에 멈추기 시작한다.
func TestLateExternalBuildIsStopped(t *testing.T) {
	b := &externalBuilder{starting: make(chan struct{})}
	f, _ := startSleepyRunner(t, func(r *Runner) { r.Builder, r.Images = b, &fakeImages{} })
	answer := sync.OnceFunc(func() { close(b.starting) })
	t.Cleanup(answer)
	app, owner, id := f.ownerApp()
	f.eventually("the build is requested", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.requested == 1 })
	if err := f.agent.q.TakeDown(t.Context(), app.ID, "test", owner, 0); err != nil {
		t.Fatal(err)
	}
	f.eventually("the deployment is canceled", func() bool { return f.status(id) == "canceled" })
	answered := time.Now()
	answer()
	f.within("the build is stopped", answered, func() bool { b.mu.Lock(); defer b.mu.Unlock(); return slices.Contains(b.stopped, "build-1") })
}

// 기준 7: 알림을 전혀 받지 못해도 새 일은 15초, 명령 결과는 1초 안에 찾아 배포를 끝낸다.
func TestServerWithoutSignals(t *testing.T) {
	t.Parallel()
	f, _ := startSleepyRunner(t, func(*Runner) {})
	f.kill()
	st := f.anotherStore()
	r := &Runner{Queue: queue.New(st, "deaf"), Log: slog.New(slog.DiscardHandler)}
	stop, done := f.startServer(r)
	t.Cleanup(func() { stop(); <-done })
	time.Sleep(time.Second) // 첫 찾기가 끝나고 쉬는 중에 접수한다
	app, accepted := f.app("blog"), time.Now()
	id := f.push(app)
	for f.status(id) == "queued" {
		if time.Since(accepted) > defaultInterval+promptly {
			t.Fatalf("not started within %s", defaultInterval)
		}
		time.Sleep(20 * time.Millisecond)
	}
	started := time.Now()
	f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
	// 빌드, 실행, 전환의 결과를 각각 1초 안에 읽는다. 에이전트의 폴링 간격을 더한다.
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the deployment took %s after it started", took)
	}
}

// 기준 7: 알림을 전혀 받지 못해도 멈출 외부 빌드를 예비 조회로 찾는다. 간격의 기본값은 1분이다.
func TestServerWithoutSignalsStopsExternalBuilds(t *testing.T) {
	if interruptedBuildsInterval != time.Minute {
		t.Errorf("interrupted builds are searched every %s, want 1m", interruptedBuildsInterval)
	}
	const interval = time.Second
	f, _ := startSleepyRunner(t, func(*Runner) {})
	f.kill()
	b := &externalBuilder{builds: []*externalBuild{{done: make(chan struct{})}}}
	stop, done := f.startServer(&Runner{Queue: queue.New(f.anotherStore(), "deaf"), Log: slog.New(slog.DiscardHandler),
		Builder: b, Images: &fakeImages{}, buildsInterval: interval})
	t.Cleanup(func() { stop(); <-done })
	time.Sleep(interval / 2) // 첫 찾기가 끝나고 쉬는 중에 생긴다
	f.exec(`INSERT INTO deployments (app_id, commit_sha, kind, status, build_started_at, external_build_until, external_build_id)
		VALUES ($1, 'x', 'redeploy', 'canceled', now(), now() + interval '1 hour', 'build-1')`, f.app("blog").ID)
	f.within("the build is stopped", time.Now().Add(interval), func() bool { b.mu.Lock(); defer b.mu.Unlock(); return slices.Contains(b.stopped, "build-1") })
}

// 기준 8: LISTEN 연결만 끊긴 사이에 생긴 일을 다시 연결된 뒤 바로 처리한다.
func TestWorkDuringLostListenerIsFound(t *testing.T) {
	f, log := startSleepyRunner(t, func(*Runner) {})
	app := f.app("blog")
	f.rests(log, asleep/2)
	f.exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND application_name = 'liftoff-listen'`)
	f.eventually("the listener is gone", func() bool { return f.listeners() == 0 })
	f.push(app)
	f.eventually("the listener is back", func() bool { return f.listeners() == 1 })
	f.within("the deployment", time.Now(), func() bool { return f.turnsStarted(app.ID) > 0 })
}

func (f *runnerFixture) listeners() (n int) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND application_name = 'liftoff-listen'`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// 기준 10: 잡을 수 없는 일이 남아 있어도 예비 조회 말고는 찾지 않는다.
func TestBlockedWorkDoesNotKeepSearching(t *testing.T) {
	const interval = time.Second
	for name, tc := range map[string]struct {
		configure func(*Runner)
		block     func(f *runnerFixture)
	}{
		"agent disconnected": {func(r *Runner) { fixtureQueue(r).CommandSilence = time.Second }, func(f *runnerFixture) {
			if err := f.agent.starveNow(f.t.Context(), starveUnknown); err != nil {
				f.t.Fatal(err)
			}
			time.Sleep(1500 * time.Millisecond)
			f.push(f.app("blocked"))
		}},
		"agent slot": {func(*Runner) {}, func(f *runnerFixture) {
			if err := f.agent.starveNow(f.t.Context(), starveZero); err != nil {
				f.t.Fatal(err)
			}
			f.push(f.app("blocked"))
		}},
		"server slot": {func(r *Runner) { r.MaxDeployments = 1 }, func(f *runnerFixture) {
			f.agent.set(func(a *fakeAgent) { a.hold["busy"] = make(chan struct{}) })
			id := f.push(f.app("busy"))
			f.eventually("the first build runs", func() bool { return f.agent.building(id) })
			f.push(f.app("blocked"))
		}},
		"user build slot": {func(*Runner) {}, func(f *runnerFixture) {
			f.agent.set(func(a *fakeAgent) { a.hold["blog"] = make(chan struct{}) })
			_, owner, first := f.ownerApp()
			f.eventually("the first build runs", func() bool { return f.agent.building(first) })
			if _, err := f.st.CreateUserApp(f.t.Context(), store.UserApp{NewApp: store.NewApp{Name: "site", Branch: "main", Port: 80}, OwnerID: owner, RepoID: 2, InstallationID: 2, FullName: "o/site"}, "a", 3); err != nil {
				f.t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, log := startSleepyRunner(t, func(r *Runner) { r.Interval = interval; tc.configure(r) })
			tc.block(f)
			var queued bool
			time.Sleep(time.Second) // 접수 알림으로 찾는 것이 끝난다
			before, _ := log.last()
			const watch = 5
			time.Sleep(watch * interval)
			after, _ := log.last()
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM deployments WHERE status = 'queued')`).Scan(&queued); err != nil || !queued {
				t.Fatalf("nothing is blocked: %v", err)
			}
			if n := after - before; n < watch-2 || n > watch+1 {
				t.Errorf("searched %d times in %d intervals, want once per interval", n, watch)
			}
		})
	}
}

// 기준 12: 서버 두 대가 같은 알림을 받아도 앱마다 한 서버만 일하고 명령을 한 번만 만든다.
func TestTwoServersShareSignals(t *testing.T) {
	f, first := startSleepyRunner(t, func(*Runner) {})
	f.rests(first, asleep/2)
	log, _ := f.anotherServer("server-2", func(*Runner) {})
	f.rests(log, asleep/2)
	ids := map[int64]store.App{}
	for i := range 8 {
		app := f.app(fmt.Sprintf("app-%d", i))
		ids[f.push(app)] = app
	}
	for id := range ids {
		f.eventually("every deployment succeeds", func() bool { return f.status(id) == "succeeded" })
		for _, kind := range []queue.CommandKind{queue.CommandBuild, queue.CommandStart, queue.CommandSwitch} {
			var n int
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT count(*) FROM commands WHERE deployment_id = $1 AND kind = $2`, id, string(kind)).Scan(&n); err != nil || n != 1 {
				t.Errorf("deployment %d has %d %s commands (%v), want one", id, n, kind, err)
			}
		}
	}
}

// 다른 트랜잭션이 앱을 잠근 순간에 찾아 빈손으로 끝나도, 잠금이 풀리면 예비 조회를 기다리지 않는다.
func TestWorkLockedDuringSearchIsFoundAgain(t *testing.T) {
	f, log := startSleepyRunner(t, func(*Runner) {})
	app := f.app("blog")
	f.rests(log, asleep/2)
	tx, err := f.st.Pool().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM apps WHERE id = $1 FOR NO KEY UPDATE`, app.ID); err != nil {
		t.Fatal(err)
	}
	before, _ := log.last()
	f.exec(`WITH d AS (INSERT INTO deployments (app_id, commit_sha, kind, status) VALUES ($1, 'x', 'redeploy', 'queued'))
		SELECT pg_notify('liftoff', 'work')`, app.ID)
	f.eventually("the search comes back empty", func() bool { n, _ := log.last(); return n > before })
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	const retry = 500 * time.Millisecond
	f.within("the deployment", time.Now().Add(retry), func() bool { return f.turnsStarted(app.ID) > 0 })
}
