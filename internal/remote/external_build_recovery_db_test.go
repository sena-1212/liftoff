package remote

import (
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// 담당 서버가 차례를 잃은 뒤에 빌드가 성공해도 다음 배포의 결과를 바꾸지 못한다.
func TestRunnerExternalBuildSurvivesServerLoss(t *testing.T) {
	b := &fakeBuilder{hold: map[string]chan struct{}{}, ignoreCancel: true}
	f := startTimedRunner(t, func(r *Runner) {
		r.Builder = b
		r.Grace = time.Minute
		r.Queue.Lease = time.Minute // 차례를 잃은 것을 알기 전에 빌드가 성공하게 한다
	})
	app := f.app("blog")
	first := f.push(app)
	f.eventually("the first deployment serves", func() bool { return f.status(first) == "succeeded" })

	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	b.set(func() { b.hold[app.Name] = gate })
	interrupted := f.push(app)
	f.eventually("the second build is running", func() bool { return len(b.requests()) == 2 })
	b.set(func() { delete(b.hold, app.Name) })

	f.agent.set(func(fa *fakeAgent) { fa.observeFails = true })
	// 먼저 종료 신호를 보내 담당 서버가 자기 만료 차례를 넘겨받지 못하게 한다.
	f.stop()
	stop, done := f.startServer(&Runner{
		Queue: queue.New(f.st, "server-2"), Builder: b,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond,
	})
	t.Cleanup(func() { stop(); <-done })
	f.clock.Advance(f.agent.q.Lease + time.Second)
	f.eventually("the interrupted deployment is verifying", func() bool { return f.status(interrupted) == "verifying" })
	next := f.push(app)
	f.eventually("the failed observation releases the turn", func() bool {
		return f.query("SELECT turn_holder IS NULL AND retry_after IS NOT NULL FROM apps WHERE id=$1", app.ID)
	})
	if f.status(interrupted) != "verifying" || f.status(next) != "queued" {
		t.Fatal("the interrupted deployment must stay verifying and the next deployment queued")
	}
	if f.query(`SELECT EXISTS (SELECT 1 FROM commands c JOIN deployments d ON d.app_id = c.app_id
		WHERE d.id = $1 AND c.created_at >= d.started_at AND c.kind IN ('remove', 'sweep'))`, interrupted) {
		t.Fatal("a container cleanup command was created before settlement")
	}
	f.agent.mu.Lock()
	target := f.agent.targets[app.Name]
	f.agent.observeFails = false
	f.agent.mu.Unlock()
	if target != deploy.ContainerName(app.Name, first) ||
		!f.query(`SELECT serving_deployment_id = $2 FROM apps WHERE id = $1`, app.ID, first) {
		t.Fatal("the first deployment stopped serving before settlement")
	}

	f.clock.Advance(retryDelay)
	f.eventually("the next deployment succeeds", func() bool { return f.status(next) == "succeeded" })
	// 확정 전에 다음 배포를 시작하지 않는다는 것은 이 시각 비교가 증명한다.
	if !f.query(`SELECT old.status = 'failed' AND old.failure_stage = 'build' AND old.finished_at <= next.started_at
		FROM deployments old, deployments next WHERE old.id = $1 AND next.id = $2`, interrupted, next) {
		t.Fatal("the next deployment started before the interrupted build was settled as failed")
	}
	release()
	f.eventually("the old build returns", func() bool { return b.has(&b.returned, interrupted) })
	if !b.has(&b.uncanceled, interrupted) {
		t.Fatal("the old build was canceled, want it to succeed before the server notices the lost turn")
	}
	time.Sleep(500 * time.Millisecond)
	assertInterruptedBuild(t, f, app, interrupted, next)
	if got := len(b.requests()); got != 3 {
		t.Fatalf("got %d builds, want 3", got)
	}
}

// 종료 유예 안에 빌드를 끝내거나, 취소에 대한 빌더 응답과 관계없이 새 서버가 결과를 확정한다.
func TestRunnerShutdownDuringExternalBuild(t *testing.T) {
	for _, tc := range []struct {
		name         string
		grace        time.Duration
		ignoreCancel bool
	}{
		{name: "finishes within grace", grace: time.Minute},
		{name: "canceled at grace", grace: 200 * time.Millisecond},
		{name: "returns after lease expires", grace: 200 * time.Millisecond, ignoreCancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &fakeBuilder{hold: map[string]chan struct{}{}, ignoreCancel: tc.ignoreCancel}
			f := startRunner(t, func(r *Runner) {
				r.Builder, r.Grace = b, tc.grace
				if tc.ignoreCancel {
					r.Queue.Lease = 3 * time.Second // 이 경우만 임대가 저절로 만료되기를 기다린다
				}
			})
			exited := func() bool {
				select {
				case <-f.done:
					return true
				default:
					return false
				}
			}
			app := f.app("blog")
			first := f.push(app)
			f.eventually("the first deployment serves", func() bool { return f.status(first) == "succeeded" })

			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(release)
			b.set(func() { b.hold[app.Name] = gate })
			id := f.push(app)
			f.eventually("the second build is running", func() bool { return len(b.requests()) == 2 })
			f.stop()

			if tc.grace == time.Minute {
				next := f.push(app)
				release()
				f.eventually("the server exits", exited)
				if f.status(id) != "succeeded" || f.status(next) != "queued" {
					t.Fatal("the build within grace must succeed and the new push must stay queued")
				}
				return
			}

			f.eventually("the builder receives cancellation", func() bool { return b.has(&b.canceled, id) })
			if !tc.ignoreCancel {
				f.eventually("the server exits", exited)
				if got := f.status(id); got != "verifying" {
					t.Fatalf("deployment status = %s after shutdown, want verifying", got)
				}
			}

			stop, done := f.startServer(&Runner{
				Queue: queue.New(f.st, "server-2"), Builder: b,
				Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond,
			})
			t.Cleanup(func() { stop(); <-done })
			f.eventually("the new server settles the deployment as failed", func() bool { return f.status(id) == "failed" })
			if tc.ignoreCancel {
				release()
				f.eventually("the canceled build returns", func() bool { return b.has(&b.returned, id) })
				time.Sleep(500 * time.Millisecond)
			}
			assertInterruptedBuild(t, f, app, id, first)
		})
	}
}

func assertInterruptedBuild(t *testing.T, f *runnerFixture, app store.App, id, serving int64) {
	t.Helper()
	if !f.query(`SELECT status = 'failed' AND failure_stage = 'build' AND image IS NULL
		FROM deployments WHERE id = $1`, id) {
		t.Fatal("the interrupted deployment did not stay failed at build without an image")
	}
	if f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind IN ('start', 'switch'))`, id) {
		t.Fatal("the interrupted deployment started or switched a container")
	}
	f.agent.mu.Lock()
	target := f.agent.targets[app.Name]
	f.agent.mu.Unlock()
	if target != deploy.ContainerName(app.Name, serving) ||
		!f.query(`SELECT serving_deployment_id = $2 FROM apps WHERE id = $1`, app.ID, serving) {
		t.Fatalf("deployment %d is not serving", serving)
	}
}
