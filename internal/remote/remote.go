// Package remote는 배포 흐름의 Builder·Runtime·Proxy를 에이전트 명령으로 실행한다.
// 서버는 명령을 DB에 쌓고 결과를 기다리며, 에이전트가 그 머신에서 실제 일을 한다.
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
)

// Executor는 가져간 배포 기록 한 건의 일을 에이전트에게 시킨다.
// deploy.Builder, deploy.Runtime, deploy.Proxy, deploy.Recorder를 구현한다.
type Executor struct {
	q   ExecutionQueue
	job queue.Job
	// deliverWithin이 0보다 크면 에이전트가 그 안에 가져가지 않은 명령을 무효로 하고 기다리지 않는다.
	// 확정·점검·정리에만 쓴다. 배포는 에이전트의 자리를 기다리는 것이 정상이다.
	deliverWithin time.Duration
	// undelivered는 기한 안에 전달되지 않아 무효로 한 명령이 있었는지다.
	undelivered bool
}

// For는 job을 위한 Executor를 만든다.
func For(q ExecutionQueue, job queue.Job) *Executor { return &Executor{q: q, job: job} }

// Undelivered는 에이전트가 기한 안에 가져가지 않아 무효로 한 명령이 있었는지다.
func (e *Executor) Undelivered() bool { return e.undelivered }

var (
	_ deploy.Builder  = (*Executor)(nil)
	_ deploy.Runtime  = (*Executor)(nil)
	_ deploy.Proxy    = (*Executor)(nil)
	_ deploy.Recorder = (*Executor)(nil)
)

// run은 명령을 만들고 끝날 때까지 기다린다. 에이전트가 확실한 실패를 알리면 deploy.Failure를,
// 실행됐는지 알 수 없으면 일반 오류를 돌려준다.
func (e *Executor) run(ctx context.Context, kind queue.CommandKind, payload any) (queue.Command, error) {
	id, err := e.q.CreateCommand(ctx, e.job, kind, payload)
	if err != nil {
		return queue.Command{}, fmt.Errorf("create %s command: %w", kind, err)
	}
	cmd, err := e.q.WaitCommandWithin(ctx, id, e.deliverWithin)
	if errors.Is(err, queue.ErrNotDelivered) {
		e.undelivered = true
	}
	if err != nil {
		return queue.Command{}, fmt.Errorf("wait for %s command %s: %w", kind, id, err)
	}
	switch {
	case cmd.Status == queue.CommandVoid:
		return cmd, fmt.Errorf("%s command %s was voided", kind, id)
	case cmd.Outcome == queue.OutcomeFailed:
		return cmd, deploy.Failf("%s", cmd.Reason)
	case cmd.Outcome != queue.OutcomeOK:
		return cmd, fmt.Errorf("%s command %s: outcome unknown: %s", kind, id, cmd.Reason)
	}
	return cmd, nil
}

// Build는 에이전트에게 이미지를 만들게 한다.
func (e *Executor) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	req.NeedsSourceCredential = e.job.OwnerID != 0
	cmd, err := e.run(ctx, queue.CommandBuild, req)
	var result protocol.BuildResult
	decodeErr := json.Unmarshal(cmd.Result, &result)
	if err != nil {
		if decodeErr != nil {
			return deploy.BuildResult{}, err
		}
		var failure *deploy.Failure
		if errors.As(err, &failure) {
			failure.Code, failure.Detail = result.Code, result.Detail
		}
		return result, err
	}
	if decodeErr != nil || result.Image == "" {
		return deploy.BuildResult{}, fmt.Errorf("build command %s returned no image", cmd.ID)
	}
	return result, nil
}

// Start는 에이전트에게 컨테이너를 띄우게 한다.
func (e *Executor) Start(ctx context.Context, spec deploy.ContainerSpec) error {
	cmd, err := e.run(ctx, queue.CommandStart, spec)
	var failure *deploy.Failure
	var result protocol.StartResult
	if errors.As(err, &failure) && json.Unmarshal(cmd.Result, &result) == nil {
		failure.Permanent, failure.Code = result.ImageMissing, result.Code
	}
	return err
}

// Remove는 에이전트에게 컨테이너를 지우게 한다.
// 종료 대기는 opts가 정한 값을 에이전트에 보낸다. 컨테이너는 그것을 만든 배포가 정한 값으로 멈추므로, 부르는 쪽이 그 값을 넘긴다.
func (e *Executor) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	stop := deploy.ResolveRemoveOptions(opts).StopTimeout
	_, err := e.run(ctx, queue.CommandRemove, protocol.RemovePayload{Container: name, AppName: e.job.AppName, StopTimeout: stop})
	return err
}

// Switch는 에이전트에게 전환을 시키고, 에이전트가 조회한 결과로 전환이 실제로 일어났는지 판정한다.
func (e *Executor) Switch(ctx context.Context, req deploy.SwitchRequest) error {
	payload, err := protocol.NewSwitchPayload(req)
	if err != nil {
		return err
	}
	cmd, err := e.run(ctx, queue.CommandSwitch, payload)
	if err != nil {
		var failure *deploy.Failure
		if errors.As(err, &failure) && cmd.GrantedAt != nil {
			// 허락한 뒤의 실패 보고는 그대로 믿지 않는다. 전환이 시작됐을 수 있다.
			return fmt.Errorf("switch command %s failed after it was granted: %s", cmd.ID, failure.Reason)
		}
		return err
	}
	judgement, err := Judge(cmd)
	if err != nil {
		return err
	}
	switch {
	case judgement.Verdict == deploy.SwitchSucceeded && judgement.Drained:
		return nil
	case judgement.Verdict == deploy.SwitchSucceeded:
		// 전환은 됐지만 이전 대상이 드레인 중일 수 있다. 성공으로 돌아가면 흐름이 이전 컨테이너를 바로 지우므로 확인에 맡긴다.
		return fmt.Errorf("switch command %s: traffic is switched but the previous target may still be draining", cmd.ID)
	case judgement.Verdict == deploy.SwitchFailed:
		return &deploy.Failure{Reason: judgement.Reason, Code: judgement.Code, Detail: judgement.Detail, KeepContainer: judgement.KeepContainer}
	default:
		return fmt.Errorf("switch command %s: %s", cmd.ID, judgement.Reason)
	}
}

// Judge는 끝난 프록시 호출 명령(전환, 재등록)의 허락 정보와 그 명령이 보낸 조회 결과로 호출의 결과를 판정한다.
// 조회는 명령을 만든 뒤에 한 것이므로 그때를 판정 시각으로 쓴다. 그래서 이 명령이 보낸 조회만으로는
// 기한이 지났다는 결론(시간 경과로 정한 실패, 드레인 완료)을 내리지 않는다.
func Judge(cmd queue.Command) (deploy.Judgement, error) {
	var res protocol.SwitchResult
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return deploy.Judgement{}, fmt.Errorf("%s command %s has no observation: %w", cmd.Kind, cmd.ID, err)
	}
	return JudgeObserved(cmd, res.Observation(), cmd.CreatedAt)
}

// JudgeObserved는 허락받은 프록시 호출(전환, 재등록)이 실제로 일어났는지를 조회 결과 obs로 판정한다.
// 정상 경로와 중단 뒤의 확정이 같은 판정을 쓴다. now는 obs를 조회시킨 명령을 만든 때의 DB 시각이다.
func JudgeObserved(cmd queue.Command, obs deploy.SwitchObservation, now time.Time) (deploy.Judgement, error) {
	grant, _, err := grantOf(cmd)
	if err != nil {
		return deploy.Judgement{}, err
	}
	j := deploy.JudgeSwitch(grant, obs, now)
	if j.Code == deploy.HealthFailed {
		var payload protocol.SwitchPayload
		if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
			return deploy.Judgement{}, err
		}
		j.Detail = &deploy.ReasonDetail{Port: payload.Port, Path: payload.HealthPath}
	}
	return j, nil
}

// grantOf는 허락받은 프록시 호출의 판정 기준과 허락 때 에이전트가 알려 준 값을 읽는다.
func grantOf(cmd queue.Command) (deploy.SwitchGrant, protocol.SwitchGrantInfo, error) {
	var info protocol.SwitchGrantInfo
	if cmd.GrantedAt == nil {
		return deploy.SwitchGrant{}, info, fmt.Errorf("%s command %s was never granted", cmd.Kind, cmd.ID)
	}
	if err := json.Unmarshal(cmd.GrantInfo, &info); err != nil {
		return deploy.SwitchGrant{}, info, fmt.Errorf("%s command %s has no grant info: %w", cmd.Kind, cmd.ID, err)
	}
	var payload protocol.SwitchPayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return deploy.SwitchGrant{}, info, fmt.Errorf("%s command %s has no payload: %w", cmd.Kind, cmd.ID, err)
	}
	req := payload.Request()
	return deploy.SwitchGrant{
		Containers:    req.Containers,
		Added:         req.Added,
		ProxyInstance: info.ProxyInstance,
		StartBy:       cmd.GrantedAt.Add(queue.GrantTimeout),
		Deadline:      deploy.SwitchDeadline(*cmd.GrantedAt, info.DeployTimeout, info.DrainTimeout),
	}, info, nil
}

// Observe는 에이전트에게 프록시 호출(callID, handle)의 상태와 앱의 현재 대상을 조회하게 한다.
// callID가 비어 있으면 현재 대상만 조회한다. 돌려준 명령의 CreatedAt은 조회를 시킨 때의 DB 시각이다.
// 확정이 쓰는 조회이므로 프록시의 네트워크 연결은 바꾸지 않는다.
func (e *Executor) Observe(ctx context.Context, callID, handle string) (deploy.SwitchObservation, queue.Command, error) {
	return e.observe(ctx, protocol.ObservePayload{AppName: e.job.AppName, CallID: callID, Handle: handle})
}

// CheckTarget은 주기 점검의 조회다. 앱의 현재 대상을 조회하면서, 프록시가 serving 컨테이너의 앱 네트워크에
// 붙어 있지 않으면 에이전트가 붙인다. serving 컨테이너의 상태도 읽게 한다(옛 에이전트는 알리지 않는다).
// serving이 비어 있으면 대상만 조회한다.
func (e *Executor) CheckTarget(ctx context.Context, serving string) (protocol.ObserveResult, error) {
	res, _, err := e.inspect(ctx, protocol.ObservePayload{
		AppName: e.job.AppName, EnsureNetworkFor: serving, InspectContainer: serving,
	})
	return res, err
}

// ObserveContainer는 확정의 조회다. 앱의 현재 대상과 container의 상태를 읽고, 프록시의 네트워크 연결은 바꾸지 않는다.
// 돌려준 명령의 Result는 그 조회 결과 그대로다.
func (e *Executor) ObserveContainer(ctx context.Context, container string) (protocol.ObserveResult, queue.Command, error) {
	return e.inspect(ctx, protocol.ObservePayload{AppName: e.job.AppName, InspectContainer: container})
}

func (e *Executor) inspect(ctx context.Context, payload protocol.ObservePayload) (protocol.ObserveResult, queue.Command, error) {
	var res protocol.ObserveResult
	cmd, err := e.run(ctx, queue.CommandObserve, payload)
	if err != nil {
		return res, cmd, err
	}
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return res, cmd, fmt.Errorf("observe command %s returned no observation: %w", cmd.ID, err)
	}
	return res, cmd, nil
}

// Restart는 에이전트에게 멈춘 컨테이너를 다시 시작하게 한다. 결과는 한 일과 마지막으로 읽은 상태다.
// 앱의 마지막 재시작 허락에서 간격이 지나지 않았으면 허락받지 못해 무효가 된다(오류).
// 이 명령을 모르는 옛 에이전트는 실패로 답하고 아무것도 하지 않는다.
func (e *Executor) Restart(ctx context.Context, container string) (protocol.RestartResult, error) {
	var res protocol.RestartResult
	cmd, err := e.run(ctx, queue.CommandRestart, protocol.RestartPayload{Container: container, AppName: e.job.AppName})
	if err != nil {
		return res, err
	}
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return res, fmt.Errorf("restart command %s returned no result: %w", cmd.ID, err)
	}
	return res, nil
}

func (e *Executor) observe(ctx context.Context, payload protocol.ObservePayload) (deploy.SwitchObservation, queue.Command, error) {
	var res protocol.SwitchResult
	cmd, err := e.run(ctx, queue.CommandObserve, payload)
	if err != nil {
		return deploy.SwitchObservation{}, cmd, err
	}
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return deploy.SwitchObservation{}, cmd, fmt.Errorf("observe command %s returned no observation: %w", cmd.ID, err)
	}
	return res.Observation(), cmd, nil
}

// Register는 에이전트에게 프록시가 잃은 앱의 대상을 다시 등록하게 하고, 그 등록이 일어났는지를 전환과 같은 방법으로 판정한다.
func (e *Executor) Register(ctx context.Context, req deploy.SwitchRequest) (deploy.Judgement, error) {
	payload, err := protocol.NewSwitchPayload(req)
	if err != nil {
		return deploy.Judgement{}, err
	}
	cmd, err := e.run(ctx, queue.CommandRegister, payload)
	if err != nil {
		return deploy.Judgement{}, err
	}
	return Judge(cmd)
}

// Sweep은 에이전트에게 그 앱의 남은 컨테이너 가운데 plan의 후보를 지우게 한다.
func (e *Executor) Sweep(ctx context.Context, plan queue.Sweep) (protocol.SweepResult, error) {
	var res protocol.SweepResult
	cmd, err := e.run(ctx, queue.CommandSweep, protocol.SweepPayload{
		AppID: e.job.AppID, AppName: e.job.AppName, Remove: plan.Remove, RemoveUnlessProxy: plan.RemoveUnlessProxy,
		StopTimeouts: plan.StopTimeouts,
	})
	if err != nil {
		return res, err
	}
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return res, fmt.Errorf("sweep command %s returned no result: %w", cmd.ID, err)
	}
	return res, nil
}

// Prune은 에이전트에게 그 앱의 이미지 가운데 keep에 없는 것을 지우게 한다. 이 명령을 모르는 옛 에이전트는
// 실패로 답하고 아무것도 지우지 않는다.
func (e *Executor) Prune(ctx context.Context, keep []string) (protocol.PruneResult, error) {
	var res protocol.PruneResult
	if keep == nil {
		keep = []string{} // 남길 것이 없다는 뜻을 null이 아닌 빈 목록으로 보낸다
	}
	cmd, err := e.run(ctx, queue.CommandPrune, protocol.PrunePayload{AppID: e.job.AppID, AppName: e.job.AppName, Keep: keep})
	if err != nil {
		return res, err
	}
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return res, fmt.Errorf("prune command %s returned no result: %w", cmd.ID, err)
	}
	return res, nil
}

// Abort는 에이전트에게 끝났는지 모르는 전환의 새 컨테이너를 일시 정지해 결과를 확정하게 한다.
// 그 컨테이너가 프록시의 대상이면 true를(그대로 둠), 아니면 false를(정지한 채로 둠) 돌려준다.
func (e *Executor) Abort(ctx context.Context, container string) (switched bool, err error) {
	var res protocol.AbortResult
	cmd, err := e.run(ctx, queue.CommandAbort, protocol.AbortPayload{Container: container, AppName: e.job.AppName})
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return false, fmt.Errorf("abort command %s returned no result: %w", cmd.ID, err)
	}
	return res.Switched, nil
}

// StageCompleted는 끝낸 단계를 기록한다.
func (e *Executor) StageCompleted(ctx context.Context, stage deploy.Stage, res deploy.Result) error {
	return e.q.StageCompleted(ctx, e.job, stage, res)
}

// Finished는 결과를 기록한다.
func (e *Executor) Finished(ctx context.Context, res deploy.Result) error {
	return e.q.Finish(ctx, e.job, res)
}
