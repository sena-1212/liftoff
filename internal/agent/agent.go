// Package agent는 머신에서 명령을 받아 Docker와 프록시로 실행한다.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const (
	// 줄 명령이 없다는 답을 바로 받아도 폴링 사이에 두는 간격.
	pollInterval = 500 * time.Millisecond
	// 붙잡는 시간을 제한 시간(defaultPollTimeout)과 합쳐도 서버의 유실 판정(20초) 전에 다시 보고할 수 있어야 한다.
	defaultPollWait       = 5 * time.Second
	DefaultMaxCommands    = 8
	DefaultMaxBuilds      = 2
	DefaultCommandSilence = 20 * time.Second
	// 허락을 요청한 때부터 실행을 시작할 수 있는 시간. 서버의 허락 제한 시간보다 짧다.
	grantWindow     = 5 * time.Second
	observeInterval = 300 * time.Millisecond
	// 허락 요청이 실패했을 때 한 번 더 묻기 전에 기다리는 시간.
	grantRetryDelay = 200 * time.Millisecond
	// 허락 요청 한 번의 제한 시간. 다시 묻는 것까지 grantWindow 안에 끝나야 한다.
	grantAttemptTimeout  = 2 * time.Second
	reportTimeout        = 30 * time.Second
	reportAttemptTimeout = 10 * time.Second
	// 허락받은 abort를 끝내는 데 쓰는 시간. 에이전트가 멈추는 중에도 지킨다.
	abortTimeout = 30 * time.Second
	unpauseTries = 3
	// Docker·프록시 호출 한 번의 제한 시간(kubelet runtimeRequestTimeout의 기본값).
	// 응답하지 않는 호출을 계속 실행 중으로 알리면 그 앱의 작업 차례가 풀리지 않는다.
	callTimeout = 2 * time.Minute
	pullTimeout = 10 * time.Minute
)

// removeTimeout은 컨테이너를 지우는 호출의 제한 시간이다. 종료 대기가 끝나기 전에 끊지 않게 그 시간을 더한다.
func removeTimeout(stopTimeout time.Duration) time.Duration {
	return callTimeout + max(stopTimeout, 0)
}

// 새 컨테이너를 일시 정지한 뒤 대상을 다시 읽기 전에 기다리는 시간. 정지 직전의 헬스체크가 반영될 시간이다.
const abortSettleDelay = 2 * time.Second

// 정지를 풀지 못했을 때 다시 시도하기 전에 기다리는 시간.
const unpauseDelay = 500 * time.Millisecond

// Server는 에이전트가 쓰는 서버 API다.
type Server interface {
	Poll(ctx context.Context, req protocol.PollRequest) (protocol.PollResponse, error)
	Grant(ctx context.Context, commandID string, req protocol.GrantRequest) (protocol.GrantResponse, error)
	Result(ctx context.Context, commandID string, req protocol.ResultRequest) error
	Report(ctx context.Context, report protocol.StateReport) error
}

// ProxyDriver는 프록시를 다룬다. 전환 호출은 준비하고, 허락받은 뒤 시작하고, 조회한다.
type ProxyDriver interface {
	// Instance는 프록시 프로세스를 구별하는 값이다.
	Instance(ctx context.Context) (string, error)
	PrepareSwitch(ctx context.Context, callID string, req deploy.SwitchRequest) (handle string, err error)
	StartSwitch(ctx context.Context, handle string) error
	Observe(ctx context.Context, callID, handle, appName string) (deploy.SwitchObservation, error)
	// Targets는 앱의 현재 대상 컨테이너다. 없으면 비어 있다.
	Targets(ctx context.Context, appName string) ([]string, error)
	// 헬스체크 대기는 전환 요청이 정하지 않았을 때 쓰는 기본값이다.
	Timeouts() (deployTimeout, drainTimeout time.Duration)
	// PrepareRemove는 조회할 핸들과 허락 뒤 실행할 함수를 돌려준다. 이미 사라진 경로도 성공이다.
	PrepareRemove(ctx context.Context, appName string) (handle string, run func(context.Context) error, err error)
}

// ContainerLister는 앱의 컨테이너 이름을 돌려준다(멈춘 것 포함).
type ContainerLister interface {
	List(ctx context.Context, appID int64, appName string) ([]string, error)
}

// ContainerFreezer는 컨테이너를 일시 정지하고 푼다. 끝났는지 모르는 전환을 확정할 때 쓴다.
type ContainerFreezer interface {
	// 이미 정지돼 있거나 컨테이너가 없으면 성공이다.
	Pause(ctx context.Context, name string) error
	// 정지돼 있지 않으면 성공이다.
	Unpause(ctx context.Context, name string) error
}

// ContainerStates는 컨테이너의 상태를 읽고, 멈춘 컨테이너를 그 설정 그대로 다시 시작한다.
type ContainerStates interface {
	// State는 protocol의 Container* 값 가운데 하나다.
	State(ctx context.Context, name string) (string, error)
	StartStopped(ctx context.Context, name string) error
}

type ProxyNetworks interface {
	EnsureProxyAttached(ctx context.Context, container string) error
}

type ImagePruner interface {
	// PlanImagePrune은 후보만 읽고, 허락 뒤 그 후보를 지울 함수를 돌려준다.
	PlanImagePrune(ctx context.Context, appID int64, appName string, keep []string) (func(context.Context) (protocol.PruneResult, error), error)
}

// AppResources는 앱이 머신에 남긴 이미지와 네트워크를 앱 ID와 이름 라벨로 찾아 지우고 읽는다.
type AppResources interface {
	// 이미 없으면 성공이다.
	RemoveAppImages(ctx context.Context, appID int64, appName string) error
	// 그 앱의 네트워크에서 프록시를 떼고 지운다. 이미 없으면 성공이다.
	RemoveAppNetworks(ctx context.Context, appID int64, appName string) error
	AppImages(ctx context.Context, appID int64, appName string) ([]string, error)
	AppNetworks(ctx context.Context, appID int64, appName string) ([]string, error)
}

var ErrImageMissing = errors.New("image not found")

type ImagePuller interface {
	// EnsureImage는 이미지가 없으면 한 번 받는다. 오류에 자격 증명이 없어야 한다.
	EnsureImage(ctx context.Context, ref string) error
}

// Agent는 명령을 가져와 실행하고, 머신의 상태를 주기적으로 보고한다. ProxyNetworks와 ImagePuller가 없으면 그 일만 건너뛰고, States가 없으면 observe가
// 상태를 알리지 않고, Apps나 ProxyTargets가 없으면 상태를 보고하지 않는다. 그 밖의 선택 필드가 없으면 그것이 필요한 명령은 실패로 답한다.
type Agent struct {
	BuildSecrets  deploy.Secrets
	Server        Server
	Builder       deploy.Builder
	Runtime       deploy.Runtime
	Containers    ContainerLister
	Freezer       ContainerFreezer
	States        ContainerStates
	Proxy         ProxyDriver
	ProxyNetworks ProxyNetworks
	ImagePruner   ImagePruner
	ImagePuller   ImagePuller
	Resources     AppResources
	MaxCommands   int
	MaxBuilds     int
	InstanceID    string
	Log           *slog.Logger
	testHooks

	// 서버의 명령 침묵 한도. 결과를 보낸 뒤에도 이만큼 ID를 기억한다.
	CommandSilence time.Duration
	// 명령이 없을 때 서버가 폴링을 붙잡아도 되는 시간. 서버는 침묵 한도에 맞춰 더 짧게 잡을 수 있다.
	PollWait time.Duration

	// 상태 보고가 읽는 앱과 프록시, 보고하는 간격.
	Apps           AppLister
	ProxyTargets   ProxyTargets
	ReportInterval time.Duration
	reports        reportState

	tracker          *commandTracker
	commands, builds chan struct{}
	slots            slotWatch
	// 받아서 아직 끝내지 않은 명령. 삭제하는 앱의 retire가 그 앱의 다른 명령을 멈출 때 쓴다.
	work appWork
	// 빌드 로그 전송의 수명(Run의 ctx)과 고루틴. 명령이 취소돼도 남은 로그는 보낸다.
	logCtx context.Context
	logs   sync.WaitGroup
}

func (a *Agent) initCommands() {
	maxCommands, maxBuilds := a.MaxCommands, a.MaxBuilds
	if maxCommands == 0 {
		maxCommands = DefaultMaxCommands
	}
	if maxBuilds == 0 {
		maxBuilds = min(DefaultMaxBuilds, maxCommands)
	}
	a.commands, a.builds = make(chan struct{}, maxCommands), make(chan struct{}, maxBuilds)
	if a.tracker == nil {
		a.tracker = newCommandTracker()
	}
	if a.CommandSilence == 0 {
		a.CommandSilence = DefaultCommandSilence
	}
	if a.PollWait == 0 {
		a.PollWait = defaultPollWait
	}
	if a.ReportInterval == 0 {
		a.ReportInterval = DefaultReportInterval
	}
	a.reports.due = make(chan struct{}, 1)
}

// Run은 ctx가 끝날 때까지 명령을 가져와 실행한다.
func (a *Agent) Run(ctx context.Context) {
	a.initCommands()
	a.logCtx = ctx
	defer a.logs.Wait()
	var wg sync.WaitGroup
	if a.Apps != nil && a.ProxyTargets != nil {
		wg.Go(func() { a.reportStates(ctx) })
	}
	connected := false
	for ctx.Err() == nil {
		sent := time.Now()
		req := a.pollRequest(cap(a.commands), cap(a.builds))
		pollCtx, stop := a.untilSlotFreed(ctx, *req.Capacity)
		resp, err := a.Server.Poll(pollCtx, req)
		if err != nil {
			// 자리가 나서 끊은 것이면 새 자리로 바로 다시 묻는다.
			if pollCtx.Err() == nil {
				a.Log.Warn("poll failed", "error", err)
				connected = false
				sleep(ctx, 2*pollInterval)
			}
			stop()
			continue
		}
		a.reports.polled(resp.DBTime, !connected)
		if !connected {
			a.Log.Info("connected to server") // 출시 스크립트(.github/scripts/release-agent.sh)가 이 문구로 연결을 확인한다.
		}
		connected = true
		for _, id := range resp.Cancel {
			a.work.cancel(id)
		}
		for _, cmd := range resp.Commands {
			cmd = cmd.Received()
			// 실행 자리를 기다리는 명령도 다음 폴링에서 알리도록 먼저 등록한다.
			if a.tracker.start(cmd.ID, cmd.Kind == protocol.KindBuild) {
				// 자리를 기다리는 명령도 retire가 멈출 수 있게 고루틴을 띄우기 전에 등록한다.
				cmdCtx := a.work.begin(ctx, cmd)
				wg.Go(func() { a.runCommand(ctx, cmdCtx, cmd) })
			}
		}
		if len(resp.Commands) == 0 {
			sleep(pollCtx, pollInterval-time.Since(sent))
		}
		stop()
	}
	wg.Wait()
}

// slotWatch는 마지막 폴링에 알린 자리와 그 폴링을 끊는 함수다.
type slotWatch struct {
	mu        sync.Mutex
	reported  protocol.Capacity
	interrupt context.CancelFunc
}

// untilSlotFreed는 알린 자리(reported)가 0이던 종류에 자리가 나면 끝나는 ctx를 돌려준다.
func (a *Agent) untilSlotFreed(ctx context.Context, reported protocol.Capacity) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	a.slots.mu.Lock()
	a.slots.reported, a.slots.interrupt = reported, cancel
	a.slots.mu.Unlock()
	a.slotFreed() // 자리를 센 뒤 여기까지 오는 사이에 났을 수 있다.
	return ctx, cancel
}

// slotFreed는 명령이 자리를 비울 때마다 부른다. 서버가 자리가 없는 줄 알고 기다리는 폴링을 끊는다.
func (a *Agent) slotFreed() {
	_, commands, builds := a.tracker.active()
	a.slots.mu.Lock()
	defer a.slots.mu.Unlock()
	if a.slots.interrupt != nil &&
		(a.slots.reported.Commands == 0 && commands < cap(a.commands) || a.slots.reported.Builds == 0 && builds < cap(a.builds)) {
		a.slots.interrupt()
	}
}

func (a *Agent) pollRequest(maxCommands, maxBuilds int) protocol.PollRequest {
	ids, commands, builds := a.tracker.active()
	if ids == nil {
		ids = []string{}
	} // 빈 목록도 []로 보낸다.
	return protocol.PollRequest{
		InstanceID: a.InstanceID,
		Running:    ids,
		Capacity: &protocol.Capacity{
			Commands: max(0, maxCommands-commands),
			Builds:   max(0, maxBuilds-builds),
		},
		Wait: a.PollWait,
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (a *Agent) runCommand(lifetime, ctx context.Context, cmd protocol.CommandMessage) {
	log := a.Log.With("command", cmd.ID, "kind", cmd.Kind)
	log.Info("command received")
	result, skipped, err := a.perform(ctx, cmd)
	// 이 명령을 기다리는 retire가 결과 전송(재시도 포함)까지 기다리지 않게 먼저 적는다.
	a.work.end(cmd.ID)
	if skipped {
		a.tracker.forget(cmd.ID)
		a.slotFreed()
		log.Info("command not started; nothing was done")
		return
	}
	a.tracker.reporting(cmd.ID)
	a.slotFreed()
	a.report(lifetime, log, cmd.ID, result, err)
	a.tracker.remember(cmd.ID, a.CommandSilence)
}

// perform은 명령을 실행한다. 빌드 자리를 기다리면서 전체 자리를 차지하지 않는다.
func (a *Agent) perform(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	if cmd.Kind == protocol.KindBuild {
		select {
		case a.builds <- struct{}{}:
			defer func() { <-a.builds }()
		case <-ctx.Done():
			return nil, true, nil
		}
	}
	select {
	case a.commands <- struct{}{}:
		defer func() { <-a.commands }()
	case <-ctx.Done():
		return nil, true, nil
	}
	if ctx.Err() != nil {
		return nil, true, nil
	}
	switch cmd.Kind {
	case protocol.KindBuild:
		result, skipped, err = a.build(ctx, cmd)
	case protocol.KindStart:
		skipped, err = a.start(ctx, cmd)
		var failure *deploy.Failure
		if errors.As(err, &failure) && (failure.Permanent || failure.Code != "" || failure.Interrupted) {
			result = protocol.StartResult{ImageMissing: failure.Permanent, Code: failure.Code,
				Interruption: protocol.Interruption{Interrupted: failure.Interrupted}}
		}
	case protocol.KindRemove:
		skipped, err = a.remove(ctx, cmd)
	case protocol.KindSwitch, protocol.KindRegister:
		result, skipped, err = a.switchTraffic(ctx, cmd)
		var failure *deploy.Failure
		if errors.As(err, &failure) && failure.Interrupted {
			result = protocol.Interruption{Interrupted: true}
		}
	case protocol.KindObserve:
		result, err = a.observe(ctx, cmd)
	case protocol.KindSweep:
		result, skipped, err = a.sweep(ctx, cmd)
	case protocol.KindPrune:
		result, skipped, err = a.prune(ctx, cmd)
	case protocol.KindAbort:
		result, skipped, err = a.abort(ctx, cmd)
	case protocol.KindRestart:
		result, skipped, err = a.restart(ctx, cmd)
	case protocol.KindRetire:
		result, skipped, err = a.retire(ctx, cmd)
	default:
		err = deploy.Failf("unknown command kind %q", cmd.Kind)
	}
	return result, skipped, err
}

func (a *Agent) build(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	var req deploy.BuildRequest
	if err := json.Unmarshal(cmd.Payload, &req); err != nil {
		return nil, false, deploy.Failf("invalid build payload: %v", err)
	}
	// 기다리는 동안 무효가 된 빌드가 빌드 자리를 잡지 않도록 빌드도 허락을 받는다.
	if granted, err := a.grant(ctx, cmd.ID, "", nil, ""); err != nil || !granted {
		return nil, !granted && err == nil, err
	}
	// 빌드는 허락 제한 시간 뒤에 시작해도 되므로 grant 안에서 붙잡지 않는다.
	a.hold(ctx, "build")
	if ctx.Err() != nil {
		// 서버가 유실 판정까지 기다리지 않게 결과를 보낸다.
		return nil, false, deploy.Failf(deploy.NotStarted + "agent is stopping")
	}
	var shipper *buildLogShipper
	if server, ok := a.Server.(LogServer); ok {
		shipper = a.shipBuildLog(server, cmd.ID)
		req.Log = shipper
		defer shipper.Close()
	}
	if server, ok := a.Server.(SourceServer); ok && req.NeedsSourceCredential {
		req.SourceCredential = func(ctx context.Context) (string, error) {
			credential, err := a.sourceCredential(ctx, server, cmd.ID)
			if shipper != nil && credential != "" {
				shipper.addCredential(credential)
			}
			return credential, err
		}
	}
	if req.HasEnv {
		req.Env = func(ctx context.Context) ([]deploy.EnvVar, error) {
			vars, err := a.env(ctx, cmd.ID)
			if shipper != nil && err == nil {
				shipper.addEnv(vars)
			}
			return vars, err
		}
	}
	started := time.Now()
	built, err := a.Builder.Build(ctx, req)
	built.Timing = &deploy.BuildTiming{StartedAt: started, FinishedAt: time.Now()}
	var failure *deploy.Failure
	if errors.As(err, &failure) {
		built.Code, built.Detail = failure.Code, failure.Detail
	}
	if err != nil {
		if req.CommitSHA != "" || failure == nil {
			built.CommitSHA = ""
		}
		// 서버가 취소한 빌드는 돈 만큼 세고, 에이전트가 멈춰서 끝난 빌드는 세지 않는다.
		built.Timing.Waived = built.Code.WaivesBuild() && !errors.Is(context.Cause(ctx), errCommandCanceled)
	}
	return built, false, err
}

func (a *Agent) start(ctx context.Context, cmd protocol.CommandMessage) (skipped bool, err error) {
	var spec deploy.ContainerSpec
	if err := json.Unmarshal(cmd.Payload, &spec); err != nil {
		return false, deploy.Failf("invalid start payload: %v", err)
	}
	if a.ImagePuller != nil && strings.Contains(spec.Image, "@sha256:") {
		// 받는 사이 배포가 취소되면 실행 허락을 받지 못한다.
		if err := a.pullImage(ctx, spec.Image); err != nil {
			return false, err
		}
	}
	if spec.HasEnv {
		// 다시 시도하면 허락 제한 시간보다 오래 걸릴 수 있어 허락받기 전에 받는다.
		spec.Env, err = a.env(ctx, cmd.ID)
		switch {
		case err == nil:
		case errors.Is(err, errWorkNotRunning): // 아래에서 허락받지 못해 무효로 끝난다.
		case ctx.Err() != nil:
			return false, &deploy.Failure{Reason: err.Error(), Interrupted: true}
		default:
			return false, err
		}
	}
	if granted, err := a.grant(ctx, cmd.ID, "", nil, "granted"); err != nil || !granted {
		return !granted && err == nil, err
	}
	if spec.HasEnv && spec.Env == nil {
		return false, &deploy.Failure{Reason: deploy.NotStarted + "the environment variables are missing", Interrupted: true}
	}
	// 제한 시간을 넘기면 Docker가 처리했을 수 있어 확실한 실패로 바꾸지 않는다.
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := a.Runtime.Start(callCtx, spec); err != nil {
		return false, err
	}
	a.hold(ctx, "started")
	return false, nil
}

func (a *Agent) pullImage(ctx context.Context, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	var err error
	for _, delay := range [...]time.Duration{0, 2 * time.Second, 5 * time.Second} {
		if delay > 0 {
			sleep(ctx, delay)
		}
		if ctx.Err() != nil {
			break
		}
		err = a.ImagePuller.EnsureImage(ctx, ref)
		if err == nil {
			break
		}
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		failure := deploy.Failf("pull image %s: %v", ref, err)
		failure.Permanent = errors.Is(err, ErrImageMissing)
		failure.Interrupted = errors.Is(ctx.Err(), context.Canceled)
		return failure
	}
	return nil
}

func (a *Agent) remove(ctx context.Context, cmd protocol.CommandMessage) (skipped bool, err error) {
	var payload protocol.RemovePayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return false, deploy.Failf("invalid remove payload: %v", err)
	}
	asked := time.Now()
	if granted, err := a.grant(ctx, cmd.ID, "", nil, "granted"); err != nil || !granted {
		return !granted && err == nil, err
	}
	// 프록시의 현재 대상이면 서비스 중이므로 지우지 않는다. 조회는 허락 제한 시간까지만 기다린다.
	targetCtx, cancel := context.WithDeadline(ctx, asked.Add(grantWindow))
	defer cancel()
	targets, err := a.Proxy.Targets(targetCtx, payload.AppName)
	if err != nil {
		return false, deploy.Failf("container not removed: cannot read proxy target: %v", err)
	}
	if slices.Contains(targets, payload.Container) {
		// 전환을 막으려고 정지해 둔 컨테이너가 대상이 됐을 수 있어 풀어 둔다.
		if a.Freezer != nil {
			if err := a.unpause(ctx, payload.Container); err != nil {
				return false, fmt.Errorf("the current proxy target may be left paused: %w", err)
			}
		}
		return false, deploy.Failf("container not removed: %s is the current proxy target", payload.Container)
	}
	// 허락 제한 시간이 지났으면 다른 서버가 차례를 넘겨받았을 수 있다.
	if elapsedSince(asked) > grantWindow {
		return false, deploy.Failf("container not removed: more than %s passed since permission was requested", grantWindow)
	}
	removeCtx, cancelRemove := context.WithTimeout(ctx, removeTimeout(payload.StopTimeout))
	defer cancelRemove()
	return false, a.Runtime.Remove(removeCtx, payload.Container, deploy.WithStopTimeout(payload.StopTimeout))
}

// observe는 전환 상태와 대상을 조회한다. 주기 점검의 요청이면 프록시의 네트워크 연결도 복구한다.
func (a *Agent) observe(ctx context.Context, cmd protocol.CommandMessage) (any, error) {
	var payload protocol.ObservePayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return nil, deploy.Failf("invalid observe payload: %v", err)
	}
	a.hold(ctx, "observe")
	if payload.EnsureNetworkFor != "" && a.ProxyNetworks != nil {
		if err := a.ensureProxyAttached(ctx, payload.EnsureNetworkFor); err != nil {
			// 연결에 실패해도 대상이 사라졌는지 알아야 서버가 다시 등록할 수 있다.
			a.Log.Warn("could not attach proxy to app network", "container", payload.EnsureNetworkFor, "error", err)
		}
	}
	// 넘기면 조회 실패로 알리고 서버가 다시 시도한다.
	if payload.CallID != "" {
		observeCtx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		obs, err := a.Proxy.Observe(observeCtx, payload.CallID, payload.Handle, payload.AppName)
		if err != nil {
			return nil, deploy.Failf("proxy could not be observed: %v", err)
		}
		return protocol.NewSwitchResult(obs), nil
	}
	instanceCtx, cancelInstance := context.WithTimeout(ctx, callTimeout)
	defer cancelInstance()
	instance, err := a.Proxy.Instance(instanceCtx)
	if err != nil {
		return nil, deploy.Failf("proxy could not be observed: %v", err)
	}
	obs := deploy.SwitchObservation{Call: deploy.CallMissing, ProxyInstance: instance}
	targetCtx, cancelTarget := context.WithTimeout(ctx, callTimeout)
	defer cancelTarget()
	if targets, err := a.Proxy.Targets(targetCtx, payload.AppName); err == nil {
		obs.Targets, obs.TargetKnown = targets, true
	}
	res := protocol.ObserveResult{SwitchResult: protocol.NewSwitchResult(obs)}
	if payload.InspectContainer != "" && a.States != nil {
		// 읽지 못하면 비워 보낸다. 서버는 아무것도 바꾸지 않는다.
		stateCtx, cancelState := context.WithTimeout(ctx, callTimeout)
		defer cancelState()
		if state, err := a.States.State(stateCtx, payload.InspectContainer); err == nil {
			res.Container = &protocol.ContainerStatus{State: state}
		} else {
			a.Log.Warn("could not read the container state", "container", payload.InspectContainer, "error", err)
		}
	}
	return res, nil
}

// restart는 허락받은 뒤 컨테이너가 멈춰 있을 때만 다시 시작하고, 마지막으로 읽은 상태를 알린다.
func (a *Agent) restart(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	var payload protocol.RestartPayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return nil, false, deploy.Failf("invalid restart payload: %v", err)
	}
	if a.States == nil {
		return nil, false, deploy.Failf("nothing changed: this agent cannot read container states")
	}
	asked := time.Now()
	granted, err := a.grant(ctx, cmd.ID, "", nil, "granted")
	if err != nil {
		return nil, false, err
	}
	if !granted {
		// 첫 허락의 응답만 유실됐을 수 있다. 시작하지 않았다고 알려 서버에 남은 허락을 닫는다.
		return nil, false, deploy.Failf("container restart was not granted")
	}
	readCtx, cancel := context.WithDeadline(ctx, asked.Add(grantWindow))
	defer cancel()
	state, err := a.States.State(readCtx, payload.Container)
	if err != nil {
		return nil, false, deploy.Failf("nothing changed: cannot read the container state: %v", err)
	}
	if state != protocol.ContainerStopped {
		return protocol.RestartResult{State: state}, false, nil
	}
	targets, err := a.Proxy.Targets(readCtx, payload.AppName)
	if err != nil {
		return nil, false, deploy.Failf("container not restarted: cannot read proxy target: %v", err)
	}
	if !slices.Contains(targets, payload.Container) {
		return protocol.RestartResult{State: state}, false, nil
	}
	// 허락 제한 시간이 지났으면 다른 서버가 차례를 넘겨받았을 수 있다.
	if readCtx.Err() != nil || elapsedSince(asked) > grantWindow {
		return nil, false, deploy.Failf("container restart permission expired before start")
	}
	if err := a.States.StartStopped(readCtx, payload.Container); err != nil {
		return nil, false, err
	}
	res := protocol.RestartResult{Started: true}
	stateCtx, cancelState := context.WithTimeout(ctx, callTimeout)
	defer cancelState()
	if state, err := a.States.State(stateCtx, payload.Container); err == nil {
		res.State = state
	} else {
		a.Log.Warn("started the container but could not read its state", "container", payload.Container, "error", err)
	}
	return res, false, nil
}

// sweep은 서버가 정한 후보 컨테이너만 지운다. 프록시의 현재 대상은 후보여도 지우지 않는다.
func (a *Agent) sweep(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	var payload protocol.SweepPayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return nil, false, deploy.Failf("invalid sweep payload: %v", err)
	}
	if a.Containers == nil {
		return nil, false, deploy.Failf("nothing removed: this agent cannot list containers")
	}
	asked := time.Now()
	if granted, err := a.grant(ctx, cmd.ID, "", nil, "granted"); err != nil || !granted {
		return nil, !granted && err == nil, err
	}
	// 허락 제한 시간 뒤로는 지우지 않으므로 조회도 그때까지만 기다린다.
	readCtx, cancel := context.WithDeadline(ctx, asked.Add(grantWindow))
	defer cancel()
	instance, err := a.Proxy.Instance(readCtx)
	if err != nil {
		return nil, false, deploy.Failf("nothing removed: cannot read the proxy instance: %v", err)
	}
	targets, err := a.Proxy.Targets(readCtx, payload.AppName)
	if err != nil {
		return nil, false, deploy.Failf("nothing removed: cannot read proxy target: %v", err)
	}
	names, err := a.Containers.List(readCtx, payload.AppID, payload.AppName)
	if err != nil {
		return nil, false, deploy.Failf("nothing removed: cannot list containers: %v", err)
	}
	a.hold(ctx, "sweep")
	candidates := slices.Clone(payload.Remove)
	for _, name := range slices.Sorted(maps.Keys(payload.RemoveUnlessProxy)) {
		if payload.RemoveUnlessProxy[name] != instance {
			candidates = append(candidates, name)
		}
	}
	// 목록에 없는 후보는 이미 없다. 실행이 끝난 기록의 컨테이너라 새로 생기지 않는다.
	res := protocol.SweepResult{Removed: []string{}, Absent: []string{}}
	present := make([]string, 0, len(candidates))
	for _, name := range candidates {
		if slices.Contains(names, name) {
			present = append(present, name)
		} else {
			res.Absent = append(res.Absent, name)
		}
	}
	for _, name := range present {
		if slices.Contains(targets, name) {
			continue
		}
		// 지우는 사이에 대상이 바뀔 수 있어 매번 다시 읽는다.
		if targets, err = a.Proxy.Targets(readCtx, payload.AppName); err != nil {
			a.Log.Warn("sweep stopped: cannot read proxy target", "error", err)
			break
		}
		// 허락 제한 시간이 지나면 다른 서버가 새 컨테이너를 띄웠을 수 있어 더 지우지 않는다.
		// 대상 조회가 오래 걸렸을 수 있어 지우기 직전에 본다.
		if elapsedSince(asked) > grantWindow {
			a.Log.Warn("sweep stopped: the grant window has passed", "command", cmd.ID)
			break
		}
		if slices.Contains(targets, name) {
			continue
		}
		// 제한 시간을 넘긴 후보는 지워졌는지 모르므로 어느 쪽에도 넣지 않는다.
		stop := payload.StopTimeouts[name]
		removeCtx, cancelRemove := context.WithTimeout(ctx, removeTimeout(stop))
		err := a.Runtime.Remove(removeCtx, name, deploy.WithStopTimeout(stop))
		cancelRemove()
		if err != nil {
			a.Log.Warn("sweep could not remove a container", "container", name, "error", err)
			continue
		}
		res.Removed = append(res.Removed, name)
	}
	return res, false, nil
}

func (a *Agent) prune(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	var payload protocol.PrunePayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return nil, false, deploy.Failf("invalid prune payload: %v", err)
	}
	if a.ImagePruner == nil {
		return nil, false, deploy.Failf("nothing removed: this agent cannot prune images")
	}
	// 후보를 먼저 정해, 허락 뒤 차례가 넘어가도 새 배포의 이미지를 지우지 않는다.
	planCtx, cancelPlan := context.WithTimeout(ctx, callTimeout)
	remove, err := a.ImagePruner.PlanImagePrune(planCtx, payload.AppID, payload.AppName, payload.Keep)
	cancelPlan()
	if err != nil {
		return nil, false, err
	}
	asked := time.Now()
	if granted, err := a.grant(ctx, cmd.ID, "", nil, "granted"); err != nil || !granted {
		return nil, !granted && err == nil, err
	}
	pruneCtx, cancel := context.WithDeadline(ctx, asked.Add(grantWindow))
	defer cancel()
	res, err := remove(pruneCtx)
	return res, false, err
}

// abort는 새 컨테이너를 일시 정지해 더는 전환될 수 없게 한 뒤 프록시의 대상을 다시 읽는다.
// 대상이면 정지를 풀고(전환됨), 아니면 정지한 채로 둔다(전환되지 않음). 풀지 못했으면 결과를 모른다고 알린다.
func (a *Agent) abort(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	var payload protocol.AbortPayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return nil, false, deploy.Failf("invalid abort payload: %v", err)
	}
	if a.Freezer == nil {
		return nil, false, deploy.Failf("nothing changed: this agent cannot pause containers")
	}
	if granted, err := a.grant(ctx, cmd.ID, "", nil, "granted"); err != nil || !granted {
		return nil, !granted && err == nil, err
	}
	// 에이전트가 멈추는 중이어도 대상인 컨테이너를 정지한 채로 두지 않는다.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()

	// undo는 정지를 풀고 아무것도 바꾸지 않았다고 답한다. 풀지 못했으면 결과를 모른다.
	undo := func(format string, args ...any) error {
		if err := a.unpause(ctx, payload.Container); err != nil {
			return fmt.Errorf("container %s may be left paused: %w", payload.Container, err)
		}
		return deploy.Failf(format, args...)
	}
	targets, err := a.Proxy.Targets(ctx, payload.AppName)
	if err != nil {
		return nil, false, deploy.Failf("nothing changed: cannot read proxy target: %v", err)
	}
	if !slices.Contains(targets, payload.Container) {
		if err := a.Freezer.Pause(ctx, payload.Container); err != nil {
			// 정지 요청이 처리됐는지 모르므로 풀어 둔다.
			return nil, false, undo("nothing changed: %v", err)
		}
		sleep(ctx, abortSettleDelay)
		if targets, err = a.Proxy.Targets(ctx, payload.AppName); err != nil {
			return nil, false, undo("nothing changed: cannot read proxy target after pausing: %v", err)
		}
	}
	if slices.Contains(targets, payload.Container) {
		// 앞선 abort가 정지한 채 중단됐을 수 있어 처음부터 대상이었어도 푼다.
		if err := a.unpause(ctx, payload.Container); err != nil {
			return nil, false, fmt.Errorf("the current proxy target may be left paused: %w", err)
		}
		return protocol.AbortResult{Switched: true}, false, nil
	}
	return protocol.AbortResult{Switched: false}, false, nil
}

// unpause는 일시 정지를 푼다. 서비스 중인 컨테이너일 수 있어 몇 번 다시 시도한다.
func (a *Agent) unpause(ctx context.Context, name string) error {
	var err error
	for try := 0; try < unpauseTries; try++ {
		if try > 0 {
			time.Sleep(unpauseDelay)
		}
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		err = a.Freezer.Unpause(callCtx, name)
		cancel()
		if err == nil {
			return nil
		}
		a.Log.Warn("could not unpause a container", "container", name, "try", try+1, "error", err)
	}
	return err
}

// switchTraffic은 전환(switch)과 다시 등록(register)을 실행한다. 둘은 같은 프록시 호출이다.
func (a *Agent) switchTraffic(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	var payload protocol.SwitchPayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return nil, false, deploy.Failf("invalid switch payload: %v", err)
	}
	req := payload.Request()
	a.hold(ctx, "switch")
	if a.ProxyNetworks != nil {
		for _, container := range req.Containers {
			if err := a.ensureProxyAttached(ctx, container); err != nil {
				return nil, false, interrupted("switch could not attach proxy to app network: %v", err)
			}
		}
	}
	// 여기서 실패하면 전환 호출은 시작되지 않았다. 프록시나 컨테이너가 재시작하는 중일 수 있어 중단으로 알린다.
	prepareCtx, cancelPrepare := context.WithTimeout(ctx, callTimeout)
	defer cancelPrepare()
	handle, err := a.Proxy.PrepareSwitch(prepareCtx, cmd.ID, req)
	if err != nil {
		return nil, false, interrupted("switch could not be prepared: %v", err)
	}
	// 허락을 구하기 직전에 읽는다. 그 뒤 프록시가 재시작하면 서버가 호출이 사라진 것으로 볼 수 있다.
	instanceCtx, cancelInstance := context.WithTimeout(ctx, callTimeout)
	defer cancelInstance()
	instance, err := a.Proxy.Instance(instanceCtx)
	if err != nil {
		return nil, false, interrupted("proxy is not available: %v", err)
	}
	// 서버가 정한 헬스체크 대기가 없으면 프록시 설정을 쓰고, 실제로 쓰는 값을 알린다.
	deployTimeout, drainTimeout := a.Proxy.Timeouts()
	if req.DeployTimeout > 0 {
		deployTimeout = req.DeployTimeout
	}
	info, _ := json.Marshal(protocol.SwitchGrantInfo{ProxyInstance: instance, DeployTimeout: deployTimeout, DrainTimeout: drainTimeout})
	if granted, err := a.grant(ctx, cmd.ID, handle, info, "granted"); err != nil || !granted {
		return nil, !granted && err == nil, err
	}
	// 허락받은 뒤의 모르는 오류는 확실한 실패로 보고하지 않는다. 판정은 서버가 조회 결과로 한다.
	// 서버보다 늦게 재기 시작하고 단조 시계로 재므로 서버의 판정 기한보다 먼저 끝나지 않는다.
	started := time.Now()
	limit := deploy.SwitchDeadline(started, deployTimeout, drainTimeout).Sub(started)
	switchCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	startErr := a.Proxy.StartSwitch(switchCtx, handle)
	if startErr != nil {
		a.Log.Warn("switch start returned an error; observing", "command", cmd.ID, "error", startErr)
	}
	var observeErr error
	for {
		obs, err := a.Proxy.Observe(switchCtx, cmd.ID, handle, req.AppName)
		res := protocol.NewSwitchResult(obs)
		if err == nil && !res.TargetKnown {
			err = errors.New("proxy target could not be read")
		}
		observeErr = err
		switch {
		case err != nil:
			a.Log.Warn("observe switch failed; retrying", "command", cmd.ID, "error", err)
		case obs.Call == deploy.CallRunning:
			// 아직 정할 수 없다.
		case obs.Call == deploy.CallNotStarted && (startErr == nil || elapsedSince(started) < grantWindow):
			// 시작 요청이 아직 반영되지 않았을 수 있다.
		case obs.Call == deploy.CallSucceeded, obs.Call == deploy.CallRejected:
			a.hold(ctx, "switched")
			return res, false, nil
		default:
			// 프록시 안에서 계속될 수 있어 결과를 모른다고 알린다. 서버가 조회로 확정한다.
			return nil, false, fmt.Errorf("switch call was not seen to finish (call %s)", obs.Call)
		}
		select {
		case <-switchCtx.Done():
		case <-time.After(observeInterval):
			continue
		}
		if ctx.Err() != nil {
			return nil, false, fmt.Errorf("switch interrupted: %w", ctx.Err())
		}
		reason := "the switch call did not finish"
		if observeErr != nil {
			reason = observeErr.Error()
		}
		return nil, false, fmt.Errorf("switch result unknown: no result within %s after the switch started: %s", limit, reason)
	}
}

func (a *Agent) ensureProxyAttached(ctx context.Context, container string) error {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return a.ProxyNetworks.EnsureProxyAttached(callCtx, container)
}

// grant는 실행을 시작해도 되는지 서버에 묻는다. 허락받지 못했으면 (false, nil)이다.
// 묻지 못했거나 grantWindow가 지났으면 중단으로 하지 못한 실패다. holdAt은 시험 지점이다.
func (a *Agent) grant(ctx context.Context, commandID, handle string, info json.RawMessage, holdAt string) (bool, error) {
	asked := time.Now()
	req := protocol.GrantRequest{InstanceID: a.InstanceID, Handle: handle, Info: info}
	ask := func() (protocol.GrantResponse, error) {
		attempt, cancel := context.WithTimeout(ctx, grantAttemptTimeout)
		defer cancel()
		return a.Server.Grant(attempt, commandID, req)
	}
	resp, err := ask()
	if err != nil && ctx.Err() == nil {
		// 응답만 유실됐을 수 있다. 서버는 같은 명령에 허락 제한 시간 안에서 같은 답을 준다.
		a.Log.Warn("asking for permission failed; asking once more", "command", commandID, "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(grantRetryDelay):
		}
		resp, err = ask()
		// 앞선 허락이 서버에 남아 있을 수 있어, 실행하지 않았다고 알려 닫는다.
		if err == nil && !resp.Granted {
			return false, interrupted(deploy.NotStarted + "permission denied after a lost response")
		}
	}
	if err != nil {
		return false, interrupted(deploy.NotStarted+"could not ask the server for permission: %v", err)
	}
	if !resp.Granted {
		return false, nil
	}
	if holdAt != "" {
		a.hold(ctx, holdAt)
	}
	if elapsedSince(asked) > grantWindow {
		return false, interrupted(deploy.NotStarted+"more than %s passed since permission was requested", grantWindow)
	}
	return true, nil
}

// interrupted는 중단 때문에 시작하지 못한 실패다.
func interrupted(format string, args ...any) *deploy.Failure {
	failure := deploy.Failf(format, args...)
	failure.Interrupted = true
	return failure
}

// elapsedSince는 단조 시계와 벽시계 가운데 더 많이 흐른 쪽으로 잰다. 절전 중에는 단조 시계가 멈출 수 있다.
func elapsedSince(start time.Time) time.Duration {
	monotonic := time.Since(start)
	wall := time.Now().Round(0).Sub(start.Round(0))
	return max(monotonic, wall)
}

// report는 결과를 보낸다. 같은 명령의 결과는 한 번만 반영되므로 일시적 오류면 다시 보낸다.
func (a *Agent) report(ctx context.Context, log *slog.Logger, commandID string, result any, execErr error) {
	req := protocol.ResultRequest{InstanceID: a.InstanceID, Outcome: protocol.OutcomeOK}
	var failure *deploy.Failure
	switch {
	case errors.As(execErr, &failure):
		req.Outcome, req.Reason = protocol.OutcomeFailed, failure.Reason
	case execErr != nil:
		req.Outcome, req.Reason = protocol.OutcomeUnknown, execErr.Error()
	}
	built, build := result.(deploy.BuildResult)
	if build && execErr != nil {
		req.Reason = a.BuildSecrets.Redact(req.Reason)
		if built.Detail != nil {
			detail := *built.Detail
			detail.Output = a.BuildSecrets.Redact(detail.Output)
			built.Detail = &detail
			result = built
		}
	}
	if result != nil && (build || req.Outcome != protocol.OutcomeUnknown) {
		req.Result, _ = json.Marshal(result)
	}
	log.Info("command finished", "outcome", req.Outcome, "reason", req.Reason)

	// 서버가 응답할 때까지 보내고, 종료 신호 뒤에만 시간을 제한한다.
	sendCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(reportTimeout, cancel) })
	defer stop()
	backoff := time.Second
	for attempt := 1; sendCtx.Err() == nil; attempt++ {
		attemptCtx, stop := context.WithTimeout(sendCtx, reportAttemptTimeout)
		err := a.Server.Result(attemptCtx, commandID, req)
		stop()
		if err == nil {
			return
		}
		if !retryable(err) {
			log.Warn("giving up sending result", "attempt", attempt, "error", err)
			return
		}
		log.Warn("sending result failed", "attempt", attempt, "error", err)
		// 여러 에이전트가 한꺼번에 재시도하지 않게 한다.
		delay := backoff/2 + rand.N(backoff/2) // #nosec G404 -- 재시도 지터에는 암호학적 난수가 필요 없다.
		sleep(sendCtx, delay)
		backoff = min(2*backoff, 8*time.Second)
	}
	log.Warn("result delivery deadline exceeded")
}
