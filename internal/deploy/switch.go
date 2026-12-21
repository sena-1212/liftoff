package deploy

import (
	"slices"
	"time"
)

// CallState는 프록시에 보낸 전환 호출 한 건이 어디까지 갔는지다.
type CallState string

const (
	// CallNotStarted: 호출을 준비만 하고 시작하지 않았다.
	CallNotStarted CallState = "not_started"
	// CallRunning: 호출이 아직 돌아오지 않았다.
	CallRunning CallState = "running"
	// CallSucceeded: 프록시가 성공을 돌려줬다.
	CallSucceeded CallState = "succeeded"
	// CallRejected: 프록시가 오류를 돌려줬거나 프록시에 닿지 못했다. 이 호출은 대상을 바꾸지 않는다.
	CallRejected CallState = "rejected"
	// CallLost: 호출한 쪽이 결과를 남기지 못하고 끝났다. 프록시 안에서는 계속 진행 중일 수 있다.
	CallLost CallState = "lost"
	// CallMissing: 호출에 대한 정보가 남아 있지 않다.
	CallMissing CallState = "missing"
)

// SwitchObservation은 전환 호출과 프록시를 조회한 결과다.
type SwitchObservation struct {
	Code   ReasonCode
	Call   CallState
	Reason string // CallRejected일 때 프록시가 준 오류 문구
	// ProxyInstance는 프록시 프로세스를 구별하는 값이다. 프록시가 재시작하면 바뀐다.
	ProxyInstance string
	// CallProxy는 호출이 프록시에 요청을 보내기 전에 남긴, 자기가 도는 프록시의 값이다. 프록시가 재시작하면 그 안의
	// 호출도 끝나므로 이 값은 요청을 받은 프록시를 가리킨다. 빈 값이면 호출이 아직 요청을 보낸 적이 없다.
	CallProxy string
	// TargetKnown이 false면 프록시의 현재 대상을 조회하지 못한 것이다.
	TargetKnown bool
	Targets     []string // 현재 대상 컨테이너. 대상이 없으면 비어 있다
}

// SwitchGrant는 실행 시작을 허락한 전환이다.
type SwitchGrant struct {
	// Containers는 이 전환이 설치하려는 프록시 대상 전체다.
	Containers []string
	// Added는 그 가운데 이 전환이 새로 넣는 컨테이너다. 작업마다 고유하다.
	Added         []string
	ProxyInstance string // 허락할 때의 프록시 프로세스
	// StartBy는 허락 시각 + 허락 제한 시간이다. 에이전트는 이 시각 뒤에는 호출을 시작하지 않는다.
	StartBy time.Time
	// Deadline은 허락 시각 + 허락 제한 시간 + 헬스체크 대기 시간 + 드레인 시간 + 여유다.
	// 정상이라면 이 시각 뒤에는 이 전환이 대상을 바꾸지 않는다.
	Deadline time.Time
}

const (
	// GrantTimeout은 실행 시작을 허락한 뒤 에이전트가 실행을 시작할 수 있는 시간이다. 서버가 허락할 때 쓴다.
	GrantTimeout = 10 * time.Second
	// SwitchMargin은 전환 판정 기한에 더하는 여유다.
	SwitchMargin = 10 * time.Second
)

// SwitchDeadline은 grantedAt에 허락한 전환의 판정 기한(SwitchGrant.Deadline)이다.
func SwitchDeadline(grantedAt time.Time, deployTimeout, drainTimeout time.Duration) time.Time {
	return grantedAt.Add(GrantTimeout + deployTimeout + drainTimeout + SwitchMargin)
}

// Verdict는 전환 결과의 판정이다.
type Verdict string

const (
	SwitchSucceeded Verdict = "succeeded"
	SwitchFailed    Verdict = "failed"
	// SwitchUndetermined: 아직 정할 수 없다. 다시 조회해야 한다.
	SwitchUndetermined Verdict = "undetermined"
)

// Judgement는 판정과 그에 따른 처리다.
type Judgement struct {
	Code    ReasonCode
	Detail  *ReasonDetail
	Verdict Verdict
	Reason  string
	// KeepContainer가 true면 실패로 정했더라도 새 컨테이너를 지우면 안 된다.
	// 호출이 끝났다는 근거 없이 시간 경과로 정한 경우이며, 프록시가 재시작할 때까지 유지한다.
	KeepContainer bool
	// Drained는 성공일 때만 뜻이 있다. false면 이전 대상이 아직 드레인 중일 수 있으므로 이전 컨테이너를 지우면 안 된다.
	Drained bool
	// Unconfirmed는 호출이 끝났다는 근거가 없어, 프록시가 그 호출로 아직(또는 늦게) 전환할 수 있다는 뜻이다.
	// 판정은 미정이거나, 시간 경과로 정한 실패다. 전환이라면 새 컨테이너를 일시 정지해 더는 전환될 수 없게 한 뒤
	// 대상을 다시 읽어 바로 정할 수 있다.
	Unconfirmed bool
}

// SameContainers는 프록시의 대상 targets가 containers와 같은지 순서와 상관없이 본다.
// containers가 비어 있으면 같다고 보지 않는다. 대상이 없는 프록시를 전환된 것으로 보지 않기 위해서다.
func SameContainers(containers, targets []string) bool {
	return len(containers) > 0 && slices.Equal(slices.Sorted(slices.Values(containers)), slices.Sorted(slices.Values(targets)))
}

// JudgeSwitch는 허락한 전환이 실제로 일어났는지 정한다. 정상 경로와 중단 뒤의 확정이 함께 쓴다.
// now는 obs를 조회한 때보다 늦지 않은 시각이어야 한다(조회를 시킨 때). 더 늦은 시각을 넘기면
// 기한 전에 한 조회로 기한 뒤의 결론을 내리게 된다.
//
// 새 컨테이너는 작업마다 고유하므로, 설치하려는 목록이 대상으로 조회되면 이 전환이 일어난 것이다.
// 이전 대상이 조회될 때는 호출이 끝났다는 근거(프록시의 응답을 받았거나, 허락 뒤에 프록시가 재시작됨)가
// 있어야 실패로 정한다. 근거가 없으면 Deadline이 지난 뒤에만 실패로 정하고 새 컨테이너는 남긴다.
// 근거 없이 내린 판정에는 Unconfirmed를 표시한다.
func JudgeSwitch(grant SwitchGrant, obs SwitchObservation, now time.Time) Judgement {
	if !obs.TargetKnown {
		return Judgement{Verdict: SwitchUndetermined, Reason: "proxy target could not be read"}
	}
	// 호출이 돈 프록시가 지금의 프록시와 다르면 그 호출은 재시작 전의 프록시에서 끝났다. 호출이 값을 남기지 않았으면
	// 요청을 보낸 적이 없으므로, 허락 때의 프록시와 비교해도 틀린 결론이 나지 않는다.
	restarted := obs.ProxyInstance != grant.ProxyInstance
	if obs.CallProxy != "" {
		restarted = obs.CallProxy != obs.ProxyInstance
	}
	expired := !now.Before(grant.Deadline)
	if SameContainers(grant.Containers, obs.Targets) {
		// 전환 호출은 드레인이 끝난 뒤 돌아온다. 호출이 성공으로 돌아왔거나, 드레인하던 프록시가 재시작했거나,
		// 기한(드레인 시간을 포함한다)이 지났으면 드레인은 끝났다. 호출이 아직 돌고 있으면 프록시가 재시작했거나
		// 기한이 지났더라도 지금의 프록시에서 드레인을 기다리는 중이다(허락받고 늦게 시작한 호출일 수 있다).
		drained := obs.Call == CallSucceeded || (obs.Call != CallRunning && (expired || restarted))
		return Judgement{Verdict: SwitchSucceeded, Drained: drained}
	}
	switch {
	case obs.Call == CallRejected:
		return Judgement{Verdict: SwitchFailed, Reason: obs.Reason, Code: obs.Code}
	case obs.Call == CallSucceeded:
		// 프록시는 성공을 돌려줬는데 대상이 다르다. 그 뒤에 다른 것이 설치됐다는 뜻이라 이 전환은 남지 않았다.
		return Judgement{Verdict: SwitchFailed, Reason: "proxy target is not the new container after the switch returned"}
	case obs.Call == CallRunning:
		// 호출이 돌고 있으면 프록시가 재시작했더라도 지금의 프록시에서 도는 것이다(재시작하면 그 안의 호출도 끝난다).
		return Judgement{Verdict: SwitchUndetermined, Reason: "switch call is still running"}
	case obs.Call == CallNotStarted && now.Before(grant.StartBy):
		// 허락받은 호출이 이제 시작될 수 있다. 프록시가 재시작했어도 새 프록시에서 시작된다.
		return Judgement{Verdict: SwitchUndetermined, Reason: "switch call has not started yet"}
	case obs.Call == CallNotStarted:
		// 시작할 수 있는 시간이 지났는데 시작한 적이 없다. 프록시에 요청이 간 적이 없으므로 기한을 기다리지 않는다.
		// 새 컨테이너를 지우면, 그 뒤에 호출이 잘못 시작되더라도 헬스체크를 통과하지 못해 대상이 바뀌지 않는다.
		return Judgement{Verdict: SwitchFailed, Reason: "switch call was never started", Unconfirmed: true}
	case restarted:
		// 프록시가 재시작되면 진행 중이던 전환은 사라진다.
		return Judgement{Verdict: SwitchFailed, Reason: "proxy restarted before the switch completed"}
	case !expired:
		return Judgement{Verdict: SwitchUndetermined, Reason: "switch result is not known yet", Unconfirmed: true}
	default:
		return Judgement{
			Verdict:       SwitchFailed,
			Reason:        "switch did not complete before its deadline",
			KeepContainer: true,
			Unconfirmed:   true,
		}
	}
}
