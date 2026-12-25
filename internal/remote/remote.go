// Package remote는 배포 흐름을 에이전트 명령으로 실행한다. 명령을 DB에 쌓고 결과를 기다린다.
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
)

// Executor는 배포 기록 하나의 일을 에이전트에게 시킨다.
// deploy.Builder, deploy.Runtime, deploy.Proxy, deploy.Recorder를 구현한다.
type Executor struct {
	q   ExecutionQueue
	job queue.Job
	// 0보다 크면 에이전트가 그 안에 가져가지 않은 명령을 무효로 한다. 확정·점검·정리에만 쓴다.
	deliverWithin time.Duration
	undelivered   bool
}

func For(q ExecutionQueue, job queue.Job) *Executor { return &Executor{q: q, job: job} }

// Undelivered는 에이전트가 기한 안에 가져가지 않아 무효로 한 명령이 있었는지다.
func (e *Executor) Undelivered() bool { return e.undelivered }

var (
	_ deploy.Builder  = (*Executor)(nil)
	_ deploy.Runtime  = (*Executor)(nil)
	_ deploy.Proxy    = (*Executor)(nil)
	_ deploy.Recorder = (*Executor)(nil)
)

// run은 명령을 만들고 끝날 때까지 기다린다. 확실한 실패는 deploy.Failure, 실행됐는지 모르면 일반 오류다.
func (e *Executor) run(ctx context.Context, kind queue.CommandKind, payload any) (queue.Command, error) {
	id, err := e.q.CreateCommand(ctx, e.job, kind, payload)
	if err != nil {
		return queue.Command{}, fmt.Errorf("create %s command: %w", kind, err)
	}
	return e.wait(ctx, kind, id)
}

// wait는 명령이 끝날 때까지 기다린다. 오류의 뜻은 run과 같다.
func (e *Executor) wait(ctx context.Context, kind queue.CommandKind, id string) (queue.Command, error) {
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
	req.NeedsSourceCredential, req.HasEnv = e.job.OwnerID != 0, e.job.HasEnv
	id, err := e.q.CreateCommand(ctx, e.job, queue.CommandBuild, req)
	if err != nil {
		return deploy.BuildResult{}, fmt.Errorf("create build command: %w", err)
	}
	return e.waitBuild(ctx, id)
}

// waitBuild는 빌드 명령의 결과를 기다린다. 실행되지 않았거나 결과를 알 수 없게 끝났으면 deploy.ErrBuildLost다.
// 에이전트를 잃은 것(queue.ErrAgentLost)은 다시 연결되면 이어질 수 있어 그대로 돌려준다.
func (e *Executor) waitBuild(ctx context.Context, id string) (deploy.BuildResult, error) {
	cmd, err := e.wait(ctx, queue.CommandBuild, id)
	var result protocol.BuildResult
	decodeErr := json.Unmarshal(cmd.Result, &result)
	if err != nil {
		if decodeErr != nil {
			result = deploy.BuildResult{}
		}
		var failure *deploy.Failure
		switch {
		case errors.As(err, &failure):
			failure.Code, failure.Detail = result.Code, result.Detail
			if failure.Code == "" && (failure.Reason == deploy.SourceCredentialUnreachable || strings.HasPrefix(failure.Reason, deploy.NotStarted)) {
				return deploy.BuildResult{}, fmt.Errorf("%w: %s", deploy.ErrBuildLost, failure.Reason)
			}
		case cmd.ID != "":
			return deploy.BuildResult{}, fmt.Errorf("%w: %w", deploy.ErrBuildLost, err)
		}
		return result, err
	}
	if decodeErr != nil || result.Image == "" {
		return deploy.BuildResult{}, fmt.Errorf("%w: build command %s returned no image", deploy.ErrBuildLost, cmd.ID)
	}
	return result, nil
}

// Start는 에이전트에게 컨테이너를 띄우게 한다. 중단 때문에 못 띄웠으면 deploy.Failure가 아닌 오류다.
func (e *Executor) Start(ctx context.Context, spec deploy.ContainerSpec) error {
	spec.HasEnv = e.job.HasEnv
	cmd, err := e.run(ctx, queue.CommandStart, spec)
	var failure *deploy.Failure
	if !errors.As(err, &failure) {
		return err
	}
	if interrupted(cmd) {
		return fmt.Errorf("start command %s was interrupted: %s", cmd.ID, failure.Reason)
	}
	return startFailure(cmd)
}

// startFailure는 실패로 끝난 실행 명령의 이유다.
func startFailure(cmd queue.Command) *deploy.Failure {
	failure := deploy.Failf("%s", cmd.Reason)
	var result protocol.StartResult
	if json.Unmarshal(cmd.Result, &result) == nil {
		failure.Permanent, failure.Code = result.ImageMissing, result.Code
	}
	return failure
}

// Remove는 에이전트에게 컨테이너를 지우게 한다. 종료 대기는 그 컨테이너를 만든 배포의 값을 넘긴다.
func (e *Executor) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	stop := deploy.ResolveRemoveOptions(opts).StopTimeout
	_, err := e.run(ctx, queue.CommandRemove, protocol.RemovePayload{Container: name, AppName: e.job.AppName, StopTimeout: stop})
	return err
}

// Switch는 에이전트에게 전환을 시키고, 조회한 결과로 실제로 일어났는지 판정한다.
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
		if failure != nil && interrupted(cmd) {
			return fmt.Errorf("switch command %s was interrupted: %s", cmd.ID, failure.Reason)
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
		// 이전 대상이 드레인 중일 수 있다. 성공으로 답하면 흐름이 이전 컨테이너를 바로 지운다.
		return fmt.Errorf("switch command %s: traffic is switched but the previous target may still be draining", cmd.ID)
	case judgement.Lost:
		return fmt.Errorf("switch command %s was lost: %s", cmd.ID, judgement.Reason)
	case judgement.Verdict == deploy.SwitchFailed:
		return &deploy.Failure{Reason: judgement.Reason, Code: judgement.Code, Detail: judgement.Detail, KeepContainer: judgement.KeepContainer}
	default:
		return fmt.Errorf("switch command %s: %s", cmd.ID, judgement.Reason)
	}
}

// Judge는 끝난 프록시 호출 명령(전환, 재등록)의 결과를 판정한다.
// 명령을 만든 때를 판정 시각으로 써, 이 조회만으로는 기한이 지났다고 결론 내리지 않는다.
func Judge(cmd queue.Command) (deploy.Judgement, error) {
	var res protocol.SwitchResult
	if err := json.Unmarshal(cmd.Result, &res); err != nil {
		return deploy.Judgement{}, fmt.Errorf("%s command %s has no observation: %w", cmd.Kind, cmd.ID, err)
	}
	return JudgeObserved(cmd, res.Observation(), cmd.CreatedAt)
}

// JudgeObserved는 허락받은 프록시 호출이 실제로 일어났는지를 obs로 판정한다. now는 조회 명령을 만든 때의 DB 시각이다.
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

// grantOf는 허락받은 프록시 호출의 판정 기준과, 허락 때 에이전트가 알려 준 값을 읽는다.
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
		DeploymentID:  req.DeploymentID,
		Containers:    req.Containers,
		Added:         req.Added,
		ProxyInstance: info.ProxyInstance,
		StartBy:       cmd.GrantedAt.Add(queue.GrantTimeout),
		Deadline:      deploy.SwitchDeadline(*cmd.GrantedAt, info.DeployTimeout, info.DrainTimeout),
	}, info, nil
}

// Observe는 프록시 호출(callID, handle)의 상태와 앱의 현재 대상을 조회한다. callID가 비어 있으면 대상만 본다.
// 확정이 쓰므로 프록시의 네트워크 연결은 바꾸지 않는다.
func (e *Executor) Observe(ctx context.Context, callID, handle string) (deploy.SwitchObservation, queue.Command, error) {
	return e.observe(ctx, protocol.ObservePayload{AppName: e.job.AppName, CallID: callID, Handle: handle})
}

// CheckTarget은 주기 점검의 조회다. 현재 대상과 serving 컨테이너의 상태를 읽고, 프록시를 그 앱 네트워크에 붙인다.
// serving이 비어 있으면 대상만 조회한다. 옛 에이전트는 컨테이너 상태를 알리지 않는다.
func (e *Executor) CheckTarget(ctx context.Context, serving string) (protocol.ObserveResult, error) {
	res, _, err := e.inspect(ctx, protocol.ObservePayload{
		AppName: e.job.AppName, EnsureNetworkFor: serving, InspectContainer: serving,
	})
	return res, err
}

// ObserveContainer는 확정의 조회다. 현재 대상과 container의 상태를 읽고 네트워크 연결은 바꾸지 않는다.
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

// Restart는 에이전트에게 멈춘 컨테이너를 다시 시작하게 하고, 한 일과 마지막으로 읽은 상태를 돌려준다.
// 마지막 재시작에서 간격이 지나지 않았으면 허락받지 못해 오류다.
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

// Register는 프록시가 잃은 앱의 대상을 다시 등록하게 하고, 전환과 같은 방법으로 판정한다.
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

// Sweep은 그 앱의 남은 컨테이너 가운데 plan의 후보를 지우게 한다.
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

// Prune은 그 앱의 이미지 가운데 keep에 없는 것을 지우게 한다.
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

// Abort는 끝났는지 모르는 전환의 새 컨테이너를 일시 정지해 결과를 확정하게 한다.
// 그 컨테이너가 프록시의 대상이면 그대로 두고 true를 돌려준다.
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
