package remote

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

const (
	reportGap = 100 * time.Millisecond
	// reportsGap은 시험에서 점검 간격이자, 보고가 끊긴 것으로 보는 시간이다.
	reportsGap = time.Second
)

// stateReports는 fixture의 머신에 있는 앱 전체의 상태를 보고한다.
type stateReports struct {
	f    *runnerFixture
	apps []store.App

	mu       sync.Mutex
	since    time.Time
	applied  time.Time // 서버가 마지막으로 받아들인 보고의 since
	seq      int64
	detached map[string]bool // 프록시가 네트워크에서 떨어진 앱
	hidden   map[string]bool // 보고에서 빼는 컨테이너
}

// reportingRunner는 보고 말고는 앱을 볼 까닭이 없는 서버와 머신을 띄운다. 예비 조회는 시험보다 길다.
func reportingRunner(t *testing.T, configure func(*Runner)) (*runnerFixture, *stateReports) {
	t.Helper()
	f := startRunner(t, func(r *Runner) {
		sleepy(r)
		r.CheckInterval = reportsGap
		configure(r)
	})
	f.realHost()
	s := &stateReports{f: f, detached: map[string]bool{}, hidden: map[string]bool{}}
	f.agent.set(func(fa *fakeAgent) {
		fa.capacity = &queue.Capacity{Commands: 8, Builds: 2}
		fa.poll = func(ctx context.Context, instance string, running []string, capacity *queue.Capacity) ([]queue.Command, error) {
			cmds, held, err := fa.q.OpenPoll(ctx, fa.machine, instance, running, capacity)
			if err == nil {
				s.mu.Lock()
				s.since = held.SeenAt()
				s.mu.Unlock()
			}
			return cmds, err
		}
		// 실제 에이전트는 대상을 조회할 때 프록시를 앱 네트워크에 다시 붙인다.
		fa.beforeGrant = func(cmd queue.Command) {
			if cmd.Kind == queue.CommandObserve {
				s.mu.Lock()
				defer s.mu.Unlock()
				delete(s.detached, commandApp(cmd))
			}
		}
	})
	return f, s
}

// send는 지금 상태를 한 번 보고한다.
func (s *stateReports) send() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.since.IsZero() {
		return nil
	}
	s.seq++
	report := protocol.StateReport{InstanceID: s.f.agent.instance(), Seq: s.seq, Since: s.since, Interval: 10 * time.Second, ProxyInstance: "proxy-1"}
	s.f.agent.set(func(fa *fakeAgent) {
		for _, app := range s.apps {
			state := protocol.AppState{ID: app.ID, Name: app.Name, ProxyDetached: s.detached[app.Name]}
			for _, name := range fa.containersOf(app.Name) {
				if !s.hidden[name] {
					state.Containers = append(state.Containers, protocol.ContainerState{Name: name, State: fa.containers[name]})
				}
			}
			if target := fa.targets[app.Name]; target != "" {
				state.Targets = []string{target}
			}
			report.Apps = append(report.Apps, state)
		}
	})
	ok, err := s.f.agent.q.Report(context.Background(), s.f.agent.machine, report)
	if errors.Is(err, queue.ErrAppsBusy) {
		return nil // 다음 보고가 맞춘다
	}
	if ok {
		s.applied = report.Since
	}
	return err
}

// start는 stop을 부르거나 시험이 끝날 때까지 reportGap마다 보고한다.
func (s *stateReports) start() (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			if err := s.send(); err != nil {
				s.f.t.Errorf("report: %v", err)
			}
			select {
			case <-quit:
				return
			case <-time.After(reportGap):
			}
		}
	}()
	stop = sync.OnceFunc(func() { close(quit); <-done })
	s.f.t.Cleanup(stop)
	return stop
}

// quiet는 점검할 앱도 도는 차례도 없을 때까지 기다린다.
func (f *runnerFixture) quiet() {
	f.t.Helper()
	f.eventually("no app is left to check", func() bool {
		var open int
		if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT count(*) FROM apps WHERE check_wanted OR turn_holder IS NOT NULL`).Scan(&open); err != nil {
			f.t.Fatal(err)
		}
		return open == 0 && f.turnsOpen() == 0
	})
}

// settled는 하던 일이 모두 끝난 뒤에 읽은 보고를 서버가 받아들이고도 점검할 앱이 없을 때까지 기다린다.
func (s *stateReports) settled() {
	s.f.t.Helper()
	seen := func() (since, applied time.Time) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.since, s.applied
	}
	turns := func() (n int) {
		for _, app := range s.apps {
			n += s.f.turnsStarted(app.ID)
		}
		return n
	}
	for before := -1; before != turns(); {
		s.f.quiet()
		before = turns()
		ended, _ := seen()
		s.f.eventually("a later report is accepted", func() bool { _, applied := seen(); return applied.After(ended) })
		s.f.quiet()
	}
}

func (f *runnerFixture) mismatched(app store.App) bool {
	f.t.Helper()
	got, err := f.st.AppByName(f.t.Context(), app.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	return got.ProxyMismatch
}

// 기준 3·4: 머신에서 상태가 바뀐 앱은 보고로 찾아 지금과 같은 방법으로 고치거나 기록하고, 정상 앱은 점검하지 않는다.
func TestReportedDifferenceIsRepaired(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(f *runnerFixture, s *stateReports, fa *fakeAgent, serving, previous string)
		done   func(f *runnerFixture, app store.App, serving, previous string) bool
		uses   queue.CommandKind // 고친 명령. 없으면 조회만 한다.
	}{
		"stopped container": {
			change: func(_ *runnerFixture, _ *stateReports, fa *fakeAgent, serving, _ string) {
				fa.containers[serving] = protocol.ContainerStopped
			},
			done: func(f *runnerFixture, app store.App, serving, _ string) bool {
				got := f.containerState(app)
				return f.containerOn(serving) == protocol.ContainerRunning && got.State == protocol.ContainerRunning && got.RestartAt != nil
			},
			uses: queue.CommandRestart,
		},
		"route is gone": {
			change: func(_ *runnerFixture, _ *stateReports, fa *fakeAgent, _, _ string) { delete(fa.targets, "blog") },
			done:   func(f *runnerFixture, app store.App, serving, _ string) bool { return f.target(app) == serving },
			uses:   queue.CommandRegister,
		},
		"proxy is detached": {
			change: func(_ *runnerFixture, s *stateReports, _ *fakeAgent, _, _ string) { s.detached["blog"] = true },
			done: func(*runnerFixture, store.App, string, string) bool {
				return true // 떨어진 채로 남았는지는 아래에서 본다
			},
		},
		"leftover container": {
			change: func(_ *runnerFixture, _ *stateReports, fa *fakeAgent, _, previous string) {
				fa.containers[previous] = protocol.ContainerRunning
			},
			done: func(f *runnerFixture, _ store.App, _, previous string) bool { return f.containerOn(previous) == "" },
			uses: queue.CommandSweep,
		},
		"another target": {
			change: func(_ *runnerFixture, _ *stateReports, fa *fakeAgent, _, _ string) {
				fa.targets["blog"] = "liftoff-blog-other"
			},
			done: func(f *runnerFixture, app store.App, _, _ string) bool {
				return f.mismatched(app) && f.target(app) == "liftoff-blog-other"
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, s := reportingRunner(t, func(*Runner) {})
			app, healthy := f.app("blog"), f.app("healthy")
			s.apps = []store.App{app, healthy}
			previous := f.serving(app)
			serving := f.serving(app)
			f.serving(healthy)
			s.start()
			f.quiet()
			if tc.uses == queue.CommandSweep {
				f.exec(`UPDATE deployments SET container_removed = false WHERE container = $1`, previous) // 지웠다는 답이 늦어 기록하지 못했다
			}
			time.Sleep(2 * reportsGap) // 바로 앞 점검에서 간격이 지난다
			checks, others := f.turnsStarted(app.ID), f.turnsStarted(healthy.ID)
			f.agent.set(func(fa *fakeAgent) { fa.seen = nil })

			changed := time.Now()
			s.mu.Lock()
			f.agent.set(func(fa *fakeAgent) { tc.change(f, s, fa, serving, previous) })
			s.mu.Unlock()
			f.within("the check", changed, func() bool { return f.turnsStarted(app.ID) > checks })
			t.Logf("checked %s after the change", time.Since(changed))
			f.within("the repair", changed, func() bool { return tc.done(f, app, serving, previous) })
			f.quiet()
			if tc.uses != "" {
				if n := len(f.agent.commandsOf(tc.uses, app.Name)); n != 1 {
					t.Errorf("%d %s commands, want 1", n, tc.uses)
				}
			}
			for _, kind := range []queue.CommandKind{queue.CommandRestart, queue.CommandRegister, queue.CommandSweep} {
				if n := len(f.agent.commandsOf(kind, app.Name)); kind != tc.uses && n != 0 {
					t.Errorf("%d %s commands, want none", n, kind)
				}
			}
			s.mu.Lock()
			if s.detached["blog"] {
				t.Error("the proxy is still detached")
			}
			s.mu.Unlock()
			after := f.turnsStarted(app.ID)
			time.Sleep(3 * reportsGap)
			if n := f.turnsStarted(app.ID); n != after {
				t.Errorf("%d more checks after the app was repaired", n-after)
			}
			if n := f.turnsStarted(healthy.ID); n != others {
				t.Errorf("the healthy app was checked %d times", n-others)
			}
			if name == "another target" {
				f.agent.set(func(fa *fakeAgent) { fa.targets["blog"] = serving })
				back := time.Now()
				f.within("the target matches again", back, func() bool { return !f.mismatched(app) })
			}
		})
	}
}

// containerOn은 머신에 있는 컨테이너의 상태다. 없으면 빈 값이다.
func (f *runnerFixture) containerOn(name string) (state string) {
	f.agent.set(func(fa *fakeAgent) { state = fa.containers[name] })
	return state
}

// 기준 3: 일시 중지한 앱의 컨테이너나 경로가 되살아나면 보고로 찾아 다시 지운다. 그대로 멈춰 있으면 점검하지 않는다.
func TestRevivedPausedAppIsRemovedAgain(t *testing.T) {
	for name, revive := range map[string]func(fa *fakeAgent, container string){
		"container": func(fa *fakeAgent, container string) { fa.containers[container] = protocol.ContainerRunning },
		"route":     func(fa *fakeAgent, container string) { fa.targets["blog"] = container },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, s := reportingRunner(t, func(*Runner) {})
			app, owner, first := f.ownerApp()
			s.apps = []store.App{app}
			f.eventually("the app serves", func() bool { return f.status(first) == "succeeded" })
			s.start()
			if err := f.agent.q.TakeDown(t.Context(), app.ID, "reason", owner, 0); err != nil {
				t.Fatal(err)
			}
			f.waitState(app, store.AppDown)
			s.settled()
			before := f.turnsStarted(app.ID)
			time.Sleep(3 * reportsGap)
			if n := f.turnsStarted(app.ID); n != before {
				t.Fatalf("the paused app was checked %d times", n-before)
			}
			container := deploy.ContainerName(app.Name, first)
			revived := time.Now()
			f.agent.set(func(fa *fakeAgent) { revive(fa, container) })
			f.within("removed again", revived, func() bool { return f.containerOn(container) == "" && f.target(app) == "" })
			t.Logf("removed %s after it came back", time.Since(revived))
			f.waitState(app, store.AppDown)
		})
	}
}

// 기준 3: 배포가 끝난 뒤 남은 컨테이너의 정리는 그것을 알리는 보고를 기다리지 않는다.
func TestCleanupAfterDeploymentDoesNotWaitForReport(t *testing.T) {
	f, s := reportingRunner(t, func(*Runner) {})
	app := f.app("blog")
	s.apps = []store.App{app}
	previous := f.serving(app)
	s.start()
	f.quiet()
	s.mu.Lock()
	s.hidden[previous] = true
	s.mu.Unlock()
	f.agent.set(func(fa *fakeAgent) { fa.host.removeFails = true })
	serving := f.serving(app)
	finished := time.Now()
	if f.containerOn(previous) == "" {
		t.Fatal("the deployment removed the previous container; nothing is left to clean up")
	}
	f.within("the previous container is removed", finished, func() bool { return f.containerOn(previous) == "" })
	t.Logf("removed %s after the deployment", time.Since(finished))
	if f.containerOn(serving) != protocol.ContainerRunning || f.target(app) != serving {
		t.Error("the new version does not serve")
	}
}

// 기준 5: 고쳐지지 않는 앱은 계속 점검하지만 점검 간격보다 자주 하지 않는다. 다음 점검은 간격이 지난 뒤 1초 안에 시작한다.
func TestUnrepairableAppIsCheckedOncePerInterval(t *testing.T) {
	const interval = 2 * time.Second
	f, s := reportingRunner(t, func(r *Runner) { r.CheckInterval = interval })
	app := f.app("blog")
	s.apps = []store.App{app}
	serving := f.serving(app)
	s.start()
	f.quiet()
	var mu sync.Mutex
	var started []time.Time
	f.agent.set(func(fa *fakeAgent) {
		repair := fa.beforeGrant
		fa.beforeGrant = func(cmd queue.Command) {
			repair(cmd)
			if cmd.Kind == queue.CommandRegister {
				mu.Lock()
				started = append(started, time.Now())
				mu.Unlock()
			}
		}
		delete(fa.targets, app.Name)
		fa.containers[serving] = protocol.ContainerDead // 대상이 될 수 없어 등록도 실패한다
	})
	time.Sleep(5 * interval)
	mu.Lock()
	defer mu.Unlock()
	if len(started) < 3 {
		t.Fatalf("checked at %v, want it to be checked again and again", started)
	}
	for i := range started[1:] {
		d := started[i+1].Sub(started[i])
		t.Logf("checked again after %s", d)
		if d < interval || d > interval+promptly {
			t.Errorf("checked again after %s, want at least %s", d, interval)
		}
	}
}

// 기준 9: 폴링은 오지만 보고가 끊긴 머신의 앱은 끊긴 것으로 볼 때가 되면 앱마다 점검하고, 보고가 돌아오면 멈춘다.
func TestPeriodicChecksReplaceMissingReports(t *testing.T) {
	f, s := reportingRunner(t, func(*Runner) {})
	app := f.app("blog")
	s.apps = []store.App{app}
	serving := f.serving(app)
	stop := s.start()
	s.settled()
	before := f.turnsStarted(app.ID)
	time.Sleep(4 * reportsGap)
	if n := f.turnsStarted(app.ID); n != before {
		t.Fatalf("checked %d times while the machine reported", n-before)
	}

	stop()
	stopped := time.Now()
	f.agent.set(func(fa *fakeAgent) { fa.containers[serving] = protocol.ContainerStopped })
	f.eventually("the app is checked", func() bool { return f.turnsStarted(app.ID) > before })
	if took := time.Since(stopped); took < reportsGap-2*reportGap || took > promptly {
		t.Errorf("checked %s after the last report, want about %s", took, reportsGap)
	} else {
		t.Logf("checked %s after the last report", took)
	}
	f.eventually("the container is started again", func() bool { return f.containerOn(serving) == protocol.ContainerRunning })
	checked := f.turnsStarted(app.ID)
	f.eventually("the checks go on", func() bool { return f.turnsStarted(app.ID) > checked+1 })

	s.start()
	s.settled()
	checked = f.turnsStarted(app.ID)
	time.Sleep(4 * reportsGap)
	if n := f.turnsStarted(app.ID); n != checked {
		t.Errorf("checked %d times after the reports came back", n-checked)
	}
}

// 기준 2: 정상 앱 100개를 10분 동안(10초마다 60번) 보고해도 점검하지 않고 앱 행을 쓰지 않는다.
// 기준 13의 일부: 그 앱 100개가 한꺼번에 멈추면 모두 30초 안에 고치기 시작한다.
func TestHundredAppsOfOneMachine(t *testing.T) {
	const apps = 100
	f, s := reportingRunner(t, func(*Runner) {})
	containers := make([]string, apps)
	ids := make([]int64, apps)
	for i := range apps {
		app := f.app(fmt.Sprintf("app%d", i))
		s.apps = append(s.apps, app)
		ids[i] = f.push(app)
		containers[i] = deploy.ContainerName(app.Name, ids[i])
	}
	deadline := time.Now().Add(time.Minute)
	for serving := 0; serving < apps; time.Sleep(100 * time.Millisecond) {
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT count(*) FROM apps WHERE serving_deployment_id IS NOT NULL`).Scan(&serving); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d apps serve", serving, apps)
		}
	}
	stop := s.start()
	f.eventually("every app was checked after its deployment", func() bool {
		var open int
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT count(*) FROM apps WHERE check_wanted OR turn_holder IS NOT NULL OR container_state IS DISTINCT FROM 'running'`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open == 0
	})
	stop()
	time.Sleep(reportsGap / 2) // 아직 끊긴 것으로 보지 않는다
	if err := s.send(); err != nil {
		t.Fatal(err)
	}
	rows := func() (all string) {
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT string_agg(ctid::text || xmin::text || xmax::text, ' ' ORDER BY id) FROM apps`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	commands := func() (n int) { f.agent.set(func(fa *fakeAgent) { n = len(fa.seen) }); return n }
	f.quiet()
	before, seen := rows(), commands()
	for range 60 {
		if err := s.send(); err != nil {
			t.Fatal(err)
		}
	}
	if rows() != before || commands() != seen {
		t.Fatalf("%d commands and written apps %t after 60 reports of healthy apps, want none", commands()-seen, rows() != before)
	}

	s.start()
	time.Sleep(2 * reportsGap)
	stopped := time.Now()
	f.agent.set(func(fa *fakeAgent) {
		fa.seen = nil
		for _, name := range containers {
			fa.containers[name] = protocol.ContainerStopped
		}
	})
	restarted := func() (n int) {
		f.agent.set(func(fa *fakeAgent) {
			for _, cmd := range fa.seen {
				if cmd.Kind == queue.CommandRestart {
					n++
				}
			}
		})
		return n
	}
	for restarted() < apps {
		if time.Since(stopped) > 30*time.Second {
			t.Fatalf("%d of %d apps were started again within 30s", restarted(), apps)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("started %d stopped apps again within %s", apps, time.Since(stopped))
	f.eventually("every container runs", func() (all bool) {
		f.agent.set(func(fa *fakeAgent) {
			all = !slices.ContainsFunc(containers, func(name string) bool { return fa.containers[name] != protocol.ContainerRunning })
		})
		return all
	})
	if n := restarted(); n != apps {
		t.Errorf("%d restarts for %d apps", n, apps)
	}
}
