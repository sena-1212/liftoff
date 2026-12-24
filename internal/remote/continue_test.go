package remote

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
)

// 전환을 허락한 적이 없는 배포를 어떻게 이어갈지의 표다(spec 요구 2·3). 확정된 실패도 아니고 이어갈 수도 없으면 기다린다.
func TestUnswitched(t *testing.T) {
	granted := time.Now()
	start := func(outcome, reason string, result any) *queue.Command {
		raw, _ := json.Marshal(result)
		return &queue.Command{Kind: queue.CommandStart, GrantedAt: &granted, Outcome: outcome, Reason: reason, Result: raw}
	}
	started := start(queue.OutcomeOK, "", protocol.StartResult{})
	lost := start("", "", nil)
	delivered := &queue.Command{Kind: queue.CommandStart}
	in := func(state string) *protocol.ContainerStatus { return &protocol.ContainerStatus{State: state} }
	switchFailed := func(interrupted bool) *queue.Command {
		raw, _ := json.Marshal(protocol.Interruption{Interrupted: interrupted})
		return &queue.Command{Kind: queue.CommandSwitch, Outcome: queue.OutcomeFailed, Reason: "it failed", Result: raw}
	}
	fromStart, fromSwitch, relaunch := &continuation{from: deploy.StageStart}, &continuation{from: deploy.StageSwitch}, &continuation{from: deploy.StageStart, lost: true}
	for _, tc := range []struct {
		name      string
		pending   queue.Unsettled
		container *protocol.ContainerStatus
		next      *continuation
		fails     bool
	}{
		{name: "start never made", container: in(protocol.ContainerMissing), next: fromStart},
		{name: "start not granted", pending: queue.Unsettled{Start: delivered}, container: in(protocol.ContainerMissing), next: fromStart},
		{name: "start not granted, container left by an earlier attempt", pending: queue.Unsettled{Start: delivered}, container: in(protocol.ContainerRunning), next: relaunch},
		{name: "start still running", pending: queue.Unsettled{Start: lost, Starting: true}, container: in(protocol.ContainerMissing)},
		{name: "start lost, no container", pending: queue.Unsettled{Start: lost}, container: in(protocol.ContainerMissing), next: relaunch},
		{name: "start lost, container up", pending: queue.Unsettled{Start: lost}, container: in(protocol.ContainerRunning), next: fromSwitch},
		{name: "started", pending: queue.Unsettled{Start: started}, container: in(protocol.ContainerRunning), next: fromSwitch},
		{name: "started, restarting", pending: queue.Unsettled{Start: started}, container: in(protocol.ContainerRestarting), next: fromSwitch},
		{name: "started, stopped", pending: queue.Unsettled{Start: started}, container: in(protocol.ContainerStopped), next: relaunch},
		{name: "started, paused", pending: queue.Unsettled{Start: started}, container: in(protocol.ContainerPaused), next: relaunch},
		{name: "started, gone", pending: queue.Unsettled{Start: started}, container: in(protocol.ContainerMissing), next: relaunch},
		{name: "container state unknown", pending: queue.Unsettled{Start: started}},
		{name: "start interrupted", pending: queue.Unsettled{Start: start(queue.OutcomeFailed, "it failed", protocol.StartResult{Interruption: protocol.Interruption{Interrupted: true}})}, container: in(protocol.ContainerMissing), next: relaunch},
		{name: "start failed", pending: queue.Unsettled{Start: start(queue.OutcomeFailed, "it failed", protocol.StartResult{Code: deploy.StartFailed, ImageMissing: true})}, container: in(protocol.ContainerMissing), fails: true},
		{name: "switch interrupted", pending: queue.Unsettled{Start: started, Switch: switchFailed(true)}, container: in(protocol.ContainerRunning), next: relaunch},
		{name: "switch failed", pending: queue.Unsettled{Start: started, Switch: switchFailed(false)}, container: in(protocol.ContainerRunning), fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, failure := unswitched(tc.pending, tc.container)
			if (next == nil) != (tc.next == nil) || next != nil && *next != *tc.next || (failure != nil) != tc.fails {
				t.Fatalf("unswitched = %+v, %v; want %+v, failure %v", next, failure, tc.next, tc.fails)
			}
			if tc.name == "start failed" && (failure.Reason != "it failed" || failure.Code != deploy.StartFailed || !failure.Permanent) {
				t.Fatalf("failure = %+v, want the reported reason, code and missing image", failure)
			}
		})
	}
}
