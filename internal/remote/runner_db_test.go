package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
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
	st      *store.Store
	machine int64

	mu       sync.Mutex
	running  map[string]bool
	targets  map[string]string        // 앱 이름 → 프록시의 대상 컨테이너
	hold     map[string]chan struct{} // 앱 이름 → 닫히면 그 앱의 빌드를 끝낸다
	images   map[int64][]string       // 앱 ID → 빌드했고 아직 정리하지 않은 이미지
	capacity *queue.Capacity
	// staleFree가 참이면 폴링 뒤 서버에 적힌 남은 자리를 모름(NULL)으로 되돌린다. 자리가 없다고 알린 직후에 서버가
	// 차례를 잡는 틈을 흉내 낸다(그때는 전달 기한이 막는다).
	staleFree bool
	// pollMu는 폴링과 자리 알림 바꾸기를 직렬로 만든다. 전환을 끝내기 전에 알림을 바꿔 두면 그 뒤 폴링이 옛 값으로 덮어쓰지 않는다.
	pollMu sync.Mutex
	// starve는 첫 전환 명령을 끝내기 전에 정해져, 그 뒤 배포 뒤 정리 판단에 보이는 자리 알림을 고정한다.
	// starveUnknown: 남은 자리를 알리지 않고(NULL) 정리 명령이 무효가 될 때까지 아무 명령도 가져가지 않는다. 정리 명령이 만들어지지만 전달되지 않는다.
	// starveZero: 남은 자리 0을 계속 알린다. 서버는 정리 명령을 만들지 않는다.
	starve starveMode
	// starveOnSwitch가 있으면 첫 전환 명령을 끝내기 전에 starve로 바꾼다. 배포가 끝나는 때와 맞추려는 것이다.
	starveOnSwitch starveMode
	// containers는 컨테이너 이름 → 상태다. 여기 없는 컨테이너는 옛 에이전트처럼 상태를 알리지 않는다.
	containers map[string]string
	// targetUnknown이 참이면 조회는 되지만 프록시의 대상을 읽지 못했다고 답한다.
	targetUnknown bool
	// restart가 있으면 restart 명령의 결과를 정한다(ok가 false면 실패로 답한다). 없으면 시작해 running이 된다.
	restart func(container string) (result agent.RestartResult, ok bool)
	// restartUnknown이 참이면 restart를 허락받은 뒤 결과를 unknown으로 알린다(Docker 시작이 답하지 않은 것).
	restartUnknown bool
	// loseSwitch가 참이면 전환을 허락받은 뒤 대상을 바꾸지 않고 결과를 unknown으로 알린다(전환 호출을 잃은 것).
	loseSwitch bool
	// loseSwitchResult는 대상을 바꾼 뒤 전환 응답만 잃는다.
	loseSwitchResult bool
	drainTimeout     time.Duration
	// observeFails가 참이면 조회를 실패로 답한다(프록시를 읽지 못한 것).
	observeFails    bool
	failNextObserve bool
	// pruneFails가 참이면 이미지 정리를 실패로 답한다.
	pruneFails bool
	// beforeGrant가 있으면 명령을 가져간 뒤 허락을 요청하기 전에 부른다.
	beforeGrant func(cmd queue.Command)
	// dropResponse가 있으면 폴링으로 받은 명령마다 부르고, 하나라도 참이면 그 응답을 통째로 버린다(응답 유실).
	dropResponse func(cmd queue.Command) bool
	// seen은 가져간 명령을 가져간 순서대로 모은다.
	seen []queue.Command
}

// set은 잠근 채로 fn을 불러 가짜 에이전트의 설정을 바꾼다. 시험이 에이전트가 도는 중에 동작을 바꿀 때 쓴다.
func (a *fakeAgent) set(fn func(fa *fakeAgent)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a)
}

// commandsOf는 앱의 kind 명령 가운데 지금까지 가져간 것을 순서대로 돌려준다.
func (a *fakeAgent) commandsOf(kind queue.CommandKind, appName string) []queue.Command {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []queue.Command
	for _, cmd := range a.seen {
		if cmd.Kind != kind {
			continue
		}
		// 전환 명령의 내용(agent.SwitchPayload)은 필드 이름 그대로, 나머지는 app_name이다.
		var named struct {
			AppName string
			Snake   string `json:"app_name"`
		}
		_ = json.Unmarshal(cmd.Payload, &named)
		if named.AppName == appName || named.Snake == appName {
			out = append(out, cmd)
		}
	}
	return out
}

type starveMode int

const (
	starveNone starveMode = iota
	starveUnknown
	starveZero
)

const fakeProxy = "proxy-1"
const fakeBranchHead = "d24f242ec0d613aa3280ba080e609e7941dba144"

func (a *fakeAgent) setCapacity(c *queue.Capacity, staleFree bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.capacity = c
	a.staleFree = staleFree
}

func (a *fakeAgent) loop(ctx context.Context, t *testing.T) {
	for ctx.Err() == nil {
		if err := a.pollAndHandle(ctx, t); err != nil {
			if ctx.Err() == nil {
				t.Errorf("poll: %v", err)
			}
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// pollAndHandle은 한 번 폴링해 받은 명령을 처리하기 시작한다. 돌아오면 이 폴링의 자리 알림이 서버에 적혀 있다.
func (a *fakeAgent) pollAndHandle(ctx context.Context, t *testing.T) error {
	cmds, err := a.pollOnce(ctx)
	if err != nil {
		return err
	}
	for _, cmd := range cmds {
		a.mu.Lock()
		a.running[cmd.ID] = true
		a.mu.Unlock()
		go a.handle(ctx, t, cmd)
	}
	return nil
}

func (a *fakeAgent) pollOnce(ctx context.Context) ([]queue.Command, error) {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	a.mu.Lock()
	ids := make([]string, 0, len(a.running))
	for id := range a.running {
		ids = append(ids, id)
	}
	capacity, staleFree, starve := a.capacity, a.staleFree, a.starve
	a.mu.Unlock()
	if starve == starveUnknown {
		// 정리 명령이 무효가 되면(배포 뒤 정리를 포기한 것) 다음 배포의 점검 명령을 가져가도록 되돌린다.
		var voided bool
		if err := a.st.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM commands WHERE kind = 'prune' AND status = 'void')`).Scan(&voided); err != nil {
			return nil, err
		}
		if voided {
			starve = starveNone
		}
	}
	switch starve {
	case starveUnknown:
		// 자리를 알리지 않은 직전 폴링 뒤 정리 명령을 가져가지 않는다.
		return nil, nil
	case starveZero:
		capacity, staleFree = &queue.Capacity{}, false
	}
	cmds, err := a.q.Poll(ctx, a.machine, "fake-agent", ids, capacity)
	if err == nil && staleFree {
		_, err = a.st.Pool().Exec(ctx, `UPDATE machines SET free_commands = NULL, free_builds = NULL WHERE id = $1`, a.machine)
	}
	a.mu.Lock()
	drop := a.dropResponse
	a.mu.Unlock()
	if drop != nil && slices.ContainsFunc(cmds, drop) {
		return nil, err
	}
	return cmds, err
}

// starveNow는 이 시점부터 자리 알림을 mode로 고정한다. 그 값이 서버에 적힌 뒤에 돌아온다.
func (a *fakeAgent) starveNow(ctx context.Context, mode starveMode) error {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	a.mu.Lock()
	a.starve = mode
	a.mu.Unlock()
	if mode == starveZero {
		_, err := a.q.Poll(ctx, a.machine, "fake-agent", nil, &queue.Capacity{})
		return err
	}
	return nil
}

func (a *fakeAgent) handle(ctx context.Context, t *testing.T, cmd queue.Command) {
	a.mu.Lock()
	a.seen = append(a.seen, cmd)
	beforeGrant := a.beforeGrant
	drainTimeout := a.drainTimeout
	a.mu.Unlock()
	if beforeGrant != nil {
		beforeGrant(cmd)
	}
	defer func() {
		a.mu.Lock()
		delete(a.running, cmd.ID)
		a.mu.Unlock()
	}()
	if cmd.Kind.NeedsGrant() {
		info, _ := json.Marshal(agent.SwitchGrantInfo{ProxyInstance: fakeProxy, DrainTimeout: drainTimeout})
		granted, err := a.q.Grant(ctx, a.machine, cmd.ID, "fake-agent", "", info)
		if err != nil || !granted {
			return
		}
	}
	var result any = struct{}{}
	outcome, reason := queue.OutcomeOK, ""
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
		built := agent.BuildResult{}
		if req.CommitSHA == "" && req.AppName != "legacy" {
			built.CommitSHA = fakeBranchHead
		}
		if req.AppName == "unbuildable" {
			outcome, reason = queue.OutcomeFailed, "docker build failed"
		} else {
			built.Image = "sha256:" + cmd.ID
			a.mu.Lock()
			a.images[req.AppID] = append(a.images[req.AppID], built.Image)
			a.mu.Unlock()
		}
		result = built
	case queue.CommandSwitch, queue.CommandRegister:
		var req agent.SwitchPayload
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		if a.loseSwitch {
			a.mu.Unlock()
			outcome, reason = queue.OutcomeUnknown, "switch call was not seen to finish"
			break
		}
		a.targets[req.AppName] = req.Container
		if a.loseSwitchResult && cmd.Kind == queue.CommandSwitch {
			a.mu.Unlock()
			outcome, reason = queue.OutcomeUnknown, "switch result lost"
			break
		}
		mode := a.starveOnSwitch
		a.mu.Unlock()
		if cmd.Kind == queue.CommandSwitch && mode != starveNone {
			if err := a.starveNow(ctx, mode); err != nil && ctx.Err() == nil {
				t.Errorf("starve: %v", err)
			}
		}
		result = agent.SwitchResult{Call: deploy.CallSucceeded, ProxyInstance: fakeProxy, CallProxy: fakeProxy,
			TargetKnown: true, Target: req.Container}
	case queue.CommandObserve:
		var req agent.ObservePayload
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		fails := a.observeFails || a.failNextObserve
		a.failNextObserve = false
		a.mu.Unlock()
		if fails {
			if _, err := a.q.FinishCommand(ctx, a.machine, cmd.ID, "fake-agent", queue.OutcomeFailed, "proxy could not be observed", nil); err != nil && ctx.Err() == nil {
				t.Errorf("finish observe: %v", err)
			}
			return
		}
		a.mu.Lock()
		target := a.targets[req.AppName]
		state, known := a.containers[req.InspectContainer]
		targetKnown := !a.targetUnknown
		a.mu.Unlock()
		if !targetKnown {
			target = ""
		}
		res := agent.ObserveResult{SwitchResult: agent.SwitchResult{ProxyInstance: fakeProxy, TargetKnown: targetKnown, Target: target}}
		if req.InspectContainer != "" && known {
			res.Container = &agent.ContainerStatus{State: state}
		}
		result = res
	case queue.CommandRestart:
		var req agent.RestartPayload
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		hook, unknown := a.restart, a.restartUnknown
		a.mu.Unlock()
		if unknown {
			if _, err := a.q.FinishCommand(ctx, a.machine, cmd.ID, "fake-agent", queue.OutcomeUnknown, "docker start did not answer", nil); err != nil && ctx.Err() == nil {
				t.Errorf("finish restart: %v", err)
			}
			return
		}
		res, ok := agent.RestartResult{Started: true, State: agent.ContainerRunning}, true
		if hook != nil {
			res, ok = hook(req.Container)
		} else {
			a.mu.Lock()
			a.containers[req.Container] = agent.ContainerRunning
			a.mu.Unlock()
		}
		if !ok {
			if _, err := a.q.FinishCommand(ctx, a.machine, cmd.ID, "fake-agent", queue.OutcomeFailed, "docker refused", nil); err != nil && ctx.Err() == nil {
				t.Errorf("finish restart: %v", err)
			}
			return
		}
		result = res
	case queue.CommandSweep:
		var req agent.SweepPayload
		json.Unmarshal(cmd.Payload, &req)
		result = agent.SweepResult{Removed: req.Remove, Absent: []string{}}
	case queue.CommandPrune:
		var req agent.PrunePayload
		json.Unmarshal(cmd.Payload, &req)
		res := agent.PruneResult{Removed: []string{}, InUse: []string{}}
		a.mu.Lock()
		if a.pruneFails {
			outcome, reason = queue.OutcomeFailed, "docker refused"
			a.mu.Unlock()
			break
		}
		a.images[req.AppID] = slices.DeleteFunc(a.images[req.AppID], func(id string) bool {
			if slices.Contains(req.Keep, id) {
				return false
			}
			res.Removed = append(res.Removed, id)
			return true
		})
		a.mu.Unlock()
		result = res
	}
	raw, _ := json.Marshal(result)
	if _, err := a.q.FinishCommand(ctx, a.machine, cmd.ID, "fake-agent", outcome, reason, raw); err != nil && ctx.Err() == nil {
		t.Errorf("finish %s: %v", cmd.Kind, err)
	}
}

type runnerFixture struct {
	clock         *storetest.Clock
	checkInterval time.Duration
	t             *testing.T
	st            *store.Store
	dsn           string
	agent         *fakeAgent
	n             atomic.Int64
	stop          context.CancelFunc
	done          <-chan struct{}
}

// startRunner는 실제 DB와 Runner, 시험용 에이전트를 띄운다. configure로 Runner 값을 바꾼다.
func startRunner(t *testing.T, configure func(*Runner)) *runnerFixture {
	return setupRunner(t, false, configure)
}

func startTimedRunner(t *testing.T, configure func(*Runner)) *runnerFixture {
	return setupRunner(t, true, configure)
}

func setupRunner(t *testing.T, timed bool, configure func(*Runner)) *runnerFixture {
	st, dsn := storetest.New(t)
	var clock *storetest.Clock
	if timed {
		clock = storetest.Freeze(st)
	}
	ctx, cancel := context.WithCancel(context.Background())
	q := queue.New(st, "server-1")
	var machine int64
	if err := st.Pool().QueryRow(ctx, `SELECT id FROM machines WHERE name = 'default'`).Scan(&machine); err != nil {
		t.Fatal(err)
	}
	fa := newFakeAgent(q, st, machine)
	r := &Runner{RestartEnabled: true, Queue: q, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond,
		CheckInterval: 300 * time.Millisecond, Grace: 2 * time.Second}
	// 에이전트와 Runner가 함께 쓰는 Queue의 값도 바꿀 수 있으므로 둘을 띄우기 전에 고친다.
	configure(r)
	agentDone := make(chan struct{})
	go func() { defer close(agentDone); fa.loop(ctx, t) }()
	f := &runnerFixture{t: t, st: st, dsn: dsn, agent: fa, clock: clock, checkInterval: r.CheckInterval}
	f.stop, f.done = f.startServer(r)
	t.Cleanup(func() {
		fa.mu.Lock()
		for name, gate := range fa.hold {
			close(gate)
			delete(fa.hold, name)
		}
		fa.mu.Unlock()
		f.stop()
		cancel()
		<-f.done
		<-agentDone
	})
	return f
}

func newFakeAgent(q *queue.Queue, st *store.Store, machine int64) *fakeAgent {
	return &fakeAgent{q: q, st: st, machine: machine, running: map[string]bool{}, targets: map[string]string{},
		hold: map[string]chan struct{}{}, images: map[int64][]string{}, containers: map[string]string{}}
}

// startAgent는 name이라는 머신을 새로 등록하고 그 머신의 시험용 에이전트를 띄운다. 시험이 끝나면 멈춘다.
func (f *runnerFixture) startAgent(name string) *fakeAgent {
	f.t.Helper()
	token, err := f.st.IssueMachineToken(context.Background(), name)
	if err != nil {
		f.t.Fatal(err)
	}
	machine, err := f.st.MachineByToken(context.Background(), token)
	if err != nil {
		f.t.Fatal(err)
	}
	fa := newFakeAgent(f.agent.q, f.st, machine)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); fa.loop(ctx, f.t) }()
	f.t.Cleanup(func() { cancel(); <-done })
	return fa
}

// appOn은 앱을 만들어 agent의 머신에 둔다. 앱을 머신에 배치하는 store API가 아직 없어 열을 직접 바꾼다.
func (f *runnerFixture) appOn(name string, agent *fakeAgent) store.App {
	f.t.Helper()
	app := f.app(name)
	if _, err := f.st.Pool().Exec(context.Background(), `UPDATE apps SET machine_id = $2 WHERE id = $1`, app.ID, agent.machine); err != nil {
		f.t.Fatal(err)
	}
	return app
}

// startServer는 에이전트와 별도로 Runner에 종료 신호를 보낼 수 있게 띄운다.
func (f *runnerFixture) startServer(r *Runner) (context.CancelFunc, <-chan struct{}) {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	return stop, done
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

func TestRunnerSwitchAndRegisterUseAppDomain(t *testing.T) {
	for _, c := range []struct{ domain, want string }{
		{"", "blog.localhost"},
		{"mainship.site", "blog.mainship.site"},
	} {
		t.Run(c.want, func(t *testing.T) {
			f := startRunner(t, func(r *Runner) { r.AppDomain = c.domain })
			app := f.app("blog")
			id := f.push(app)
			f.eventually("the deployment to succeed", func() bool { return f.status(id) == "succeeded" })

			// 프록시에서 앱의 대상만 잃게 해 주기 점검이 재등록하도록 한다.
			f.agent.set(func(fa *fakeAgent) { delete(fa.targets, app.Name) })
			f.eventually("the serving version to be registered again", func() bool {
				return len(f.agent.commandsOf(queue.CommandRegister, app.Name)) > 0
			})

			for _, kind := range []queue.CommandKind{queue.CommandSwitch, queue.CommandRegister} {
				cmds := f.agent.commandsOf(kind, app.Name)
				if len(cmds) != 1 {
					t.Fatalf("%s commands = %d, want 1", kind, len(cmds))
				}
				var req agent.SwitchPayload
				if err := json.Unmarshal(cmds[0].Payload, &req); err != nil {
					t.Fatal(err)
				}
				if req.Host != c.want {
					t.Errorf("%s host = %q, want %q", kind, req.Host, c.want)
				}
			}
		})
	}
}

func TestRunnerDeployLatestRecordsCommit(t *testing.T) {
	f := startRunner(t, func(*Runner) {})
	app := f.app("blog")
	id, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("deploy latest to succeed", func() bool { return f.status(id) == "succeeded" })
	if !f.query(`SELECT commit_sha = $2 AND image IS NOT NULL FROM deployments WHERE id = $1`, id, fakeBranchHead) {
		t.Fatal("deploy latest did not record the built commit and image")
	}
}

func TestRunnerDeployLatestRecordsCommitOnBuildFailure(t *testing.T) {
	f := startRunner(t, func(*Runner) {})
	app := f.app("unbuildable")
	id, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("deploy latest to fail", func() bool { return f.status(id) == "failed" })
	if !f.query(`SELECT failure_stage = 'build' AND commit_sha = $2 AND image IS NULL FROM deployments WHERE id = $1`, id, fakeBranchHead) {
		t.Fatal("deploy latest did not record the resolved commit on build failure")
	}
}

func TestRunnerDeployLatestRejectsBuildResultWithoutCommit(t *testing.T) {
	f := startRunner(t, func(*Runner) {})
	app := f.app("legacy")
	id, _, err := f.agent.q.RequestDeployLatest(t.Context(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("deploy latest to fail", func() bool { return f.status(id) == "failed" })
	if !f.query(`SELECT failure_stage = 'build' AND commit_sha = '' FROM deployments WHERE id = $1`, id) {
		t.Fatal("deploy latest without a commit did not fail in the build stage")
	}
	if f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind IN ('start', 'switch'))`, id) {
		t.Fatal("deploy latest started or switched a container without a commit")
	}
}

func TestRunnerPrunesWhileDeploymentsKeepQueuing(t *testing.T) {
	const retain = 2
	f := startRunner(t, func(r *Runner) {
		r.ImageRetain = retain
		r.CheckInterval = time.Hour
		r.MaxDeployments = 1
		r.MaxMaintenance = 1
	})
	app := f.app("blog")
	gate := make(chan struct{}, 1)
	f.agent.set(func(fa *fakeAgent) { fa.hold[app.Name] = gate })

	waitForBuild := func(id int64) {
		f.eventually("build is waiting at the gate", func() bool {
			return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind = 'build' AND status = 'started')`, id)
		})
	}
	current := f.push(app)
	waitForBuild(current)
	for i := 0; i < 5; i++ {
		// 매번 다음 배포가 대기 중인 상태에서 현재 빌드를 끝낸다.
		next := f.push(app)
		gate <- struct{}{}
		waitForBuild(next)
		if got := f.status(current); got != "succeeded" {
			t.Fatalf("deployment %d = %s, want succeeded", current, got)
		}
		current = next
	}
	if !f.query(`
		SELECT count(*) = 5 FROM commands
		WHERE app_id = $1 AND kind = 'prune' AND deployment_id IS NULL AND outcome = 'ok' AND delivered_at IS NOT NULL`, app.ID) {
		t.Fatal("want a delivered and completed prune after each finished deployment")
	}
	f.agent.mu.Lock()
	count := len(f.agent.images[app.ID])
	f.agent.mu.Unlock()
	if count != retain+1 {
		t.Fatalf("agent has %d images, want %d while deployments keep queuing", count, retain+1)
	}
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
	f.agent.set(func(fa *fakeAgent) { fa.hold["a"] = gate })
	aID := f.push(a)
	f.eventually("the build of a is running", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind = 'build' AND status IN ('delivered', 'started'))`, aID)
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
	// B의 배포를 접수한 뒤에 시작한 B의 점검 차례가 끝까지 갔다: 그 차례의 조회가 끝났고, 그 뒤에 차례를 놓으며
	// 다음 점검 기한을 그 조회보다 뒤로 적었다. 점검 차례는 점검 기한이 지난 뒤에만 잡히므로 이 조건은 그 차례의 해제다.
	f.eventually("a check turn of b that began after its deployment was accepted has finished", func() bool {
		return f.query(`
			SELECT EXISTS (
				SELECT 1 FROM commands c JOIN apps a ON a.id = c.app_id
				WHERE c.app_id = $1 AND c.kind = 'observe' AND c.deployment_id IS NULL AND c.status = 'finished'
				  AND c.created_at > (SELECT created_at FROM deployments WHERE id = $2)
				  AND a.next_check_at > c.created_at)`, b.ID, bID)
	})
	f.eventually("c is checked while a is deploying", checked(c))
	time.Sleep(time.Second)
	if got := f.status(aID); got != "running" {
		t.Fatalf("the deployment of a is %s, want running", got)
	}
	// 게이트를 열기 직전까지 B는 시작하지 않았다.
	if got := f.status(bID); got != "queued" {
		t.Fatalf("the deployment of b is %s while a is deploying with a limit of 1, want queued", got)
	}
	close(gate)
	f.agent.set(func(fa *fakeAgent) { delete(fa.hold, "a") })
	f.eventually("a finishes", func() bool { return f.status(aID) == "succeeded" })
	f.eventually("b starts and finishes after a", func() bool { return f.status(bID) == "succeeded" })
}

// 남은 자리가 없다고 알린 머신의 앱은 차례를 잡지 않는다. 자리가 생기면 다시 점검한다.
// 점검 자리가 하나뿐이라, 차례를 잡았다면 전달되지 않는 명령을 기다리며 자리를 쥐어 다른 머신의 앱도 점검하지 못한다.
func TestRunnerSkipsMachineWithoutFreeSlots(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) {
		r.CheckInterval = 3 * time.Second // 두 앱의 기한을 넘겨도 양쪽 에이전트는 연결돼 있다
		r.MaxMaintenance = 1
		r.deliverWithin = time.Minute
	})
	other := f.startAgent("other")
	// ID 순서와 반대로 c의 점검 기한이 먼저 오게 한다.
	control := f.appOn("control", other)
	c := f.app("c")
	f.serving(c)
	f.waitReleased(c)
	f.clock.Advance(time.Second)
	f.serving(control)
	f.waitReleased(control)
	checksOfC := len(f.agent.commandsOf(queue.CommandObserve, c.Name))
	checksOfControl := len(other.commandsOf(queue.CommandObserve, control.Name))
	ctx := t.Context()
	f.agent.setCapacity(&queue.Capacity{}, false)
	if err := f.agent.pollAndHandle(ctx, t); err != nil { // 자리가 없다는 알림이 서버에 닿았다
		t.Fatal(err)
	}
	f.clock.Advance(f.checkInterval)
	f.eventually("the app on the other machine is checked", func() bool {
		return len(other.commandsOf(queue.CommandObserve, control.Name)) > checksOfControl
	})
	if n := len(f.agent.commandsOf(queue.CommandObserve, c.Name)); n != checksOfC {
		t.Fatalf("the agent without free slots took %d check commands", n-checksOfC)
	}
	f.agent.setCapacity(nil, false)
	f.eventually("c is checked once its machine has free slots", func() bool {
		return len(f.agent.commandsOf(queue.CommandObserve, c.Name)) > checksOfC
	})
}

// 남은 자리를 알린 뒤 차례를 잡기 전에 자리가 찼거나 보고가 늦어, 에이전트가 점검 명령을 가져가지 않으면 기한 뒤 그 명령을
// 무효로 하고 차례를 재시도 간격과 대기 사유와 함께 놓는다(유지보수 자리를 쥐고 있지 않는다).
func TestRunnerReleasesTurnWhenMaintenanceCommandIsNotTaken(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.deliverWithin = 300 * time.Millisecond; r.CheckInterval = 200 * time.Millisecond })
	c := f.app("c")
	id := f.push(c)
	f.eventually("the deployment and its prune finish", func() bool {
		return f.query(`
			SELECT d.status = 'succeeded' AND COALESCE(a.pruned_at >= d.finished_at, false)
			FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.id = $1`, id)
	})
	f.agent.setCapacity(&queue.Capacity{}, true)
	f.eventually("an undelivered check command is voided and the turn is released", func() bool {
		return f.query(`
			SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'observe' AND status = 'void' AND delivered_at IS NULL)
			   AND (SELECT turn_holder IS NULL AND retry_after > now() AND wait_reason = $2 FROM apps WHERE id = $1)`,
			c.ID, undeliveredReason)
	})
}

// 배포 뒤 정리 명령이 전달되지 않아도(남은 자리를 알리지 않아 명령은 만들어지지만 에이전트가 가져가지 않는다) 그 앱의
// 다음 대기 배포는 재시도 간격 없이 곧바로 시작한다.
func TestRunnerStartsNextDeploymentWhenPostDeploymentPruneIsNotTaken(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.deliverWithin = 300 * time.Millisecond; r.CheckInterval = time.Hour })
	app := f.app("blog")
	gate := make(chan struct{}, 1)
	f.agent.set(func(fa *fakeAgent) {
		fa.hold[app.Name] = gate
		fa.starveOnSwitch = starveUnknown
	})
	first := f.push(app)
	f.eventually("the first build is waiting at the gate", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind = 'build' AND status = 'started')`, first)
	})
	next := f.push(app)
	gate <- struct{}{}
	f.eventually("the post-deployment prune is created and voided as undelivered", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'prune' AND status = 'void' AND delivered_at IS NULL)`, app.ID)
	})
	// 재시도 간격(30초)이 걸렸다면 시험 제한 시간(15초) 안에 시작하지 못한다.
	f.eventually("the next deployment starts without a retry delay", func() bool {
		return f.status(first) == "succeeded" && f.status(next) == "running"
	})
}

// 머신이 남은 자리 0을 계속 알리는 동안 배포가 끝나면 정리 명령을 만들지 않고, 차례를 재시도 간격 없이 놓는다.
// 자리가 나면 다음 대기 배포가 곧 시작한다.
func TestRunnerSkipsPostDeploymentPruneWhileMachineReportsNoFreeSlots(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.deliverWithin = 300 * time.Millisecond; r.CheckInterval = time.Hour })
	app := f.app("blog")
	gate := make(chan struct{}, 1)
	f.agent.set(func(fa *fakeAgent) {
		fa.hold[app.Name] = gate
		fa.starveOnSwitch = starveZero
	})
	first := f.push(app)
	f.eventually("the first build is waiting at the gate", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind = 'build' AND status = 'started')`, first)
	})
	next := f.push(app)
	gate <- struct{}{}
	f.eventually("the first deployment finishes and the turn is released without a retry delay", func() bool {
		return f.status(first) == "succeeded" &&
			f.query(`SELECT turn_holder IS NULL AND retry_after IS NULL FROM apps WHERE id = $1`, app.ID)
	})
	if f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'prune')`, app.ID) {
		t.Fatal("a prune command was created while the machine reported no free slots")
	}
	if got := f.status(next); got != "queued" {
		t.Fatalf("the next deployment is %s while the machine has no free slots, want queued", got)
	}
	f.agent.set(func(fa *fakeAgent) {
		fa.starve = starveNone
		delete(fa.hold, app.Name)
	})
	f.agent.setCapacity(nil, false)
	f.eventually("the next deployment starts once slots are free", func() bool { return f.status(next) == "succeeded" })
}

// 빌드·실행·전환 명령을 넘긴 폴링의 응답이 한 번씩 유실돼도 다음 폴링에서 같은 명령을 받아 배포가 성공한다.
func TestRunnerDeploysDespiteLostPollResponses(t *testing.T) {
	f := startRunner(t, func(*Runner) {})
	var mu sync.Mutex
	dropped := map[queue.CommandKind]string{}
	f.agent.mu.Lock()
	f.agent.dropResponse = func(cmd queue.Command) bool {
		mu.Lock()
		defer mu.Unlock()
		if _, done := dropped[cmd.Kind]; done {
			return false
		}
		switch cmd.Kind {
		case queue.CommandBuild, queue.CommandStart, queue.CommandSwitch:
			dropped[cmd.Kind] = cmd.ID
			return true
		}
		return false
	}
	f.agent.mu.Unlock()

	id := f.push(f.app("blog"))
	f.eventually("the deployment finishes", func() bool {
		status := f.status(id)
		return status != string(store.StatusQueued) && status != string(store.StatusRunning)
	})
	if got := f.status(id); got != string(store.StatusSucceeded) {
		t.Fatalf("status = %s, want succeeded", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, kind := range []queue.CommandKind{queue.CommandBuild, queue.CommandStart, queue.CommandSwitch} {
		got := f.agent.commandsOf(kind, "blog")
		if len(got) != 1 || got[0].ID != dropped[kind] {
			t.Errorf("%s commands executed = %+v, want only the dropped command %q once", kind, got, dropped[kind])
		}
	}
}

// 결과를 잃었지만 새 대상이 확인된 전환은 드레인 시간과 여유가 지난 뒤 이전 컨테이너를 지운다.
func TestRunnerWaitsForDrainAfterLostSwitchResult(t *testing.T) {
	const drain = 17 * time.Second
	f := startTimedRunner(t, func(r *Runner) {})
	app := f.app("blog")
	old := f.serving(app)
	f.waitReleased(app)
	f.agent.set(func(a *fakeAgent) { a.loseSwitchResult = true; a.drainTimeout = drain })
	f.serving(app)
	f.waitReleased(app)
	f.stop()
	<-f.done
	removed := func() bool {
		for _, cmd := range f.agent.commandsOf(queue.CommandRemove, app.Name) {
			if payloadOf[agent.RemovePayload](t, cmd).Container == old {
				return true
			}
		}
		for _, cmd := range f.agent.commandsOf(queue.CommandSweep, app.Name) {
			if slices.Contains(payloadOf[agent.SweepPayload](t, cmd).Remove, old) {
				return true
			}
		}
		return false
	}
	f.clock.Advance(drain + deploy.SwitchMargin - time.Microsecond)
	if err := f.agent.pollAndHandle(t.Context(), t); err != nil {
		t.Fatal(err)
	}
	q := queue.New(f.st, "server-2")
	if turn, err := q.ClaimTurn(t.Context(), queue.ClaimFilter{Maintenance: true}); err != nil || turn != nil || removed() {
		t.Fatalf("cleanup before drain finished: turn=%+v, err=%v", turn, err)
	}
	f.clock.Advance(time.Microsecond)
	f.stop, f.done = f.startServer(&Runner{Queue: q, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond})
	f.eventually("the old container is removed after draining", removed)
}
