package queue_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

func TestDeployJobHost(t *testing.T) {
	job := queue.Job{AppName: "blog"}
	for _, c := range []struct{ domain, want string }{
		{"", "blog.localhost"},
		{"mainship.site", "blog.mainship.site"},
	} {
		if got := job.DeployJob(c.domain).Host; got != c.want {
			t.Errorf("DeployJob(%q).Host = %q, want %q", c.domain, got, c.want)
		}
	}
}

// 작업 차례를 잡을 때 앱에 정한 헬스체크 대기와 종료 대기를 읽는다. 정하지 않았으면 0이다. 진행 중인 작업은 잡을 때 읽은
// 값으로 끝까지 가고, 그 뒤에 바꾼 값은 다음 작업 차례부터 쓴다.
func TestJobCarriesAppTimeouts(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog, shop := f.app("blog"), f.app("shop")
	deploySeconds, stopSeconds := 45, 20
	if _, err := f.st.UpdateApp(ctx, blog.Name, store.AppUpdate{DeployTimeoutSeconds: &deploySeconds, StopTimeoutSeconds: &stopSeconds}); err != nil {
		t.Fatal(err)
	}

	// 정하지 않은 앱
	f.serve(shop)
	f.push(shop)
	job := f.claim()
	if job == nil || job.AppName != "shop" || job.DeployTimeout != 0 || job.StopTimeout != 0 {
		t.Fatalf("shop job = %+v, want no timeouts", job)
	}
	f.finish(*job, deploy.Succeeded)

	// 정한 앱
	f.push(blog)
	job = f.claim()
	if job == nil || job.AppName != "blog" || job.DeployTimeout != 45*time.Second || job.StopTimeout != 20*time.Second {
		t.Fatalf("blog job = %+v, want 45s and 20s", job)
	}
	if dj := job.DeployJob(""); dj.DeployTimeout != 45*time.Second || dj.StopTimeout != 20*time.Second {
		t.Fatalf("deploy job timeouts = %s and %s, want 45s and 20s", dj.DeployTimeout, dj.StopTimeout)
	}
	// 진행 중에 바꿔도 이 작업은 그대로이고, 다음 작업 차례가 바뀐 값을 읽는다.
	changed := 100
	if _, err := f.st.UpdateApp(ctx, blog.Name, store.AppUpdate{DeployTimeoutSeconds: &changed}); err != nil {
		t.Fatal(err)
	}
	if job.DeployTimeout != 45*time.Second {
		t.Fatal("a running job's timeout changed")
	}
	f.finish(*job, deploy.Succeeded)
	f.push(blog)
	turn := f.turn()
	if turn == nil || turn.ServingDeployTimeout != 45*time.Second {
		t.Fatalf("recovery turn = %+v, want serving timeout of 45s", turn)
	}
	next, err := f.q.StartNext(ctx, *turn)
	if err != nil {
		t.Fatal(err)
	}
	if next == nil || next.DeployTimeout != 100*time.Second || next.StopTimeout != 20*time.Second {
		t.Fatalf("next job = %+v, want deploy 100s and stop 20s", next)
	}
}

func (f *fixture) patchTimeouts(app string, deploySeconds, stopSeconds *int) {
	f.t.Helper()
	if _, err := f.st.UpdateApp(context.Background(), app, store.AppUpdate{DeployTimeoutSeconds: deploySeconds, StopTimeoutSeconds: stopSeconds}); err != nil {
		f.t.Fatal(err)
	}
}

// 대기 중인 배포는 시작하는 순간의 값을 쓴다. 차례를 잡은 뒤 프록시 재등록 등으로 시작이 늦어지는 사이에 성공한 수정이
// 그 배포에 반영되고, 시작한 뒤의 수정은 영향이 없다.
func TestStartNextReadsTheTimeoutsWhenTheDeploymentStarts(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.patchTimeouts("blog", ptr(30), ptr(5))
	f.push(blog)

	turn := f.turn()
	if turn == nil || turn.Purpose != queue.PurposeWork {
		t.Fatalf("turn = %+v, want work", turn)
	}
	f.patchTimeouts("blog", ptr(90), ptr(60)) // 차례를 잡은 뒤, 시작하기 전
	job, err := f.q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("StartNext = %+v, %v", job, err)
	}
	if job.DeployTimeout != 90*time.Second || job.StopTimeout != 60*time.Second {
		t.Fatalf("job timeouts = %s and %s, want the values at the start (90s and 60s)", job.DeployTimeout, job.StopTimeout)
	}
	f.patchTimeouts("blog", ptr(1), ptr(1)) // 시작한 뒤
	var deploySeconds, stopSeconds int
	if err := f.st.Pool().QueryRow(ctx, `SELECT deploy_timeout_seconds, stop_timeout_seconds FROM deployments WHERE id = $1`,
		job.DeploymentID).Scan(&deploySeconds, &stopSeconds); err != nil || deploySeconds != 90 || stopSeconds != 60 {
		t.Fatalf("pinned %d and %d (%v), want 90 and 60", deploySeconds, stopSeconds, err)
	}
}

func ptr(v int) *int { return &v }

// 서버가 넘겨받아 확정하거나 남은 컨테이너를 정리할 때는 앱의 현재 값이 아니라 그 배포를 시작할 때 고정한 값을 쓴다.
func TestTakeoverAndSweepUseTheTimeoutsPinnedAtStart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.patchTimeouts("blog", ptr(100), ptr(120))
	f.push(blog)
	job := f.claim()
	if job == nil || job.StopTimeout != 120*time.Second {
		t.Fatalf("job = %+v, want stop timeout 120s", job)
	}

	// 진행 중에 운영자가 값을 바꾸고, 그 사이 서버가 멈춰 다른 서버가 넘겨받는다.
	f.patchTimeouts("blog", ptr(1), ptr(1))
	other := queue.New(f.st.Pool(), "server-2")
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET turn_expires_at = now() - interval '1 second' WHERE id = $1`, blog.ID); err != nil {
		t.Fatal(err)
	}
	if took, err := other.TakeOverExpired(ctx); err != nil || !took {
		t.Fatalf("takeover = %v, %v", took, err)
	}
	turn, err := other.ClaimTurn(ctx, everything)
	if err != nil || turn == nil || turn.Purpose != queue.PurposeSettle {
		t.Fatalf("turn = %+v, %v, want a settle turn", turn, err)
	}
	pending, err := other.Unsettled(ctx, *turn)
	if err != nil || pending.Deployment == nil {
		t.Fatalf("Unsettled = %+v, %v", pending, err)
	}
	if pending.Deployment.StopTimeout != 120*time.Second || pending.Deployment.DeployTimeout != 100*time.Second {
		t.Fatalf("settled deployment timeouts = %s and %s, want the pinned 100s and 120s",
			pending.Deployment.DeployTimeout, pending.Deployment.StopTimeout)
	}

	// 실패로 확정한 배포가 남긴 컨테이너를 정리할 때도 같다.
	res := deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "it failed", Image: "sha256:x",
		Containers: []string{deploy.ContainerName("blog", job.DeploymentID)}}
	if err := other.FinishVerifying(ctx, *turn, job.DeploymentID, res, 0); err != nil {
		t.Fatal(err)
	}
	plan, err := other.SweepPlan(ctx, *turn)
	if err != nil {
		t.Fatal(err)
	}
	name := deploy.ContainerName("blog", job.DeploymentID)
	if plan.Empty() || plan.StopTimeouts[name] != 120*time.Second {
		t.Fatalf("sweep plan = %+v, want the failed container %s with the pinned stop timeout 120s", plan, name)
	}
}

// 컨테이너는 그것을 만든 배포가 시작할 때 고정한 종료 대기로 멈춘다. A가 서비스 중일 때 B(120초)가 A를 교체하고, 서버가
// B의 성공을 기록한 직후 죽어 A가 남는다. 운영자가 1초로 고친 뒤 시작한 C가 실패해도, 남은 A는 자기 값(30초)으로 지워지고
// C의 1초가 A에 적용되지 않는다. B가 교체한 A를 멈추는 값(작업의 이전 컨테이너 값)도 A의 것이다.
func TestEachContainerIsStoppedWithTheTimeoutOfItsOwnDeployment(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	run := func(stop int, outcome deploy.Outcome) *queue.Job {
		t.Helper()
		f.patchTimeouts("blog", nil, ptr(stop))
		f.push(blog)
		job := f.claim()
		if job == nil {
			t.Fatal("no job claimed")
		}
		f.finish(*job, outcome)
		return job
	}

	a := run(30, deploy.Succeeded)
	if len(a.PreviousContainers) != 0 || a.PreviousStopTimeout != 0 {
		t.Fatalf("first job = %+v, want no previous container", a)
	}
	b := run(120, deploy.Succeeded)
	if !slices.Equal(b.PreviousContainers, []string{deploy.ContainerName("blog", a.DeploymentID)}) || b.PreviousStopTimeout != 30*time.Second || b.StopTimeout != 120*time.Second {
		t.Fatalf("B = previous %q (%s), own %s; want A's container with A's 30s and its own 120s", b.PreviousContainers, b.PreviousStopTimeout, b.StopTimeout)
	}
	// B가 서비스 중인 채 서버가 죽어 A가 남았다. 그 뒤 값이 바뀌고 C가 시작했다가 실패한다.
	c := run(1, deploy.Failed)
	if c.PreviousStopTimeout != 120*time.Second || c.StopTimeout != time.Second {
		t.Fatalf("C = previous %s, own %s; want B's 120s and its own 1s", c.PreviousStopTimeout, c.StopTimeout)
	}

	turn := f.turn()
	if turn == nil {
		t.Fatal("no turn")
	}
	if turn.ServingStopTimeout != 120*time.Second {
		t.Fatalf("serving stop timeout = %s, want B's 120s", turn.ServingStopTimeout)
	}
	plan, err := f.q.SweepPlan(ctx, *turn)
	if err != nil {
		t.Fatal(err)
	}
	nameA, nameC := deploy.ContainerName("blog", a.DeploymentID), deploy.ContainerName("blog", c.DeploymentID)
	if len(plan.StopTimeouts) != 2 || plan.StopTimeouts[nameA] != 30*time.Second || plan.StopTimeouts[nameC] != time.Second {
		t.Fatalf("sweep stop timeouts = %v, want A (%s) 30s and C (%s) 1s", plan.StopTimeouts, nameA, nameC)
	}
	if err := f.q.ReleaseTurn(ctx, *turn, time.Hour, 0, ""); err != nil {
		t.Fatal(err)
	}

	// 롤백이 취소한 배포 D의 컨테이너도 D가 시작할 때 고정한 값으로 멈춘다.
	f.patchTimeouts("blog", nil, ptr(45))
	f.push(blog)
	d := f.claim()
	if d == nil {
		t.Fatal("no job claimed")
	}
	f.patchTimeouts("blog", nil, ptr(2))
	if _, err := f.q.RequestRollback(ctx, blog.ID, a.DeploymentID); err != nil {
		t.Fatal(err)
	}
	rollback := f.claim()
	if rollback == nil {
		t.Fatal("the rollback was not claimed")
	}
	canceled, err := f.q.CanceledBy(ctx, *rollback)
	if err != nil || len(canceled) != 1 || canceled[0].ID != d.DeploymentID || canceled[0].StopTimeout != 45*time.Second {
		t.Fatalf("CanceledBy = %+v, %v, want D (%d) with its own 45s", canceled, err, d.DeploymentID)
	}
}
