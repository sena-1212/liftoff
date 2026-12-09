package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// fakeAgent는 시험용 에이전트다. 명령을 Poll로 가져가 허락이 필요하면 Grant를 받고 바로 성공으로 답한다.
// 프록시의 대상은 앱마다 기억해 전환과 조회에 쓴다. hold가 닫히지 않은 앱의 빌드는 끝내지 않고 실행 중으로 알린다.
type fakeAgent struct {
	q       *queue.Queue
	machine int64

	mu       sync.Mutex
	running  map[string]bool
	targets  map[string]string        // 앱 이름 → 프록시의 대상 컨테이너
	hold     map[string]chan struct{} // 앱 이름 → 닫히면 그 앱의 빌드를 끝낸다
	capacity *queue.Capacity
}

const fakeProxy = "proxy-1"

func (a *fakeAgent) setCapacity(c *queue.Capacity) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.capacity = c
}

func (a *fakeAgent) loop(ctx context.Context, t *testing.T) {
	for ctx.Err() == nil {
		a.mu.Lock()
		ids := make([]string, 0, len(a.running))
		for id := range a.running {
			ids = append(ids, id)
		}
		capacity := a.capacity
		a.mu.Unlock()
		cmds, err := a.q.Poll(ctx, a.machine, "fake-agent", ids, capacity)
		if err != nil {
			if ctx.Err() == nil {
				t.Errorf("poll: %v", err)
			}
			return
		}
		for _, cmd := range cmds {
			a.mu.Lock()
			a.running[cmd.ID] = true
			a.mu.Unlock()
			go a.handle(ctx, t, cmd)
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (a *fakeAgent) handle(ctx context.Context, t *testing.T, cmd queue.Command) {
	defer func() {
		a.mu.Lock()
		delete(a.running, cmd.ID)
		a.mu.Unlock()
	}()
	if cmd.Kind.NeedsGrant() {
		info, _ := json.Marshal(agent.SwitchGrantInfo{ProxyInstance: fakeProxy})
		granted, err := a.q.Grant(ctx, a.machine, cmd.ID, "fake-agent", "", info)
		if err != nil || !granted {
			return
		}
	}
	var result any = struct{}{}
	switch cmd.Kind {
	case queue.CommandBuild:
		var req deploy.BuildRequest
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		gate := a.hold[req.AppName]
		a.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return
			}
		}
		result = agent.BuildResult{Image: "sha256:" + cmd.ID}
	case queue.CommandSwitch, queue.CommandRegister:
		var req deploy.SwitchRequest
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		a.targets[req.AppName] = req.Container
		a.mu.Unlock()
		result = deploy.SwitchObservation{Call: deploy.CallSucceeded, ProxyInstance: fakeProxy, CallProxy: fakeProxy,
			TargetKnown: true, Target: req.Container}
	case queue.CommandObserve:
		var req agent.ObservePayload
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		target := a.targets[req.AppName]
		a.mu.Unlock()
		result = deploy.SwitchObservation{ProxyInstance: fakeProxy, TargetKnown: true, Target: target}
	case queue.CommandSweep:
		var req agent.SweepPayload
		json.Unmarshal(cmd.Payload, &req)
		result = agent.SweepResult{Removed: req.Remove, Absent: []string{}}
	case queue.CommandPrune:
		result = agent.PruneResult{Removed: []string{}, InUse: []string{}}
	}
	raw, _ := json.Marshal(result)
	if _, err := a.q.FinishCommand(ctx, a.machine, cmd.ID, "fake-agent", queue.OutcomeOK, "", raw); err != nil && ctx.Err() == nil {
		t.Errorf("finish %s: %v", cmd.Kind, err)
	}
}

type runnerFixture struct {
	t     *testing.T
	st    *store.Store
	agent *fakeAgent
	n     atomic.Int64
}

// startRunner는 실제 DB와 Runner, 시험용 에이전트를 띄운다. configure로 Runner 값을 바꾼다.
func startRunner(t *testing.T, configure func(*Runner)) *runnerFixture {
	st, _ := storetest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	q := queue.New(st.Pool(), "server-1")
	var machine int64
	if err := st.Pool().QueryRow(ctx, `SELECT id FROM machines WHERE name = 'default'`).Scan(&machine); err != nil {
		t.Fatal(err)
	}
	fa := &fakeAgent{q: q, machine: machine, running: map[string]bool{}, targets: map[string]string{}, hold: map[string]chan struct{}{}}
	agentDone := make(chan struct{})
	go func() { defer close(agentDone); fa.loop(ctx, t) }()
	r := &Runner{Queue: q, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond,
		CheckInterval: 300 * time.Millisecond, Grace: 2 * time.Second}
	configure(r)
	runnerDone := make(chan struct{})
	go func() { defer close(runnerDone); r.Run(ctx) }()
	t.Cleanup(func() {
		fa.mu.Lock()
		for name, gate := range fa.hold {
			close(gate)
			delete(fa.hold, name)
		}
		fa.mu.Unlock()
		cancel()
		<-runnerDone
		<-agentDone
	})
	return &runnerFixture{t: t, st: st, agent: fa}
}

func (f *runnerFixture) app(name string) store.App {
	f.t.Helper()
	app, err := f.st.CreateApp(context.Background(), store.NewApp{
		Name: name, RepoURL: "/repos/" + name, RepoKey: "/repos/" + name, Branch: "main", HealthPath: "/up", Port: 80,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return app
}

func (f *runnerFixture) push(app store.App) int64 {
	f.t.Helper()
	n := f.n.Add(1)
	created, err := f.st.CreateAutoDeployments(context.Background(), store.Push{
		DeliveryID: fmt.Sprintf("d-%d", n), RepoKey: app.RepoKey, Branch: "main", CommitSHA: fmt.Sprintf("sha-%d", n),
	})
	if err != nil || len(created) != 1 {
		f.t.Fatalf("push: %v, %v", created, err)
	}
	return created[0].ID
}

func (f *runnerFixture) status(id int64) string {
	f.t.Helper()
	var status string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT status FROM deployments WHERE id = $1`, id).Scan(&status); err != nil {
		f.t.Fatal(err)
	}
	return status
}

// eventually는 cond가 참이 될 때까지 기다린다.
func (f *runnerFixture) eventually(what string, cond func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (f *runnerFixture) query(sql string, args ...any) bool {
	f.t.Helper()
	var ok bool
	if err := f.st.Pool().QueryRow(context.Background(), sql, args...).Scan(&ok); err != nil {
		f.t.Fatal(err)
	}
	return ok
}

// 요구 7(완료 기준 10): 배포 상한 1에서 앱 A의 배포가 진행 중인 동안 B의 대기 배포는 B의 점검 차례가 돌아도 시작하지 않고,
// 다른 앱 C의 점검은 계속 끝난다. A가 끝나면 B가 시작해 끝난다.
func TestRunnerDeploymentLimit(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.MaxDeployments = 1; r.MaxMaintenance = 4 })
	a, b, c := f.app("a"), f.app("b"), f.app("c")
	for _, app := range []store.App{c, b} {
		id := f.push(app)
		f.eventually(app.Name+" serves", func() bool { return f.status(id) == "succeeded" })
	}

	gate := make(chan struct{})
	f.agent.mu.Lock()
	f.agent.hold["a"] = gate
	f.agent.mu.Unlock()
	aID := f.push(a)
	f.eventually("the build of a is running", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind = 'build' AND status = 'delivered')`, aID)
	})

	var since time.Time
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT now()`).Scan(&since); err != nil {
		t.Fatal(err)
	}
	bID := f.push(b)
	checked := func(app store.App) func() bool {
		return func() bool {
			return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'observe'
				AND deployment_id IS NULL AND status = 'finished' AND created_at > $2)`, app.ID, since)
		}
	}
	// B의 점검 차례가 대기 중인 배포가 있는 채로 끝났고, C의 점검도 끝났다.
	f.eventually("b is checked while its deployment waits", checked(b))
	f.eventually("c is checked while a is deploying", checked(c))
	time.Sleep(time.Second)
	if got := f.status(bID); got != "queued" {
		t.Fatalf("the deployment of b is %s while a is deploying with a limit of 1, want queued", got)
	}
	if got := f.status(aID); got != "running" {
		t.Fatalf("the deployment of a is %s, want running", got)
	}

	close(gate)
	f.agent.mu.Lock()
	delete(f.agent.hold, "a")
	f.agent.mu.Unlock()
	f.eventually("a finishes", func() bool { return f.status(aID) == "succeeded" })
	f.eventually("b starts and finishes after a", func() bool { return f.status(bID) == "succeeded" })
}

// 에이전트가 연결돼 있지만 자리가 없어 점검 명령을 가져가지 않으면, 기한 뒤 그 명령을 무효로 하고 차례를 재시도 간격과
// 대기 사유와 함께 놓는다(유지보수 자리를 쥐고 있지 않는다).
func TestRunnerReleasesTurnWhenMaintenanceCommandIsNotTaken(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.deliverWithin = 300 * time.Millisecond; r.CheckInterval = 200 * time.Millisecond })
	c := f.app("c")
	id := f.push(c)
	f.eventually("c serves", func() bool { return f.status(id) == "succeeded" })
	f.agent.setCapacity(&queue.Capacity{})
	f.eventually("an undelivered check command is voided and the turn is released", func() bool {
		return f.query(`
			SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'observe' AND status = 'void' AND delivered_at IS NULL)
			   AND (SELECT turn_holder IS NULL AND retry_after > now() AND wait_reason = $2 FROM apps WHERE id = $1)`,
			c.ID, undeliveredReason)
	})
}
