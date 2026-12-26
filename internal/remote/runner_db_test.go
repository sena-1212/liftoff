package remote

import (
	"cmp"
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

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// fakeAgent는 시험용 에이전트다. 명령을 Poll로 가져가 허락이 필요하면 Grant를 받고 바로 성공으로 답한다.
// 프록시의 대상은 앱마다 기억해 전환과 조회에 쓴다. hold가 닫히지 않은 앱의 빌드는 끝내지 않고 실행 중으로 알린다.
type fakeAgent struct {
	removeCall                            deploy.CallState
	retireFails, startFails, imageMissing bool
	afterGrant                            func(queue.Command)
	q                                     *queue.Queue
	machine                               int64
	// restarts는 에이전트가 다시 시작한 횟수다. 시작할 때마다 인스턴스가 바뀐다.
	restarts atomic.Int64

	mu       sync.Mutex
	running  map[string]bool
	targets  map[string]string        // 앱 이름 → 프록시의 대상 컨테이너
	hold     map[string]chan struct{} // 앱 이름 → 닫히면 그 앱의 빌드를 끝낸다
	images   map[int64][]string       // 앱 ID → 빌드했고 아직 정리하지 않은 이미지
	capacity *queue.Capacity
	// pollMu는 폴링과 자리 알림 바꾸기를 직렬로 만든다. 전환을 끝내기 전에 알림을 바꿔 두면 그 뒤 폴링이 옛 값으로 덮어쓰지 않는다.
	pollMu sync.Mutex
	// starve는 첫 전환 명령을 끝내기 전에 정해져, 그 뒤 배포 뒤 정리 판단에 보이는 자리 알림을 고정한다.
	// starveUnknown: 폴링을 멈춘다. 서버에는 남은 자리를 모르는(NULL) 에이전트로 남아, 명령이 만들어지지만 전달되지 않는다.
	// starveZero: 남은 자리 0을 계속 알린다. 서버는 정리 명령을 만들지 않는다.
	starve starveMode
	// starveOnSwitch가 있으면 첫 전환 명령을 끝내기 전에 starve로 바꾼다. 배포가 끝나는 때와 맞추려는 것이다.
	starveOnSwitch starveMode
	// containers는 컨테이너 이름 → 상태다. 여기 없는 컨테이너는 옛 에이전트처럼 상태를 알리지 않는다.
	containers map[string]string
	// targetUnknown이 참이면 조회는 되지만 프록시의 대상을 읽지 못했다고 답한다.
	targetUnknown bool
	// restart가 있으면 restart 명령의 결과를 정한다(ok가 false면 실패로 답한다). 없으면 시작해 running이 된다.
	restart func(container string) (result protocol.RestartResult, ok bool)
	// restartUnknown이 참이면 restart를 허락받은 뒤 결과를 unknown으로 알린다(Docker 시작이 답하지 않은 것).
	restartUnknown bool
	// loseSwitch가 참이면 전환을 허락받은 뒤 대상을 바꾸지 않고 결과를 unknown으로 알린다(전환 호출을 잃은 것).
	loseSwitch bool
	unhealthy  bool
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
	// answered는 결과를 알린 명령을 알리기 직전에 순서대로 모은다. Outcome은 알린 결과다.
	answered []queue.Command
	// gated는 hold에 걸려 기다리기 시작한 빌드의 배포 ID다.
	gated []int64
	// refused는 허락을 요청했지만 받지 못한 명령이다.
	refused []queue.Command
	// buildFailure가 있으면 빌드마다 불러, nil이 아닌 실패를 실제 에이전트처럼 코드·세부값과 함께 실패로 답한다.
	buildFailure  func(req deploy.BuildRequest) *deploy.Failure
	buildPackages map[string]string // 빌드 결과에 담을 언어 버전. nil이면 이 값을 모르는 이전 에이전트와 같다.
	// buildTiming이 있으면 빌드 결과에 그 실행 시각을 담는다(빌드 시간 세기).
	buildTiming func() *deploy.BuildTiming
	// startFailure가 있으면 컨테이너 시작을 그 실패로 답한다(실제 에이전트처럼 코드만 결과에 담는다).
	startFailure *deploy.Failure
	// proxyRejects가 있으면 프록시가 전환을 그 문구로 거절했다고 답한다. 설정 충돌처럼 다시 해도 같은 오류다.
	proxyRejects string
	// loseBuild가 참이면 다음에 끝나는 빌드 하나의 결과를 unknown으로 알린다.
	loseBuild bool
	// poll이 있으면 큐를 직접 부르는 대신 이것으로 묻는다(붙잡히는 폴링).
	poll func(ctx context.Context, instance string, running []string, capacity *queue.Capacity) ([]queue.Command, error)
	// host가 있으면 실제 머신처럼 컨테이너와 프록시 호출을 기억한다(fakeHost).
	host *fakeHost
}

func (a *fakeAgent) instance() string {
	if n := a.restarts.Load(); n > 0 {
		return fmt.Sprintf("fake-agent-%d", n)
	}
	return "fake-agent"
}

// restartNow는 하던 명령을 모두 잃고 새 인스턴스로 다시 시작한 것으로 만든다.
func (a *fakeAgent) restartNow() {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.restarts.Add(1)
	a.running, a.hold = map[string]bool{}, map[string]chan struct{}{}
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
		if cmd.Kind == kind && commandApp(cmd) == appName {
			out = append(out, cmd)
		}
	}
	return out
}

// commandApp은 명령의 내용에 적힌 앱 이름이다.
func commandApp(cmd queue.Command) string {
	// 빌드·실행·전환 명령의 내용은 필드 이름 그대로, 나머지는 app_name이다.
	var named struct {
		AppName string
		Snake   string `json:"app_name"`
	}
	_ = json.Unmarshal(cmd.Payload, &named)
	return cmp.Or(named.AppName, named.Snake)
}

// answeredOf는 앱의 kind 명령 가운데 outcome으로 결과를 알린 것이다. outcome이 비어 있으면 결과를 가리지 않는다.
func (a *fakeAgent) answeredOf(kind queue.CommandKind, appName, outcome string) []queue.Command {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []queue.Command
	for _, cmd := range a.answered {
		if cmd.Kind == kind && commandApp(cmd) == appName && (outcome == "" || cmd.Outcome == outcome) {
			out = append(out, cmd)
		}
	}
	return out
}

// building은 그 배포의 빌드가 hold에 걸려 기다리고 있는지(기다린 적이 있는지)다.
func (a *fakeAgent) building(deploymentID int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.gated, deploymentID)
}

// finish는 명령의 결과를 알리고 answered에 남긴다.
func (a *fakeAgent) finish(ctx context.Context, t *testing.T, cmd queue.Command, outcome, reason string, result json.RawMessage) {
	cmd.Outcome = outcome
	a.mu.Lock()
	a.answered = append(a.answered, cmd)
	a.mu.Unlock()
	if _, err := a.q.FinishCommand(ctx, a.machine, cmd.ID, a.instance(), outcome, reason, result); err != nil && ctx.Err() == nil {
		t.Errorf("finish %s: %v", cmd.Kind, err)
	}
}

type starveMode int

const (
	starveNone starveMode = iota
	starveUnknown
	starveZero
)

const fakeProxy = "proxy-1"
const fakeBranchHead = "d24f242ec0d613aa3280ba080e609e7941dba144"

func (a *fakeAgent) setCapacity(c *queue.Capacity) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.capacity = c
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
	capacity, starve, poll := a.capacity, a.starve, a.poll
	a.mu.Unlock()
	switch starve {
	case starveUnknown:
		return nil, nil
	case starveZero:
		capacity = &queue.Capacity{}
	}
	if poll == nil {
		poll = func(ctx context.Context, instance string, running []string, capacity *queue.Capacity) ([]queue.Command, error) {
			return a.q.Poll(ctx, a.machine, instance, running, capacity)
		}
	}
	cmds, err := poll(ctx, a.instance(), ids, capacity)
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
		_, err := a.q.Poll(ctx, a.machine, a.instance(), nil, &queue.Capacity{})
		return err
	}
	return nil
}

func (a *fakeAgent) handle(ctx context.Context, t *testing.T, cmd queue.Command) {
	a.mu.Lock()
	a.seen = append(a.seen, cmd)
	beforeGrant := a.beforeGrant
	drainTimeout := a.drainTimeout
	host, instance := a.host, a.instance()
	a.mu.Unlock()
	if beforeGrant != nil {
		beforeGrant(cmd)
	}
	if host != nil {
		defer func() {
			a.mu.Lock()
			delete(a.running, cmd.ID)
			a.mu.Unlock()
		}()
		host.handle(ctx, t, a, cmd, instance)
		return
	}
	defer func() {
		a.mu.Lock()
		delete(a.running, cmd.ID)
		a.mu.Unlock()
	}()
	if cmd.Kind.NeedsGrant() {
		info, _ := json.Marshal(protocol.SwitchGrantInfo{ProxyInstance: fakeProxy, DrainTimeout: drainTimeout})
		handle := ""
		a.mu.Lock()
		if cmd.Kind == queue.CommandRetire {
			// 실제 에이전트처럼 지우는 retire는 늘 경로 삭제 exec의 핸들과 함께 허락받는다.
			var p protocol.RetirePayload
			json.Unmarshal(cmd.Payload, &p)
			if !p.DryRun {
				handle = "remove-handle"
			}
		}
		a.mu.Unlock()
		granted, err := a.q.Grant(ctx, a.machine, cmd.ID, a.instance(), handle, info)
		if err != nil || !granted {
			a.mu.Lock()
			a.refused = append(a.refused, cmd)
			a.mu.Unlock()
			return
		}
	}
	a.mu.Lock()
	hook := a.afterGrant
	a.mu.Unlock()
	if hook != nil {
		hook(cmd)
	}
	var result any = struct{}{}
	outcome, reason := queue.OutcomeOK, ""
	switch cmd.Kind {
	case queue.CommandStart:
		a.mu.Lock()
		if a.startFails || a.imageMissing {
			outcome, reason = queue.OutcomeFailed, "start failed"
			result = protocol.StartResult{ImageMissing: a.imageMissing}
		} else if f := a.startFailure; f != nil {
			outcome, reason = queue.OutcomeFailed, f.Reason
			result = protocol.StartResult{Code: f.Code}
		}
		a.mu.Unlock()
	case queue.CommandRetire:
		var p protocol.RetirePayload
		json.Unmarshal(cmd.Payload, &p)
		a.mu.Lock()
		if a.retireFails {
			outcome, reason = queue.OutcomeUnknown, "proxy unavailable"
		} else if !p.DryRun {
			delete(a.targets, p.AppName)
			if p.RemoveImages {
				delete(a.images, p.AppID)
			}
		}
		remaining := protocol.RetireResult{Images: a.images[p.AppID]}
		if target := a.targets[p.AppName]; target != "" {
			remaining.Targets = []string{target}
		}
		result = remaining
		a.mu.Unlock()
	case queue.CommandBuild:
		var req deploy.BuildRequest
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		gate := a.hold[req.AppName]
		a.mu.Unlock()
		if gate != nil {
			a.mu.Lock()
			a.gated = append(a.gated, req.DeploymentID)
			a.mu.Unlock()
			select {
			case <-gate:
			case <-ctx.Done():
				return
			}
		}
		built := protocol.BuildResult{}
		if req.CommitSHA == "" && req.AppName != "legacy" {
			built.CommitSHA = fakeBranchHead
		}
		a.mu.Lock()
		failWith, timing, lose := a.buildFailure, a.buildTiming, a.loseBuild
		a.loseBuild = false
		a.mu.Unlock()
		if timing != nil {
			built.Timing = timing()
		}
		var failure *deploy.Failure
		if failWith != nil {
			failure = failWith(req)
		}
		if failure != nil {
			outcome, reason = queue.OutcomeFailed, failure.Reason
			built.Code, built.Detail = failure.Code, failure.Detail
		} else if req.AppName == "unbuildable" {
			outcome, reason = queue.OutcomeFailed, "docker build failed"
		} else {
			built.Image = "sha256:" + cmd.ID
			a.mu.Lock()
			built.Packages = a.buildPackages
			a.images[req.AppID] = append(a.images[req.AppID], built.Image)
			a.mu.Unlock()
		}
		if lose {
			outcome, reason, built = queue.OutcomeUnknown, "the build result was lost", protocol.BuildResult{}
		}
		result = built
	case queue.CommandSwitch, queue.CommandRegister:
		var req protocol.SwitchPayload
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		if a.loseSwitch || a.unhealthy {
			a.mu.Unlock()
			outcome, reason = queue.OutcomeUnknown, "switch call was not seen to finish"
			break
		}
		if rejected := a.proxyRejects; rejected != "" && cmd.Kind == queue.CommandSwitch {
			target := a.targets[req.AppName]
			a.mu.Unlock()
			result = protocol.SwitchResult{Call: deploy.CallRejected, Reason: rejected, Code: deploy.Liftoff, ProxyInstance: fakeProxy, CallProxy: fakeProxy,
				TargetKnown: true, Target: target}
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
		result = protocol.SwitchResult{Call: deploy.CallSucceeded, ProxyInstance: fakeProxy, CallProxy: fakeProxy,
			TargetKnown: true, Target: req.Container}
	case queue.CommandObserve:
		var req protocol.ObservePayload
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		fails := a.observeFails || a.failNextObserve
		a.failNextObserve = false
		a.mu.Unlock()
		if fails {
			a.finish(ctx, t, cmd, queue.OutcomeFailed, "proxy could not be observed", nil)
			return
		}
		a.mu.Lock()
		target := a.targets[req.AppName]
		state, known := a.containers[req.InspectContainer]
		targetKnown := !a.targetUnknown
		unhealthy := a.unhealthy
		call := a.removeCall
		a.mu.Unlock()
		if !targetKnown {
			target = ""
		}
		res := protocol.ObserveResult{SwitchResult: protocol.SwitchResult{ProxyInstance: fakeProxy, TargetKnown: targetKnown, Target: target}}
		if unhealthy && req.CallID != "" {
			res.Call = deploy.CallRejected
			res.Code = deploy.HealthFailed
		}
		if req.Handle == "remove-handle" {
			// 정하지 않았으면 경로 삭제 exec가 결과 없이 끝난 것으로 답한다.
			res.Call = cmp.Or(call, deploy.CallLost)
		}
		if req.InspectContainer != "" && known {
			res.Container = &protocol.ContainerStatus{State: state}
		}
		result = res
	case queue.CommandRestart:
		var req protocol.RestartPayload
		json.Unmarshal(cmd.Payload, &req)
		a.mu.Lock()
		hook, unknown := a.restart, a.restartUnknown
		a.mu.Unlock()
		if unknown {
			a.finish(ctx, t, cmd, queue.OutcomeUnknown, "docker start did not answer", nil)
			return
		}
		res, ok := protocol.RestartResult{Started: true, State: protocol.ContainerRunning}, true
		if hook != nil {
			res, ok = hook(req.Container)
		} else {
			a.mu.Lock()
			a.containers[req.Container] = protocol.ContainerRunning
			a.mu.Unlock()
		}
		if !ok {
			a.finish(ctx, t, cmd, queue.OutcomeFailed, "docker refused", nil)
			return
		}
		result = res
	case queue.CommandSweep:
		var req protocol.SweepPayload
		json.Unmarshal(cmd.Payload, &req)
		result = protocol.SweepResult{Removed: req.Remove, Absent: []string{}}
	case queue.CommandPrune:
		var req protocol.PrunePayload
		json.Unmarshal(cmd.Payload, &req)
		res := protocol.PruneResult{Removed: []string{}, InUse: []string{}}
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
	a.finish(ctx, t, cmd, outcome, reason, raw)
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

	mu   sync.Mutex
	apps []store.App
	// turns는 가장 최근에 띄운 서버가 처리한 차례의 기록이다(Runner의 시험 훅이 알린다).
	turns *turnLog
}

// turnLog는 서버 하나가 처리 중인 차례 수(open)와 처리를 끝낸 차례 수(ended)를 앱 ID별로 센다.
type turnLog struct {
	mu          sync.Mutex
	open, ended map[int64]int
}

// started는 Runner의 시험 훅이다. 시계를 멈춘 시험은 차례가 놓인 뒤에 시계를 밀어야 하는데, 놓을 때는 명령이
// 나가지 않고 시계를 밀기 전에는 다음 명령도 오지 않아 에이전트 기록으로는 그때를 알 수 없다. 그 시험만 이것을 쓴다.
func (l *turnLog) started(turn queue.Turn) func() {
	l.mu.Lock()
	l.open[turn.AppID]++
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.open[turn.AppID]--
		l.ended[turn.AppID]++
	}
}

// idle은 가장 최근에 띄운 서버가 그 앱에서 처리 중인 차례가 없는지다.
func (f *runnerFixture) idle(app store.App) bool {
	f.mu.Lock()
	l := f.turns
	f.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.open[app.ID] == 0
}

// turnsEnded는 가장 최근에 띄운 서버가 그 앱에서 처리를 끝낸(놓은) 차례 수다.
func (f *runnerFixture) turnsEnded(app store.App) int {
	f.mu.Lock()
	l := f.turns
	f.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ended[app.ID]
}

// waitReleased는 그 앱에서 처리 중인 차례가 없을 때까지 기다린다. 시계를 멈춘 시험이 차례 안에서 일어난 일(명령, 배포 결과)을
// 본 뒤, 시계를 밀기 전에 부른다.
func (f *runnerFixture) waitReleased(app store.App) {
	f.t.Helper()
	f.eventually("the turn is released", func() bool { return f.idle(app) })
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
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	fa := newFakeAgent(q, machine)
	r := &Runner{RestartEnabled: true, Queue: q, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond,
		CheckInterval: 300 * time.Millisecond, Grace: 2 * time.Second}
	// 에이전트와 Runner가 함께 쓰는 Queue의 값도 바꿀 수 있으므로 둘을 띄우기 전에 고친다.
	configure(r)
	q.CheckInterval, q.RestartEnabled = r.CheckInterval, r.RestartEnabled
	listenDone := make(chan struct{})
	go func() { defer close(listenDone); st.Listen(ctx, r.Log) }()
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
		<-listenDone
	})
	return f
}

func newFakeAgent(q *queue.Queue, machine int64) *fakeAgent {
	return &fakeAgent{q: q, machine: machine, running: map[string]bool{}, targets: map[string]string{},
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
	fa := newFakeAgent(f.agent.q, machine)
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

// fixtureQueue는 시험 서버를 띄우기 전에 실제 DB 큐의 설정을 바꿀 때 쓴다.
func fixtureQueue(r *Runner) *queue.Queue {
	switch q := r.Queue.(type) {
	case killedQueue:
		return q.Queue
	case *searchLog:
		return q.Queue
	}
	return r.Queue.(*queue.Queue)
}

// startServer는 에이전트와 별도로 Runner에 종료 신호를 보낼 수 있게 띄운다.
func (f *runnerFixture) startServer(r *Runner) (context.CancelFunc, <-chan struct{}) {
	r.RestartRetry = fixtureQueue(r).RestartRetry
	l := &turnLog{open: map[int64]int{}, ended: map[int64]int{}}
	r.turnStarted = l.started
	f.mu.Lock()
	f.turns = l
	f.mu.Unlock()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := r.Run(ctx); err != nil {
			f.t.Errorf("runner: %v", err)
		}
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
	f.mu.Lock()
	f.apps = append(f.apps, app)
	f.mu.Unlock()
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

// deployment는 이 시험이 만든 앱의 배포 기록을 읽는다.
func (f *runnerFixture) deployment(id int64) store.Deployment {
	f.t.Helper()
	f.mu.Lock()
	apps := slices.Clone(f.apps)
	f.mu.Unlock()
	for _, app := range apps {
		ds, err := f.st.ListDeployments(context.Background(), app.ID, id+1, 1)
		if err != nil {
			f.t.Fatal(err)
		}
		if len(ds) == 1 && ds[0].ID == id {
			return ds[0]
		}
	}
	f.t.Fatalf("deployment %d does not belong to an app of this test", id)
	return store.Deployment{}
}

func (f *runnerFixture) status(id int64) string {
	f.t.Helper()
	return string(f.deployment(id).Status)
}

// servingID는 앱이 지금 서비스 중인 배포 기록이다. 없으면 0이다.
func (f *runnerFixture) servingID(app store.App) int64 {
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

// startedOrSwitched는 그 배포의 컨테이너를 띄우거나 그 컨테이너로 전환하는 명령을 에이전트가 받았는지다.
func (f *runnerFixture) startedOrSwitched(app store.App, id int64) bool {
	f.t.Helper()
	for _, cmd := range f.agent.commandsOf(queue.CommandStart, app.Name) {
		if payloadOf[deploy.ContainerSpec](f.t, cmd).DeploymentID == id {
			return true
		}
	}
	for _, cmd := range f.agent.commandsOf(queue.CommandSwitch, app.Name) {
		if payloadOf[protocol.SwitchPayload](f.t, cmd).DeploymentID == id {
			return true
		}
	}
	return false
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
				var req protocol.SwitchPayload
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
	builds, starts := f.agent.commandsOf(queue.CommandBuild, app.Name), f.agent.commandsOf(queue.CommandStart, app.Name)
	if got := f.deployment(id).CommitSHA; got != fakeBranchHead || len(builds) != 1 || len(starts) != 1 ||
		payloadOf[deploy.ContainerSpec](t, starts[0]).Image != "sha256:"+builds[0].ID {
		t.Fatalf("deploy latest recorded commit %q and started %+v, want the built commit and image", got, starts)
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
	if d := f.deployment(id); d.FailureStage == nil || *d.FailureStage != "build" || d.CommitSHA != fakeBranchHead {
		t.Fatalf("deployment = %+v, want a build failure with the resolved commit", d)
	}
	if f.startedOrSwitched(app, id) {
		t.Fatal("a container was started or switched after the build failed")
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
	if d := f.deployment(id); d.FailureStage == nil || *d.FailureStage != "build" || d.CommitSHA != "" {
		t.Fatalf("deployment = %+v, want a build failure without a commit", d)
	}
	if f.startedOrSwitched(app, id) {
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
		f.eventually("build is waiting at the gate", func() bool { return f.agent.building(id) })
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
	// 정리를 몇 번 했는지가 아니라, 배포가 계속 쌓여도 이미지가 보관 개수(+대기 배포의 것)를 넘지 않는지 본다.
	f.agent.mu.Lock()
	count := len(f.agent.images[app.ID])
	f.agent.mu.Unlock()
	if count != retain+1 {
		t.Fatalf("agent has %d images, want %d while deployments keep queuing", count, retain+1)
	}
}

// 요구 7(완료 기준 10): 배포 상한 1에서 앱 A의 배포가 진행 중인 동안 B의 대기 배포는 시작하지 않아 에이전트가 그 배포의 명령을
// 하나도 받지 않고 B는 이전 버전으로 서비스한다. 그동안에도 점검은 계속되어, B의 배포를 접수한 뒤 프록시가 잃은 B와 C의 대상을
// 다시 등록한다. A가 끝나면 B가 push된 커밋으로 빌드해 새 컨테이너로 서비스하고, C는 복구된 대상 그대로다.
func TestRunnerDeploymentLimit(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.MaxDeployments = 1; r.MaxMaintenance = 4 })
	a, b, c := f.app("a"), f.app("b"), f.app("c")
	for _, app := range []store.App{c, b} {
		id := f.push(app)
		f.eventually(app.Name+" serves", func() bool { return f.status(id) == "succeeded" })
	}
	targetOf := func(app store.App) string {
		var target string
		f.agent.set(func(fa *fakeAgent) { target = fa.targets[app.Name] })
		return target
	}
	previousOfB, targetOfC := targetOf(b), targetOf(c)
	if previousOfB == "" || targetOfC == "" {
		t.Fatalf("proxy targets before the test: b %q, c %q", previousOfB, targetOfC)
	}

	gate := make(chan struct{})
	f.agent.set(func(fa *fakeAgent) { fa.hold["a"] = gate })
	aID := f.push(a)
	f.eventually("the build of a is running", func() bool { return f.agent.building(aID) })

	const pushedSHA = "sha-b-second"
	bID := f.pushCommit(b, pushedSHA)
	// B의 배포를 접수한 뒤 프록시가 B와 C의 대상을 잃는다(프록시가 상태를 잃고 다시 시작한 것). 둘 다 다시 등록되면
	// 접수 뒤에 B와 C의 점검 차례가 돌았다는 뜻이다.
	f.agent.set(func(fa *fakeAgent) {
		delete(fa.targets, b.Name)
		delete(fa.targets, c.Name)
	})
	f.eventually("the lost proxy targets of b and c are registered again while a is deploying", func() bool {
		return targetOf(b) == previousOfB && targetOf(c) == targetOfC
	})
	// 같은 차례에서 복구 뒤에 배포를 시작할지 정한다. 앱의 차례는 한 번에 하나이므로, B의 대상을 한 번 더 잃게 해 다음
	// 차례가 다시 등록한 것을 보면 앞선 차례는 시작 여부를 정하고 끝났다.
	f.agent.set(func(fa *fakeAgent) { delete(fa.targets, b.Name) })
	f.eventually("a later check turn of b registers its lost proxy target again", func() bool { return targetOf(b) == previousOfB })
	if got := f.status(aID); got != "running" {
		t.Fatalf("the deployment of a is %s, want running", got)
	}
	// 게이트를 열기 직전까지 B는 시작하지 않았고, 에이전트는 B의 대기 배포의 명령을 하나도 받지 않았다.
	if got := f.status(bID); got != "queued" {
		t.Fatalf("the deployment of b is %s while a is deploying with a limit of 1, want queued", got)
	}
	if builds := f.builds(b, bID); len(builds) != 0 || f.startedOrSwitched(b, bID) {
		t.Fatalf("the agent received commands of the queued deployment of b (builds %+v)", builds)
	}
	if got := targetOf(b); got != previousOfB {
		t.Fatalf("proxy target of b = %q while its deployment waits, want the previous %q", got, previousOfB)
	}
	close(gate)
	f.agent.set(func(fa *fakeAgent) { delete(fa.hold, "a") })
	f.eventually("a finishes", func() bool { return f.status(aID) == "succeeded" })
	f.eventually("b starts and finishes after a", func() bool { return f.status(bID) == "succeeded" })
	if got := f.deployment(bID).CommitSHA; got != pushedSHA {
		t.Fatalf("b's deployment recorded commit %s, want the pushed %s", got, pushedSHA)
	}
	builds := f.builds(b, bID)
	if len(builds) == 0 {
		t.Fatal("the agent received no build of b's deployment")
	}
	for _, req := range builds {
		if req.CommitSHA != pushedSHA {
			t.Fatalf("build of b's deployment = %+v, want the pushed commit %s", req, pushedSHA)
		}
	}
	if got, want := targetOf(b), deploy.ContainerName(b.Name, bID); f.servingID(b) != bID || got != want {
		t.Fatalf("b serves deployment %d with proxy target %q, want %d with %q", f.servingID(b), got, bID, want)
	}
	if got := targetOf(c); got != targetOfC {
		t.Fatalf("proxy target of c = %q after b deployed, want the recovered %q", got, targetOfC)
	}
}

// pushCommit은 앱의 등록 브랜치에 sha를 push한 웹훅을 받은 것처럼 자동 배포를 만든다.
func (f *runnerFixture) pushCommit(app store.App, sha string) int64 {
	f.t.Helper()
	created, err := f.st.CreateAutoDeployments(context.Background(), store.Push{
		DeliveryID: "d-" + app.Name + "-" + sha, RepoKey: app.RepoKey, Branch: "main", CommitSHA: sha,
	})
	if err != nil || len(created) != 1 {
		f.t.Fatalf("push %s: %v, %v", sha, created, err)
	}
	return created[0].ID
}

// builds는 에이전트가 받은 그 배포의 빌드 요청이다.
func (f *runnerFixture) builds(app store.App, id int64) []deploy.BuildRequest {
	f.t.Helper()
	var out []deploy.BuildRequest
	for _, cmd := range f.agent.commandsOf(queue.CommandBuild, app.Name) {
		if req := payloadOf[deploy.BuildRequest](f.t, cmd); req.DeploymentID == id {
			out = append(out, req)
		}
	}
	return out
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
	f.agent.setCapacity(&queue.Capacity{})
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
	f.agent.setCapacity(nil)
	f.eventually("c is checked once its machine has free slots", func() bool {
		return len(f.agent.commandsOf(queue.CommandObserve, c.Name)) > checksOfC
	})
}

// 남은 자리를 알린 뒤 차례를 잡기 전에 자리가 찼거나 보고가 늦어, 에이전트가 점검 명령을 가져가지 않으면 기한 뒤 그 명령을
// 무효로 하고 차례를 재시도 간격과 대기 사유와 함께 놓는다(유지보수 자리를 쥐고 있지 않는다).
func TestRunnerReleasesTurnWhenMaintenanceCommandIsNotTaken(t *testing.T) {
	const deliverWithin = 10 * time.Millisecond
	f := startTimedRunner(t, func(r *Runner) { r.deliverWithin = deliverWithin; r.CheckInterval = time.Hour })
	c := f.app("c")
	f.serving(c)
	f.waitReleased(c)
	// 에이전트가 폴링을 멈춘다. 서버에는 연결돼 있고 남은 자리를 모르는 에이전트로 남는다.
	if err := f.agent.starveNow(t.Context(), starveUnknown); err != nil {
		t.Fatal(err)
	}
	checks, turns := len(f.agent.commandsOf(queue.CommandObserve, c.Name)), f.turnsEnded(c)
	f.clock.Advance(f.checkInterval)
	// 점검 기한이 된 뒤의 마지막 폴링이다. 아직 명령이 없어 아무것도 가져가지 않는다. 시계를 끊김 판정보다 멀리 밀었으므로
	// 이 폴링 전에는 에이전트가 연결되지 않은 것으로 보여 Runner가 차례를 잡지 못하고, 명령도 이 폴링 뒤에야 만들어진다.
	if cmds, err := f.agent.q.Poll(t.Context(), f.agent.machine, "fake-agent", nil, nil); err != nil || len(cmds) != 0 {
		t.Fatalf("poll = %+v, %v, want no commands yet", cmds, err)
	}
	f.expireUndelivered(c, deliverWithin)
	f.eventually("the check turn gives up on the undelivered command", func() bool {
		return f.turnsEnded(c) > turns
	})
	f.stop()
	<-f.done

	// 자리가 다시 나도 무효가 된 명령은 오지 않고, 재시도 간격 동안 그 앱의 차례를 잡지 않는다.
	id := f.push(c)
	f.agent.set(func(fa *fakeAgent) { fa.starve = starveNone })
	// 폴링이 돌려준 명령을 그 자리에서 본다. 처리는 고루틴에서 기록되므로 처리 기록으로는 늦게 보일 수 있다.
	cmds, err := f.agent.pollOnce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 0 {
		t.Fatalf("the reconnected agent got %+v; the check command was not delivered in time and must not come", cmds)
	}
	if n := len(f.agent.commandsOf(queue.CommandObserve, c.Name)); n != checks {
		t.Fatalf("the agent took %d check commands that were not delivered in time", n-checks)
	}
	q := queue.New(f.st, "server-2")
	if turn, err := q.ClaimTurn(t.Context(), queue.ClaimFilter{Work: true, Maintenance: true}); err != nil || turn != nil {
		t.Fatalf("turn = %+v, %v right after an undelivered command; want none during the retry delay", turn, err)
	}
	if err := q.UpdateWaitingReasons(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.deployment(id).WaitingReason; got == nil || *got != undeliveredReason {
		t.Fatalf("waiting reason = %v, want %q", got, undeliveredReason)
	}
	f.clock.Advance(undeliveredRetry)
	if err := f.agent.pollAndHandle(t.Context(), t); err != nil {
		t.Fatal(err)
	}
	if turn, err := q.ClaimTurn(t.Context(), queue.ClaimFilter{Work: true, Maintenance: true}); err != nil || turn == nil || turn.AppID != c.ID {
		t.Fatalf("turn = %+v, %v after the retry delay; want the turn of c", turn, err)
	}
}

// 배포 뒤 정리 명령이 전달되지 않아도(남은 자리를 알리지 않아 명령은 만들어지지만 에이전트가 가져가지 않는다) 그 앱의
// 다음 대기 배포는 재시도 간격 없이 곧바로 시작한다.
func TestRunnerStartsNextDeploymentWhenPostDeploymentPruneIsNotTaken(t *testing.T) {
	const deliverWithin = 10 * time.Millisecond
	f := startTimedRunner(t, func(r *Runner) { r.deliverWithin = deliverWithin; r.CheckInterval = time.Hour })
	app := f.app("blog")
	gate := make(chan struct{}, 1)
	f.agent.set(func(fa *fakeAgent) {
		fa.hold[app.Name] = gate
		fa.starveOnSwitch = starveUnknown
	})
	first := f.push(app)
	f.eventually("the first build is waiting at the gate", func() bool { return f.agent.building(first) })
	next := f.push(app)
	gate <- struct{}{}
	f.eventually("first deployment succeeds", func() bool { return f.status(first) == "succeeded" })
	f.expireUndelivered(app, deliverWithin)
	f.eventually("the first deployment succeeds and its turn gives up on the undelivered prune", func() bool {
		return f.status(first) == "succeeded" && f.turnsEnded(app) > 0
	})
	// 시계가 멈춰 있어 재시도 간격이 걸렸다면 다음 배포는 시작하지 못한다.
	f.agent.set(func(fa *fakeAgent) { fa.starve, fa.starveOnSwitch = starveNone, starveNone })
	f.eventually("the next deployment starts without a retry delay", func() bool { return f.status(next) == "running" })
	if got := f.agent.commandsOf(queue.CommandPrune, app.Name); len(got) != 0 {
		t.Fatalf("the agent took prune commands %+v that were not delivered in time", got)
	}
}

// 머신이 남은 자리 0을 계속 알리는 동안 배포가 끝나면 정리 명령을 만들지 않고, 차례를 재시도 간격 없이 놓는다.
// 자리가 나면 다음 대기 배포가 곧 시작한다.
func TestRunnerSkipsPostDeploymentPruneWhileMachineReportsNoFreeSlots(t *testing.T) {
	// 시계가 멈춰 있어 정리 명령을 만들었다면 전달 기한이 지나지 않아 차례를 놓지 못하고, 재시도 간격을 걸었다면 다음 배포가 시작하지 못한다.
	f := startTimedRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
	app := f.app("blog")
	gate := make(chan struct{}, 1)
	f.agent.set(func(fa *fakeAgent) {
		fa.hold[app.Name] = gate
		fa.starveOnSwitch = starveZero
	})
	first := f.push(app)
	f.eventually("the first build is waiting at the gate", func() bool { return f.agent.building(first) })
	next := f.push(app)
	gate <- struct{}{}
	f.eventually("the first deployment finishes", func() bool { return f.status(first) == "succeeded" })
	f.waitReleased(app)
	if got := f.status(next); got != "queued" {
		t.Fatalf("the next deployment is %s while the machine has no free slots, want queued", got)
	}
	f.agent.set(func(fa *fakeAgent) {
		fa.starve, fa.starveOnSwitch = starveNone, starveNone
		delete(fa.hold, app.Name)
	})
	f.eventually("the next deployment starts once slots are free", func() bool { return f.status(next) == "succeeded" })
	// 두 배포 뒤의 정리 가운데 자리가 없던 첫 배포의 것은 만들지 않았다.
	f.waitReleased(app)
	if n := len(f.agent.commandsOf(queue.CommandPrune, app.Name)); n != 1 {
		t.Fatalf("the agent took %d prune commands, want only the one after the second deployment", n)
	}
}

// 빌드·실행·전환 명령을 넘긴 폴링의 응답이 한 번씩 유실돼도 확인 기한 뒤의 폴링에서 같은 명령을 받아 배포가 성공한다.
func TestRunnerDeploysDespiteLostPollResponses(t *testing.T) {
	f := startTimedRunner(t, func(*Runner) {})
	const ackWait = 2 * time.Second // 기본 침묵 한도에서 서버가 수신 확인을 기다리는 시간(queue의 ackLease: min(2초, CommandSilence/2))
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
			f.clock.Advance(ackWait) // 응답을 잃은 채 기한이 지난다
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
			if payloadOf[protocol.RemovePayload](t, cmd).Container == old {
				return true
			}
		}
		for _, cmd := range f.agent.commandsOf(queue.CommandSweep, app.Name) {
			if slices.Contains(payloadOf[protocol.SweepPayload](t, cmd).Remove, old) {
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

// 명령이 DB에 접수된 뒤에만 시계를 한 번 민다. 폴링 횟수는 에이전트의 연결 시한에 영향을 주지 않는다.
func (f *runnerFixture) expireUndelivered(app store.App, within time.Duration) {
	f.t.Helper()
	f.eventually("a command awaits delivery", func() bool {
		var pending bool
		if err := f.st.Pool().QueryRow(f.t.Context(), "SELECT EXISTS (SELECT 1 FROM commands WHERE app_id=$1 AND status='pending')", app.ID).Scan(&pending); err != nil {
			f.t.Fatal(err)
		}
		return pending
	})
	f.clock.Advance(within + time.Microsecond)
}

func TestSettleHealthFailure(t *testing.T) {
	f := startRunner(t, func(*Runner) {})
	app := f.app("health")
	f.agent.set(func(a *fakeAgent) { a.unhealthy = true })
	id := f.push(app)
	f.eventually("health rejection settled", func() bool { return f.deployment(id).Status == store.StatusFailed })
	d := f.deployment(id)
	if d.ReasonCode != deploy.HealthFailed || d.ReasonDetail == nil || d.ReasonDetail.Port != app.Port || d.ReasonDetail.Path != app.HealthPath {
		t.Fatalf("settled failure = %+v", d)
	}
}

func TestTwoRunnersMaintainAppWaitingForBuild(t *testing.T) {
	f := startRunner(t, func(r *Runner) {})
	ctx := t.Context()
	app, owner, first := f.ownerApp()
	f.eventually("serving", func() bool { return f.servingID(app) == first })
	q := queue.New(f.st, "server-2")
	stop, done := f.startServer(&Runner{Queue: q, RestartEnabled: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Interval: 50 * time.Millisecond, CheckInterval: f.checkInterval})
	defer func() { stop(); <-done }()
	f.agent.set(func(a *fakeAgent) { a.hold["busy"] = make(chan struct{}) })
	defer f.agent.set(func(a *fakeAgent) { close(a.hold["busy"]); delete(a.hold, "busy") })
	busy, err := f.st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "busy", Branch: "main", Port: 80}, OwnerID: owner, RepoID: 2, InstallationID: 2, FullName: "o/busy"}, "other", 3)
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("other build started", func() bool { return f.agent.building(busy.Last.ID) })
	pending, _, err := q.RequestRedeploy(ctx, app.ID, first, queue.AppCondition{Name: app.Name, OwnerID: owner})
	if err != nil {
		t.Fatal(err)
	}
	f.eventually("waiting for build slot", func() bool { return f.deployment(pending).ReasonCode == deploy.WaitBuildSlot })
	name := deploy.ContainerName(app.Name, first)
	f.agent.set(func(a *fakeAgent) { a.containers[name] = protocol.ContainerStopped })
	f.eventually("serving container restarted", func() bool {
		f.agent.mu.Lock()
		defer f.agent.mu.Unlock()
		return f.agent.containers[name] == protocol.ContainerRunning
	})
	if err := q.TakeDown(ctx, app.ID, "test", owner, 0); err != nil {
		t.Fatal(err)
	}
	f.waitState(app, store.AppDown)
	if d := f.deployment(pending); d.Status != store.StatusSkipped || d.StartedAt != nil || d.ReasonCode != deploy.TakenDown {
		t.Fatalf("waiting app = %+v", d)
	}
}
