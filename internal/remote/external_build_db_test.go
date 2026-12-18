package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// fakeBuilder는 시험용 외부 빌더다. hold에 있는 앱의 빌드는 채널이 닫히거나 ctx가 끝날 때까지 끝내지 않는다.
type fakeBuilder struct {
	mu   sync.Mutex
	head string // 요청에 커밋이 없을 때 빌드하는 커밋
	fail bool
	hold map[string]chan struct{}
	// ignoreCancel이 참이면 ctx가 끝나도 채널이 닫힐 때까지 기다렸다가 성공으로 답한다(취소보다 먼저 끝난 빌드).
	ignoreCancel bool
	calls        []deploy.BuildRequest
	canceled     []int64
	returned     []int64
	uncanceled   []int64 // 끝날 때 ctx가 취소되지 않은 빌드
}

func registryImage(id int64) string { return fmt.Sprintf("registry.test/app@sha256:%064d", id) }

func (b *fakeBuilder) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	b.mu.Lock()
	b.calls = append(b.calls, req)
	gate, ignoreCancel, fail := b.hold[req.AppName], b.ignoreCancel, b.fail
	res := deploy.BuildResult{CommitSHA: b.head}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.returned = append(b.returned, req.DeploymentID)
		if ctx.Err() == nil {
			b.uncanceled = append(b.uncanceled, req.DeploymentID)
		}
		b.mu.Unlock()
	}()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			b.mu.Lock()
			b.canceled = append(b.canceled, req.DeploymentID)
			b.mu.Unlock()
			if !ignoreCancel {
				return deploy.BuildResult{}, ctx.Err()
			}
			<-gate
		}
	}
	if fail {
		return res, deploy.Failf("boom at the end of the log")
	}
	res.Image = registryImage(req.DeploymentID)
	return res, nil
}

func (b *fakeBuilder) set(change func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change()
}

// requests는 지금까지 받은 빌드 요청이다.
func (b *fakeBuilder) requests() []deploy.BuildRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls)
}

func (b *fakeBuilder) has(ids *[]int64, id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(*ids, id)
}

func (f *runnerFixture) noAgentBuild() {
	f.t.Helper()
	if f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE kind = 'build')`) {
		f.t.Fatal("the agent was asked to build")
	}
}

// 빌드 자리가 없는 머신에서도 여러 앱을 동시에 빌드해 배포하고, 기록과 실행에 빌더가 준 이미지를 쓴다. 에이전트는 빌드하지 않는다.
func TestRunnerExternalBuilderDeploysWithoutAgentBuildSlots(t *testing.T) {
	gate := make(chan struct{})
	names := []string{"a", "b", "c"}
	b := &fakeBuilder{hold: map[string]chan struct{}{}}
	for _, name := range names {
		b.hold[name] = gate
	}
	f := startRunner(t, func(r *Runner) { r.Builder = b })
	f.agent.setCapacity(&queue.Capacity{Commands: 8}, false)
	f.eventually("the machine reports no build slot", func() bool {
		return f.query(`SELECT COALESCE(free_builds = 0 AND free_commands > 0, false) FROM machines WHERE id = $1`, f.agent.machine)
	})
	ids := map[string]int64{}
	for _, name := range names {
		ids[name] = f.push(f.app(name))
	}
	f.eventually("all apps build at once", func() bool { return len(b.requests()) == len(names) })
	close(gate)
	for _, name := range names {
		id := ids[name]
		f.eventually(name+" serves", func() bool { return f.status(id) == "succeeded" })
		if !f.query(`SELECT image = $2 AND NOT agent_build FROM deployments WHERE id = $1`, id, registryImage(id)) {
			t.Fatalf("the deployment of %s does not record the image of the external build", name)
		}
		starts := f.agent.commandsOf(queue.CommandStart, name)
		var spec deploy.ContainerSpec
		if len(starts) != 1 || json.Unmarshal(starts[0].Payload, &spec) != nil || spec.Image != registryImage(id) {
			t.Fatalf("start commands of %s = %+v, want one with the image of the external build", name, starts)
		}
	}
	f.noAgentBuild()
}

// 최신 버전 배포는 빌더가 정한 커밋을 성공·실패와 상관없이 남기고, 다시 배포는 브랜치가 나아갔어도 그 기록의 커밋을 빌드한다.
func TestRunnerExternalBuilderRecordsCommits(t *testing.T) {
	commitA, commitB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	b := &fakeBuilder{head: commitA, fail: true}
	f := startRunner(t, func(r *Runner) { r.Builder = b })
	app := f.app("blog")
	failed, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("deploy latest to fail", func() bool { return f.status(failed) == "failed" })
	if !f.query(`SELECT failure_stage = 'build' AND failure_reason = 'boom at the end of the log' AND commit_sha = $2 AND image IS NULL
		FROM deployments WHERE id = $1`, failed, commitA) {
		t.Fatal("the failed build did not record its stage, reason and commit")
	}

	b.set(func() { b.head, b.fail = commitB, false })
	redeploy, err := f.agent.q.RequestRedeploy(t.Context(), app.ID, failed)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("the redeployment to succeed", func() bool { return f.status(redeploy) == "succeeded" })
	latest, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("deploy latest to succeed", func() bool { return f.status(latest) == "succeeded" })
	var requested []string
	for _, req := range b.requests() {
		requested = append(requested, req.CommitSHA)
	}
	if want := []string{"", commitA, ""}; !slices.Equal(requested, want) {
		t.Fatalf("requested commits = %q, want %q", requested, want)
	}
	for id, want := range map[int64]string{redeploy: commitA, latest: commitB} {
		if !f.query(`SELECT commit_sha = $2 AND image = $3 FROM deployments WHERE id = $1`, id, want, registryImage(id)) {
			t.Fatalf("deployment %d does not record commit %s and its image", id, want)
		}
	}
	f.noAgentBuild()
}

// 빌드 중에 롤백하면 빌더의 ctx가 끝나고, 롤백은 다시 빌드하지 않고 끝난다. 취소를 알기 전에 빌드가 끝났어도 그 이미지로
// 컨테이너를 띄우거나 전환하지 않는다.
func TestRunnerRollbackCancelsExternalBuild(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lease time.Duration
		late  bool // 취소를 알고도 성공으로 끝난다
		// unaware면 서버가 임대를 갱신해 차례를 잃은 것을 알기 전에 빌드가 성공으로 끝난다.
		unaware bool
	}{
		{name: "build stops", lease: 6 * time.Second},
		{name: "build finishes after cancellation", lease: 6 * time.Second, late: true},
		{name: "build finishes before the lost turn is noticed", lease: time.Minute, unaware: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &fakeBuilder{hold: map[string]chan struct{}{}, ignoreCancel: tc.late}
			f := startRunner(t, func(r *Runner) {
				r.Builder = b
				r.ImageRetain = DefaultImageRetain
				r.Queue.Lease = tc.lease // 이 시간의 1/3마다 갱신하면서 차례를 잃은 것을 안다
			})
			app := f.app("blog")
			first := f.push(app)
			f.eventually("the first deployment serves", func() bool { return f.status(first) == "succeeded" })
			second := f.push(app)
			f.eventually("the second deployment serves", func() bool { return f.status(second) == "succeeded" })

			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(release)
			b.set(func() { b.hold[app.Name] = gate })
			third := f.push(app)
			f.eventually("the third build is running", func() bool { return len(b.requests()) == 3 })
			rollback, err := f.agent.q.RequestRollback(t.Context(), app.ID, first)
			if err != nil {
				t.Fatal(err)
			}
			if tc.unaware {
				release()
			} else {
				f.eventually("the build is told to stop", func() bool { return b.has(&b.canceled, third) })
			}
			f.eventually("the rollback serves", func() bool { return f.status(rollback) == "succeeded" })
			release()
			f.eventually("the canceled build returns", func() bool { return b.has(&b.returned, third) })
			if got := b.has(&b.uncanceled, third); got != tc.unaware {
				t.Fatalf("the build ended with a live context = %t, want %t", got, tc.unaware)
			}
			time.Sleep(500 * time.Millisecond) // 늦은 결과로 무언가를 한다면 할 시간을 준다

			if got := len(b.requests()); got != 3 {
				t.Fatalf("%d builds, want 3: a rollback must not build", got)
			}
			if !f.query(`SELECT status = 'canceled' AND image IS NULL FROM deployments WHERE id = $1`, third) {
				t.Fatal("the canceled deployment recorded the late build")
			}
			if f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind IN ('start', 'switch'))`, third) {
				t.Fatal("the canceled deployment started or switched a container")
			}
			if !f.query(`SELECT a.serving_deployment_id = $2 AND d.image = $3 FROM apps a JOIN deployments d ON d.id = a.serving_deployment_id
				WHERE a.id = $1`, app.ID, rollback, registryImage(first)) {
				t.Fatal("the app does not serve the rollback with the first image")
			}
			f.noAgentBuild()
		})
	}
}

type pruneCall struct {
	appID         int64
	appName       string
	keep, retired []string
	// agentPrunes는 불렸을 때 끝나 있던 그 앱의 에이전트 정리 명령 수다.
	agentPrunes int
}

// fakeImages는 시험용 레지스트리다. err이 있으면 실패하고, block이면 ctx가 끝날 때까지 답하지 않는다.
type fakeImages struct {
	mu    sync.Mutex
	st    *store.Store
	err   error
	block bool
	calls []pruneCall
}

func (i *fakeImages) Prune(ctx context.Context, appID int64, appName string, keep, retired []string) ([]string, error) {
	call := pruneCall{appID: appID, appName: appName, keep: keep, retired: retired}
	i.mu.Lock()
	st := i.st
	i.mu.Unlock()
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM commands WHERE app_id = $1 AND kind = 'prune' AND status = 'finished'`,
		appID).Scan(&call.agentPrunes); err != nil {
		return nil, err
	}
	i.mu.Lock()
	i.calls = append(i.calls, call)
	err, block := i.err, i.block
	i.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, err
}

func (i *fakeImages) set(change func()) {
	i.mu.Lock()
	defer i.mu.Unlock()
	change()
}

func (i *fakeImages) got() []pruneCall {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.calls)
}

// startRunnerWithImages는 레지스트리 대역을 쓰는 Runner를 띄운다.
func startRunnerWithImages(t *testing.T, timed bool, configure func(*Runner)) (*runnerFixture, *fakeImages) {
	images := &fakeImages{}
	f := setupRunner(t, timed, func(r *Runner) {
		r.Builder, r.Images = &fakeBuilder{}, images
		configure(r)
	})
	images.set(func() { images.st = f.st })
	return f, images
}

// pruned는 마지막으로 끝난 기록 뒤에 정리한 것으로 적혔고 차례가 놓였는지다.
func (f *runnerFixture) pruned(app store.App) bool {
	f.t.Helper()
	return f.query(`
		SELECT turn_holder IS NULL AND COALESCE(pruned_at >= (SELECT max(finished_at) FROM deployments WHERE app_id = $1), false)
		FROM apps WHERE id = $1`, app.ID)
}

// 레지스트리 정리는 에이전트 정리가 끝난 뒤에 같은 keep과 정리 대상으로 부른다. 에이전트 정리가 실패해도 부른다.
func TestRunnerPrunesRegistryAfterAgent(t *testing.T) {
	for _, agentFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("agent prune fails=%t", agentFails), func(t *testing.T) {
			f, images := startRunnerWithImages(t, false, func(r *Runner) { r.ImageRetain = 1 })
			f.agent.set(func(fa *fakeAgent) { fa.pruneFails = agentFails })
			app := f.app("blog")
			var ids []int64
			for range 3 {
				id := f.push(app)
				ids = append(ids, id)
				f.eventually("the deployment serves and its images are pruned", func() bool { return f.status(id) == "succeeded" && f.pruned(app) })
			}
			calls := images.got()
			if len(calls) != 3 {
				t.Fatalf("registry prunes = %+v, want one per deployment", calls)
			}
			for n, call := range calls {
				if call.agentPrunes != n+1 {
					t.Fatalf("registry prune %d ran after %d finished agent prunes, want %d", n+1, call.agentPrunes, n+1)
				}
			}
			last := calls[2]
			keep := []string{registryImage(ids[1]), registryImage(ids[2])}
			if last.appID != app.ID || last.appName != app.Name || !slices.Equal(last.keep, keep) ||
				!slices.Equal(last.retired, []string{registryImage(ids[0])}) {
				t.Fatalf("registry prune = %+v, want keep %v and the first image retired", last, keep)
			}
		})
	}
}

// 레지스트리 정리가 실패하거나 한도 안에 답하지 않으면 차례를 놓고, 정리 주기가 지난 뒤에 다시 부른다.
func TestRunnerRetriesRegistryPruneAfterInterval(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		block bool
	}{{name: "error", err: errors.New("registry is down")}, {name: "timeout", block: true}} {
		t.Run(c.name, func(t *testing.T) {
			f, images := startRunnerWithImages(t, true, func(r *Runner) { r.pruneImagesWithin = 200 * time.Millisecond })
			images.set(func() { images.err, images.block = c.err, c.block })
			app := f.app("blog")
			id := f.push(app)
			f.eventually("the turn is released after the failed prune", func() bool { return f.status(id) == "succeeded" && f.pruned(app) })
			before := len(f.agent.commandsOf(queue.CommandObserve, app.Name))
			f.checkNow(app)
			f.eventually("a check before the prune interval", func() bool { return len(f.agent.commandsOf(queue.CommandObserve, app.Name)) > before })
			f.waitReleased(app)
			if got := len(images.got()); got != 1 {
				t.Fatalf("%d registry prunes before the interval passed, want 1", got)
			}
			images.set(func() { images.err, images.block = nil, false })
			f.clock.Advance(f.agent.q.PruneInterval)
			f.eventually("the registry is pruned again after the interval", func() bool { return len(images.got()) == 2 && f.pruned(app) })
		})
	}
}

// 에이전트가 정리 명령을 가져가지 않았으면 레지스트리도 정리하지 않고, 정리한 것으로 적지 않는다.
func TestRunnerSkipsRegistryPruneWhenAgentPruneIsNotDelivered(t *testing.T) {
	b := &fakeBuilder{hold: map[string]chan struct{}{}}
	f, images := startRunnerWithImages(t, false, func(r *Runner) {
		r.Builder = b
		r.deliverWithin = 300 * time.Millisecond
		r.CheckInterval = time.Hour
	})
	app := f.app("blog")
	first := make(chan struct{})
	b.set(func() { b.hold[app.Name] = first })
	f.agent.set(func(fa *fakeAgent) { fa.starveOnSwitch = starveUnknown })
	id := f.push(app)
	f.eventually("the first build is running", func() bool { return len(b.requests()) == 1 })
	// 다음 배포의 빌드는 붙잡아 둬 그 배포 뒤의 정리가 이 시험에 섞이지 않게 한다.
	second := make(chan struct{})
	t.Cleanup(func() { close(second) })
	b.set(func() { b.hold[app.Name] = second })
	f.push(app)
	close(first)
	f.eventually("the prune command is voided and the next build starts", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'prune' AND status = 'void' AND delivered_at IS NULL)`, app.ID) &&
			len(b.requests()) == 2
	})
	if got := images.got(); f.status(id) != "succeeded" || len(got) != 0 {
		t.Fatalf("registry prunes = %+v after an undelivered agent prune, want none", got)
	}
	if !f.query(`SELECT pruned_at IS NULL FROM apps WHERE id = $1`, app.ID) {
		t.Fatal("an undelivered prune was recorded as done")
	}
}

// 에이전트 정리 중에 차례를 잃었으면 낡은 keep으로 레지스트리를 정리하지 않는다.
func TestRunnerSkipsRegistryPruneAfterLosingTheTurn(t *testing.T) {
	f, images := startRunnerWithImages(t, true, func(*Runner) {})
	app := f.app("blog")
	f.agent.mu.Lock()
	f.agent.beforeGrant = func(cmd queue.Command) {
		if cmd.Kind != queue.CommandPrune {
			return
		}
		// 임대가 끝난 뒤 새 점검 차례를 잡지 못하게 자리가 없다고 알린다.
		if err := f.agent.starveNow(t.Context(), starveZero); err != nil {
			t.Error(err)
			return
		}
		f.clock.Advance(f.agent.q.Lease + time.Second)
		if _, err := queue.New(f.st, "server-2").TakeOverExpired(t.Context()); err != nil {
			t.Error(err)
		}
	}
	f.agent.mu.Unlock()
	f.push(app)
	f.eventually("the agent prune is refused", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'prune' AND status = 'void')`, app.ID)
	})
	time.Sleep(time.Second) // Runner가 무효가 된 명령을 알아채고 다음 일을 할 시간을 준다
	if got := images.got(); len(got) != 0 {
		t.Fatalf("registry prunes = %+v after the turn was lost, want none", got)
	}
}
