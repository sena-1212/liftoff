package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// serve는 push 한 건을 성공으로 끝내 서비스 중으로 만든다. 이미지와 컨테이너 이름은 기록 ID로 만든다.
func (f *fixture) serve(app store.App) store.Deployment {
	f.t.Helper()
	dep := f.push(app)
	job := f.claim()
	if job == nil || job.DeploymentID != dep.ID {
		f.t.Fatalf("claim = %+v, want deployment %d", job, dep.ID)
	}
	f.finish(*job, deploy.Succeeded)
	return dep
}

func image(id int64) string { return fmt.Sprintf("sha256:image-%d", id) }

// finish는 job의 결과를 기록하고 작업 차례를 놓는다. 롤백이 아니면 이미지는 기록 ID로 만든다.
func (f *fixture) finish(job queue.Job, outcome deploy.Outcome) {
	f.t.Helper()
	ctx := context.Background()
	res := deploy.Result{Outcome: outcome, Image: job.Image, Containers: []string{deploy.ContainerName(job.AppName, job.DeploymentID)}}
	if res.Image == "" {
		res.Image = image(job.DeploymentID)
	}
	if outcome == deploy.Failed {
		res.Stage, res.Reason = deploy.StageBuild, "it failed"
	}
	if err := f.q.Finish(ctx, job, res); err != nil {
		f.t.Fatalf("finish deployment %d: %v", job.DeploymentID, err)
	}
	if err := f.q.Release(ctx, job); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) paused(app store.App) bool {
	f.t.Helper()
	got, err := f.st.AppByName(context.Background(), app.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	return got.AutoDeployPaused
}

func (f *fixture) serving(app store.App) int64 {
	f.t.Helper()
	got, err := f.st.AppByName(context.Background(), app.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	if got.ServingDeploymentID == nil {
		return 0
	}
	return *got.ServingDeploymentID
}

// snapshot은 앱의 자동 배포 설정, 서비스 중인 기록, 모든 기록의 상태를 한 줄로 만든다.
func (f *fixture) snapshot(app store.App) string {
	f.t.Helper()
	list, err := f.st.ListDeployments(context.Background(), app.ID, 0, 200)
	if err != nil {
		f.t.Fatal(err)
	}
	s := fmt.Sprintf("paused=%t serving=%d", f.paused(app), f.serving(app))
	for _, d := range list {
		s += fmt.Sprintf(" %d:%s:%s", d.ID, d.Kind, d.Status)
	}
	return s
}

func (f *fixture) deployment(app store.App, id int64) store.Deployment {
	f.t.Helper()
	list, err := f.st.ListDeployments(context.Background(), app.ID, 0, 200)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, d := range list {
		if d.ID == id {
			return d
		}
	}
	f.t.Fatalf("deployment %d not found", id)
	return store.Deployment{}
}

// 요구 9·10: 롤백 대상은 같은 앱에서 서비스된 적이 있고 지금 서비스 중인 이미지와 다른 기록이다.
// 거절한 요청은 아무것도 바꾸지 않는다.
func TestRollbackTargetRules(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog, shop := f.app("blog"), f.app("shop")
	a, b := f.serve(blog), f.serve(blog)
	failed := f.push(blog)
	f.finish(*f.claim(), deploy.Failed)
	skipped := f.push(blog)
	queued := f.push(blog) // skipped를 건너뜀으로 만든다
	f.finish(*f.claim(), deploy.Failed)
	other := f.serve(shop)
	f.serve(shop)

	before := f.snapshot(blog)
	rejections := []struct {
		name   string
		app    int64
		target int64
		want   error
	}{
		{"serving now", blog.ID, b.ID, queue.ErrAlreadyServing},
		{"failed", blog.ID, failed.ID, queue.ErrNeverServed},
		{"skipped", blog.ID, skipped.ID, queue.ErrNeverServed},
		{"failed later", blog.ID, queued.ID, queue.ErrNeverServed},
		{"of another app", blog.ID, other.ID, queue.ErrDeploymentNotFound},
		{"missing", blog.ID, 1 << 40, queue.ErrDeploymentNotFound},
		{"missing app", 1 << 40, a.ID, store.ErrNotFound},
	}
	for _, r := range rejections {
		if _, err := f.q.RequestRollback(ctx, r.app, r.target); !errors.Is(err, r.want) {
			t.Fatalf("rollback to a deployment that is %s: %v, want %v", r.name, err, r.want)
		}
		if after := f.snapshot(blog); after != before {
			t.Fatalf("rejected rollback (%s) changed the app:\n before %s\n after  %s", r.name, before, after)
		}
	}

	id, err := f.q.RequestRollback(ctx, blog.ID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.deployment(blog, id)
	if rec.Kind != store.KindRollback || rec.Status != store.StatusQueued || rec.CommitSHA != a.CommitSHA ||
		rec.SourceDeploymentID == nil || *rec.SourceDeploymentID != a.ID {
		t.Fatalf("rollback record = %+v", rec)
	}
	if !f.paused(blog) {
		t.Fatal("accepting a rollback did not pause auto deploy")
	}
	// 끝나지 않은 롤백이 있으면 다음 롤백과 재개를 거절한다.
	before = f.snapshot(blog)
	if _, err := f.q.RequestRollback(ctx, blog.ID, a.ID); !errors.Is(err, queue.ErrRollbackUnfinished) {
		t.Fatalf("second rollback: %v, want ErrRollbackUnfinished", err)
	}
	if _, err := f.q.ResumeAutoDeploy(ctx, blog.ID, true); !errors.Is(err, queue.ErrRollbackUnfinished) {
		t.Fatalf("resume during a rollback: %v, want ErrRollbackUnfinished", err)
	}
	if after := f.snapshot(blog); after != before {
		t.Fatalf("rejected requests changed the app:\n before %s\n after  %s", before, after)
	}

	// 롤백은 빌드하지 않고 대상 기록의 이미지를 쓰며, 지금 서비스 중인 컨테이너를 이전 것으로 안다.
	job := f.claim()
	if job == nil || job.DeploymentID != id || job.Kind != store.KindRollback || job.Image != image(a.ID) ||
		!slices.Equal(job.PreviousContainers, []string{deploy.ContainerName("blog", b.ID)}) {
		t.Fatalf("rollback job = %+v", job)
	}
	if got := job.DeployJob("").Image; got != image(a.ID) {
		t.Fatalf("deploy job image = %q, want the image of the target", got)
	}
	f.finish(*job, deploy.Succeeded)
	if f.serving(blog) != id {
		t.Fatalf("serving = %d, want the rollback %d", f.serving(blog), id)
	}
	// 롤백 기록이 A의 이미지를 서비스하므로 A는 대상이 될 수 없고, B와 롤백 기록 자신은 규칙대로다.
	if _, err := f.q.RequestRollback(ctx, blog.ID, a.ID); !errors.Is(err, queue.ErrAlreadyServing) {
		t.Fatalf("rollback to the image that serves now: %v, want ErrAlreadyServing", err)
	}
	if _, err := f.q.RequestRollback(ctx, blog.ID, id); !errors.Is(err, queue.ErrAlreadyServing) {
		t.Fatalf("rollback to the serving rollback record: %v, want ErrAlreadyServing", err)
	}
	if _, err := f.q.RequestRollback(ctx, blog.ID, b.ID); err != nil {
		t.Fatalf("rollback to B: %v", err)
	}
}

// 요구 11: 롤백을 접수하면 대기 중인 기록은 건너뜀으로, 전환 명령 전인 진행 중 기록은 취소로 바꾸고,
// 취소된 실행은 더는 기록하거나 명령을 만들지 못한다.
func TestRollbackCancelsWorkBeforeSwitch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	a := f.serve(blog)
	f.serve(blog)

	running := f.push(blog)
	job := f.claim()
	buildCmd, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil {
		t.Fatal(err)
	}
	waiting := f.push(blog)

	id, err := f.q.RequestRollback(ctx, blog.ID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.status(running.ID); got != store.StatusCanceled {
		t.Fatalf("running deployment is %s, want canceled", got)
	}
	if got := f.status(waiting.ID); got != store.StatusSkipped {
		t.Fatalf("queued deployment is %s, want skipped", got)
	}
	// 취소된 실행의 늦은 결과와 명령은 받아들이지 않는다.
	if err := f.q.StageCompleted(ctx, *job, deploy.StageBuild, deploy.Result{Image: "img"}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("StageCompleted after cancel: %v, want ErrLost", err)
	}
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("Finish after cancel: %v, want ErrLost", err)
	}
	for _, kind := range []queue.CommandKind{queue.CommandStart, queue.CommandSwitch, queue.CommandRemove} {
		if _, err := f.q.CreateCommand(ctx, *job, kind, map[string]string{}); !errors.Is(err, queue.ErrLost) {
			t.Fatalf("CreateCommand(%s) after cancel: %v, want ErrLost", kind, err)
		}
	}
	if cmd, _ := f.q.WaitCommand(ctx, buildCmd); cmd.Status != queue.CommandVoid {
		t.Fatalf("build command of the canceled deployment is %s, want void", cmd.Status)
	}
	if got := f.status(running.ID); got != store.StatusCanceled {
		t.Fatalf("canceled deployment became %s", got)
	}

	// 취소된 배포의 빌드가 남아 있어도 롤백은 바로 시작할 수 있고, 취소한 기록의 컨테이너를 정리할 수 있게 안다.
	rollback := f.claim()
	if rollback == nil || rollback.DeploymentID != id {
		t.Fatalf("claim after cancel = %+v, want the rollback %d", rollback, id)
	}
	canceled, err := f.q.CanceledBy(ctx, *rollback)
	if err != nil || len(canceled) != 1 || canceled[0].ID != running.ID ||
		!slices.Equal(canceled[0].Containers, []string{deploy.ContainerName("blog", running.ID)}) {
		t.Fatalf("CanceledBy = %+v, %v; want deployment %d and its container", canceled, err, running.ID)
	}
	// 멈춘 동안의 push는 건너뜀으로 기록되고 가져갈 것이 없다.
	later := f.push(blog)
	if later.Status != store.StatusSkipped || later.FinishedAt == nil {
		t.Fatalf("push while paused = %+v, want skipped", later)
	}
	f.finish(*rollback, deploy.Failed)
	if !f.paused(blog) {
		t.Fatal("auto deploy resumed by itself after a failed rollback")
	}
	if next := f.claim(); next != nil {
		t.Fatalf("claimed %+v while auto deploy is paused", next)
	}
}

// 요구 10: 진행 중인 작업이 전환 명령을 이미 만들었거나 확인 중이면 롤백을 거절하고 아무것도 바꾸지 않는다.
func TestRollbackRejectedOnceSwitchIsSent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	a := f.serve(blog)
	f.serve(blog)
	f.push(blog)
	job := f.claim()
	f.push(blog)
	if _, err := f.q.CreateCommand(ctx, *job, queue.CommandSwitch, map[string]string{}); err != nil {
		t.Fatal(err)
	}

	before := f.snapshot(blog)
	if _, err := f.q.RequestRollback(ctx, blog.ID, a.ID); !errors.Is(err, queue.ErrSwitchSent) {
		t.Fatalf("rollback after the switch command: %v, want ErrSwitchSent", err)
	}
	if after := f.snapshot(blog); after != before {
		t.Fatalf("rejected rollback changed the app:\n before %s\n after  %s", before, after)
	}

	if err := f.q.MarkVerifying(ctx, *job, "unknown"); err != nil {
		t.Fatal(err)
	}
	before = f.snapshot(blog)
	if _, err := f.q.RequestRollback(ctx, blog.ID, a.ID); !errors.Is(err, queue.ErrVerifying) {
		t.Fatalf("rollback while verifying: %v, want ErrVerifying", err)
	}
	if after := f.snapshot(blog); after != before {
		t.Fatalf("rejected rollback changed the app:\n before %s\n after  %s", before, after)
	}
}

// 같은 앱 행을 먼저 잠그고, 두 요청이 차례로 잠금 대기열에 들어온 뒤 풀어 준다.
// 두 번째 요청은 첫 번째 요청 뒤에서 기다릴 수도 있다.
func (f *fixture) raceOnApp(appID int64, first, second func()) {
	f.t.Helper()
	var wg sync.WaitGroup
	defer wg.Wait()
	holder, release := f.lockApp(store.App{ID: appID})
	defer release() // 대기 확인이 실패해도 두 요청이 끝나게 잠금을 푼다
	for i, run := range []func(){first, second} {
		wg.Go(run)
		f.waitBlocked(holder, i+1)
	}
}

// 전환 명령 생성과 롤백의 취소가 동시에 오면 하나만 이긴다.
func TestRollbackAndSwitchCommandRace(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	rollbackWon, switchWon := 0, 0
	for i := 0; i < 2; i++ {
		app := f.app(fmt.Sprintf("race-%d", i))
		a := f.serve(app)
		f.serve(app)
		running := f.push(app)
		job := f.claim()

		var (
			switchErr, cancelErr error
		)
		first := func() {
			_, switchErr = f.q.CreateCommand(ctx, *job, queue.CommandSwitch, map[string]string{})
		}
		second := func() {
			_, cancelErr = f.q.RequestRollback(ctx, app.ID, a.ID)
		}
		if i == 1 {
			first, second = second, first
		}
		f.raceOnApp(app.ID, first, second)

		switch {
		case switchErr == nil && errors.Is(cancelErr, queue.ErrSwitchSent):
			switchWon++
			if got := f.status(running.ID); got != store.StatusRunning || f.paused(app) {
				t.Fatalf("switch won but deployment is %s, paused %t", got, f.paused(app))
			}
		case cancelErr == nil && errors.Is(switchErr, queue.ErrLost):
			rollbackWon++
			if got := f.status(running.ID); got != store.StatusCanceled || !f.paused(app) {
				t.Fatalf("rollback won but deployment is %s, paused %t", got, f.paused(app))
			}
		default:
			t.Fatalf("both or neither won: switch command %v, rollback %v", switchErr, cancelErr)
		}
		// 다음 앱의 준비가 이 앱의 남은 작업을 가져가지 않게 끝낸다.
		if cancelErr != nil {
			f.finish(*job, deploy.Succeeded)
		}
		for rest := f.claim(); rest != nil; rest = f.claim() {
			f.finish(*rest, deploy.Succeeded)
		}
	}
	if rollbackWon != 1 || switchWon != 1 {
		t.Fatalf("rollback won %d times, switch command won %d times", rollbackWon, switchWon)
	}
}

// 요구 12: 재개하면 그 뒤의 push부터 배포한다. 지정하면 멈춰서 배포하지 않은 자동 배포 가운데
// push를 가장 나중에 받은 한 건의 커밋을 함께 배포한다.
func TestResumeAutoDeploy(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	a, b := f.serve(blog), f.serve(blog)

	// rollback은 target으로 롤백을 접수해 성공으로 끝낸다.
	rollback := func(target store.Deployment) {
		t.Helper()
		id, err := f.q.RequestRollback(ctx, blog.ID, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		job := f.claim()
		if job == nil || job.DeploymentID != id {
			t.Fatalf("claim = %+v, want the rollback %d", job, id)
		}
		f.finish(*job, deploy.Succeeded)
	}
	count := func() int {
		list, _ := f.st.ListDeployments(ctx, blog.ID, 0, 200)
		return len(list)
	}

	// 멈춘 동안 push 두 건 → 지정해 재개하면 나중 push의 커밋을 배포한다.
	rollback(a)
	f.push(blog)
	last := f.push(blog)
	created, err := f.q.ResumeAutoDeploy(ctx, blog.ID, true)
	if err != nil || created == nil {
		t.Fatalf("resume = %v, %v; want a new deployment", created, err)
	}
	rec := f.deployment(blog, *created)
	if rec.Kind != store.KindAuto || rec.Status != store.StatusQueued || rec.CommitSHA != last.CommitSHA ||
		rec.SourceDeploymentID == nil || *rec.SourceDeploymentID != last.ID {
		t.Fatalf("resumed deployment = %+v, want the commit %s of push %d", rec, last.CommitSHA, last.ID)
	}
	if f.paused(blog) {
		t.Fatal("still paused after resume")
	}
	f.finish(*f.claim(), deploy.Succeeded)
	// 재개한 뒤의 push는 배포된다.
	if next := f.push(blog); next.Status != store.StatusQueued {
		t.Fatalf("push after resume is %s, want queued", next.Status)
	}
	f.finish(*f.claim(), deploy.Succeeded)

	// 다음 멈춤에서 push가 없으면 예전 멈춤의 기록을 고르지 않는다. 지정하지 않으면 새 기록이 없다.
	rollback(b)
	if created, err := f.q.ResumeAutoDeploy(ctx, blog.ID, true); err != nil || created != nil {
		t.Fatalf("resume with nothing held = %v, %v; want no deployment", created, err)
	}
	rollback(a)
	f.push(blog)
	n := count()
	if created, err := f.q.ResumeAutoDeploy(ctx, blog.ID, false); err != nil || created != nil || count() != n || f.paused(blog) {
		t.Fatalf("plain resume = %v, %v; records %d → %d; paused %t", created, err, n, count(), f.paused(blog))
	}
	// 지정하지 않고 재개한 뒤에는 그때의 기록도 더는 후보가 아니다.
	if created, _ := f.q.ResumeAutoDeploy(ctx, blog.ID, true); created != nil {
		t.Fatalf("resume of an app that is not paused created deployment %d", *created)
	}

	// 롤백 접수 때 대기에서 건너뛴 자동 배포도 고른다.
	waiting := f.push(blog)
	rollback(b)
	if got := f.status(waiting.ID); got != store.StatusSkipped {
		t.Fatalf("queued auto deployment is %s, want skipped", got)
	}
	created, err = f.q.ResumeAutoDeploy(ctx, blog.ID, true)
	if err != nil || created == nil || f.deployment(blog, *created).CommitSHA != waiting.CommitSHA {
		t.Fatalf("resume = %v, %v; want the commit of the deployment skipped at the rollback", created, err)
	}
	f.finish(*f.claim(), deploy.Succeeded)

	// 롤백 접수 때 취소한 자동 배포가 마지막이면 그 커밋을 고른다.
	canceled := f.push(blog)
	f.claim()
	rollback(b)
	if got := f.status(canceled.ID); got != store.StatusCanceled {
		t.Fatalf("running auto deployment is %s, want canceled", got)
	}
	created, err = f.q.ResumeAutoDeploy(ctx, blog.ID, true)
	if err != nil || created == nil || f.deployment(blog, *created).CommitSHA != canceled.CommitSHA {
		t.Fatalf("resume = %v, %v; want the commit of the canceled deployment", created, err)
	}
	f.finish(*f.claim(), deploy.Failed)

	// 취소한 것이 다시 배포뿐이면 고를 것이 없다.
	redeploy, _, err := f.q.RequestRedeploy(ctx, blog.ID, *created)
	if err != nil {
		t.Fatal(err)
	}
	f.claim()
	rollback(a)
	if got := f.status(redeploy); got != store.StatusCanceled {
		t.Fatalf("running redeploy is %s, want canceled", got)
	}
	n = count()
	if created, err := f.q.ResumeAutoDeploy(ctx, blog.ID, true); err != nil || created != nil || count() != n {
		t.Fatalf("resume after only a redeploy was canceled = %v, %v; records %d → %d", created, err, n, count())
	}
}

// history는 앱의 자동 배포 설정, 서비스 중인 기록과 모든 기록의 공개 필드를 글자열 하나로 만든다.
// 거절한 요청이 이력이나 원본 기록을 바꾸지 않았는지 볼 때 쓴다.
func (f *fixture) history(app store.App) string {
	f.t.Helper()
	h, err := f.st.History(context.Background(), app.ID, 0, 500)
	if err != nil {
		f.t.Fatal(err)
	}
	s := fmt.Sprintf("paused=%t serving=%d mismatch=%t", f.paused(app), f.serving(app), h.ProxyMismatch)
	for _, d := range h.Deployments {
		s += "\n" + jsonOf(f.t, d)
	}
	return s
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// records는 앱의 기록 수다.
func (f *fixture) records(app store.App) int {
	f.t.Helper()
	list, err := f.st.ListDeployments(context.Background(), app.ID, 0, 500)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(list)
}

// failed는 push 한 건을 빌드 단계 실패로 끝낸다.
func (f *fixture) failed(app store.App) store.Deployment {
	f.t.Helper()
	dep := f.push(app)
	job := f.claim()
	if job == nil || job.DeploymentID != dep.ID {
		f.t.Fatalf("claim = %+v, want deployment %d", job, dep.ID)
	}
	f.finish(*job, deploy.Failed)
	return dep
}

// startLatest는 최신 배포를 접수해 시작하고, sha가 있으면 빌드가 그 커밋을 정한 것으로 기록한다.
func (f *fixture) startLatest(app store.App, sha string) queue.Job {
	f.t.Helper()
	id, _, err := f.q.RequestDeployLatest(context.Background(), app.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	job := f.claim()
	if job == nil || job.DeploymentID != id {
		f.t.Fatalf("claim = %+v, want the latest deployment %d", job, id)
	}
	if sha != "" {
		if err := f.q.StageCompleted(context.Background(), *job, deploy.StageBuild, deploy.Result{Image: image(id), CommitSHA: sha}); err != nil {
			f.t.Fatal(err)
		}
	}
	return *job
}

// rollbackTo는 target으로 롤백을 접수하고 그 ID를 돌려준다.
func (f *fixture) rollbackTo(app store.App, target int64) int64 {
	f.t.Helper()
	id, err := f.q.RequestRollback(context.Background(), app.ID, target)
	if err != nil {
		f.t.Fatalf("rollback to %d: %v", target, err)
	}
	return id
}

// runRollback은 롤백 id를 시작해 outcome으로 끝낸다.
func (f *fixture) runRollback(id int64, outcome deploy.Outcome) {
	f.t.Helper()
	job := f.claim()
	if job == nil || job.DeploymentID != id {
		f.t.Fatalf("claim = %+v, want the rollback %d", job, id)
	}
	f.finish(*job, outcome)
}

// cancelRunning은 실행 중인 기록을 롤백 접수로 취소하고 그 롤백을 성공으로 끝낸다. 롤백 대상으로 쓸 수 있게
// 서비스 중인 기록과 다른 이미지로 서비스했던 기록 target이 있어야 한다.
func (f *fixture) cancelRunning(app store.App, running, target int64) {
	f.t.Helper()
	rollback := f.rollbackTo(app, target)
	if got := f.deployment(app, running).Status; got != store.StatusCanceled {
		f.t.Fatalf("running deployment %d is %s after the rollback, want canceled", running, got)
	}
	f.runRollback(rollback, deploy.Succeeded)
}

// settle은 확인 중인 기록 id를 확정 차례로 outcome으로 정한다.
func (f *fixture) settle(app store.App, id int64, outcome deploy.Outcome) {
	f.t.Helper()
	turn := f.claimWith(maintenanceOnly)
	if turn == nil || turn.AppID != app.ID || turn.Purpose != queue.PurposeSettle {
		f.t.Fatalf("turn = %+v, want a settle turn of %s", turn, app.Name)
	}
	res := deploy.Result{Outcome: outcome, Image: image(id), Containers: []string{deploy.ContainerName(app.Name, id)}}
	if outcome == deploy.Failed {
		res = deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "it failed"}
	}
	if err := f.q.FinishVerifying(context.Background(), *turn, id, res, 0); err != nil {
		f.t.Fatal(err)
	}
	f.releaseTurn(*turn, time.Hour)
}

// redeployStarted는 다시 배포 id가 접수된 커밋 sha로 새로 빌드하는 작업으로 시작되는지 본다.
func (f *fixture) redeployStarted(id int64, sha string) queue.Job {
	f.t.Helper()
	job := f.claim()
	if job == nil || job.DeploymentID != id || job.Kind != store.KindRedeploy || job.Image != "" || job.CommitSHA != sha {
		f.t.Fatalf("claim = %+v, want redeploy %d of %s that builds", job, id, sha)
	}
	return *job
}

// 요구 1·2: 커밋이 정해진 끝난 기록은 결과와 종류에 관계없이 다시 배포할 수 있다. 같은 커밋으로 새 다시 배포 기록이
// 대기로 생기고, 롤백 원본이어도 새로 빌드하며, 지금 서비스 중인 기록이어도 건너뛰지 않고 성공하면 새 기록이 서비스한다.
func TestRedeployAcceptsFinishedDeployments(t *testing.T) {
	ctx := context.Background()
	sources := map[string]func(f *fixture, app store.App) int64{
		"auto succeeded (serving)": func(f *fixture, app store.App) int64 { return f.serve(app).ID },
		"auto failed":              func(f *fixture, app store.App) int64 { return f.failed(app).ID },
		"auto skipped": func(f *fixture, app store.App) int64 {
			skipped := f.push(app)
			f.serve(app)
			return skipped.ID
		},
		"auto canceled": func(f *fixture, app store.App) int64 {
			a := f.serve(app)
			f.serve(app)
			running := f.push(app)
			f.claim()
			f.cancelRunning(app, running.ID, a.ID)
			return running.ID
		},
		"redeploy succeeded": func(f *fixture, app store.App) int64 {
			source := f.failed(app)
			id, _, err := f.q.RequestRedeploy(ctx, app.ID, source.ID)
			if err != nil {
				f.t.Fatal(err)
			}
			f.finish(f.redeployStarted(id, source.CommitSHA), deploy.Succeeded)
			return id
		},
		"redeploy failed": func(f *fixture, app store.App) int64 {
			source := f.serve(app)
			id, _, err := f.q.RequestRedeploy(ctx, app.ID, source.ID)
			if err != nil {
				f.t.Fatal(err)
			}
			f.finish(f.redeployStarted(id, source.CommitSHA), deploy.Failed)
			return id
		},
		"redeploy skipped": func(f *fixture, app store.App) int64 {
			source := f.serve(app)
			id, _, err := f.q.RequestRedeploy(ctx, app.ID, source.ID)
			if err != nil {
				f.t.Fatal(err)
			}
			f.serve(app) // 나중 push가 대기 중인 다시 배포를 건너뛴다
			return id
		},
		"redeploy canceled": func(f *fixture, app store.App) int64 {
			a, b := f.serve(app), f.serve(app)
			id, _, err := f.q.RequestRedeploy(ctx, app.ID, b.ID)
			if err != nil {
				f.t.Fatal(err)
			}
			f.redeployStarted(id, b.CommitSHA)
			f.cancelRunning(app, id, a.ID)
			return id
		},
		"deploy latest succeeded": func(f *fixture, app store.App) int64 {
			job := f.startLatest(app, "latest-sha")
			f.finish(job, deploy.Succeeded)
			return job.DeploymentID
		},
		"deploy latest failed after build": func(f *fixture, app store.App) int64 {
			job := f.startLatest(app, "latest-sha")
			f.finish(job, deploy.Failed)
			return job.DeploymentID
		},
		"deploy latest canceled after build": func(f *fixture, app store.App) int64 {
			a := f.serve(app)
			f.serve(app)
			job := f.startLatest(app, "latest-sha")
			f.cancelRunning(app, job.DeploymentID, a.ID)
			return job.DeploymentID
		},
		// 사용자 앱의 빌드 전 확인이 브랜치 최신이 서비스 중인 커밋과 같다고 보면 커밋을 적고 건너뛴다.
		"deploy latest skipped with a commit": func(f *fixture, app store.App) int64 {
			id, _, err := f.q.RequestDeployLatest(ctx, app.ID)
			if err != nil {
				f.t.Fatal(err)
			}
			turn := f.claimWith(workOnly)
			if turn == nil {
				f.t.Fatal("no turn for the latest deployment")
			}
			if err := f.q.DeferOrFinish(ctx, *turn, id, queue.Decision{SHA: "latest-sha", Skip: true}); err != nil {
				f.t.Fatal(err)
			}
			return id
		},
		"rollback succeeded": func(f *fixture, app store.App) int64 {
			a := f.serve(app)
			f.serve(app)
			id := f.rollbackTo(app, a.ID)
			f.runRollback(id, deploy.Succeeded)
			return id
		},
		"rollback failed": func(f *fixture, app store.App) int64 {
			a := f.serve(app)
			f.serve(app)
			id := f.rollbackTo(app, a.ID)
			f.runRollback(id, deploy.Failed)
			return id
		},
	}
	for name, build := range sources {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			app := f.app("blog")
			sourceID := build(f, app)
			source := f.deployment(app, sourceID)
			if source.CommitSHA == "" {
				t.Fatalf("source %+v has no commit", source)
			}
			paused := f.paused(app)
			id, gotPaused, err := f.q.RequestRedeploy(ctx, app.ID, sourceID)
			if err != nil || gotPaused != paused {
				t.Fatalf("redeploy = %v, paused %t; want paused %t", err, gotPaused, paused)
			}
			rec := f.deployment(app, id)
			if id == sourceID || rec.Kind != store.KindRedeploy || rec.Status != store.StatusQueued || rec.CommitSHA != source.CommitSHA ||
				rec.SourceDeploymentID == nil || *rec.SourceDeploymentID != sourceID {
				t.Fatalf("redeploy record = %+v, want a queued redeploy of %+v", rec, source)
			}
			if before, after := jsonOf(t, source), jsonOf(t, f.deployment(app, sourceID)); after != before {
				t.Fatalf("source changed:\n before %s\n after  %s", before, after)
			}
			f.finish(f.redeployStarted(id, source.CommitSHA), deploy.Succeeded)
			if f.serving(app) != id || f.paused(app) != paused {
				t.Fatalf("after the redeploy: %s; want %d serving and paused %t", f.snapshot(app), id, paused)
			}
		})
	}
}

// 요구 3: 커밋이 정해지지 않았거나 끝나지 않은 원본, 다른 앱의 기록과 없는 기록은 거절하고 아무것도 바꾸지 않는다.
func TestRedeployRejectsSources(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog, shop := f.app("blog"), f.app("shop")
	a := f.serve(blog)
	f.serve(blog)
	other := f.serve(shop)

	skippedLatest, _, err := f.q.RequestDeployLatest(ctx, blog.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.failed(blog) // 이 push가 대기 중인 최신 배포를 건너뛴다
	failedLatest := f.startLatest(blog, "")
	f.finish(failedLatest, deploy.Failed)
	canceledLatest := f.startLatest(blog, "")
	f.cancelRunning(blog, canceledLatest.DeploymentID, a.ID)
	if _, err := f.q.ResumeAutoDeploy(ctx, blog.ID, false); err != nil {
		t.Fatal(err)
	}

	type rejection struct {
		name   string
		source int64
		want   error
	}
	check := func(rows ...rejection) {
		t.Helper()
		for _, r := range rows {
			before, beforeShop := f.history(blog), f.history(shop)
			if _, _, err := f.q.RequestRedeploy(ctx, blog.ID, r.source); !errors.Is(err, r.want) {
				t.Fatalf("redeploy of %s: %v, want %v", r.name, err, r.want)
			}
			if after, afterShop := f.history(blog), f.history(shop); after != before || afterShop != beforeShop {
				t.Fatalf("rejected redeploy of %s changed the history:\n before %s\n after  %s", r.name, before+beforeShop, after+afterShop)
			}
		}
	}
	check(
		rejection{"a skipped deploy latest", skippedLatest, queue.ErrCommitUnresolved},
		rejection{"a deploy latest that failed before its build", failedLatest.DeploymentID, queue.ErrCommitUnresolved},
		rejection{"a deploy latest canceled before its build", canceledLatest.DeploymentID, queue.ErrCommitUnresolved},
		rejection{"a deployment of another app", other.ID, queue.ErrDeploymentNotFound},
		rejection{"a missing deployment", 1 << 40, queue.ErrDeploymentNotFound},
	)
	if _, _, err := f.q.RequestRedeploy(ctx, 1<<40, a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("redeploy in a missing app: %v", err)
	}

	queued := f.push(blog)
	check(rejection{"a queued deployment", queued.ID, queue.ErrSourceUnfinished})
	job := f.claim()
	check(rejection{"a running deployment", queued.ID, queue.ErrSourceUnfinished})
	if err := f.q.MarkVerifying(ctx, *job, "outcome unknown"); err != nil {
		t.Fatal(err)
	}
	check(rejection{"a verifying deployment", queued.ID, queue.ErrSourceUnfinished})
	latest, _, err := f.q.RequestDeployLatest(ctx, blog.ID)
	if err != nil {
		t.Fatal(err)
	}
	check(rejection{"a queued deploy latest without a commit", latest, queue.ErrSourceUnfinished})
}

// 요구 4·6: 끝나지 않은 롤백이 있으면(대기·진행·확인 중) 거절하고 이력을 바꾸지 않는다. 롤백이 끝나면 받아 실행하고,
// 끝난 뒤에도 자동 배포는 멈춰 있다.
func TestRedeployDuringRollback(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []store.Status{store.StatusQueued, store.StatusRunning, store.StatusVerifying} {
		t.Run(string(phase), func(t *testing.T) {
			f := newFixture(t)
			app := f.app("blog")
			a, b := f.serve(app), f.serve(app)
			rollback := f.rollbackTo(app, a.ID)
			var job *queue.Job
			if phase != store.StatusQueued {
				job = f.claim()
				if job == nil || job.DeploymentID != rollback {
					t.Fatalf("claim = %+v, want the rollback %d", job, rollback)
				}
			}
			if phase == store.StatusVerifying {
				if err := f.q.MarkVerifying(ctx, *job, "outcome unknown"); err != nil {
					t.Fatal(err)
				}
			}
			before := f.history(app)
			if _, _, err := f.q.RequestRedeploy(ctx, app.ID, b.ID); !errors.Is(err, queue.ErrRollbackUnfinished) {
				t.Fatalf("redeploy while the rollback is %s: %v, want ErrRollbackUnfinished", phase, err)
			}
			if after := f.history(app); after != before {
				t.Fatalf("rejected redeploy changed the history:\n before %s\n after  %s", before, after)
			}
			switch phase {
			case store.StatusQueued:
				f.runRollback(rollback, deploy.Succeeded)
			case store.StatusRunning:
				f.finish(*job, deploy.Succeeded)
			case store.StatusVerifying:
				f.settle(app, rollback, deploy.Succeeded)
			}
			id, _, err := f.q.RequestRedeploy(ctx, app.ID, b.ID)
			if err != nil {
				t.Fatalf("redeploy after the rollback: %v", err)
			}
			f.finish(f.redeployStarted(id, b.CommitSHA), deploy.Succeeded)
			if f.serving(app) != id || !f.paused(app) {
				t.Fatalf("after the redeploy: %s; want %d serving and auto deploy still paused", f.snapshot(app), id)
			}
		})
	}
}

// 요구 4: 끝나지 않은 자동 배포·최신 배포·다시 배포가 있으면(확인 중 포함) 받아 대기로 두고, 앞선 작업이 끝나기
// 전에는 어느 서버도 그 앱의 다시 배포를 시작하지 못한다. 앞선 작업이 끝나면 시작한다. 원본이 성공한 기록이든
// 실패한 기록이든 같다.
func TestRedeployWaitsForUnfinishedWork(t *testing.T) {
	ctx := context.Background()
	starts := map[string]func(f *fixture, app store.App, source store.Deployment) queue.Job{
		"auto": func(f *fixture, app store.App, _ store.Deployment) queue.Job {
			f.push(app)
			return *f.claim()
		},
		"deploy latest": func(f *fixture, app store.App, _ store.Deployment) queue.Job {
			return f.startLatest(app, "latest-sha")
		},
		"redeploy": func(f *fixture, app store.App, source store.Deployment) queue.Job {
			id, _, err := f.q.RequestRedeploy(ctx, app.ID, source.ID)
			if err != nil {
				f.t.Fatal(err)
			}
			return f.redeployStarted(id, source.CommitSHA)
		},
	}
	sources := map[string]func(f *fixture, app store.App) store.Deployment{
		"succeeded source": (*fixture).serve,
		"failed source":    (*fixture).failed,
	}
	for name, start := range starts {
		for sourceName, makeSource := range sources {
			for _, phase := range []store.Status{store.StatusRunning, store.StatusVerifying} {
				t.Run(name+"/"+sourceName+"/"+string(phase), func(t *testing.T) {
					f := newFixture(t)
					app := f.app("blog")
					source := makeSource(f, app)
					job := start(f, app, source)
					if phase == store.StatusVerifying {
						f.built(job)
						if err := f.q.MarkVerifying(ctx, job, "outcome unknown"); err != nil {
							t.Fatal(err)
						}
					}
					id, _, err := f.q.RequestRedeploy(ctx, app.ID, source.ID)
					if err != nil {
						t.Fatalf("redeploy while a %s is %s: %v", name, phase, err)
					}
					if got := f.deployment(app, id).Status; got != store.StatusQueued {
						t.Fatalf("redeploy is %s, want queued", got)
					}
					other := queue.New(f.st, "server-2")
					for _, q := range []*queue.Queue{f.q, other} {
						if next, err := startWork(ctx, q); err != nil || next != nil {
							t.Fatalf("started %+v, %v while a %s is %s", next, err, name, phase)
						}
					}
					if got := f.deployment(app, job.DeploymentID).Status; got != phase {
						t.Fatalf("earlier %s is %s, want %s", name, got, phase)
					}
					if phase == store.StatusRunning {
						f.finish(job, deploy.Succeeded)
					} else {
						f.settle(app, job.DeploymentID, deploy.Succeeded)
					}
					next, err := startWork(ctx, other)
					if err != nil || next == nil || next.DeploymentID != id || next.Image != "" || next.CommitSHA != source.CommitSHA {
						t.Fatalf("start after the %s finished = %+v, %v; want redeploy %d", name, next, err, id)
					}
					f.finish(*next, deploy.Succeeded)
					if got := f.serving(app); got != id {
						t.Fatalf("serving %d after the redeploy finished, want redeploy %d", got, id)
					}
				})
			}
		}
	}
}

// 요구 5: 앱마다 자동 배포·최신 배포·다시 배포 가운데 가장 나중에 대기로 들어온 하나만 남고 앞의 대기는 건너뜀이 된다.
func TestRedeployKeepsOnlyLastQueued(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	app := f.app("blog")
	source := f.serve(app)
	running := f.push(app)
	f.claim() // 진행 중인 기록이 있어 이 시험의 대기 기록은 시작되지 않는다
	redeploy := func() int64 {
		t.Helper()
		id, _, err := f.q.RequestRedeploy(ctx, app.ID, source.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	latest := func() int64 {
		t.Helper()
		id, _, err := f.q.RequestDeployLatest(ctx, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	push := func() int64 { return f.push(app).ID }
	steps := []struct {
		name string
		next func() int64
	}{
		{"push", push},
		{"redeploy after a queued push", redeploy},
		{"push after a queued redeploy", push},
		{"deploy latest after a queued push", latest},
		{"redeploy after a queued deploy latest", redeploy},
		{"deploy latest after a queued redeploy", latest},
		{"redeploy", redeploy},
		{"redeploy after a queued redeploy", redeploy},
	}
	var previous int64
	for _, s := range steps {
		id := s.next()
		if f.deployment(app, id).Status != store.StatusQueued || previous != 0 && f.deployment(app, previous).Status != store.StatusSkipped {
			t.Fatalf("%s: %s", s.name, f.snapshot(app))
		}
		previous = id
	}
	if f.deployment(app, running.ID).Status != store.StatusRunning {
		t.Fatalf("running deployment changed: %s", f.snapshot(app))
	}
}

// 요구 5: GitHub App 앱은 같은 커밋이 끝나지 않았으면 push를 기록하지 않으므로, 같은 커밋의 push는 대기 중인 다시
// 배포를 건너뛰지 않는다. 다른 커밋의 push는 건너뛴다.
func TestRedeployQueuedAndSameCommitPush(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	u, err := f.st.SignInUser(ctx, 1, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	app, err := f.st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "user", Branch: "main", Port: 8080, HealthPath: "/"},
		OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	f.finish(*f.claim(), deploy.Succeeded)
	id, _, err := f.q.RequestRedeploy(ctx, app.ID, app.Last.ID)
	if err != nil {
		t.Fatal(err)
	}
	push := func(delivery, sha string) []store.Deployment {
		t.Helper()
		created, err := f.st.CreateAutoDeployments(ctx, store.Push{RepoID: 1, Branch: "main", DeliveryID: delivery, CommitSHA: sha})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	if created := push("same", "first"); len(created) != 0 || f.deployment(store.App{ID: app.ID}, id).Status != store.StatusQueued {
		t.Fatalf("push of the queued commit created %v; redeploy is %s", created, f.deployment(store.App{ID: app.ID}, id).Status)
	}
	if created := push("other", "second"); len(created) != 1 || f.deployment(store.App{ID: app.ID}, id).Status != store.StatusSkipped || created[0].Status != store.StatusQueued {
		t.Fatalf("push of another commit created %v; redeploy is %s", created, f.deployment(store.App{ID: app.ID}, id).Status)
	}
}

// 요구 5: 롤백을 접수하면 대기 중인 다시 배포는 건너뜀, 전환 명령 전의 진행 중인 다시 배포는 취소가 된다. 둘 다 재개가
// 고르는 대상이 아니다.
func TestRedeployAndRollback(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []store.Status{store.StatusQueued, store.StatusRunning} {
		t.Run(string(phase), func(t *testing.T) {
			f := newFixture(t)
			app := f.app("blog")
			a, b := f.serve(app), f.serve(app)
			id, _, err := f.q.RequestRedeploy(ctx, app.ID, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := store.StatusSkipped
			if phase == store.StatusRunning {
				f.redeployStarted(id, b.CommitSHA)
				want = store.StatusCanceled
			}
			rollback := f.rollbackTo(app, a.ID)
			if got := f.deployment(app, id).Status; got != want {
				t.Fatalf("redeploy is %s after the rollback, want %s", got, want)
			}
			f.runRollback(rollback, deploy.Succeeded)
			n := f.records(app)
			created, err := f.q.ResumeAutoDeploy(ctx, app.ID, true)
			if err != nil || created != nil || f.records(app) != n {
				t.Fatalf("resume = %v, %v; it must not pick the redeploy: %s", created, err, f.snapshot(app))
			}
		})
	}
}

// 요구 5·6: 멈춘 동안 받은 push는 대기 중인 다시 배포를 건너뛰지 않는다. 마지막 커밋으로 재개해 새 자동 배포가 생길
// 때만 다시 배포가 건너뜀이 되고, 새 배포가 없으면 그대로 대기한다. 다시 배포는 재개가 고르는 커밋에 영향이 없다.
func TestRedeployWhilePausedAndResume(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	app := f.app("blog")
	a, b := f.serve(app), f.serve(app)
	f.runRollback(f.rollbackTo(app, a.ID), deploy.Succeeded)

	// 멈춘 동안의 다시 배포는 실행되고 멈춤은 그대로다. 그 뒤에 재개해도 다시 배포의 커밋을 고르지 않는다.
	f.push(app)
	held := f.push(app)
	done, _, err := f.q.RequestRedeploy(ctx, app.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.finish(f.redeployStarted(done, b.CommitSHA), deploy.Succeeded)
	if !f.paused(app) || f.serving(app) != done {
		t.Fatalf("after a redeploy while paused: %s", f.snapshot(app))
	}

	// 멈춘 동안 push가 와도 대기 중인 다시 배포는 남는다.
	queued, _, err := f.q.RequestRedeploy(ctx, app.ID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := f.push(app)
	if last.Status != store.StatusSkipped || f.deployment(app, queued).Status != store.StatusQueued || f.deployment(app, held.ID).Status != store.StatusSkipped {
		t.Fatalf("push while paused: %s", f.snapshot(app))
	}
	created, err := f.q.ResumeAutoDeploy(ctx, app.ID, true)
	if err != nil || created == nil {
		t.Fatalf("resume = %v, %v; want a new auto deployment", created, err)
	}
	if rec := f.deployment(app, *created); rec.Kind != store.KindAuto || rec.CommitSHA != last.CommitSHA || f.deployment(app, queued).Status != store.StatusSkipped {
		t.Fatalf("resume created %+v (want commit %s); redeploy is %s", rec, last.CommitSHA, f.deployment(app, queued).Status)
	}
	f.finish(*f.claim(), deploy.Succeeded)

	// 재개가 새 배포를 만들지 않으면 대기 중인 다시 배포는 그대로다.
	f.runRollback(f.rollbackTo(app, a.ID), deploy.Succeeded)
	kept, _, err := f.q.RequestRedeploy(ctx, app.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := f.q.ResumeAutoDeploy(ctx, app.ID, true); err != nil || created != nil || f.deployment(app, kept).Status != store.StatusQueued {
		t.Fatalf("resume without held pushes = %v, %v; redeploy is %s", created, err, f.deployment(app, kept).Status)
	}
}

// 요구 5·6: 자동 배포가 멈춘 동안 실패한 기록을 다시 배포해도 실행되어 서비스하고, 멈춤은 그대로다.
func TestRedeployFailedSourceWhilePaused(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	app := f.app("blog")
	a := f.serve(app)
	f.serve(app)
	failed := f.failed(app)
	f.runRollback(f.rollbackTo(app, a.ID), deploy.Succeeded)
	if !f.paused(app) {
		t.Fatalf("auto deploy is not paused after the rollback: %s", f.snapshot(app))
	}
	id, paused, err := f.q.RequestRedeploy(ctx, app.ID, failed.ID)
	if err != nil || !paused {
		t.Fatalf("redeploy of the failed record while paused = %d, paused %t, %v; want accepted while paused", id, paused, err)
	}
	f.finish(f.redeployStarted(id, failed.CommitSHA), deploy.Succeeded)
	if !f.paused(app) || f.serving(app) != id {
		t.Fatalf("after redeploying the failed record while paused: %s, want redeploy %d serving and still paused", f.snapshot(app), id)
	}
}

// 요구 12: 재개와 동시에 도착한 push는 건너뜀과 배포 중 하나로만 기록된다.
func TestResumeAndPushConcurrently(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	skipped, queued := 0, 0
	for i := 0; i < 2; i++ {
		if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET auto_deploy_paused = true WHERE id = $1`, blog.ID); err != nil {
			t.Fatal(err)
		}
		var (
			pushed    []store.Deployment
			pushErr   error
			resumeErr error
		)
		first := func() {
			pushed, pushErr = f.st.CreateAutoDeployments(ctx, store.Push{
				DeliveryID: fmt.Sprintf("race-%d", i), RepoKey: blog.RepoKey, Branch: "main", CommitSHA: fmt.Sprintf("sha-%d", i),
			})
		}
		second := func() {
			_, resumeErr = f.q.ResumeAutoDeploy(ctx, blog.ID, false)
		}
		if i == 1 {
			first, second = second, first
		}
		f.raceOnApp(blog.ID, first, second)
		if pushErr != nil || resumeErr != nil || len(pushed) != 1 {
			t.Fatalf("push %v (%d records), resume %v", pushErr, len(pushed), resumeErr)
		}
		list, err := f.st.ListDeployments(ctx, blog.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		records := 0
		for _, d := range list {
			if d.DeliveryID != nil && *d.DeliveryID == fmt.Sprintf("race-%d", i) {
				records++
			}
		}
		if records != 1 {
			t.Fatalf("%d records for one push", records)
		}
		switch got := f.status(pushed[0].ID); got {
		case store.StatusSkipped:
			skipped++
		case store.StatusQueued:
			queued++
			f.finish(*f.claim(), deploy.Succeeded)
		default:
			t.Fatalf("push is %s, want skipped or queued", got)
		}
	}
	if skipped != 1 || queued != 1 {
		t.Fatalf("%d pushes were skipped, %d were deployed", skipped, queued)
	}
}

// 여러 서버가 같은 앱에 push·최신 배포·다시 배포·롤백·재개를 한꺼번에 보내고, 앞선 작업이 진행·확인 중이거나
// 서버가 죽어 넘겨받는 경우를 섞어 정해진 횟수만큼 반복한다. 매회 요청 직후(실행을 풀기 전)와 실행을 다 끝낸 뒤에
// 공개 이력을 읽어, 앱마다 대기 기록은 하나 이하이고 진행·확인 중인 기록도 하나 이하인지 본다. 실행은 겹치지 않고,
// 한 기록이 두 번 끝나거나 뒤 세대보다 늦게 끝나지 않는다.
func TestMixedOperationsKeepInvariants(t *testing.T) {
	f := newTimedFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	blog := f.app("blog")
	a, b := f.serve(blog), f.serve(blog)
	machine := f.machine()
	workers := []*queue.Queue{queue.New(f.st, "worker-0"), queue.New(f.st, "worker-1"), queue.New(f.st, "worker-2")}

	allowed := func(err error, ok ...error) bool {
		if err == nil {
			return true
		}
		for _, e := range ok {
			if errors.Is(err, e) {
				return true
			}
		}
		return false
	}
	// heartbeat는 남은 자리를 알리지 않는 에이전트의 폴링이다(남은 자리를 모르는 채로 두어 차례 잡기에 영향이 없다).
	// 넘겨받은 명령은 쓰지 않는다. 시험 고루틴 밖에서도 부를 수 있게 t.Fatal 대신 오류를 돌려준다.
	heartbeat := func() error {
		_, err := f.q.Poll(ctx, machine, "agent-1", nil, nil)
		return err
	}
	type counts struct{ queued, active, rollbacks int }
	// observe는 공개 이력을 읽어 불변 조건을 보고 상태별 건수를 돌려준다.
	observe := func(when string) counts {
		h, err := f.st.History(ctx, blog.ID, 0, 10000)
		if err != nil {
			t.Errorf("%s: history: %v", when, err)
			return counts{}
		}
		var c counts
		// 시작 전에 두 배포가 성공했으므로 서비스 중인 기록이 늘 있어야 한다.
		servingOK := false
		for _, d := range h.Deployments {
			switch d.Status {
			case store.StatusQueued:
				c.queued++
			case store.StatusRunning, store.StatusVerifying:
				c.active++
			}
			if d.Kind == store.KindRollback && (d.Status == store.StatusQueued || d.Status == store.StatusRunning || d.Status == store.StatusVerifying) {
				c.rollbacks++
			}
			if h.ServingID != nil && d.ID == *h.ServingID {
				servingOK = d.Status == store.StatusSucceeded
			}
		}
		if c.queued > 1 || c.active > 1 || c.rollbacks > 1 || !servingOK {
			t.Errorf("%s: invariant broken: %d queued, %d running or verifying, %d unfinished rollbacks, serving record succeeded = %t",
				when, c.queued, c.active, c.rollbacks, servingOK)
		}
		return c
	}

	var (
		mu        sync.Mutex
		finished  = map[int64]int64{} // 기록 ID → 끝낸 세대
		lastGen   int64
		executing atomic.Int32
	)
	// finish는 job의 결과를 기록하고 차례를 놓는다. 끝낸 순서를 DB에 기록된 순서대로 보려고, 기록과 그 관찰을 한 잠금 안에서 한다.
	finish := func(q *queue.Queue, job queue.Job, r *rand.Rand) {
		res := deploy.Result{Outcome: deploy.Succeeded, Image: job.Image, Containers: []string{deploy.ContainerName("blog", job.DeploymentID)}}
		if res.Image == "" {
			res.Image = image(job.DeploymentID)
		}
		if r.IntN(3) == 0 {
			res = deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "it failed"}
		}
		mu.Lock()
		err := q.Finish(ctx, job, res)
		if !allowed(err, queue.ErrLost) {
			t.Errorf("finish: %v", err)
		}
		if err == nil {
			if gen, dup := finished[job.DeploymentID]; dup {
				t.Errorf("deployment %d finished twice (generations %d and %d)", job.DeploymentID, gen, job.Generation)
			}
			if job.Generation <= lastGen {
				t.Errorf("deployment %d of generation %d finished after generation %d", job.DeploymentID, job.Generation, lastGen)
			}
			finished[job.DeploymentID], lastGen = job.Generation, job.Generation
		}
		mu.Unlock()
		if err := q.Release(ctx, job); err != nil {
			t.Errorf("release: %v", err)
		}
	}
	// begin은 빌드를 마치고, 섞어서 전환 명령까지 만든다. 넘겨받기나 롤백의 취소가 앞서면 ErrLost다(공개 API가 약속한 결과).
	begin := func(q *queue.Queue, job queue.Job, switchCommand bool) {
		built := deploy.Result{Image: "img"}
		if job.Kind == store.KindDeployLatest {
			built.CommitSHA = "d24f242ec0d613aa3280ba080e609e7941dba144"
		}
		if err := q.StageCompleted(ctx, job, deploy.StageBuild, built); !allowed(err, queue.ErrLost) {
			t.Errorf("stage: %v", err)
		}
		if switchCommand {
			if _, err := q.CreateCommand(ctx, job, queue.CommandSwitch, map[string]string{}); !allowed(err, queue.ErrLost) {
				t.Errorf("switch command: %v", err)
			}
		}
	}
	// settle은 확인 중인 기록을 확정 차례로 실패로 정한다(5단계의 확정 대신).
	settle := func(id int64) {
		turn, err := f.q.ClaimTurn(ctx, maintenanceOnly)
		if err != nil || turn == nil || turn.Purpose != queue.PurposeSettle {
			t.Fatalf("settle turn = %+v, %v", turn, err)
		}
		if err := f.q.FinishVerifying(ctx, *turn, id, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "unknown"}, 0); err != nil {
			t.Fatal(err)
		}
		if err := f.q.ReleaseTurn(ctx, *turn, 0, 0, ""); err != nil {
			t.Fatal(err)
		}
	}

	const rounds = 24
	r := rand.New(rand.NewPCG(1, 2))
	for round := 0; round < rounds && !t.Failed(); round++ {
		// 앞선 작업: 다시 배포(멈춰 있어도 실행된다)를 하나 시작해 진행 중으로 붙잡는다. 셋 가운데 하나는 확인 중으로 둔다.
		if _, _, err := f.q.RequestRedeploy(ctx, blog.ID, b.ID); err != nil {
			t.Fatal(err)
		}
		held, err := startWork(ctx, workers[0])
		if err != nil || held == nil {
			t.Fatalf("start = %+v, %v; want the redeploy", held, err)
		}
		// 롤백을 보내는 짝수 회차 가운데 절반은 전환 명령 전이라 롤백이 이 실행을 취소한다.
		begin(workers[0], *held, round%4 == 0)
		if round%3 == 1 {
			if err := workers[0].MarkVerifying(ctx, *held, "outcome unknown"); !allowed(err, queue.ErrLost) {
				t.Fatal(err)
			}
		}

		// 요청을 한 신호로 함께 보낸다.
		n := f.n.Add(1)
		redeploySource := []int64{a.ID, b.ID}[round%2]
		requests := []func(){
			func() {
				if _, err := f.st.CreateAutoDeployments(ctx, store.Push{
					DeliveryID: fmt.Sprintf("mix-%d", n), RepoKey: blog.RepoKey, Branch: "main", CommitSHA: fmt.Sprintf("sha-%d", n),
				}); err != nil {
					t.Errorf("push: %v", err)
				}
			},
			func() {
				if _, _, err := f.q.RequestDeployLatest(ctx, blog.ID); !allowed(err, queue.ErrRollbackUnfinished) {
					t.Errorf("deploy latest: %v", err)
				}
			},
			func() {
				if _, _, err := workers[1].RequestRedeploy(ctx, blog.ID, redeploySource); !allowed(err, queue.ErrRollbackUnfinished) {
					t.Errorf("redeploy: %v", err)
				}
			},
			func() {
				if _, _, err := workers[2].RequestRedeploy(ctx, blog.ID, redeploySource); !allowed(err, queue.ErrRollbackUnfinished) {
					t.Errorf("redeploy: %v", err)
				}
			},
			func() {
				if round%2 == 1 {
					return
				}
				// 지금 서비스 중인 이미지가 아닌 쪽으로 되돌린다.
				_, err := f.q.RequestRollback(ctx, blog.ID, a.ID)
				if errors.Is(err, queue.ErrAlreadyServing) {
					_, err = f.q.RequestRollback(ctx, blog.ID, b.ID)
				}
				if !allowed(err, queue.ErrRollbackUnfinished, queue.ErrSwitchSent, queue.ErrVerifying) {
					t.Errorf("rollback: %v", err)
				}
			},
			func() {
				if _, err := f.q.ResumeAutoDeploy(ctx, blog.ID, round%4 < 2); !allowed(err, queue.ErrRollbackUnfinished) {
					t.Errorf("resume: %v", err)
				}
			},
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, request := range requests {
			wg.Go(func() {
				<-start
				request()
			})
		}
		close(start)
		wg.Wait()
		observe(fmt.Sprintf("round %d after the requests", round))

		// 붙잡은 작업을 푼다. 넷 가운데 하나는 그 서버가 죽은 것처럼 임대를 만료시켜 다른 서버가 넘겨받는다.
		switch {
		case round%4 == 3:
			f.clock.Advance(workers[0].Lease + time.Second)
			if err := heartbeat(); err != nil {
				t.Fatal(err)
			}
			if _, err := workers[1].TakeOverExpired(ctx); err != nil {
				t.Fatal(err)
			}
			finish(workers[0], *held, r) // 넘겨받은 뒤라 ErrLost다
		case round%3 == 1: // 확인 중으로 둔 작업은 아래에서 확정한다
		default:
			finish(workers[0], *held, r)
		}
		if f.deployment(blog, held.DeploymentID).Status == store.StatusVerifying {
			settle(held.DeploymentID)
		}

		// 남은 작업을 세 서버가 함께 실행한다. 한 앱의 실행은 겹치지 않는다.
		var drain sync.WaitGroup
		for i, q := range workers {
			drain.Go(func() {
				r := rand.New(rand.NewPCG(uint64(round), uint64(i)))
				for ctx.Err() == nil && !t.Failed() {
					job, err := startWork(ctx, q)
					if !allowed(err, queue.ErrLost) {
						t.Errorf("claim: %v", err)
						return
					}
					if job == nil {
						if c := observe(fmt.Sprintf("round %d while running", round)); c.queued+c.active == 0 {
							return
						}
						continue
					}
					if executing.Add(1) > 1 {
						t.Errorf("deployment %d started while another deployment of the app was running", job.DeploymentID)
					}
					begin(q, *job, r.IntN(2) == 0)
					executing.Add(-1)
					finish(q, *job, r)
				}
			})
		}
		drain.Wait()
		if c := observe(fmt.Sprintf("round %d after running", round)); c.queued+c.active != 0 {
			t.Fatalf("round %d: %d queued and %d running or verifying deployments left", round, c.queued, c.active)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(finished) < rounds {
		t.Fatalf("only %d deployments finished; the test did not exercise the queue", len(finished))
	}
	byStatus := map[store.Status]int{}
	list, err := f.st.ListDeployments(ctx, blog.ID, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		byStatus[d.Status]++
	}
	t.Logf("%d deployments finished by workers; records: %v", len(finished), byStatus)
}

func TestDeployLatestSupersedesQueuedBranchDeployments(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	app := f.app("blog")
	running := f.push(app)
	if job := f.claim(); job == nil || job.DeploymentID != running.ID {
		t.Fatalf("claim = %+v, want %d running", job, running.ID)
	}
	auto := f.push(app)

	first, paused, err := f.q.RequestDeployLatest(ctx, app.ID)
	if err != nil || paused || f.status(auto.ID) != store.StatusSkipped {
		t.Fatalf("deploy latest = %d, %t, %v; previous auto = %s", first, paused, err, f.status(auto.ID))
	}
	last, _, err := f.q.RequestDeployLatest(ctx, app.ID)
	if err != nil || f.status(first) != store.StatusSkipped || f.status(last) != store.StatusQueued {
		t.Fatalf("deploy latest = %d, %v; previous = %s", last, err, f.status(first))
	}
	newest := f.push(app)
	if f.status(last) != store.StatusSkipped || f.status(newest.ID) != store.StatusQueued || f.status(running.ID) != store.StatusRunning {
		t.Fatalf("after push: %s", f.snapshot(app))
	}
}

func TestResumeUsesHeldPushReceivedAfterQueuedDeployLatest(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	app := f.app("blog")
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET auto_deploy_paused = true WHERE id = $1`, app.ID); err != nil {
		t.Fatal(err)
	}
	manual, paused, err := f.q.RequestDeployLatest(ctx, app.ID)
	if err != nil || !paused {
		t.Fatalf("deploy latest while paused = %d, %t, %v", manual, paused, err)
	}
	held := f.push(app)
	if f.status(manual) != store.StatusQueued || held.Status != store.StatusSkipped {
		t.Fatalf("push while paused: %s", f.snapshot(app))
	}
	resumed, err := f.q.ResumeAutoDeploy(ctx, app.ID, true)
	if err != nil || resumed == nil {
		t.Fatalf("resume = %v, %v", resumed, err)
	}
	if f.status(manual) != store.StatusSkipped || f.status(*resumed) != store.StatusQueued || f.paused(app) {
		t.Fatalf("after resume: %s", f.snapshot(app))
	}
}

func TestResumeAfterDeployLatestAndMissedPush(t *testing.T) {
	const latestSHA = "d24f242ec0d613aa3280ba080e609e7941dba144"
	for _, status := range []store.Status{
		store.StatusQueued, store.StatusRunning, store.StatusVerifying, store.StatusSucceeded, store.StatusFailed,
	} {
		t.Run(string(status), func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			app := f.app("blog")
			previous := f.serve(app)
			f.serve(app)
			rollback, err := f.q.RequestRollback(ctx, app.ID, previous.ID)
			if err != nil {
				t.Fatal(err)
			}
			if job := f.claim(); job == nil || job.DeploymentID != rollback {
				t.Fatalf("claim = %+v, want rollback %d", job, rollback)
			} else {
				f.finish(*job, deploy.Succeeded)
			}

			held := f.push(app)
			if held.Status != store.StatusSkipped {
				t.Fatalf("push while paused = %+v", held)
			}
			// B의 웹훅은 받지 못했다고 가정한다. 최신 배포의 빌드가 B의 SHA를 돌려준다.
			manual, paused, err := f.q.RequestDeployLatest(ctx, app.ID)
			if err != nil || !paused {
				t.Fatalf("deploy latest = %d, %t, %v", manual, paused, err)
			}
			var deployJob *queue.Job
			if status != store.StatusQueued {
				job := f.claim()
				deployJob = job
				if job == nil || job.DeploymentID != manual {
					t.Fatalf("claim = %+v, want latest deployment %d", job, manual)
				}
				switch status {
				case store.StatusVerifying:
					if err := f.q.MarkVerifying(ctx, *job, "outcome unknown"); err != nil {
						t.Fatal(err)
					}
				case store.StatusSucceeded:
					if err := f.q.StageCompleted(ctx, *job, deploy.StageBuild, deploy.Result{Image: image(manual), CommitSHA: latestSHA}); err != nil {
						t.Fatal(err)
					}
					f.finish(*job, deploy.Succeeded)
				case store.StatusFailed:
					f.finish(*job, deploy.Failed)
				}
			}

			resumed, err := f.q.ResumeAutoDeploy(ctx, app.ID, true)
			if err != nil || f.paused(app) {
				t.Fatalf("resume = %v, %v; state = %s", resumed, err, f.snapshot(app))
			}
			if status == store.StatusFailed {
				if resumed == nil {
					t.Fatal("resume did not enqueue the held push after latest deployment failed")
				}
				if rec := f.deployment(app, *resumed); rec.Status != store.StatusQueued || rec.CommitSHA != held.CommitSHA {
					t.Fatalf("resume record = %+v, want held commit %s", rec, held.CommitSHA)
				}
				return
			}
			if resumed != nil || f.status(manual) != status {
				t.Fatalf("resume superseded latest deployment: %s", f.snapshot(app))
			}
			if status == store.StatusRunning {
				f.finish(*deployJob, deploy.Failed)
				resumedAgain, err := f.q.ResumeAutoDeploy(ctx, app.ID, true)
				if err != nil || resumedAgain != nil {
					t.Fatalf("repeat resume revived an older push: %v, %v", resumedAgain, err)
				}
			}
			if status == store.StatusSucceeded && (f.serving(app) != manual || f.deployment(app, manual).CommitSHA != latestSHA) {
				t.Fatalf("latest commit stopped serving: %s", f.snapshot(app))
			}
		})
	}
}

func TestRedeployFailedLatestRequiresResolvedCommit(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	app := f.app("blog")
	for _, sha := range []string{"", "resolved-sha"} {
		id, _, err := f.q.RequestDeployLatest(ctx, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		job := f.claim()
		if job == nil || job.DeploymentID != id {
			t.Fatalf("claim = %+v, want %d", job, id)
		}
		failureStage := deploy.StageBuild
		if sha != "" {
			if err := f.q.StageCompleted(ctx, *job, deploy.StageBuild, deploy.Result{Image: image(id), CommitSHA: sha}); err != nil {
				t.Fatal(err)
			}
			failureStage = deploy.StageStart
		}
		if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Failed, Stage: failureStage, Reason: "it failed"}); err != nil {
			t.Fatal(err)
		}
		if err := f.q.Release(ctx, *job); err != nil {
			t.Fatal(err)
		}

		retry, _, err := f.q.RequestRedeploy(ctx, app.ID, id)
		if sha == "" {
			if !errors.Is(err, queue.ErrCommitUnresolved) {
				t.Fatalf("redeploy without a resolved commit: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if rec := f.deployment(app, retry); rec.Kind != store.KindRedeploy || rec.CommitSHA != sha {
			t.Fatalf("redeploy = %+v, want commit %s", rec, sha)
		}
	}
}
