package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

func (f *fixture) turn() *queue.Turn {
	f.t.Helper()
	f.refreshHeartbeat()
	turn, err := f.q.ClaimTurn(context.Background(), everything)
	if err != nil {
		f.t.Fatal(err)
	}
	return turn
}

func (f *fixture) releaseTurn(turn queue.Turn, nextCheck time.Duration) {
	f.t.Helper()
	if err := f.q.ReleaseTurn(context.Background(), turn, nextCheck, 0, ""); err != nil {
		f.t.Fatal(err)
	}
}

// grantSwitch는 job의 전환 명령을 만들고 에이전트가 가져가 허락받은 것으로 만든다.
func (f *fixture) grantSwitch(job queue.Job, proxyInstance string) string {
	f.t.Helper()
	return f.grantCommand(job, queue.CommandSwitch, proxyInstance)
}

// grantCommand는 job의 kind 명령을 만들고 에이전트(agent-1)가 가져가 실행 시작을 허락받은 것으로 만든다.
func (f *fixture) grantCommand(job queue.Job, kind queue.CommandKind, proxyInstance string) string {
	f.t.Helper()
	ctx := context.Background()
	id, err := f.q.CreateCommand(ctx, job, kind, protocol.SwitchPayload{
		Container: deploy.ContainerName(job.AppName, job.DeploymentID),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil {
		f.t.Fatal(err)
	}
	info, _ := json.Marshal(map[string]any{"proxy_instance": proxyInstance})
	if ok, err := f.q.Grant(ctx, f.machine(), id, "agent-1", "handle-1", info); err != nil || !ok {
		f.t.Fatalf("grant = %v, %v", ok, err)
	}
	return id
}

// 요구 15·17: 작업 차례는 확정할 것이 있는 앱, 대기 중인 기록이 있는 앱, 점검 때가 된 앱의 순서로 잡고,
// 확정할 것이 남은 앱에서는 다른 일을 시작하지 않는다.
func TestClaimTurnPurposeAndOrder(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// 서비스 중인 버전이 없는 앱은 점검할 것이 없다.
	blog := f.app("blog")
	if turn := f.turn(); turn != nil {
		t.Fatalf("claimed %+v for an app with nothing to do", turn)
	}
	first := f.push(blog)
	turn := f.turn()
	if turn == nil || turn.Purpose != queue.PurposeWork || len(turn.ServingContainers) != 0 {
		t.Fatalf("turn = %+v, want work without a serving container", turn)
	}
	// 차례를 잡은 동안에는 다른 서버가 잡지 못한다.
	other := queue.New(f.st, "server-2")
	if second, _ := other.ClaimTurn(ctx, everything); second != nil {
		t.Fatalf("another server claimed %+v while the turn is held", second)
	}
	if _, err := other.StartNext(ctx, *turn); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("StartNext by another server: %v, want ErrLost", err)
	}
	job, err := f.q.StartNext(ctx, *turn)
	if err != nil || job == nil || job.DeploymentID != first.ID || job.Generation != turn.Generation {
		t.Fatalf("StartNext = %+v, %v", job, err)
	}
	if again, err := f.q.StartNext(ctx, *turn); err != nil || again != nil {
		t.Fatalf("second StartNext = %+v, %v; want nothing", again, err)
	}
	f.finish(*job, deploy.Succeeded)

	// 서비스 중인 버전이 생겼으므로 점검 때가 됐다(한 번도 점검하지 않았다).
	turn = f.turn()
	if turn == nil || turn.Purpose != queue.PurposeCheck || turn.ServingID != first.ID ||
		!slices.Equal(turn.ServingContainers, []string{deploy.ContainerName("blog", first.ID)}) {
		t.Fatalf("turn = %+v, want a check of the serving deployment", turn)
	}
	if err := f.q.RecordProxyCheck(ctx, *turn, true); err != nil {
		t.Fatal(err)
	}
	f.releaseTurn(*turn, time.Hour)
	if app, _ := f.st.AppByName(ctx, "blog"); !app.ProxyMismatch {
		t.Fatal("proxy mismatch was not recorded")
	}
	if turn := f.turn(); turn != nil {
		t.Fatalf("claimed %+v before the next check is due", turn)
	}

	// 대기 중인 기록이 점검보다 먼저고, 확정할 것이 그보다 먼저다.
	shop := f.app("shop")
	f.serve(shop) // 점검 때가 된 앱
	f.push(blog)  // 확정할 것이 남을 앱
	stuck := f.claim()
	if stuck == nil || stuck.AppName != "blog" {
		t.Fatalf("claim = %+v, want the blog deployment", stuck)
	}
	news := f.app("news")
	f.push(news) // 대기 중인 기록이 있는 앱
	f.built(*stuck)
	if err := f.q.MarkVerifying(ctx, *stuck, "unknown"); err != nil {
		t.Fatal(err)
	}
	var order []string
	for i := 0; i < 3; i++ {
		turn := f.turn()
		if turn == nil {
			t.Fatalf("only %d turns could be claimed: %v", i, order)
		}
		order = append(order, turn.AppName+":"+string(turn.Purpose))
	}
	want := []string{"blog:settle", "news:work", "shop:check"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("turns were claimed as %v, want %v", order, want)
		}
	}
}

// 요구 15: 확인 중인 기록은 한 번만 성공이나 실패로 기록되고, 그때까지 그 앱의 다음 작업은 시작되지 않는다.
func TestSettleVerifyingDeployment(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	a := f.serve(blog)
	b := f.push(blog)
	job := f.claim()
	f.built(*job)
	switchID := f.grantSwitch(*job, "proxy-1")
	if err := f.q.MarkVerifying(ctx, *job, "the agent restarted"); err != nil {
		t.Fatal(err)
	}
	next := f.push(blog)

	// 확인 중인 기록과 허락받은 호출이 남아 있으면 대기 중인 기록을 가져가지 못한다.
	if got := f.claim(); got != nil {
		t.Fatalf("claimed %+v while the app is unsettled", got)
	}
	turn := f.turn()
	if turn == nil || turn.Purpose != queue.PurposeSettle || turn.ServingID != a.ID {
		t.Fatalf("turn = %+v, want settle", turn)
	}
	if started, err := f.q.StartNext(ctx, *turn); err != nil || started != nil {
		t.Fatalf("StartNext while the app is unsettled = %+v, %v; want nothing", started, err)
	}
	if f.status(next.ID) != store.StatusQueued {
		t.Fatalf("the waiting deployment became %s", f.status(next.ID))
	}

	pending, err := f.q.Unsettled(ctx, *turn)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Deployment == nil || pending.Deployment.ID != b.ID || pending.Deployment.Reason != "the agent restarted" ||
		pending.Switch == nil || pending.Switch.ID != switchID || pending.Switch.GrantedAt == nil ||
		len(pending.OpenCalls) != 1 || pending.OpenCalls[0].ID != switchID || pending.OpenCalls[0].Handle != "handle-1" {
		t.Fatalf("unsettled = %+v", pending)
	}

	// 다른 서버(이전 세대)는 확정하지 못한다.
	stale := *turn
	stale.Generation--
	if _, err := f.q.SettleCommand(ctx, stale, switchID, json.RawMessage(`{}`)); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("SettleCommand with a stale turn: %v, want ErrLost", err)
	}
	if err := f.q.FinishVerifying(ctx, stale, b.ID, deploy.Result{Outcome: deploy.Succeeded}, 0); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("FinishVerifying with a stale turn: %v, want ErrLost", err)
	}

	if _, err := f.q.SettleCommand(ctx, *turn, switchID, json.RawMessage(`{"Call":"succeeded"}`)); err != nil {
		t.Fatal(err)
	}
	if cmd, _ := f.q.WaitCommand(ctx, switchID); cmd.Status != queue.CommandFinished {
		t.Fatalf("settled command is %s, want finished", cmd.Status)
	}
	res := deploy.Result{Outcome: deploy.Succeeded, Containers: []string{deploy.ContainerName("blog", b.ID)}}
	if err := f.q.FinishVerifying(ctx, *turn, b.ID, res, 0); err != nil {
		t.Fatal(err)
	}
	if f.status(b.ID) != store.StatusSucceeded || f.serving(blog) != b.ID {
		t.Fatalf("after settling: status %s, serving %d", f.status(b.ID), f.serving(blog))
	}
	// 한 번만 기록된다.
	if err := f.q.FinishVerifying(ctx, *turn, b.ID, deploy.Result{Outcome: deploy.Failed}, 0); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("second FinishVerifying: %v, want ErrLost", err)
	}
	if f.status(b.ID) != store.StatusSucceeded {
		t.Fatalf("settled deployment became %s", f.status(b.ID))
	}
	f.releaseTurn(*turn, 0)

	// 확정된 뒤에는 대기하던 기록을 가져간다. 이전 컨테이너는 방금 확정된 기록의 것이다.
	if got := f.claim(); got == nil || got.DeploymentID != next.ID || !slices.Equal(got.PreviousContainers, []string{deploy.ContainerName("blog", b.ID)}) {
		t.Fatalf("claim after settling = %+v", got)
	}
}

// sweepPlan은 그 차례로 정리 후보를 읽는다.
func (f *fixture) sweepPlan(turn queue.Turn) queue.Sweep {
	f.t.Helper()
	plan, err := f.q.SweepPlan(context.Background(), turn)
	if err != nil {
		f.t.Fatal(err)
	}
	return plan
}

// wantRemove는 정리 후보(Remove)가 그 기록들의 컨테이너인지 본다.
func (f *fixture) wantRemove(plan queue.Sweep, app string, ids ...int64) {
	f.t.Helper()
	want := []string{}
	for _, id := range ids {
		want = append(want, deploy.ContainerName(app, id))
	}
	if !slices.Equal(plan.Remove, want) {
		f.t.Fatalf("sweep candidates = %v, want %v", plan.Remove, want)
	}
}

// canceledWithOpenStart는 대기 기록을 실행해 컨테이너 실행을 허락받게 한 뒤 target으로의 롤백으로 그 기록을 취소한다.
// 컨테이너 실행 명령은 결과 없이 남는다.
func (f *fixture) canceledWithOpenStart(app store.App, target store.Deployment) (canceled store.Deployment, startID string) {
	f.t.Helper()
	canceled = f.push(app)
	job := f.claim()
	if job == nil || job.DeploymentID != canceled.ID {
		f.t.Fatalf("claim = %+v, want deployment %d", job, canceled.ID)
	}
	startID = f.grantCommand(*job, queue.CommandStart, "")
	if _, err := f.q.RequestRollback(context.Background(), app.ID, target.ID); err != nil {
		f.t.Fatal(err)
	}
	if f.status(canceled.ID) != store.StatusCanceled {
		f.t.Fatalf("deployment %d is %s, want canceled", canceled.ID, f.status(canceled.ID))
	}
	return canceled, startID
}

// 정리 후보는 끝난 것이 기록으로 확인된 기록의 컨테이너다: 밀려난 성공, 실패, 취소. 서비스 중인 기록, 대기 기록,
// 허락받은 컨테이너 실행이 끝나지 않은 취소 기록은 후보가 아니다. 없음을 표시한 기록은 다시 나오지 않는다.
func TestSweepPlanCandidates(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	a := f.serve(blog) // 밀려난 성공
	b := f.serve(blog) // 서비스 중
	c := f.push(blog)
	f.finish(*f.claim(), deploy.Failed)
	d, startID := f.canceledWithOpenStart(blog, a) // 롤백 기록은 대기 중이다
	turn := f.turn()
	if turn == nil || turn.ServingID != b.ID {
		t.Fatalf("turn = %+v, want %d serving", turn, b.ID)
	}

	plan := f.sweepPlan(*turn)
	f.wantRemove(plan, "blog", a.ID, c.ID)
	if len(plan.RemoveUnlessProxy) != 0 {
		t.Fatalf("candidates kept while the proxy runs = %v, want none", plan.RemoveUnlessProxy)
	}
	// 취소된 기록의 컨테이너 실행이 끝나면 후보가 된다.
	if ok, err := f.q.FinishCommand(ctx, f.machine(), startID, "agent-1", queue.OutcomeOK, "", nil); err != nil || !ok {
		t.Fatalf("FinishCommand = %v, %v", ok, err)
	}
	plan = f.sweepPlan(*turn)
	f.wantRemove(plan, "blog", a.ID, c.ID, d.ID)

	// 이전 세대의 차례로는 표시하지 않는다.
	stale := *turn
	stale.Generation--
	if err := f.q.MarkContainersRemoved(ctx, stale, plan, plan.Remove, nil); err != nil {
		t.Fatal(err)
	}
	f.wantRemove(f.sweepPlan(*turn), "blog", a.ID, c.ID, d.ID)
	// 없음을 확인한 기록은 다시 나오지 않는다. 후보가 아닌 이름은 무시한다.
	if err := f.q.MarkContainersRemoved(ctx, *turn, plan, []string{deploy.ContainerName("blog", a.ID)}, []string{
		deploy.ContainerName("blog", c.ID), deploy.ContainerName("blog", b.ID), "liftoff-shop-1",
	}); err != nil {
		t.Fatal(err)
	}
	f.wantRemove(f.sweepPlan(*turn), "blog", d.ID)
	if f.serving(blog) != b.ID {
		t.Fatalf("serving deployment became %d", f.serving(blog))
	}
	// 서비스 중이라 무시한 기록은 없음으로 적히지 않았으므로, 밀려나면 후보가 된다.
	f.releaseTurn(*turn, time.Hour)
	rollback := f.claim()
	if rollback == nil || rollback.Kind != store.KindRollback {
		t.Fatalf("claim = %+v, want the queued rollback", rollback)
	}
	f.finish(*rollback, deploy.Succeeded)
	after := queue.Turn{AppID: rollback.AppID, MachineID: rollback.MachineID, Generation: rollback.Generation, AppName: rollback.AppName}
	f.wantRemove(f.sweepPlan(after), "blog", b.ID, d.ID)
}

// failedWithStart는 대기 기록을 실행해 컨테이너 실행을 허락받게 하고, 그 명령을 outcome으로 끝낸 뒤 기록을 실패로 끝낸다.
func (f *fixture) failedWithStart(app store.App, outcome string) store.Deployment {
	f.t.Helper()
	dep := f.push(app)
	job := f.claim()
	if job == nil || job.DeploymentID != dep.ID {
		f.t.Fatalf("claim = %+v, want deployment %d", job, dep.ID)
	}
	start := f.grantCommand(*job, queue.CommandStart, "")
	if ok, err := f.q.FinishCommand(context.Background(), f.machine(), start, "agent-1", outcome, "", nil); err != nil || !ok {
		f.t.Fatalf("FinishCommand = %v, %v", ok, err)
	}
	f.finish(*job, deploy.Failed)
	return dep
}

// 이미 없다는 답은 컨테이너 실행 결과가 확실한 기록에만 표시한다. 결과를 모르면(에이전트가 재시작한 채 끝나지 않은 명령,
// 결과를 모른다고 끝난 명령) Docker가 생성 요청을 뒤늦게 처리할 수 있으므로 다음 정리에서 다시 본다. 지웠다는 답은 늘 표시한다.
func TestSweepPlanMarksAbsentOnlyWhenStartIsKnown(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	a := f.serve(blog) // 컨테이너 실행 명령이 없다
	unknown := f.failedWithStart(blog, queue.OutcomeUnknown)
	ok := f.failedWithStart(blog, queue.OutcomeOK)
	failed := f.failedWithStart(blog, queue.OutcomeFailed)
	f.serve(blog)
	restarted, _ := f.canceledWithOpenStart(blog, a)
	f.heartbeat("agent-2") // 명령을 가져간 에이전트가 재시작했다
	turn := f.turn()
	if turn == nil {
		t.Fatal("no turn")
	}
	plan := f.sweepPlan(*turn)
	f.wantRemove(plan, "blog", a.ID, unknown.ID, ok.ID, failed.ID, restarted.ID)

	if err := f.q.MarkContainersRemoved(ctx, *turn, plan, nil, plan.Remove); err != nil {
		t.Fatal(err)
	}
	plan = f.sweepPlan(*turn)
	f.wantRemove(plan, "blog", unknown.ID, restarted.ID)

	if err := f.q.MarkContainersRemoved(ctx, *turn, plan, plan.Remove, nil); err != nil {
		t.Fatal(err)
	}
	if plan := f.sweepPlan(*turn); !plan.Empty() {
		t.Fatalf("sweep candidates after the containers were removed = %+v", plan)
	}
}

// 진행 중·확인 중·대기 기록은 정리 후보가 아니다.
func TestSweepPlanSkipsUnfinishedRecords(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	turn := queue.Turn{AppID: blog.ID, AppName: "blog"}
	f.push(blog)
	job := f.claim()
	if plan := f.sweepPlan(turn); !plan.Empty() {
		t.Fatalf("sweep candidates while a deployment is running = %+v", plan)
	}
	if err := f.q.MarkVerifying(ctx, *job, "unknown"); err != nil {
		t.Fatal(err)
	}
	f.push(blog)
	if plan := f.sweepPlan(turn); !plan.Empty() {
		t.Fatalf("sweep candidates with a verifying and a queued deployment = %+v", plan)
	}
}

// 컨테이너 실행 명령을 가져간 에이전트가 재시작했으면 그 명령은 더는 실행 중일 수 없으므로 취소된 기록은 후보가 된다.
func TestSweepPlanCanceledAfterAgentRestart(t *testing.T) {
	f := newFixture(t)
	blog := f.app("blog")
	a := f.serve(blog)
	f.serve(blog)
	d, _ := f.canceledWithOpenStart(blog, a)
	turn := queue.Turn{AppID: blog.ID, AppName: "blog"}
	f.wantRemove(f.sweepPlan(turn), "blog", a.ID)
	f.heartbeat("agent-2")
	f.wantRemove(f.sweepPlan(turn), "blog", a.ID, d.ID)
}

// 시간 경과로 실패를 정한 전환의 새 컨테이너는 그 호출이 돈 프록시 인스턴스와 함께 후보가 된다.
// 에이전트는 프록시가 그 인스턴스가 아닐 때만 지운다.
func TestSweepPlanKeepsUnconfirmedContainer(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	b := f.push(blog)
	job := f.claim()
	f.built(*job)
	f.grantSwitch(*job, "proxy-1")
	if err := f.q.MarkVerifying(ctx, *job, "unknown"); err != nil {
		t.Fatal(err)
	}
	turn := f.turn()
	if err := f.q.FinishVerifying(ctx, *turn, b.ID, deploy.Result{
		Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "deadline", KeepContainer: true,
	}, 0); err != nil {
		t.Fatal(err)
	}

	plan := f.sweepPlan(*turn)
	kept := deploy.ContainerName("blog", b.ID)
	f.wantRemove(plan, "blog")
	if len(plan.RemoveUnlessProxy) != 1 || plan.RemoveUnlessProxy[kept] != "proxy-1" {
		t.Fatalf("candidates kept while the proxy runs = %v, want %s with proxy-1", plan.RemoveUnlessProxy, kept)
	}
	// 지웠다는 답을 받아 표시하면 다시 나오지 않는다.
	if err := f.q.MarkContainersRemoved(ctx, *turn, plan, []string{kept}, nil); err != nil {
		t.Fatal(err)
	}
	if plan := f.sweepPlan(*turn); !plan.Empty() {
		t.Fatalf("sweep candidates after the container was removed = %+v", plan)
	}
}

// 허락한 뒤 호출 전에 프록시가 재시작했으면 호출은 새 프록시에서 돈다. 남겨 둘지는 호출이 돈 프록시로 정한다.
func TestSweepPlanUsesTheProxyTheCallRanIn(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	b := f.push(blog)
	job := f.claim()
	f.built(*job)
	callID := f.grantSwitch(*job, "proxy-1")
	if err := f.q.MarkVerifying(ctx, *job, "unknown"); err != nil {
		t.Fatal(err)
	}
	turn := f.turn()
	observation, err := json.Marshal(protocol.SwitchResult{Call: deploy.CallLost, CallProxy: "proxy-2", ProxyInstance: "proxy-2", TargetKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.SettleCommand(ctx, *turn, callID, observation); err != nil {
		t.Fatal(err)
	}
	if err := f.q.FinishVerifying(ctx, *turn, b.ID, deploy.Result{
		Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "deadline", KeepContainer: true,
	}, 0); err != nil {
		t.Fatal(err)
	}
	kept := deploy.ContainerName("blog", b.ID)
	if plan := f.sweepPlan(*turn); plan.RemoveUnlessProxy[kept] != "proxy-2" {
		t.Fatalf("candidates kept while the proxy runs = %v, want %s with proxy-2", plan.RemoveUnlessProxy, kept)
	}
}

// settleSwitch는 서비스 중인 a가 있는 앱에서 b의 전환을 확인 중으로 만들고, 확정하는 차례를 잡아 res로 기록한다.
// before가 있으면 결과를 기록하기 직전에 부른다.
func (f *fixture) settleSwitch(res deploy.Result, drainGrace time.Duration, before func(appID int64)) (a, b store.Deployment, turn queue.Turn) {
	f.t.Helper()
	ctx := context.Background()
	blog := f.app("blog")
	a = f.serve(blog)
	b = f.push(blog)
	job := f.claim()
	f.built(*job)
	switchID := f.grantSwitch(*job, "proxy-1")
	if err := f.q.MarkVerifying(ctx, *job, "unknown"); err != nil {
		f.t.Fatal(err)
	}
	claimed := f.turn()
	if claimed == nil || claimed.Purpose != queue.PurposeSettle {
		f.t.Fatalf("turn = %+v, want settle", claimed)
	}
	if _, err := f.q.SettleCommand(ctx, *claimed, switchID, json.RawMessage(`{"Call":"succeeded"}`)); err != nil {
		f.t.Fatal(err)
	}
	if before != nil {
		before(blog.ID)
	}
	res.Containers = []string{deploy.ContainerName("blog", b.ID)}
	if err := f.q.FinishVerifying(ctx, *claimed, b.ID, res, drainGrace); err != nil {
		f.t.Fatal(err)
	}
	return a, b, *claimed
}

// 드레인이 끝났다는 근거 없이 성공으로 확정하면, 차례를 놓기 전에 서버가 죽어도(다음 점검 시각이 저장되지 않아도)
// 넘겨받은 서버는 드레인 유예 동안 그 앱의 남은 컨테이너를 정리하지 않는다.
func TestSweepPlanWaitsForDrainGrace(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	a, b, _ := f.settleSwitch(deploy.Result{Outcome: deploy.Succeeded}, time.Hour, nil)

	// 차례를 놓지 않은 채 임대가 만료되고 다른 서버가 넘겨받아 점검한다.
	f.clock.Advance(f.q.Lease + time.Second)
	f.connectAgent()
	other := queue.New(f.st, "server-2")
	if took, err := other.TakeOverExpired(ctx); err != nil || !took {
		t.Fatalf("takeover = %v, %v", took, err)
	}
	check, err := other.ClaimTurn(ctx, everything)
	if err != nil || check == nil || check.Purpose != queue.PurposeCheck || check.ServingID != b.ID {
		t.Fatalf("turn after takeover = %+v, %v; want a check with %d serving", check, err, b.ID)
	}
	if plan, err := other.SweepPlan(ctx, *check); !errors.Is(err, queue.ErrSweepLater) {
		t.Fatalf("sweep plan during the drain grace = %+v, %v; want ErrSweepLater", plan, err)
	}

	// 유예가 지나면 정리한다. 후보는 밀려난 이전 버전이다.
	f.clock.Advance(time.Hour)
	plan, err := other.SweepPlan(ctx, *check)
	if err != nil {
		t.Fatal(err)
	}
	f.wantRemove(plan, "blog", a.ID)
}

// 기록상 서비스 중인 버전이 프록시가 실제로 밀어낸 대상과 달라도(여기서는 기록이 비어 있다) 유예 동안은 정리하지 않는다.
// 서버는 전환이 실제로 무엇을 밀어냈는지 모른다.
func TestSweepPlanWaitsForDrainGraceWhateverTheRecordSays(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_, _, turn := f.settleSwitch(deploy.Result{Outcome: deploy.Succeeded}, time.Hour, func(appID int64) {
		if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET serving_deployment_id = NULL WHERE id = $1`, appID); err != nil {
			t.Fatal(err)
		}
	})
	if plan, err := f.q.SweepPlan(ctx, turn); !errors.Is(err, queue.ErrSweepLater) {
		t.Fatalf("sweep plan = %+v, %v; want ErrSweepLater", plan, err)
	}
}

// 드레인이 끝났다는 근거가 있어 유예 없이 성공으로 확정하면 바로 정리한다.
func TestSweepPlanWithoutDrainGrace(t *testing.T) {
	f := newFixture(t)
	a, _, turn := f.settleSwitch(deploy.Result{Outcome: deploy.Succeeded}, 0, nil)
	f.wantRemove(f.sweepPlan(turn), "blog", a.ID)
}

// 실패로 확정하면 유예가 주어져도 서비스 대상이 바뀌지 않으므로 유예 없이 실패한 기록을 정리한다.
func TestFinishVerifyingFailureIgnoresDrainGrace(t *testing.T) {
	f := newFixture(t)
	_, b, turn := f.settleSwitch(deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "not switched"}, time.Hour, nil)
	f.wantRemove(f.sweepPlan(turn), "blog", b.ID)
}

// 명령을 가져간 에이전트가 재시작했거나 실행 중이라고 알리지 않으면 기다리던 서버는 결과를 알 수 없다고 본다.
func TestWaitCommandDetectsLostAgent(t *testing.T) {
	f := newTimedFixture(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	blog := f.app("blog")
	f.push(blog)
	job := f.claim()

	// 에이전트가 가져가기 전에는 계속 기다린다.
	id, _ := f.q.CreateCommand(ctx, *job, queue.CommandBuild, map[string]string{})
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	if _, err := f.q.WaitCommand(short, id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for a pending command: %v, want it to keep waiting", err)
	}
	cancel()

	// 가져간 에이전트가 재시작해 새 인스턴스가 명령을 가져가면 알 수 없게 된다.
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-2", nil, nil); err != nil {
		t.Fatal(err)
	}
	if cmd, err := f.q.WaitCommand(ctx, id); !errors.Is(err, queue.ErrAgentLost) || cmd.Status != queue.CommandDelivered {
		t.Fatalf("WaitCommand after the agent restarted = %+v, %v; want ErrAgentLost", cmd, err)
	}

	// 같은 에이전트라도 실행 중이라고 알리지 않은 지 오래되면 알 수 없게 된다. 알리는 동안에는 기다린다.
	second, _ := f.q.CreateCommand(ctx, *job, queue.CommandBuild, map[string]string{})
	if _, err := f.q.Poll(ctx, f.machine(), "agent-2", nil, nil); err != nil {
		t.Fatal(err)
	}
	f.q.CommandSilence = time.Second
	for range 2 {
		f.clock.Advance(750 * time.Millisecond)
		if _, err := f.q.Poll(ctx, f.machine(), "agent-2", []string{second}, nil); err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		if _, err := f.q.WaitCommand(short, second); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitCommand while the agent reports the command: %v, want it to keep waiting", err)
		}
		cancel()
	}
	f.clock.Advance(f.q.CommandSilence + time.Microsecond)
	if _, err := f.q.WaitCommand(ctx, second); !errors.Is(err, queue.ErrAgentLost) {
		t.Fatalf("WaitCommand after the agent went silent: %v, want ErrAgentLost", err)
	}
}

// 요구 18: 프록시 불일치가 표시된 동안에는 기록상 서비스 중인 버전도 롤백 대상으로 고를 수 있다.
func TestRollbackToServingAllowedDuringMismatch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	b := f.serve(blog)
	if _, err := f.q.RequestRollback(ctx, blog.ID, b.ID); !errors.Is(err, queue.ErrAlreadyServing) {
		t.Fatalf("rollback to the serving deployment: %v, want ErrAlreadyServing", err)
	}
	turn := f.turn()
	if err := f.q.RecordProxyCheck(ctx, *turn, true); err != nil {
		t.Fatal(err)
	}
	f.releaseTurn(*turn, time.Hour)
	id, err := f.q.RequestRollback(ctx, blog.ID, b.ID)
	if err != nil {
		t.Fatalf("rollback to the serving deployment during a mismatch: %v", err)
	}
	// 그 롤백이 성공하면 프록시의 대상이 다시 기록과 같아지므로 불일치 표시가 사라진다.
	job := f.claim()
	if job == nil || job.DeploymentID != id || job.Image != image(b.ID) {
		t.Fatalf("rollback job = %+v", job)
	}
	f.finish(*job, deploy.Succeeded)
	if app, _ := f.st.AppByName(ctx, "blog"); app.ProxyMismatch {
		t.Fatal("proxy mismatch remains after the rollback succeeded")
	}
}

// 실행 시작을 허락받은 프록시 호출(전환, 재등록)을 에이전트가 끝까지 지켜보지 못했다고 알리면, 그 호출은 끝난 것으로
// 적히지 않고 확정할 것으로 남는다. 호출은 프록시 안에서 계속될 수 있기 때문이다. 다른 명령은 그대로 끝난다.
func TestUnknownProxyCallStaysOpen(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	turn := f.turn()
	if turn == nil || turn.Purpose != queue.PurposeCheck {
		t.Fatalf("turn = %+v, want a check", turn)
	}
	id := f.grantCommand(turn.Job(), queue.CommandRegister, "proxy-1")
	for i := 0; i < 2; i++ { // 같은 보고를 다시 보내도 같다
		if ok, err := f.q.FinishCommand(ctx, f.machine(), id, "agent-1", queue.OutcomeUnknown, "switch interrupted", nil); err != nil || !ok {
			t.Fatalf("FinishCommand = %v, %v", ok, err)
		}
	}
	cmd, err := f.q.WaitCommand(ctx, id)
	if !errors.Is(err, queue.ErrAgentLost) || cmd.Status != queue.CommandStarted {
		t.Fatalf("WaitCommand = %+v, %v; want the call still started and ErrAgentLost", cmd, err)
	}
	f.releaseTurn(*turn, time.Hour)

	// 대기 중인 기록이 있어도 그 호출을 확정하는 것이 먼저다.
	next := f.push(blog)
	if got := f.claim(); got != nil {
		t.Fatalf("claimed %+v while a proxy call is open", got)
	}
	settle := f.turn()
	if settle == nil || settle.Purpose != queue.PurposeSettle {
		t.Fatalf("turn = %+v, want settle", settle)
	}
	pending, err := f.q.Unsettled(ctx, *settle)
	if err != nil || pending.Deployment != nil || len(pending.OpenCalls) != 1 || pending.OpenCalls[0].ID != id {
		t.Fatalf("unsettled = %+v, %v", pending, err)
	}
	if _, err := f.q.SettleCommand(ctx, *settle, id, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	// 확정한 뒤에 온 에이전트의 같은 보고는 이미 끝난 것으로 받는다.
	if ok, err := f.q.FinishCommand(ctx, f.machine(), id, "agent-1", queue.OutcomeUnknown, "switch interrupted", nil); err != nil || !ok {
		t.Fatalf("FinishCommand after settling = %v, %v", ok, err)
	}
	if cmd, err := f.q.WaitCommand(ctx, id); err != nil || cmd.Status != queue.CommandFinished {
		t.Fatalf("settled call = %+v, %v", cmd, err)
	}
	f.releaseTurn(*settle, time.Hour)

	// 프록시 호출이 아닌 명령(컨테이너 실행)의 알 수 없는 결과는 전처럼 끝난 것으로 적힌다.
	job := f.claim()
	if job == nil || job.DeploymentID != next.ID {
		t.Fatalf("claim after settling = %+v", job)
	}
	start := f.grantCommand(*job, queue.CommandStart, "")
	if ok, err := f.q.FinishCommand(ctx, f.machine(), start, "agent-1", queue.OutcomeUnknown, "interrupted", nil); err != nil || !ok {
		t.Fatalf("FinishCommand = %v, %v", ok, err)
	}
	if cmd, err := f.q.WaitCommand(ctx, start); err != nil || cmd.Status != queue.CommandFinished || cmd.Outcome != queue.OutcomeUnknown {
		t.Fatalf("start command = %+v, %v; want finished with an unknown outcome", cmd, err)
	}
}

func TestCheckedDeploymentReplaced(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	u, err := f.st.SignInUser(ctx, 1, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "user", Branch: "main", Port: 8080, HealthPath: "/"}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	push := func(id, sha string, n int) {
		ds, err := f.st.CreateAutoDeployments(ctx, store.Push{RepoID: 1, Branch: "main", DeliveryID: id, CommitSHA: sha})
		if err != nil || len(ds) != n {
			t.Fatal(ds, err)
		}
	}
	push("same", "first", 0)
	turn := *f.turn()
	p, err := f.q.Pending(ctx, turn)
	if err != nil || p.DeploymentID != a.Last.ID || p.OwnerID != u.ID {
		t.Fatalf("Pending = %+v, %v; want deployment %d of owner %d", p, err, a.Last.ID, u.ID)
	}
	push("next", "new", 1)
	if job, err := f.q.StartChecked(ctx, turn, p.DeploymentID, "first", ""); err != nil || job != nil {
		t.Fatalf("StartChecked after a newer push = %+v, %v; want nothing started", job, err)
	}
	p, err = f.q.Pending(ctx, turn)
	if err != nil {
		t.Fatalf("Pending after the newer push: %v", err)
	}
	if err = f.q.DeferOrFinish(ctx, turn, p.DeploymentID, queue.Decision{RetryAfter: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if f.turn() != nil {
		t.Fatal("retry too early")
	}
	f.clock.Advance(time.Minute)
	f.connectAgent()
	next := *f.turn()
	if err = f.q.DeferOrFinish(ctx, turn, p.DeploymentID, queue.Decision{Failure: "stale"}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("DeferOrFinish with the old turn = %v, want ErrLost", err)
	}
	p, err = f.q.Pending(ctx, next)
	if err != nil || p.Attempts != 1 {
		t.Fatalf("Pending in the next turn = %+v, %v; want one attempt", p, err)
	}
	job, err := f.q.StartChecked(ctx, next, p.DeploymentID, "latest", "title")
	if err != nil || job == nil || job.CommitSHA != "latest" {
		t.Fatalf("StartChecked with the latest commit = %+v, %v; want a job for commit latest", job, err)
	}
	push("during", "latest", 0)
	ds, err := f.st.ListDeployments(ctx, a.ID, 0, 5)
	if err != nil || len(ds) != 2 || ds[0].CommitSHA != "latest" {
		t.Fatalf("deployments = %+v, %v; want two with the newest at commit latest", ds, err)
	}
}

// 다른 큐 구현이 공개된 정리 대상만 채워도 Runner가 작업을 건너뛰지 않는다.
func TestSweepEmpty(t *testing.T) {
	for _, plan := range []queue.Sweep{
		{Remove: []string{"old"}},
		{RemoveUnlessProxy: map[string]string{"old": "proxy-1"}},
	} {
		if plan.Empty() {
			t.Errorf("non-empty sweep ignored: %+v", plan)
		}
	}
}
