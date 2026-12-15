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
	external := queue.New(f.st.Pool(), "server-2")
	external.ExternalBuilds = true
	poll := func(builds int) {
		t.Helper()
		if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: 8, Builds: builds}); err != nil {
			t.Fatal(err)
		}
	}
	freeBuilds := func(want int) {
		t.Helper()
		if !f.query(`SELECT COALESCE(free_builds = $2, false) FROM machines WHERE id = $1`, f.machine(), want) {
			t.Fatalf("free_builds is not %d", want)
		}
	}
	start := func(q *queue.Queue, agentBuild bool) {
		t.Helper()
		turn, err := q.ClaimTurn(ctx, workOnly)
		if err != nil || turn == nil {
			t.Fatalf("ClaimTurn = %+v, %v; want work", turn, err)
		}
		job, err := q.StartNext(ctx, *turn)
		if err != nil || job == nil {
			t.Fatalf("StartNext = %+v, %v; want a job", job, err)
		}
		if !f.query(`SELECT agent_build = $2 FROM deployments WHERE id = $1`, job.DeploymentID, agentBuild) {
			t.Fatalf("agent_build of the started deployment is not %t", agentBuild)
		}
	}

	poll(0)
	f.push(f.app("blog"))
	if turn := f.claimWith(workOnly); turn != nil {
		t.Fatalf("a server that builds on the agent claimed %+v without a build slot", turn)
	}
	start(external, false)
	f.push(f.app("shop"))
	poll(1)
	freeBuilds(1) // 빌드 중인 blog를 빼지 않는다
	start(external, false)
	freeBuilds(1) // 예약하지 않는다

	f.push(f.app("wiki"))
	start(f.q, true)
	freeBuilds(0)
	poll(1)
	freeBuilds(0)
}
