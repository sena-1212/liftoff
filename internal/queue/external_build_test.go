package queue_test

import (
	"testing"

	"github.com/sena-1212/liftoff/internal/queue"
)

// 외부에서 빌드하는 서버는 머신의 빌드 자리를 보지도 예약하지도 않는다. 폴링은 다른 서버가 받아도 그 배포를 빌드 자리에서
// 빼지 않고, 같은 DB를 쓰는 에이전트 빌드 서버의 예약은 지금처럼 센다.
func TestExternalBuildsDoNotUseAgentBuildSlots(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	external := queue.New(f.st, "server-2")
	external.SetExternalBuilds(true)
	poll := func(builds int) {
		t.Helper()
		if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: 8, Builds: builds}); err != nil {
			t.Fatal(err)
		}
	}
	start := func(q *queue.Queue) {
		t.Helper()
		turn, err := q.ClaimTurn(ctx, workOnly)
		if err != nil || turn == nil {
			t.Fatalf("ClaimTurn = %+v, %v; want work", turn, err)
		}
		job, err := q.StartNext(ctx, *turn)
		if err != nil || job == nil {
			t.Fatalf("StartNext = %+v, %v; want a job", job, err)
		}
	}
	// agentCannotBuild는 에이전트 빌드 서버가 빌드 자리가 없어 대기 중인 배포의 차례를 잡지 못하는지 본다.
	agentCannotBuild := func(why string) {
		t.Helper()
		if turn := f.claimWith(workOnly); turn != nil {
			t.Fatalf("a server that builds on the agent claimed %+v %s", turn, why)
		}
	}

	poll(0)
	f.push(f.app("blog"))
	agentCannotBuild("without a build slot")
	start(external) // 외부 빌드 서버는 자리를 보지 않는다
	f.push(f.app("shop"))
	poll(1)
	start(external) // 빌드 중인 blog를 자리에서 빼지 않았고, shop도 예약하지 않는다

	// 그래서 에이전트 빌드 서버는 남은 한 자리로 wiki를 시작하고, 그 예약 때문에 docs는 시작하지 못한다.
	f.push(f.app("wiki"))
	start(f.q)
	f.push(f.app("docs"))
	agentCannotBuild("after wiki reserved the only build slot")
	poll(1)
	agentCannotBuild("after a poll while wiki's build was not delivered yet")
}
