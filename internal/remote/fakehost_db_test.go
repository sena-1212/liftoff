package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// fakeHost는 가짜 에이전트가 다루는 머신이다. 컨테이너와 프록시 호출이 에이전트보다 오래 남는다.
// 필드는 fakeAgent.mu로 지킨다. 컨테이너와 프록시의 대상은 fakeAgent의 containers와 targets를 쓴다.
type fakeHost struct {
	calls   map[string]*fakeCall // 전환 명령 ID → 호출
	proxies int                  // 프록시가 재시작한 횟수
	// refuse가 있으면 실행·전환의 허락을 묻기 전에 부른다. 빈 값이 아니면 그 문구로 실패했다고 알린다.
	refuse func(cmd queue.Command) string
	// old면 중단 때문이라고 따로 알리지 않는 이전 에이전트다. 문구만 보낸다.
	old bool
	// removeFails가 참이면 배포가 이전 컨테이너를 지우지 못한다.
	removeFails bool
	// startError가 있으면 컨테이너 실행을 그 실패로 답한다.
	startError *deploy.Failure
	// call이 있으면 돌고 있는 전환 호출을 끝내기 직전에 부른다. 돌려준 값대로 끝난다. 빈 값이면 정상이다.
	call func(cmd queue.Command) callEnd
	// broken은 일어나면 안 되는 일이다.
	broken []string
}

type fakeCall struct {
	state deploy.CallState
	code  deploy.ReasonCode
	proxy string
}

type callEnd string

const (
	callDiedSwitched callEnd = "switched"   // 명령만 죽고 프록시가 전환을 마쳤다
	callDied         callEnd = "unswitched" // 명령이 죽고 전환되지 않았다
	callUnhealthy    callEnd = "unhealthy"
	callConflict     callEnd = "conflict"
)

func (h *fakeHost) proxy() string { return fmt.Sprintf("proxy-%d", h.proxies+1) }

// restartProxy는 프록시만 다시 시작한다. 돌던 전환은 사라지고 대상은 남는다.
func (a *fakeAgent) restartProxy() {
	a.set(func(a *fakeAgent) { a.host.proxies++ })
}

// reboot는 머신을 다시 켠다. 에이전트가 하던 일과 돌던 전환은 사라지고 컨테이너는 다시 뜬다. forgets면 프록시가 대상도 잃는다.
func (a *fakeAgent) reboot(forgets bool) {
	a.restartNow()
	a.set(func(a *fakeAgent) {
		a.host.proxies++
		if forgets {
			clear(a.targets)
		}
	})
}

// left는 머신에 있는 컨테이너의 이름이다. 멈춘 것도 들어 있다.
func (a *fakeAgent) left() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(maps.Keys(a.containers))
}

// containersOf는 머신에 있는 그 앱의 컨테이너 이름이다. mu를 잠그고 부른다.
func (a *fakeAgent) containersOf(app string) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(a.containers)), func(name string) bool {
		id, ok := strings.CutPrefix(name, "liftoff-"+app+"-")
		return !ok || strings.Contains(id, "-")
	})
}

// remove는 컨테이너를 지운다. 트래픽을 받는 컨테이너를 지우면 앱이 응답하지 않게 된 것이다. mu를 잠그고 부른다.
func (a *fakeAgent) remove(app, name string) {
	if a.targets[app] == name && a.containers[name] != "" {
		a.host.broken = append(a.host.broken, "removed "+name+" while it takes traffic")
	}
	delete(a.containers, name)
}

// handle은 에이전트 instance가 가져간 명령 하나를 실제 에이전트의 순서대로 한다. 허락받은 뒤 에이전트가 다시 시작했으면 결과를 알리지 못하고, 이미 시작한 프록시 호출은 끝까지 간다.
func (h *fakeHost) handle(ctx context.Context, t *testing.T, a *fakeAgent, cmd queue.Command, instance string) {
	app := commandApp(cmd)
	fail := func(reason string, result any) {
		raw, _ := json.Marshal(result)
		a.finish(ctx, t, cmd, queue.OutcomeFailed, reason, raw)
	}
	ok := func(result any) {
		raw, _ := json.Marshal(result)
		a.finish(ctx, t, cmd, queue.OutcomeOK, "", raw)
	}
	a.mu.Lock()
	refuse := h.refuse
	a.mu.Unlock()
	gone := func() bool { return instance != a.instance() }
	if gone() {
		return
	}
	if refuse != nil && (cmd.Kind == queue.CommandStart || cmd.Kind == queue.CommandSwitch) {
		if reason := refuse(cmd); reason != "" {
			fail(reason, protocol.Interruption{Interrupted: !h.old})
			return
		}
	}
	if cmd.Kind.NeedsGrant() {
		a.mu.Lock()
		info, _ := json.Marshal(protocol.SwitchGrantInfo{ProxyInstance: h.proxy(), DrainTimeout: a.drainTimeout})
		a.mu.Unlock()
		if granted, err := a.q.Grant(ctx, a.machine, cmd.ID, a.instance(), "handle", info); err != nil || !granted {
			return
		}
	}
	a.mu.Lock()
	if cmd.Kind == queue.CommandSwitch || cmd.Kind == queue.CommandRegister {
		h.calls[cmd.ID] = &fakeCall{state: deploy.CallRunning, proxy: h.proxy()}
	}
	hook := a.afterGrant
	a.mu.Unlock()
	if hook != nil {
		hook(cmd)
	}
	a.mu.Lock()
	end := h.call
	a.mu.Unlock()
	var ended callEnd
	if end != nil && cmd.Kind == queue.CommandSwitch {
		ended = end(cmd)
	}
	if ctx.Err() != nil {
		return
	}

	a.mu.Lock()
	switch cmd.Kind {
	case queue.CommandBuild:
		image := "sha256:" + cmd.ID
		a.mu.Unlock()
		ok(protocol.BuildResult{Image: image, CommitSHA: fakeCommit(cmd)})
	case queue.CommandStart:
		var spec deploy.ContainerSpec
		json.Unmarshal(cmd.Payload, &spec)
		failure := h.startError
		conflict := a.containers[spec.Name] != ""
		if !conflict && failure == nil && !gone() {
			a.containers[spec.Name] = protocol.ContainerRunning
		}
		a.mu.Unlock()
		switch {
		case gone():
		case conflict:
			fail(fmt.Sprintf(`create container %s: Error response from daemon: Conflict. The container name "/%s" is already in use by container "abc"`, spec.Name, spec.Name),
				protocol.StartResult{Interruption: protocol.Interruption{Interrupted: !h.old}})
		case failure != nil:
			fail(failure.Reason, protocol.StartResult{Code: failure.Code})
		default:
			ok(protocol.StartResult{})
		}
	case queue.CommandSwitch, queue.CommandRegister:
		var req protocol.SwitchPayload
		json.Unmarshal(cmd.Payload, &req)
		call, reason := h.calls[cmd.ID], ""
		switch {
		case call.proxy != h.proxy(), ended == callDied:
			call.state = deploy.CallLost
		case ended == callUnhealthy, a.containers[req.Container] != protocol.ContainerRunning:
			call.state, call.code, reason = deploy.CallRejected, deploy.HealthFailed, "target failed to become healthy"
		case ended == callConflict:
			call.state, call.code, reason = deploy.CallRejected, deploy.Liftoff, "host settings conflict with another service"
		default:
			a.targets[req.AppName] = req.Container
			call.state = deploy.CallSucceeded
			if ended == callDiedSwitched {
				call.state = deploy.CallLost
			}
		}
		res := protocol.SwitchResult{Call: call.state, Code: call.code, Reason: reason, ProxyInstance: h.proxy(), CallProxy: call.proxy, TargetKnown: true, Target: a.targets[req.AppName]}
		a.mu.Unlock()
		switch {
		case gone():
		case res.Call == deploy.CallLost:
			a.finish(ctx, t, cmd, queue.OutcomeUnknown, "switch call was not seen to finish", nil)
		default:
			ok(res)
		}
	case queue.CommandObserve:
		var req protocol.ObservePayload
		json.Unmarshal(cmd.Payload, &req)
		res := protocol.ObserveResult{SwitchResult: protocol.SwitchResult{ProxyInstance: h.proxy(), TargetKnown: true, Target: a.targets[req.AppName]}}
		if req.CallID != "" {
			res.Call = deploy.CallMissing
			if call := h.calls[req.CallID]; call != nil {
				res.Call, res.Code, res.CallProxy = call.state, call.code, call.proxy
				if call.state == deploy.CallRunning && call.proxy != h.proxy() {
					res.Call = deploy.CallLost
				}
			}
		}
		if req.InspectContainer != "" {
			state := a.containers[req.InspectContainer]
			if state == "" {
				state = protocol.ContainerMissing
			}
			res.Container = &protocol.ContainerStatus{State: state}
		}
		a.mu.Unlock()
		ok(res)
	case queue.CommandAbort:
		var req protocol.AbortPayload
		json.Unmarshal(cmd.Payload, &req)
		switched := a.targets[app] == req.Container
		if !switched && a.containers[req.Container] != "" {
			a.containers[req.Container] = protocol.ContainerPaused
		}
		a.mu.Unlock()
		ok(protocol.AbortResult{Switched: switched})
	case queue.CommandRemove:
		var req protocol.RemovePayload
		json.Unmarshal(cmd.Payload, &req)
		if h.removeFails {
			a.mu.Unlock()
			fail("docker refused", struct{}{})
			return
		}
		a.remove(app, req.Container)
		a.mu.Unlock()
		ok(struct{}{})
	case queue.CommandSweep:
		var req protocol.SweepPayload
		json.Unmarshal(cmd.Payload, &req)
		for _, name := range req.Remove {
			a.remove(app, name)
		}
		a.mu.Unlock()
		ok(protocol.SweepResult{Removed: req.Remove, Absent: []string{}})
	case queue.CommandRestart:
		var req protocol.RestartPayload
		json.Unmarshal(cmd.Payload, &req)
		a.containers[req.Container] = protocol.ContainerRunning
		a.mu.Unlock()
		ok(protocol.RestartResult{Started: true, State: protocol.ContainerRunning})
	case queue.CommandRetire:
		var req protocol.RetirePayload
		json.Unmarshal(cmd.Payload, &req)
		if !req.DryRun {
			delete(a.targets, req.AppName)
			for _, name := range a.containersOf(req.AppName) {
				delete(a.containers, name)
			}
		}
		res := protocol.RetireResult{Containers: a.containersOf(req.AppName)}
		if target := a.targets[req.AppName]; target != "" {
			res.Targets = []string{target}
		}
		a.mu.Unlock()
		ok(res)
	default:
		a.mu.Unlock()
		ok(struct{}{})
	}
}

// fakeCommit은 커밋이 정해지지 않은 빌드가 정한 커밋이다.
func fakeCommit(cmd queue.Command) string {
	var req deploy.BuildRequest
	json.Unmarshal(cmd.Payload, &req)
	if req.CommitSHA == "" {
		return fakeBranchHead
	}
	return ""
}

// realHost는 가짜 에이전트가 실제 머신처럼 컨테이너와 전환 호출을 기억하게 한다. 배포하기 전에 부른다.
func (f *runnerFixture) realHost() *fakeHost {
	h := &fakeHost{calls: map[string]*fakeCall{}}
	f.agent.set(func(a *fakeAgent) { a.host = h })
	return h
}

// pass는 cond가 참이 될 때까지, 처리 중인 차례가 없을 때마다 시계를 1초씩 민다. 민 시간을 돌려준다.
func (f *runnerFixture) pass(what string, app store.App, cond func() bool) (passed time.Duration) {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting until %s (%s passed)", what, passed)
		}
		time.Sleep(20 * time.Millisecond)
		if f.idle(app) && !cond() {
			f.clock.Advance(time.Second)
			passed += time.Second
		}
	}
	return passed
}
