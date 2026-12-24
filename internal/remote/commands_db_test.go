package remote

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
)

// 앱의 컨테이너가 하나일 때 서버가 보내는 명령의 종류, 순서, 대상 컨테이너는 이름 하나만 다루던 때와 같다.
// 기대값은 커밋 3f38473에서 이 시험을 돌려 얻은 것과 같고, 전환 결과를 잃은 뒤는 spec/resume-deploy-2-switch.md를 따른다. 때에 따라 끼어드는 이미지 정리(prune)는 뺀다.
func TestRunnerCommandsForOneContainer(t *testing.T) {
	f := startTimedRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
	app := f.app("blog")
	commands := func() []string {
		t.Helper()
		f.agent.mu.Lock()
		defer f.agent.mu.Unlock()
		var got []string
		for _, cmd := range f.agent.seen {
			if cmd.Kind == queue.CommandPrune {
				continue
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(cmd.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			value := "-"
			for _, key := range []string{"Container", "Name", "container", "inspect_container", "remove"} {
				if raw, ok := fields[key]; ok {
					if raw[0] == '[' {
						value = string(raw)
					} else if err := json.Unmarshal(raw, &value); err != nil {
						t.Fatal(err)
					}
					break
				}
			}
			got = append(got, string(cmd.Kind)+" "+value)
		}
		return got
	}
	var want []string
	expect := func(what string, more ...string) {
		t.Helper()
		want = append(want, more...)
		// 남는 명령이 더 없는지 보도록 차례가 놓인 뒤에 비교한다.
		f.eventually(what, func() bool {
			return len(commands()) >= len(want) && f.idle(app)
		})
		if got := commands(); !slices.Equal(got, want) {
			t.Fatalf("%s: commands = %q\nwant %q", what, got, want)
		}
	}
	name := func(id int64) string { return fmt.Sprintf("liftoff-blog-%d", id) }
	deployed := func(status string) string {
		t.Helper()
		id := f.push(app)
		f.eventually("the deployment is "+status, func() bool { return f.status(id) == status })
		return name(id)
	}

	a := deployed("succeeded")
	expect("the first deployment", "build -", "start "+a, "switch "+a)

	b := deployed("succeeded")
	expect("the second deployment", "observe "+a, "build -", "start "+b, "switch "+b, "remove "+a)

	f.checkNow(app)
	expect("a check that sweeps", "observe "+b, `sweep ["`+a+`"]`)

	f.setContainer(b, protocol.ContainerStopped)
	f.checkNow(app)
	expect("a check of a stopped container", "observe "+b, "restart "+b)

	f.agent.set(func(fa *fakeAgent) { delete(fa.targets, app.Name) })
	f.checkNow(app)
	expect("a check without a proxy target", "observe "+b, "register "+b)

	// 전환 결과를 잃으면 판정 기한까지 새 컨테이너를 멈추지 않고 기다렸다가, 지우고 같은 이름으로 다시 띄운다.
	f.agent.set(func(fa *fakeAgent) { fa.loseSwitch = true })
	id := f.push(app)
	c := name(id)
	f.eventually("the switch is lost", func() bool { return f.status(id) == "verifying" })
	expect("an unconfirmed switch before its deadline", "observe "+b, "build -", "start "+c, "switch "+c, "observe -")
	f.agent.set(func(fa *fakeAgent) { fa.loseSwitch = false })
	f.clock.Advance(deploy.GrantTimeout + deploy.SwitchMargin)
	f.eventually("the deployment succeeds", func() bool { return f.status(id) == "succeeded" })
	expect("an unconfirmed switch after its deadline", "observe -", "abort "+c, "observe "+b, "remove "+c,
		"remove "+c, "start "+c, "switch "+c, "remove "+b)
}
