package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

type fixture struct {
	clock *storetest.Clock
	t     *testing.T
	st    *store.Store
	q     *queue.Queue
	n     atomic.Int64
}

func newFixture(t *testing.T) *fixture {
	return setupFixture(t, false)
}

func newTimedFixture(t *testing.T) *fixture {
	return setupFixture(t, true)
}

func setupFixture(t *testing.T, timed bool) *fixture {
	st, _ := storetest.New(t)
	f := &fixture{t: t, st: st, q: queue.New(st, "server-1")}
	if timed {
		f.clock = storetest.Freeze(st)
	}
	f.connectAgent()
	return f
}

func (f *fixture) app(name string) store.App {
	f.t.Helper()
	app, err := f.st.CreateApp(context.Background(), store.NewApp{
		Name: name, RepoURL: "/repos/" + name, RepoKey: "/repos/" + name,
		Branch: "main", HealthPath: "/up", Port: 80,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return app
}

// push는 자동 배포 한 건을 대기 상태로 만든다.
func (f *fixture) push(app store.App) store.Deployment {
	f.t.Helper()
	n := f.n.Add(1)
	created, err := f.st.CreateAutoDeployments(context.Background(), store.Push{
		DeliveryID: fmt.Sprintf("d-%d", n), RepoKey: app.RepoKey, Branch: "main", CommitSHA: fmt.Sprintf("sha-%d", n),
	})
	if err != nil || len(created) != 1 {
		f.t.Fatalf("push: %v, %v", created, err)
	}
	return created[0]
}

// connectAgent는 기본 머신의 에이전트가 방금 명령을 가져간 것으로 만든다.
func (f *fixture) connectAgent() {
	f.t.Helper()
	f.heartbeat("agent-1")
}

// heartbeat는 기본 머신의 에이전트 instance가 명령을 하나도 가져가지 않고 폴링한 것으로 만든다. 남은 자리는 모르는 채로
// 둬서(옛 에이전트처럼) 차례를 잡는 데 영향을 주지 않는다.
func (f *fixture) heartbeat(instance string) {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.q.Poll(ctx, f.machine(), instance, nil, &queue.Capacity{}); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.st.Pool().Exec(ctx, `UPDATE machines SET free_commands = NULL, free_builds = NULL WHERE id = $1`, f.machine()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) machine() int64 {
	f.t.Helper()
	var id int64
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM machines WHERE name = 'default'`).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// enqueue는 자동 배포가 아닌 기록을 대기 상태로 만든다. 자동 배포와 달리 여러 건이 함께 대기할 수 있다.
func (f *fixture) enqueue(app store.App) int64 {
	f.t.Helper()
	var id int64
	if err := f.st.Pool().QueryRow(context.Background(), `
		INSERT INTO deployments (app_id, commit_sha, kind, status) VALUES ($1, 'sha', 'redeploy', 'queued')
		RETURNING id`, app.ID).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// claim은 운영 서버처럼 배포 자리로 차례를 잡고(ClaimTurn) 가장 오래 기다린 기록을 시작한다(StartNext).
// 시작할 것이 없으면 nil이다.
func (f *fixture) claim() *queue.Job {
	f.t.Helper()
	f.refreshHeartbeat()
	job, err := startWork(context.Background(), f.q)
	if err != nil {
		f.t.Fatal(err)
	}
	return job
}

// startWork는 q로 work 차례를 잡아 기록 하나를 시작한다. 차례를 잡고도 시작하지 못하면 차례를 놓고 nil을 돌려준다.
func startWork(ctx context.Context, q *queue.Queue) (*queue.Job, error) {
	turn, err := q.ClaimTurn(ctx, workOnly)
	if err != nil || turn == nil {
		return nil, err
	}
	job, err := q.StartNext(ctx, *turn)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, q.ReleaseTurn(ctx, *turn, -1, 0, "")
	}
	return job, nil
}

// built는 job의 빌드 결과를 적는다. 여기서부터 중단되면 이어받지 않고 확정한다.
func (f *fixture) built(job queue.Job) {
	f.t.Helper()
	if err := f.q.StageCompleted(context.Background(), job, deploy.StageBuild, deploy.Result{Image: image(job.DeploymentID)}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) status(id int64) store.Status {
	f.t.Helper()
	var status store.Status
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT status FROM deployments WHERE id = $1`, id).Scan(&status); err != nil {
		f.t.Fatal(err)
	}
	return status
}

func TestClaimRunsOneDeploymentPerAppInOrder(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog, shop := f.app("blog"), f.app("shop")
	first := f.push(blog)
	other := f.push(shop)

	job1 := f.claim()
	if job1 == nil || job1.DeploymentID != first.ID || job1.AppName != "blog" || len(job1.PreviousContainers) != 0 {
		t.Fatalf("first claim = %+v, want deployment %d", job1, first.ID)
	}
	second := f.push(blog)
	// 같은 앱의 다음 기록은 앞의 것이 끝나야 가져갈 수 있다. 다른 앱은 가져갈 수 있다.
	job2 := f.claim()
	if job2 == nil || job2.DeploymentID != other.ID {
		t.Fatalf("second claim = %+v, want deployment %d of the other app", job2, other.ID)
	}
	if job := f.claim(); job != nil {
		t.Fatalf("claimed %+v while both apps have a running deployment", job)
	}

	if err := f.q.StageCompleted(ctx, *job1, deploy.StageStart, deploy.Result{Image: "sha256:img1", Containers: []string{"liftoff-blog-1"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.q.Finish(ctx, *job1, deploy.Result{Outcome: deploy.Succeeded, Image: "sha256:img1", Containers: []string{"liftoff-blog-1"}}); err != nil {
		t.Fatal(err)
	}
	app, err := f.st.AppByName(ctx, "blog")
	if err != nil || app.ServingDeploymentID == nil || *app.ServingDeploymentID != first.ID {
		t.Fatalf("serving deployment = %v, want %d", app.ServingDeploymentID, first.ID)
	}
	// 결과를 기록했어도 작업 차례를 놓기 전에는 다음 기록을 가져갈 수 없고, 정리용 삭제 명령은 만들 수 있다.
	if job := f.claim(); job != nil {
		t.Fatalf("claimed %+v before the turn was released", job)
	}
	if _, err := f.q.CreateCommand(ctx, *job1, queue.CommandRemove, map[string]string{"container": "old"}); err != nil {
		t.Fatalf("remove command after finish: %v", err)
	}
	if _, err := f.q.CreateCommand(ctx, *job1, queue.CommandSwitch, map[string]string{}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("switch command after finish: %v, want ErrLost", err)
	}
	if err := f.q.Release(ctx, *job1); err != nil {
		t.Fatal(err)
	}

	job3 := f.claim()
	if job3 == nil || job3.DeploymentID != second.ID || !slices.Equal(job3.PreviousContainers, []string{"liftoff-blog-1"}) {
		t.Fatalf("third claim = %+v, want deployment %d with the serving container", job3, second.ID)
	}
	if job3.Generation <= job1.Generation {
		t.Fatalf("generation did not grow: %d then %d", job1.Generation, job3.Generation)
	}
	// 실패한 배포는 서비스 중 표시를 바꾸지 않는다.
	if err := f.q.Finish(ctx, *job3, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "Dockerfile not found"}); err != nil {
		t.Fatal(err)
	}
	app, err = f.st.AppByName(ctx, "blog")
	if err != nil || app.ServingDeploymentID == nil || *app.ServingDeploymentID != first.ID {
		t.Fatalf("serving deployment after a failure = %v, %v; want %d", app.ServingDeploymentID, err, first.ID)
	}
	list, err := f.st.ListDeployments(ctx, blog.ID, 0, 10)
	if err != nil || len(list) == 0 {
		t.Fatalf("deployments of blog = %+v, %v; want the failed record %d first", list, err, job3.DeploymentID)
	}
	if list[0].Status != store.StatusFailed || list[0].FailureStage == nil || *list[0].FailureStage != "build" ||
		list[0].FailureReason == nil || *list[0].FailureReason != "Dockerfile not found" {
		t.Fatalf("failed record = %+v", list[0])
	}
}

// 여러 서버가 각자 연결로 동시에 차례를 잡고 시작해도(운영 경로인 ClaimTurn+StartNext) 한 기록은 한 번만 실행된다.
// 시계를 고정해 임대와 에이전트 연결이 실행 시간과 상관없이 유지되고, 작업자는 모든 기록이 끝나면 멈춘다.
// 한 앱에서 겹쳐 시작하지 않는다는 보장은 TestRunningDeploymentBlocksOtherServers가 순서를 고정해 확인한다.
// 여기의 겹침 검사는 실행이 실제로 겹쳐 보일 때만 잡는 보조 검사다.
func TestClaimConcurrently(t *testing.T) {
	f := newTimedFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // 멈춤 방지
	defer cancel()
	const apps, perApp, workers = 4, 5, 8
	for i := 0; i < apps; i++ {
		app := f.app(fmt.Sprintf("app-%d", i))
		for j := 0; j < perApp; j++ {
			f.enqueue(app)
		}
	}

	var (
		mu       sync.Mutex
		running  = map[int64]int64{} // 앱 ID → 실행 중인 기록
		executed = map[int64]int{}
		overlap  atomic.Int32
		done     atomic.Int32
		wg       sync.WaitGroup
	)
	for w := 0; w < workers; w++ {
		q := queue.New(f.st, fmt.Sprintf("server-%d", w))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for done.Load() < apps*perApp {
				if ctx.Err() != nil {
					t.Errorf("%d of %d deployments finished before the deadline", done.Load(), apps*perApp)
					return
				}
				turn, err := q.ClaimTurn(ctx, workOnly)
				if err != nil {
					t.Errorf("ClaimTurn: %v", err)
					return
				}
				if turn == nil {
					continue
				}
				job, err := q.StartNext(ctx, *turn)
				if err != nil || job == nil {
					t.Errorf("StartNext in a work turn = %+v, %v; want a job", job, err)
					return
				}
				mu.Lock()
				if _, busy := running[job.AppID]; busy {
					overlap.Add(1)
				}
				running[job.AppID] = job.DeploymentID
				executed[job.DeploymentID]++
				mu.Unlock()

				if err := q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded}); err != nil {
					t.Errorf("Finish: %v", err)
					return
				}
				mu.Lock()
				delete(running, job.AppID)
				mu.Unlock()
				if err := q.ReleaseTurn(ctx, *turn, -1, 0, ""); err != nil {
					t.Errorf("ReleaseTurn: %v", err)
					return
				}
				done.Add(1)
			}
		}()
	}
	wg.Wait()

	if overlap.Load() != 0 {
		t.Fatalf("%d claims overlapped within one app", overlap.Load())
	}
	if len(executed) != apps*perApp {
		t.Fatalf("%d deployments executed, want %d", len(executed), apps*perApp)
	}
	for id, n := range executed {
		if n != 1 {
			t.Fatalf("deployment %d executed %d times", id, n)
		}
	}
}

// 한 서버가 앱의 기록을 실행하는 동안에는 다른 서버들이 함께 차례를 잡아도 그 앱의 다음 기록을 시작하지 못한다.
// 결과를 적고 차례를 놓은 뒤에는 그 가운데 한 서버만 다음 기록을 시작한다.
func TestRunningDeploymentBlocksOtherServers(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	first := f.push(blog)
	job := f.claim()
	if job == nil || job.DeploymentID != first.ID {
		t.Fatalf("claim = %+v, want deployment %d", job, first.ID)
	}
	second := f.push(blog).ID // 실행 중에 온 push는 대기한다
	others := make([]*queue.Queue, 4)
	for i := range others {
		others[i] = queue.New(f.st, fmt.Sprintf("server-%d", i+2))
	}
	// startAll은 다른 서버들이 함께 출발해 차례를 잡고 시작한 기록을 돌려준다.
	startAll := func() []*queue.Job {
		t.Helper()
		var (
			mu      sync.Mutex
			started []*queue.Job
			wg      sync.WaitGroup
		)
		begin := make(chan struct{})
		for _, q := range others {
			wg.Go(func() {
				<-begin
				job, err := startWork(ctx, q)
				if err != nil {
					t.Errorf("start on another server: %v", err)
					return
				}
				if job != nil {
					mu.Lock()
					started = append(started, job)
					mu.Unlock()
				}
			})
		}
		close(begin)
		wg.Wait()
		return started
	}

	if got := startAll(); len(got) != 0 {
		t.Fatalf("other servers started %+v while deployment %d of the app was running", got[0], first.ID)
	}
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded}); err != nil {
		t.Fatal(err)
	}
	if err := f.q.Release(ctx, *job); err != nil {
		t.Fatal(err)
	}
	got := startAll()
	if len(got) != 1 || got[0].DeploymentID != second {
		t.Fatalf("after the first deployment finished, other servers started %d deployments (%+v); want only %d", len(got), got, second)
	}
}

func TestStaleRunCannotRecord(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	dep := f.push(blog)
	job := f.claim()
	f.built(*job)

	if err := f.q.MarkVerifying(ctx, *job, "agent connection lost"); err != nil {
		t.Fatal(err)
	}
	if got := f.status(dep.ID); got != store.StatusVerifying {
		t.Fatalf("status = %s, want verifying", got)
	}
	// 확인 중으로 넘어간 뒤에는 예전 실행이 아무것도 기록하지 못한다.
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("Finish after verifying: %v, want ErrLost", err)
	}
	if err := f.q.StageCompleted(ctx, *job, deploy.StageBuild, deploy.Result{Image: "img"}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("StageCompleted after verifying: %v, want ErrLost", err)
	}
	if _, err := f.q.CreateCommand(ctx, *job, queue.CommandSwitch, map[string]string{}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("CreateCommand after verifying: %v, want ErrLost", err)
	}
	if got := f.status(dep.ID); got != store.StatusVerifying {
		t.Fatalf("status = %s, want verifying", got)
	}
	// 확인 중인 동안 그 앱의 다음 작업은 시작되지 않는다.
	f.push(blog)
	if next := f.claim(); next != nil {
		t.Fatalf("claimed %+v while the app has a verifying deployment", next)
	}
}

func TestCommandLifecycle(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	machine := job.MachineID

	id, err := f.q.CreateCommand(ctx, *job, queue.CommandStart, map[string]string{"name": "c1"})
	if err != nil {
		t.Fatal(err)
	}
	// 다른 머신의 에이전트는 이 명령을 받지 못한다.
	if got, err := f.q.Poll(ctx, machine+1, "other-machine", nil, nil); err != nil || len(got) != 0 {
		t.Fatalf("poll from another machine = %v, %v", got, err)
	}
	// 가져가기 전에는 허락받을 수 없다.
	delivered, err := f.q.Poll(ctx, machine, "agent-1", nil, nil)
	if err != nil || len(delivered) != 1 || delivered[0].ID != id || delivered[0].Kind != queue.CommandStart {
		t.Fatalf("poll = %+v, %v", delivered, err)
	}
	if again, err := f.q.Poll(ctx, machine, "agent-1", []string{id}, nil); err != nil || len(again) != 0 {
		t.Fatalf("poll after reporting the command = %+v, %v; want no commands", again, err)
	}

	granted, err := f.q.Grant(ctx, machine, id, "agent-1", "", nil)
	if err != nil || !granted {
		t.Fatalf("grant = %v, %v", granted, err)
	}
	// 허락 응답이 유실돼 다시 물으면 같은 답을 받는다.
	if granted, err := f.q.Grant(ctx, machine, id, "agent-1", "", nil); err != nil || !granted {
		t.Fatalf("repeated grant = %v, %v; want granted", granted, err)
	}
	// 재시작한(다른 인스턴스의) 에이전트는 허락받지 못한다.
	if granted, err := f.q.Grant(ctx, machine, id, "agent-2", "", nil); err != nil || granted {
		t.Fatalf("grant to another agent instance = %v, %v; want refused", granted, err)
	}

	result := json.RawMessage(`{"ok":true}`)
	if ok, err := f.q.FinishCommand(ctx, machine, id, "agent-2", queue.OutcomeOK, "", result); err != nil || ok {
		t.Fatalf("result from another instance accepted: %v, %v", ok, err)
	}
	for i := 0; i < 2; i++ { // 같은 결과를 두 번 보내도 된다
		if ok, err := f.q.FinishCommand(ctx, machine, id, "agent-1", queue.OutcomeOK, "", result); err != nil || !ok {
			t.Fatalf("FinishCommand #%d = %v, %v", i, ok, err)
		}
	}
	cmd, err := f.q.WaitCommand(ctx, id)
	if err != nil || cmd.Status != queue.CommandFinished || cmd.Outcome != queue.OutcomeOK {
		t.Fatalf("command = %+v, %v", cmd, err)
	}
	var got struct{ OK *bool }
	if err := json.Unmarshal(cmd.Result, &got); err != nil || got.OK == nil || !*got.OK {
		t.Fatalf("command result = %s (%v), want ok=true", cmd.Result, err)
	}
	// 끝난 명령의 결과는 바뀌지 않는다.
	f.q.FinishCommand(ctx, machine, id, "agent-1", queue.OutcomeFailed, "late", nil)
	if cmd, _ := f.q.WaitCommand(ctx, id); cmd.Outcome != queue.OutcomeOK {
		t.Fatalf("finished command changed to %s", cmd.Outcome)
	}
}

// 요구 16: 세대가 바뀐 뒤에는 이미 전달된 명령도 실행 시작을 허락받지 못한다.
func TestGrantRefusesOldGeneration(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.push(f.app("blog"))
	job := f.claim()
	machine := job.MachineID

	pendingID, _ := f.q.CreateCommand(ctx, *job, queue.CommandRemove, map[string]string{"name": "old"})
	deliveredID, _ := f.q.CreateCommand(ctx, *job, queue.CommandSwitch, map[string]string{})
	startedID, _ := f.q.CreateCommand(ctx, *job, queue.CommandStart, map[string]string{})
	// 뒤의 둘만 전달하려고 먼저 만든 명령을 건너뛸 수 없으므로 셋 다 가져가고, 하나만 허락받는다.
	if got, _ := f.q.Poll(ctx, machine, "agent-1", nil, nil); len(got) != 3 {
		t.Fatalf("poll delivered %d commands, want 3", len(got))
	}
	if granted, _ := f.q.Grant(ctx, machine, startedID, "agent-1", "", nil); !granted {
		t.Fatal("grant before the generation change was refused")
	}

	if err := f.q.MarkVerifying(ctx, *job, "taken over"); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{pendingID, deliveredID} {
		if granted, err := f.q.Grant(ctx, machine, id, "agent-1", "", nil); err != nil || granted {
			t.Fatalf("command %s of the old generation was granted (%v)", id, err)
		}
		cmd, err := f.q.WaitCommand(ctx, id)
		if err != nil || cmd.Status != queue.CommandVoid {
			t.Fatalf("command %s = %+v, %v, want void", id, cmd, err)
		}
		// 무효가 된 명령의 결과는 받지 않는다.
		if ok, err := f.q.FinishCommand(ctx, machine, id, "agent-1", queue.OutcomeOK, "", nil); err != nil || ok {
			t.Fatalf("result of void command %s = %v, %v; want refused", id, ok, err)
		}
	}
	// 이미 허락받은 명령은 그대로 실행 중이고 결과를 받을 수 있다.
	if ok, err := f.q.FinishCommand(ctx, machine, startedID, "agent-1", queue.OutcomeOK, "", nil); err != nil || !ok {
		t.Fatalf("result of the granted command refused: %v, %v", ok, err)
	}
}

// 요구 4: 아직 시작하지 않은 자동 배포는 마지막 하나만 대기하고, 앞선 대기는 건너뜀으로 기록한다.
func TestOnlyLastQueuedAutoDeploymentWaits(t *testing.T) {
	f := newFixture(t)
	blog := f.app("blog")
	running := f.push(blog)
	job := f.claim()
	if job == nil || job.DeploymentID != running.ID {
		t.Fatalf("claim = %+v", job)
	}
	second, third, fourth := f.push(blog), f.push(blog), f.push(blog)

	// 이미 진행 중인 기록은 건너뛰지 않는다.
	if got := f.status(running.ID); got != store.StatusRunning {
		t.Fatalf("running deployment became %s", got)
	}
	for _, d := range []store.Deployment{second, third} {
		if got := f.status(d.ID); got != store.StatusSkipped {
			t.Fatalf("deployment %d is %s, want skipped", d.ID, got)
		}
	}
	if got := f.status(fourth.ID); got != store.StatusQueued {
		t.Fatalf("last deployment is %s, want queued", got)
	}
	// 대기 중인 다시 배포도 나중 push가 건너뛴다.
	redeploy, _, err := f.q.RequestRedeploy(context.Background(), blog.ID, second.ID)
	if got := f.deployment(blog, fourth.ID).Status; err != nil || got != store.StatusSkipped {
		t.Fatalf("redeploy = %d, %v; queued push is %s", redeploy, err, got)
	}
	if last := f.push(blog); f.deployment(blog, redeploy).Status != store.StatusSkipped || last.Status != store.StatusQueued {
		t.Fatalf("queued redeploy became %s", f.deployment(blog, redeploy).Status)
	}
}

// 여러 서버가 같은 앱에 push를 동시에 접수해도 대기 중인 자동 배포는 하나만 남는다.
func TestConcurrentPushesLeaveOneQueued(t *testing.T) {
	f := newFixture(t)
	blog := f.app("blog")
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := f.n.Add(1)
			_, err := f.st.CreateAutoDeployments(context.Background(), store.Push{
				DeliveryID: fmt.Sprintf("c-%d", n), RepoKey: blog.RepoKey, Branch: "main", CommitSHA: fmt.Sprintf("sha-%d", n),
			})
			if err != nil {
				t.Errorf("push: %v", err)
			}
		}()
	}
	wg.Wait()
	list, err := f.st.ListDeployments(context.Background(), blog.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var queued, skipped int
	for _, d := range list {
		switch d.Status {
		case store.StatusQueued:
			queued++
		case store.StatusSkipped:
			skipped++
		}
	}
	if queued != 1 || skipped != 11 {
		t.Fatalf("%d queued and %d skipped, want 1 and 11", queued, skipped)
	}
}

// 요구 14: 앱이 배치된 머신의 에이전트가 연결되어 있지 않으면 작업을 대기로 두고 사유를 보여 준다.
func TestAgentOfflineKeepsDeploymentQueued(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	dep := f.push(blog)
	f.clock.Advance(f.q.CommandSilence)
	if job := f.claim(); job != nil {
		t.Fatalf("claimed %+v although the agent is not connected", job)
	}
	if err := f.q.UpdateWaitingReasons(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := f.st.ListDeployments(ctx, blog.ID, 0, 10)
	if err != nil || len(list) == 0 {
		t.Fatalf("deployments of blog = %+v, %v; want deployment %d", list, err, dep.ID)
	}
	if list[0].Status != store.StatusQueued || list[0].WaitingReason == nil || *list[0].WaitingReason == "" {
		t.Fatalf("record = %+v, want queued with a waiting reason", list[0])
	}

	f.connectAgent()
	if err := f.q.UpdateWaitingReasons(ctx); err != nil {
		t.Fatal(err)
	}
	list, err = f.st.ListDeployments(ctx, blog.ID, 0, 10)
	if err != nil || len(list) == 0 {
		t.Fatalf("deployments of blog after the agent connected = %+v, %v; want deployment %d", list, err, dep.ID)
	}
	if list[0].WaitingReason != nil {
		t.Fatalf("waiting reason %q remains after the agent connected", *list[0].WaitingReason)
	}
	if job := f.claim(); job == nil || job.DeploymentID != dep.ID {
		t.Fatalf("claim after the agent connected = %+v", job)
	}
}

// 임대가 만료된 작업 차례는 다른 서버가 넘겨받고, 빌드 결과를 적은 뒤에 멈춘 기록은 확인 중이 된다.
func TestLeaseExpiryAndTakeover(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	dep := f.push(blog)
	job := f.claim()
	f.built(*job)
	other := queue.New(f.st, "server-2")

	// 임대가 살아 있으면 넘겨받지 못하고, 차례를 잡은 서버만 갱신할 수 있다.
	if took, err := other.TakeOverExpired(ctx); err != nil || took {
		t.Fatalf("took over a live lease: %v, %v", took, err)
	}
	if err := f.q.Renew(ctx, *job); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if err := other.Renew(ctx, *job); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("another server renewed the lease: %v", err)
	}
	startCmd, _ := f.q.CreateCommand(ctx, *job, queue.CommandStart, map[string]string{})

	// 만료된 임대는 아직 아무도 넘겨받지 않았어도 갱신할 수 없다.
	f.clock.Advance(f.q.Lease + time.Second)
	f.connectAgent()
	if err := f.q.Renew(ctx, *job); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("renewed an expired lease: %v", err)
	}
	if took, err := other.TakeOverExpired(ctx); err != nil || !took {
		t.Fatalf("takeover = %v, %v", took, err)
	}
	if took, err := other.TakeOverExpired(ctx); err != nil || took {
		t.Fatalf("second takeover = %v, %v; want nothing taken over", took, err)
	}
	if got := f.status(dep.ID); got != store.StatusVerifying {
		t.Fatalf("deployment is %s after takeover, want verifying", got)
	}
	// 넘겨준 서버는 더는 기록하지 못하고, 그 서버가 만든 명령은 실행 시작을 허락받지 못한다.
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded}); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("Finish after takeover: %v, want ErrLost", err)
	}
	if cmd, _ := f.q.WaitCommand(ctx, startCmd); cmd.Status != queue.CommandVoid {
		t.Fatalf("command of the old generation is %s, want void", cmd.Status)
	}
	// 확인 중인 동안 다음 작업은 시작되지 않는다.
	f.push(blog)
	if next, err := startWork(ctx, other); err != nil || next != nil {
		t.Fatalf("claimed %+v, %v while the app has a verifying deployment", next, err)
	}
}

// 실제 시계를 쓰는 시험에서만 기본 머신의 연결을 유지한다. 남은 자리와 인스턴스는 바꾸지 않는다.
func (f *fixture) refreshHeartbeat() {
	f.t.Helper()
	if f.clock == nil {
		if _, err := f.st.Pool().Exec(f.t.Context(), "UPDATE machines SET agent_seen_at=now() WHERE name='default' AND agent_seen_at IS NOT NULL"); err != nil {
			f.t.Fatal(err)
		}
	}
}
