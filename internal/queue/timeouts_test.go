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

// 시작한 작업은 앱에 정한 헬스체크 대기와 종료 대기를 싣고, 정하지 않았으면 0이다. 서비스 중인 배포의 값은 그 배포가
// 시작할 때 고정한 것이어서, 그 뒤에 앱의 값을 바꿔도 다음 차례가 읽는 서비스 중인 배포의 대기는 그대로다.
func TestJobCarriesAppTimeouts(t *testing.T) {
	f := newFixture(t)
	blog, shop := f.app("blog"), f.app("shop")
	f.patchTimeouts(blog.Name, ptr(45), ptr(20))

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
	// 진행 중에 앱의 값을 바꿔도, 서비스하게 된 이 배포의 대기는 시작할 때의 값이다.
	f.patchTimeouts(blog.Name, ptr(100), nil)
	f.finish(*job, deploy.Succeeded)
	turn := f.turn()
	if turn == nil || turn.ServingID != job.DeploymentID || turn.ServingDeployTimeout != 45*time.Second {
		t.Fatalf("turn = %+v, want the serving deployment %d with its pinned 45s", turn, job.DeploymentID)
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
	f.finish(*job, deploy.Succeeded)
	if err := f.q.Release(ctx, *job); err != nil {
		t.Fatal(err)
	}
	// 다음 차례가 넘겨받는 서비스 중인 배포의 값도 시작할 때의 값이다.
	next := f.turn()
	if next == nil || next.ServingID != job.DeploymentID || next.ServingDeployTimeout != 90*time.Second || next.ServingStopTimeout != 60*time.Second {
		t.Fatalf("turn = %+v, want the serving deployment %d with the values at its start (90s and 60s)", next, job.DeploymentID)
	}
}

func ptr(v int) *int { return &v }

// 서버가 넘겨받아 확정하거나 남은 컨테이너를 정리할 때는 앱의 현재 값이 아니라 그 배포를 시작할 때 고정한 값을 쓴다.
func TestTakeoverAndSweepUseTheTimeoutsPinnedAtStart(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.patchTimeouts("blog", ptr(100), ptr(120))
	f.push(blog)
	job := f.claim()
	if job == nil || job.StopTimeout != 120*time.Second {
		t.Fatalf("job = %+v, want stop timeout 120s", job)
	}
	f.built(*job)

	// 진행 중에 운영팀이 값을 바꾸고, 그 사이 서버가 멈춰 다른 서버가 넘겨받는다.
	f.patchTimeouts("blog", ptr(1), ptr(1))
	other := queue.New(f.st, "server-2")
	f.clock.Advance(f.q.Lease + time.Second)
	f.connectAgent()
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

// 큐는 컨테이너마다 그것을 만든 배포가 시작할 때 고정한 종료 대기를 작업(이전 컨테이너 값)과 정리 계획에 실어 준다.
// A(30초)가 서비스 중일 때 B(120초)가 A를 교체하고, A의 컨테이너는 아직 정리되지 않았다. 운영팀이 1초로 고친 뒤 시작한
// C가 실패해도, 정리 계획은 A에 A의 30초를, C에 C의 1초를 싣는다. B가 교체한 A의 값(작업의 이전 컨테이너 값)도 A의 것이다.
func TestQueueCarriesTheStopTimeoutOfEachContainersOwnDeployment(t *testing.T) {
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
