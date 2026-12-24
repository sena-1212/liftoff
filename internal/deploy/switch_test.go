package deploy

import (
	"testing"
	"time"
)

func TestJudgeSwitch(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	grant := SwitchGrant{Containers: []string{"new"}, Added: []string{"new"}, ProxyInstance: "p1", StartBy: now.Add(10 * time.Second), Deadline: now.Add(time.Minute)}
	startMissed := SwitchGrant{Containers: []string{"new"}, Added: []string{"new"}, ProxyInstance: "p1", StartBy: now.Add(-time.Second), Deadline: now.Add(time.Minute)}
	past := SwitchGrant{Containers: []string{"new"}, Added: []string{"new"}, ProxyInstance: "p1", StartBy: now.Add(-time.Minute), Deadline: now.Add(-time.Second)}
	obs := func(call CallState, target string) SwitchObservation {
		o := SwitchObservation{Call: call, ProxyInstance: "p1", TargetKnown: true}
		if target != "" {
			o.Targets = []string{target}
		}
		return o
	}
	restarted := func(call CallState, target string) SwitchObservation {
		o := obs(call, target)
		o.ProxyInstance = "p2"
		return o
	}

	ranIn := func(o SwitchObservation, proxy string) SwitchObservation {
		o.CallProxy = proxy
		return o
	}

	tests := []struct {
		name     string
		grant    SwitchGrant
		obs      SwitchObservation
		want     Verdict
		wantKeep bool
	}{
		{"succeeded and new target", grant, obs(CallSucceeded, "new"), SwitchSucceeded, false},
		{"rejected, old target", grant, obs(CallRejected, "old"), SwitchFailed, false},
		{"rejected on first deploy", grant, obs(CallRejected, ""), SwitchFailed, false},
		{"still running", grant, obs(CallRunning, "old"), SwitchUndetermined, false},
		{"still running past the deadline", past, obs(CallRunning, "old"), SwitchUndetermined, false},
		// 호출이 끝났다는 근거가 없어도 새 컨테이너가 대상이면 전환된 것이다.
		{"call lost but new target", grant, obs(CallLost, "new"), SwitchSucceeded, false},
		{"call missing but new target", past, obs(CallMissing, "new"), SwitchSucceeded, false},
		{"still draining with new target", grant, obs(CallRunning, "new"), SwitchSucceeded, false},
		// 근거 없이 이전 대상만 보이면 기한 전에는 정하지 않는다.
		{"call lost, old target, before deadline", grant, obs(CallLost, "old"), SwitchUndetermined, false},
		{"not started, may still start", grant, obs(CallNotStarted, "old"), SwitchUndetermined, false},
		// 시작할 수 있는 시간이 지나도록 시작하지 않은 호출은 기한을 기다리지 않고 실패로 정하고, 새 컨테이너도 남기지 않는다.
		{"not started, start time missed", startMissed, obs(CallNotStarted, "old"), SwitchFailed, false},
		// 기한이 지나면 실패로 정하되 새 컨테이너는 남긴다.
		{"call lost, old target, after deadline", past, obs(CallLost, "old"), SwitchFailed, true},
		{"call missing, old target, after deadline", past, obs(CallMissing, "old"), SwitchFailed, true},
		{"not started, after deadline", past, obs(CallNotStarted, ""), SwitchFailed, false},
		// 프록시가 재시작됐으면 복원된 대상이 최종이다.
		{"proxy restarted during health wait", grant, restarted(CallLost, "old"), SwitchFailed, false},
		{"proxy restarted during drain", grant, restarted(CallLost, "new"), SwitchSucceeded, false},
		// 대상을 읽지 못하면 정하지 않는다.
		{"target unknown", past, SwitchObservation{Call: CallRejected, ProxyInstance: "p1"}, SwitchUndetermined, false},
		{"succeeded but another target", grant, obs(CallSucceeded, "other"), SwitchFailed, false},
		// 프록시 인스턴스를 읽은 뒤 호출 전에 프록시가 재시작했으면 호출은 새 프록시에서 돈다.
		{"running in a restarted proxy", grant, restarted(CallRunning, "old"), SwitchUndetermined, false},
		{"not started in a restarted proxy, before deadline", grant, restarted(CallNotStarted, "old"), SwitchUndetermined, false},
		{"not started in a restarted proxy, after deadline", past, restarted(CallNotStarted, "old"), SwitchFailed, false},
		// 허락을 구한 뒤 호출 전에 프록시가 재시작했어도, 호출이 지금의 프록시에서 돌았으면 재시작으로 사라진 것이 아니다.
		{"call lost in the current proxy that restarted before the call", grant, ranIn(restarted(CallLost, "old"), "p2"), SwitchUndetermined, false},
		{"same, after deadline", past, ranIn(restarted(CallLost, "old"), "p2"), SwitchFailed, true},
		{"call ran in a proxy that has restarted since", grant, ranIn(restarted(CallLost, "old"), "p1"), SwitchFailed, false},
	}
	// 호출이 끝났다는 근거 없이 이전 대상만 본 판정(유실된 호출, 시작 시간을 놓친 호출)에만 Unconfirmed가 붙는다.
	unconfirmed := map[string]bool{
		"call lost, old target, before deadline":                        true,
		"not started, start time missed":                                true,
		"call lost, old target, after deadline":                         true,
		"call missing, old target, after deadline":                      true,
		"not started, after deadline":                                   true,
		"not started in a restarted proxy, after deadline":              true,
		"call lost in the current proxy that restarted before the call": true,
		"same, after deadline":                                          true,
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := JudgeSwitch(tt.grant, tt.obs, now)
			if got.Verdict != tt.want || got.KeepContainer != tt.wantKeep {
				t.Fatalf("JudgeSwitch() = %+v, want %s (keep %v)", got, tt.want, tt.wantKeep)
			}
			if got.Unconfirmed != unconfirmed[tt.name] {
				t.Fatalf("JudgeSwitch() = %+v, want unconfirmed %v", got, unconfirmed[tt.name])
			}
			if got.Verdict != SwitchSucceeded && got.Reason == "" && tt.obs.Call != CallRejected {
				t.Fatalf("no reason given for %s", got.Verdict)
			}
		})
	}
}

// 성공으로 정해도 이전 대상의 드레인이 끝났다는 근거가 있을 때만 Drained다.
func TestJudgeSwitchDrained(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	grant := SwitchGrant{Containers: []string{"new"}, Added: []string{"new"}, ProxyInstance: "p1", Deadline: now.Add(time.Minute)}
	tests := []struct {
		name      string
		call      CallState
		instance  string
		callProxy string
		now       time.Time
		want      bool
	}{
		{"call returned", CallSucceeded, "p1", "p1", now, true},
		{"call lost while draining", CallLost, "p1", "p1", now, false},
		{"call missing while draining", CallMissing, "p1", "", now, false},
		{"call still running", CallRunning, "p1", "p1", now, false},
		{"proxy restarted", CallLost, "p2", "p1", now, true},
		{"call still running in a restarted proxy", CallRunning, "p2", "", now, false},
		{"call lost while draining in a proxy that restarted before the call", CallLost, "p2", "p2", now, false},
		{"call lost, deadline reached", CallLost, "p1", "p1", grant.Deadline, true},
		{"call still running, deadline reached", CallRunning, "p1", "p1", grant.Deadline, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs := SwitchObservation{Call: tt.call, ProxyInstance: tt.instance, CallProxy: tt.callProxy, TargetKnown: true, Targets: []string{"new"}}
			got := JudgeSwitch(grant, obs, tt.now)
			if got.Verdict != SwitchSucceeded || got.Drained != tt.want {
				t.Fatalf("JudgeSwitch() = %+v, want succeeded with drained %v", got, tt.want)
			}
		})
	}
}

// 전환되지 않은 까닭이 중단인 것(Lost)과 거절인 것을 나눈다. 중단만 다시 할 수 있다.
func TestJudgeSwitchLost(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	started := SwitchGrant{Containers: []string{"new"}, Added: []string{"new"}, ProxyInstance: "p1", StartBy: now.Add(-time.Second), Deadline: now.Add(time.Minute)}
	expired := started
	expired.Deadline = now.Add(-time.Second)
	for _, tt := range []struct {
		name  string
		grant SwitchGrant
		obs   SwitchObservation
		want  bool
	}{
		{"health check failed", started, SwitchObservation{Call: CallRejected, Code: HealthFailed, ProxyInstance: "p1", CallProxy: "p1"}, false},
		{"settings conflict", started, SwitchObservation{Call: CallRejected, Code: Liftoff, ProxyInstance: "p1", CallProxy: "p1"}, false},
		{"request did not reach the proxy", started, SwitchObservation{Call: CallRejected, ProxyInstance: "p1", CallProxy: "p1"}, true},
		{"another target was installed later", started, SwitchObservation{Call: CallSucceeded, ProxyInstance: "p1", CallProxy: "p1"}, false},
		{"proxy restarted and forgot the switch", started, SwitchObservation{Call: CallSucceeded, ProxyInstance: "p2", CallProxy: "p1"}, true},
		{"never started", started, SwitchObservation{Call: CallNotStarted, ProxyInstance: "p1"}, true},
		{"proxy restarted during the switch", started, SwitchObservation{Call: CallLost, ProxyInstance: "p2", CallProxy: "p1"}, true},
		{"result lost past the deadline", expired, SwitchObservation{Call: CallLost, ProxyInstance: "p1", CallProxy: "p1"}, true},
		{"call record gone past the deadline", expired, SwitchObservation{Call: CallMissing, ProxyInstance: "p1"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.obs.TargetKnown, tt.obs.Targets = true, []string{"old"}
			if got := JudgeSwitch(tt.grant, tt.obs, now); got.Verdict != SwitchFailed || got.Lost != tt.want {
				t.Fatalf("JudgeSwitch() = %+v, want failed with lost %v", got, tt.want)
			}
		})
	}
}

// 전환은 프록시의 대상이 설치하려는 목록과 같을 때만 성공이다. 순서는 상관없고, 일부만 같거나 목록이 비면 성공이 아니다.
func TestJudgeSwitchComparesAllTargets(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		containers []string
		targets    []string
		want       Verdict
	}{
		{"same", []string{"new", "old"}, []string{"new", "old"}, SwitchSucceeded},
		{"another order", []string{"new", "old"}, []string{"old", "new"}, SwitchSucceeded},
		{"a container is missing", []string{"new", "old"}, []string{"new"}, SwitchFailed},
		{"a target remains", []string{"new"}, []string{"new", "old"}, SwitchFailed},
		{"one differs", []string{"new", "old"}, []string{"new", "older"}, SwitchFailed},
		{"nothing in common", []string{"new", "old"}, []string{"older", "oldest"}, SwitchFailed},
		{"no target", []string{"new", "old"}, nil, SwitchFailed},
		{"no containers and no target", nil, nil, SwitchFailed},
		{"no containers", nil, []string{"old"}, SwitchFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grant := SwitchGrant{Containers: tt.containers, ProxyInstance: "p1", Deadline: now.Add(time.Minute)}
			obs := SwitchObservation{Call: CallSucceeded, ProxyInstance: "p1", CallProxy: "p1", TargetKnown: true, Targets: tt.targets}
			if got := JudgeSwitch(grant, obs, now); got.Verdict != tt.want {
				t.Fatalf("JudgeSwitch() = %+v, want %s", got, tt.want)
			}
		})
	}
}
