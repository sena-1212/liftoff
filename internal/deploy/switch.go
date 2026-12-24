package deploy

import (
	"slices"
	"time"
)

// CallState는 프록시에 보낸 전환 호출이 어디까지 갔는지다.
type CallState string

const (
	// 준비만 하고 시작하지 않았다.
	CallNotStarted CallState = "not_started"
	// 아직 돌아오지 않았다.
	CallRunning CallState = "running"
	// 프록시가 성공을 돌려줬다.
	CallSucceeded CallState = "succeeded"
	// 프록시가 오류를 돌려줬거나(사유 코드가 있다) 닿지 못했다. 이 호출은 대상을 바꾸지 않는다.
	CallRejected CallState = "rejected"
	// 호출한 쪽이 결과를 남기지 못하고 끝났다. 프록시 안에서는 진행 중일 수 있다.
	CallLost CallState = "lost"
	// 호출에 대한 정보가 남아 있지 않다.
	CallMissing CallState = "missing"
)

// SwitchObservation은 전환 호출과 프록시를 조회한 결과다.
type SwitchObservation struct {
	Code   ReasonCode
	Call   CallState
	Reason string // CallRejected일 때 프록시가 준 오류 문구
	// 프록시 프로세스를 구별하는 값. 프록시가 재시작하면 바뀐다.
	ProxyInstance string
	// 호출이 요청을 보내기 전에 남긴 프록시의 값. 비어 있으면 요청을 보낸 적이 없다.
	CallProxy string
	// false면 프록시의 현재 대상을 조회하지 못했다.
	TargetKnown bool
	Targets     []string // 현재 대상 컨테이너. 대상이 없으면 비어 있다
}

// SwitchGrant는 실행 시작을 허락한 전환이다.
type SwitchGrant struct {
	DeploymentID int64
	// 이 전환이 설치하려는 프록시 대상 전체.
	Containers []string
	// 그 가운데 새로 넣는 컨테이너. 작업마다 고유하다.
	Added         []string
	ProxyInstance string // 허락할 때의 프록시 프로세스
	// 에이전트는 이 시각 뒤에는 호출을 시작하지 않는다.
	StartBy time.Time
	// 정상이라면 이 시각 뒤에는 이 전환이 대상을 바꾸지 않는다(SwitchDeadline).
	Deadline time.Time
}

const (
	// 허락한 뒤 에이전트가 실행을 시작할 수 있는 시간.
	GrantTimeout = 10 * time.Second
	// 전환 판정 기한에 더하는 여유.
	SwitchMargin = 10 * time.Second
)

// SwitchDeadline은 grantedAt에 허락한 전환의 판정 기한이다.
func SwitchDeadline(grantedAt time.Time, deployTimeout, drainTimeout time.Duration) time.Time {
	return grantedAt.Add(GrantTimeout + deployTimeout + drainTimeout + SwitchMargin)
}

// Verdict는 전환 결과의 판정이다.
type Verdict string

const (
	SwitchSucceeded Verdict = "succeeded"
	SwitchFailed    Verdict = "failed"
	// 아직 정할 수 없다. 다시 조회해야 한다.
	SwitchUndetermined Verdict = "undetermined"
)

// Judgement는 판정과 그에 따른 처리다.
type Judgement struct {
	Code    ReasonCode
	Detail  *ReasonDetail
	Verdict Verdict
	Reason  string
	// true면 실패로 정했더라도 새 컨테이너를 지우면 안 된다. 호출이 끝났다는 근거 없이 시간으로 정한 경우다.
	KeepContainer bool
	// 성공일 때 false면 이전 대상이 드레인 중일 수 있어 이전 컨테이너를 지우면 안 된다.
	Drained bool
	// 호출이 끝났다는 근거가 없어 늦게 전환될 수 있다. 새 컨테이너를 일시 정지하고 대상을 다시 읽으면 정할 수 있다.
	Unconfirmed bool
	// 실패일 때, 요청이 거절된 것이 아니라 중단으로 사라졌다. 다시 하면 될 수 있다.
	Lost bool
}

// SameContainers는 프록시의 대상이 containers와 같은지 순서와 상관없이 본다. containers가 비어 있으면 false다.
func SameContainers(containers, targets []string) bool {
	return len(containers) > 0 && slices.Equal(slices.Sorted(slices.Values(containers)), slices.Sorted(slices.Values(targets)))
}

// JudgeSwitch는 허락한 전환이 실제로 일어났는지 정한다. now는 obs를 조회한 때보다 늦으면 안 된다.
// 설치하려는 목록이 대상으로 조회되면 성공이다. 이전 대상이면 호출이 끝났다는 근거가 있을 때 실패로 정하고,
// 근거가 없으면 Deadline 뒤에만 실패로 정하고 새 컨테이너는 남긴다(Unconfirmed).
func JudgeSwitch(grant SwitchGrant, obs SwitchObservation, now time.Time) Judgement {
	if !obs.TargetKnown {
		return Judgement{Verdict: SwitchUndetermined, Reason: "proxy target could not be read"}
	}
	// 호출이 돈 프록시와 지금의 프록시가 다르면 그 호출은 끝났다. 값이 없으면 요청을 보낸 적이 없다.
	restarted := obs.ProxyInstance != grant.ProxyInstance
	if obs.CallProxy != "" {
		restarted = obs.CallProxy != obs.ProxyInstance
	}
	expired := !now.Before(grant.Deadline)
	if SameContainers(grant.Containers, obs.Targets) {
		// 전환 호출은 드레인이 끝난 뒤 돌아온다. 아직 돌고 있으면 기한이 지났어도 드레인을 기다리는 중이다.
		drained := obs.Call == CallSucceeded || (obs.Call != CallRunning && (expired || restarted))
		return Judgement{Verdict: SwitchSucceeded, Drained: drained}
	}
	switch {
	case obs.Call == CallRejected:
		return Judgement{Verdict: SwitchFailed, Reason: obs.Reason, Code: obs.Code, Lost: obs.Code == ""}
	case obs.Call == CallSucceeded:
		// 전환한 뒤에 다른 것이 설치됐거나, 프록시가 재시작하며 상태를 잃었다.
		return Judgement{Verdict: SwitchFailed, Reason: "proxy target is not the new container after the switch returned", Lost: restarted}
	case obs.Call == CallRunning:
		// 프록시가 재시작하면 그 안의 호출도 끝나므로, 돌고 있는 호출은 지금의 프록시에 있다.
		return Judgement{Verdict: SwitchUndetermined, Reason: "switch call is still running"}
	case obs.Call == CallNotStarted && now.Before(grant.StartBy):
		// 프록시가 재시작했어도 새 프록시에서 시작될 수 있다.
		return Judgement{Verdict: SwitchUndetermined, Reason: "switch call has not started yet"}
	case obs.Call == CallNotStarted:
		// 요청이 간 적이 없어 기한을 기다리지 않는다.
		// 새 컨테이너를 지우면 호출이 늦게 시작돼도 헬스체크를 통과하지 못한다.
		return Judgement{Verdict: SwitchFailed, Reason: "switch call was never started", Unconfirmed: true, Lost: true}
	case restarted:
		// 프록시가 재시작되면 진행 중이던 전환은 사라진다.
		return Judgement{Verdict: SwitchFailed, Reason: "proxy restarted before the switch completed", Lost: true}
	case !expired:
		return Judgement{Verdict: SwitchUndetermined, Reason: "switch result is not known yet", Unconfirmed: true}
	default:
		return Judgement{
			Verdict:       SwitchFailed,
			Reason:        "switch did not complete before its deadline",
			KeepContainer: true,
			Unconfirmed:   true,
			Lost:          true,
		}
	}
}
