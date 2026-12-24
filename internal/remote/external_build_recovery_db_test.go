package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// externalBuild는 externalBuilder가 시작한 빌드 하나다. done이 닫히면 image와 err가 결과다.
type externalBuild struct {
	req        deploy.BuildRequest
	done       chan struct{}
	image      string
	err        error
	waits      int           // 지금 결과를 기다리는 서버 수
	unreadable chan struct{} // 닫히면 빌드는 도는데 상태를 조회할 수 없다
}

// externalBuilder는 서버와 따로 도는 시험용 빌더다. 빌드는 시험이 끝내거나 중지할 때까지 돈다.
type externalBuilder struct {
	mu        sync.Mutex
	builds    []*externalBuild
	stopped   []string
	requested int           // 받은 시작 요청 수
	starting  chan struct{} // 있으면 닫힐 때까지 시작 요청에 답하지 않는다
	losing    bool          // 처음 빌드한 배포의 빌드가 모두 바로 사라진다
}

func (b *externalBuilder) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	return deploy.BuildResult{}, errors.New("the server must track the build")
}

func (b *externalBuilder) BuildTracked(ctx context.Context, req deploy.BuildRequest, tracker deploy.BuildTracker) (deploy.BuildResult, error) {
	if err := tracker.Reserve(ctx, time.Hour); err != nil {
		return deploy.BuildResult{}, err
	}
	b.mu.Lock()
	b.requested++
	gate := b.starting
	b.mu.Unlock()
	if gate != nil {
		<-gate // 보낸 시작 요청은 ctx가 끝나도 답을 받는다
	}
	b.mu.Lock()
	build := &externalBuild{req: req, done: make(chan struct{}), unreadable: make(chan struct{})}
	b.builds = append(b.builds, build)
	id := fmt.Sprintf("build-%d", len(b.builds))
	if b.losing && req.DeploymentID == b.builds[0].req.DeploymentID {
		build.err = deploy.ErrBuildLost
		close(build.done)
	}
	b.mu.Unlock()
	if err := tracker.Record(ctx, id); err != nil {
		return deploy.BuildResult{}, errors.Join(err, b.StopBuild(ctx, id))
	}
	return b.ResumeBuild(ctx, id, req, tracker)
}

func (b *externalBuilder) ResumeBuild(ctx context.Context, id string, _ deploy.BuildRequest, _ deploy.BuildTracker) (deploy.BuildResult, error) {
	build := b.get(id)
	b.set(func() { build.waits++ })
	defer b.set(func() { build.waits-- })
	select {
	case <-ctx.Done():
		return deploy.BuildResult{}, ctx.Err()
	case <-build.unreadable:
		return deploy.BuildResult{}, deploy.Failf("could not read the build status").WithCode(deploy.Liftoff)
	case <-build.done:
		return deploy.BuildResult{Image: build.image, Timing: buildTime()}, build.err
	}
}

func (b *externalBuilder) StopBuild(_ context.Context, id string) error {
	b.set(func() { b.stopped = append(b.stopped, id) })
	b.end(id, "", deploy.ErrBuildLost)
	return nil
}

func (b *externalBuilder) BuildFinished(_ context.Context, id string) (bool, *deploy.BuildTiming, error) {
	select {
	case <-b.get(id).done:
		return true, buildTime(), nil
	default:
		return false, nil, nil
	}
}

func buildTime() *deploy.BuildTiming {
	return &deploy.BuildTiming{StartedAt: time.Now().Add(-time.Minute), FinishedAt: time.Now()}
}

func (b *externalBuilder) set(change func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change()
}

func (b *externalBuilder) get(id string) *externalBuild {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, build := range b.builds {
		if id == fmt.Sprintf("build-%d", i+1) {
			return build
		}
	}
	panic("no external build " + id)
}

// end는 빌드를 끝낸다. 이미 끝났으면 그대로 둔다.
func (b *externalBuilder) end(id, image string, err error) {
	build := b.get(id)
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-build.done:
	default:
		build.image, build.err = image, err
		close(build.done)
	}
}

func (b *externalBuilder) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.builds)
}

func (b *externalBuilder) waiting(id string) int {
	build := b.get(id)
	b.mu.Lock()
	defer b.mu.Unlock()
	return build.waits
}

func (b *externalBuilder) stops() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.stopped)
}

// killedQueue를 쓰는 서버는 종료 신호를 받아도 배포를 넘기지 못한다. 강제로 꺼진 것처럼 임대가 만료돼야 이어받을 수 있다.
type killedQueue struct{ *queue.Queue }

var errKilled = errors.New("the server is dead")

func (killedQueue) HandOffBuild(context.Context, queue.Job) error          { return errKilled }
func (killedQueue) MarkVerifying(context.Context, queue.Job, string) error { return errKilled }

func killable(r *Runner) { r.Queue = killedQueue{fixtureQueue(r)} }

// kill은 처음 띄운 서버를 강제로 끈다.
func (f *runnerFixture) kill() {
	f.t.Helper()
	f.stop()
	f.waitExit()
}

func (f *runnerFixture) waitExit() {
	f.t.Helper()
	f.eventually("the first server exits", func() bool {
		select {
		case <-f.done:
			return true
		default:
			return false
		}
	})
}

// secondServer는 같은 DB를 쓰는 다른 서버를 띄운다. b가 nil이면 에이전트가 빌드한다.
func (f *runnerFixture) secondServer(b deploy.Builder) { f.limitedServer(b, 0) }

// limitedServer는 동시 배포 자리가 max개인 secondServer다.
func (f *runnerFixture) limitedServer(b deploy.Builder, max int) {
	stop, done := f.startServer(&Runner{
		MaxDeployments: max,
		Queue:          queue.New(f.st, "server-2"), Builder: b,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond,
	})
	f.t.Cleanup(func() { stop(); <-done })
}

func (f *runnerFixture) expireLease() { f.clock.Advance(f.agent.q.Lease + time.Second) }

func (f *runnerFixture) retries(id int64) int {
	f.t.Helper()
	var n int
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT coalesce(retries, 0) FROM deployments WHERE id = $1`, id).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// servedApp은 외부 빌드 build-1로 서비스 중인 앱과, build-2를 기다리는 다음 배포를 만든다.
func (f *runnerFixture) servedApp(b *externalBuilder) (app store.App, first, second int64) {
	f.t.Helper()
	app = f.app("blog")
	first = f.push(app)
	f.eventually("the first build runs", func() bool { return b.count() == 1 })
	b.end("build-1", registryImage(first), nil)
	f.eventually("the first deployment serves", func() bool { return f.status(first) == "succeeded" })
	f.waitReleased(app)
	second = f.push(app)
	f.eventually("the second build runs", func() bool { return b.count() == 2 && b.waiting("build-2") == 1 })
	return app, first, second
}

// wantServing은 프록시와 기록이 모두 그 배포를 가리키는지 본다.
func (f *runnerFixture) wantServing(app store.App, id int64) {
	f.t.Helper()
	f.agent.mu.Lock()
	target := f.agent.targets[app.Name]
	f.agent.mu.Unlock()
	if target != deploy.ContainerName(app.Name, id) || f.servingID(app) != id {
		f.t.Fatalf("serving deployment %d with target %s, want deployment %d", f.servingID(app), target, id)
	}
}

// wantSame은 이어받은 배포가 같은 배포인지 본다.
func (f *runnerFixture) wantSame(before store.Deployment) {
	f.t.Helper()
	after := f.deployment(before.ID)
	if after.CommitSHA != before.CommitSHA || after.StartedAt == nil || !after.StartedAt.Equal(*before.StartedAt) {
		f.t.Fatalf("deployment = %+v, want the commit and the start time of %+v", after, before)
	}
}

// 기준 1·2·5: 서버가 강제로 꺼져도 외부 빌드는 계속되고, 다른 서버가 그 결과로 배포를 끝낸다. 확정된 실패는 다시 빌드하지 않는다.
func TestRunnerResumesExternalBuild(t *testing.T) {
	for _, tc := range []struct {
		name   string
		early  bool // 서버가 없는 동안 끝난다
		failed bool
	}{
		{name: "finishes after the resume"},
		{name: "finished without a server", early: true},
		{name: "failed without a server", early: true, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &externalBuilder{}
			f := startTimedRunner(t, func(r *Runner) { r.Builder = b; killable(r) })
			app, first, id := f.servedApp(b)
			before := f.deployment(id)
			f.kill()
			end := func() { b.end("build-2", registryImage(id), nil) }
			if tc.failed {
				end = func() { b.end("build-2", "", deploy.Failf("the Dockerfile is broken").WithCode(deploy.BuildFailed)) }
			}
			if tc.early {
				end()
			}
			f.secondServer(b)
			f.expireLease()
			if !tc.early {
				f.eventually("the other server waits for the same build", func() bool { return b.waiting("build-2") == 1 })
				if got := f.status(id); got != "running" {
					t.Fatalf("status = %s while the build is resumed, want running", got)
				}
				f.wantServing(app, first)
				end()
			}
			if tc.failed {
				f.eventually("the deployment fails", func() bool { return f.status(id) == "failed" })
				if d := f.deployment(id); d.FailureStage == nil || *d.FailureStage != "build" || f.startedOrSwitched(app, id) {
					t.Fatalf("deployment = %+v, want it failed at the build without a container", d)
				}
				f.wantServing(app, first)
			} else {
				f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
				f.wantServing(app, id)
				if got := f.startedImage(app, id); got != registryImage(id) {
					t.Fatalf("started image %q, want the image of the resumed build", got)
				}
			}
			f.wantSame(before)
			if n, stops, retries := b.count(), b.stops(), f.retries(id); n != 2 || len(stops) != 0 || retries != 0 {
				t.Fatalf("%d builds, stopped %v, %d retries; want 2 builds and nothing stopped or retried", n, stops, retries)
			}
		})
	}
}

// 기준 10: 차례를 잃은 서버가 살아 있어도 이어받은 빌드를 중지하거나 결과를 바꾸지 않는다.
func TestRunnerExternalBuildSurvivesServerLoss(t *testing.T) {
	for _, tc := range []struct {
		name  string
		renew time.Duration
		// notices면 빌드가 끝나기 전에 차례를 잃은 것을 안다. 아니면 갱신 주기가 시험 시간보다 길어 끝까지 모른다.
		notices bool
	}{
		{name: "before the lost turn is noticed", renew: 10 * time.Minute},
		{name: "after the lost turn is noticed", renew: 2 * time.Second, notices: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &externalBuilder{}
			f := startTimedRunner(t, func(r *Runner) {
				r.Builder, r.RenewInterval = b, tc.renew
				fixtureQueue(r).Lease = 30 * time.Minute
				r.MaxDeployments = 1 // 자기가 잃은 배포를 자기가 이어받지 않게 한다
			})
			app, _, id := f.servedApp(b)
			f.secondServer(b)
			f.expireLease()
			f.eventually("the other server waits for the build", func() bool {
				var gen int64
				if err := f.st.Pool().QueryRow(t.Context(), `SELECT generation - build_generation FROM deployments WHERE id = $1`, id).Scan(&gen); err != nil {
					t.Fatal(err)
				}
				return gen > 0 && b.waiting("build-2") >= 1
			})
			if tc.notices {
				f.eventually("the first server stops waiting", func() bool { return b.waiting("build-2") == 1 })
			}
			b.end("build-2", registryImage(id), nil)
			f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
			f.kill()
			f.wantServing(app, id)
			if n, stops, starts := b.count(), b.stops(), len(f.agent.commandsOf(queue.CommandStart, app.Name)); n != 2 || len(stops) != 0 || starts != 2 {
				t.Fatalf("%d builds, stopped %v, %d containers started; want one build and one container for each deployment", n, stops, starts)
			}
			if got := f.status(id); got != "succeeded" {
				t.Fatalf("status = %s after the first server returned, want succeeded", got)
			}
		})
	}
}

// 기준 3·10: 취소하지 않았는데 중지된 빌드와 시작했는지 모르는 빌드는 같은 커밋으로 새로 한다. 늦게 시작된 앞 빌드는 중지한다.
func TestRunnerRebuildsLostExternalBuild(t *testing.T) {
	t.Run("stopped", func(t *testing.T) {
		b := &externalBuilder{}
		f := startTimedRunner(t, func(r *Runner) { r.Builder = b; killable(r) })
		app, _, id := f.servedApp(b)
		before := f.deployment(id)
		f.kill()
		b.end("build-2", "", deploy.ErrBuildLost)
		f.secondServer(b)
		f.expireLease()
		f.rebuilt(b, app, before)
	})
	t.Run("start not answered", func(t *testing.T) {
		b := &externalBuilder{}
		f := startTimedRunner(t, func(r *Runner) { r.Builder = b; killable(r) })
		app := f.app("blog")
		gate := make(chan struct{})
		release := sync.OnceFunc(func() { close(gate) })
		t.Cleanup(release)
		b.set(func() { b.starting = gate })
		id := f.push(app)
		f.eventually("the start is requested", func() bool {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.requested == 1
		})
		before := f.deployment(id)
		f.stop()
		b.set(func() { b.starting = nil })
		f.secondServer(b)
		f.expireLease()
		f.eventually("the other server builds again", func() bool { return b.count() == 1 && b.waiting("build-1") == 1 })
		release()
		f.waitExit()
		if stops := b.stops(); !slices.Equal(stops, []string{"build-2"}) {
			t.Fatalf("stopped %v, want only the build that started late", stops)
		}
		f.rebuilt(b, app, before)
	})
}

// rebuilt는 배포 before가 새 빌드 하나로 성공하는지 본다.
func (f *runnerFixture) rebuilt(b *externalBuilder, app store.App, before store.Deployment) {
	f.t.Helper()
	var id string
	f.eventually("a new build of the same deployment runs", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		for i, build := range b.builds {
			if build.waits > 0 && build.req.DeploymentID == before.ID {
				id = fmt.Sprintf("build-%d", i+1)
			}
		}
		return id != ""
	})
	if got := b.get(id).req.CommitSHA; got != before.CommitSHA {
		f.t.Fatalf("the new build uses commit %s, want %s", got, before.CommitSHA)
	}
	b.end(id, "rebuilt", nil)
	f.eventually("the deployment succeeds", func() bool { return f.status(before.ID) == "succeeded" })
	f.wantServing(app, before.ID)
	f.wantSame(before)
	if image, retries := f.startedImage(app, before.ID), f.retries(before.ID); image != "rebuilt" || retries != 1 {
		f.t.Fatalf("started image %q after %d retries, want the image of the new build after 1", image, retries)
	}
}

// 기준 6: 종료 신호를 받은 서버는 유예를 기다리지 않고 빌드를 넘기고, 다른 서버가 임대 만료 전에 이어받는다(시계는 멈춰 있다).
// 시작 요청 중이면 ID를 기록한 뒤 넘기므로 빌드는 한 번만 시작된다.
func TestRunnerShutdownDuringExternalBuild(t *testing.T) {
	for _, starting := range []bool{false, true} {
		t.Run(fmt.Sprintf("while starting=%t", starting), func(t *testing.T) {
			b := &externalBuilder{}
			f := startTimedRunner(t, func(r *Runner) { r.Builder, r.Grace = b, time.Hour })
			app := f.app("blog")
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(release)
			if starting {
				b.set(func() { b.starting = gate })
			}
			id := f.push(app)
			f.eventually("the build is requested", func() bool {
				b.mu.Lock()
				defer b.mu.Unlock()
				return b.requested == 1 && (starting || len(b.builds) == 1 && b.builds[0].waits == 1)
			})
			f.stop()
			next := f.push(app)
			release()
			f.waitExit()
			if got := f.status(id); got != "running" {
				t.Fatalf("status = %s after the shutdown, want running", got)
			}
			f.secondServer(b)
			f.eventually("the other server waits for the build", func() bool { return b.waiting("build-1") == 1 })
			if got := f.status(next); got != "queued" {
				t.Fatalf("the next push is %s during the resumed build, want queued", got)
			}
			b.end("build-1", registryImage(id), nil)
			f.eventually("the deployment succeeds and the next one builds", func() bool {
				return f.status(id) == "succeeded" && b.count() == 2
			})
			if stops, retries := b.stops(), f.retries(id); len(stops) != 0 || retries != 0 || b.get("build-2").req.DeploymentID != next {
				t.Fatalf("stopped %v after %d retries; want the only build of the deployment kept", stops, retries)
			}
		})
	}
}

// 기준 8: 서버가 없는 동안 롤백하면 그 빌드를 중지하고 새 버전을 띄우지 않는다.
func TestRunnerStopsCanceledExternalBuild(t *testing.T) {
	b := &externalBuilder{}
	f := startTimedRunner(t, func(r *Runner) { r.Builder, r.ImageRetain = b, DefaultImageRetain; killable(r) })
	app, first, second := f.servedApp(b)
	b.end("build-2", registryImage(second), nil)
	f.eventually("the second deployment serves", func() bool { return f.status(second) == "succeeded" })
	f.waitReleased(app)
	third := f.push(app)
	f.eventually("the third build runs", func() bool { return b.count() == 3 && b.waiting("build-3") == 1 })
	f.kill()
	rollback, err := f.agent.q.RequestRollback(t.Context(), app.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	f.secondServer(b)
	f.expireLease()
	f.eventually("the canceled build stops and the rollback serves", func() bool {
		return slices.Equal(b.stops(), []string{"build-3"}) && f.status(rollback) == "succeeded"
	})
	if f.status(third) != "canceled" || f.startedOrSwitched(app, third) || b.count() != 3 {
		t.Fatalf("the canceled deployment is %s after %d builds, want canceled without a container", f.status(third), b.count())
	}
	f.wantServing(app, rollback)
}

// 빌드 상태를 끝내 조회하지 못하면 배포는 Liftoff 쪽 실패로 끝나고, 아직 도는 빌드는 뒷정리가 중지한다.
func TestRunnerStopsUnreadableExternalBuild(t *testing.T) {
	b := &externalBuilder{}
	f := startTimedRunner(t, func(r *Runner) { r.Builder = b })
	app, first, second := f.servedApp(b)
	close(b.get("build-2").unreadable)
	f.eventually("the deployment fails and its build stops", func() bool {
		return f.status(second) == "failed" && slices.Equal(b.stops(), []string{"build-2"})
	})
	if d := f.deployment(second); d.ReasonCode != deploy.Liftoff || b.count() != 2 {
		t.Fatalf("deployment = %+v after %d builds, want a failure on the Liftoff side without another build", d, b.count())
	}
	f.wantServing(app, first)
}

// 기준 11: 빌드를 계속 잃으면 5번까지 새로 하고, 그래도 잃으면 실패로 끝낸 뒤 다음 배포를 진행한다.
func TestRunnerGivesUpAfterRepeatedInterruptions(t *testing.T) {
	b := &externalBuilder{losing: true}
	f := startTimedRunner(t, func(r *Runner) { r.Builder = b })
	app := f.app("blog")
	id := f.push(app)
	f.eventually("the first build starts", func() bool { return b.count() > 0 })
	next := f.push(app)
	// 첫 번째 새 빌드는 바로 시작하므로 두 번째부터 시계를 민다. 진행 중인 차례가 있을 때 밀면 임대가 만료된다.
	for n := 2; n <= queue.MaxRetries; n++ {
		f.eventually(fmt.Sprintf("build %d is lost", n), func() bool { return b.count() == n && f.idle(app) })
		f.clock.Advance(80 * time.Second)
	}
	f.eventually("the deployment fails", func() bool { return f.status(id) == "failed" })
	if d := f.deployment(id); d.FailureStage == nil || *d.FailureStage != "build" || d.ReasonCode != deploy.Liftoff {
		t.Fatalf("deployment = %+v, want a build failure on the Liftoff side", d)
	}
	last := fmt.Sprintf("build-%d", 2+queue.MaxRetries)
	f.eventually("the next deployment builds", func() bool { return b.count() == 2+queue.MaxRetries && b.waiting(last) == 1 })
	b.end(last, registryImage(next), nil)
	f.eventually("the next deployment succeeds", func() bool { return f.status(next) == "succeeded" })
}

// 기준 12: 동시 배포 자리가 하나면 이어받을 배포가 다른 앱의 새 배포보다 먼저 쓰고, 다음 시도를 기다리는 동안은 자리를 내준다.
func TestRunnerResumeUsesDeploySlot(t *testing.T) {
	b := &externalBuilder{}
	f := startTimedRunner(t, func(r *Runner) { r.Builder = b; killable(r) })
	id := f.push(f.app("interrupted"))
	f.eventually("the build runs", func() bool { return b.count() == 1 && b.waiting("build-1") == 1 })
	f.kill()
	other := f.push(f.app("other"))
	f.expireLease()
	f.eventually("the agent is connected again", func() bool {
		var connected bool
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT agent_seen_at = $1 FROM machines`, f.st.Now()).Scan(&connected); err != nil {
			t.Fatal(err)
		}
		return connected
	})
	f.limitedServer(b, 1)
	f.eventually("the interrupted build is resumed", func() bool { return b.waiting("build-1") == 1 })
	builds := func(n int, id int64) {
		t.Helper()
		f.eventually(fmt.Sprintf("build %d runs", n), func() bool { return b.count() == n && b.waiting(fmt.Sprintf("build-%d", n)) == 1 })
		if got := b.get(fmt.Sprintf("build-%d", n)).req.DeploymentID; got != id {
			t.Fatalf("build %d is for deployment %d, want %d", n, got, id)
		}
	}
	b.end("build-1", "", deploy.ErrBuildLost)
	builds(2, id) // 첫 새 빌드는 바로 하므로 여전히 먼저다
	if got := f.status(other); got != "queued" {
		t.Fatalf("the other app is %s while the slot is used, want queued", got)
	}
	b.end("build-2", "", deploy.ErrBuildLost)
	builds(3, other) // 다음 시도까지 10초 동안 자리를 내준다
	b.end("build-3", registryImage(other), nil)
	f.eventually("the other deployment succeeds", func() bool { return f.status(other) == "succeeded" })
	f.clock.Advance(10 * time.Second)
	builds(4, id)
	b.end("build-4", registryImage(id), nil)
	f.eventually("the interrupted deployment succeeds", func() bool { return f.status(id) == "succeeded" })
}
