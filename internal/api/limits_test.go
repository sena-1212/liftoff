package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sena-1212/liftoff/internal/queue"
)

// 요구 13: 롤백할 수 없는 이미지로 적힌 기록으로 롤백을 요청하면 409 image_not_retained이고 아무것도 바뀌지 않는다.
func TestRollbackToRetiredImageIsConflict(t *testing.T) {
	srv, st, dsn, _ := newAuthServerWithStore(t)
	q := agentQueue(t, st)
	turn := serveTwo(t, srv, q)
	// 이전 이미지를 하나도 남기지 않는 정리가 배포 1의 이미지를 롤백할 수 없는 이미지로 적는다.
	if _, retired, err := q.PrunePlan(t.Context(), *turn, 0); err != nil || len(retired) != 1 {
		t.Fatalf("prune plan retired %v, %v, want the image of deployment 1", retired, err)
	}
	releaseTurn(t, q, turn)
	before := dbSnapshot(t, dsn)
	status, _, raw := sendManagement(t, srv, http.MethodPost, "/apps/blog/rollbacks", `{"deployment_id":1}`, "Bearer "+testOperatorToken)
	var body map[string]any
	json.Unmarshal(raw, &body)
	if status != http.StatusConflict || errorCode(body) != "image_not_retained" {
		t.Fatalf("rollback to a retired image: %d %s, want 409 image_not_retained", status, raw)
	}
	if after := dbSnapshot(t, dsn); after != before {
		t.Fatalf("the rejected rollback changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// 요구 6: 에이전트가 알린 남은 자리를 Poll에 넘긴다. 빌드 자리가 없으면 빌드가 아닌 명령만 받고,
// 남은 자리를 알리지 않으면 지금처럼 받는다.
func TestAgentPollPassesCapacity(t *testing.T) {
	srv, st, _, _ := newAuthServerWithStore(t)
	ctx := t.Context()
	agentToken, err := st.IssueMachineToken(ctx, "default") // 앱이 놓인 머신의 에이전트
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, agentToken)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "server")
	if _, err := q.Poll(ctx, machine, "i-1", nil, nil); err != nil {
		t.Fatal(err)
	}
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		t.Fatalf("claim: %v, %v", turn, err)
	}
	job, err := q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("start: %v, %v", job, err)
	}
	for _, kind := range []queue.CommandKind{queue.CommandBuild, queue.CommandObserve} {
		if _, err := q.CreateCommand(ctx, *job, kind, struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	var observe string // 받은 조회 명령의 ID
	poll := func(body string) []string {
		t.Helper()
		status, _, raw := sendManagement(t, srv, http.MethodPost, "/agent/v1/poll", body, "Bearer "+agentToken)
		var resp struct {
			Commands []struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			} `json:"commands"`
		}
		if status != http.StatusOK || json.Unmarshal(raw, &resp) != nil {
			t.Fatalf("poll: %d %s", status, raw)
		}
		var kinds []string
		for _, c := range resp.Commands {
			kinds = append(kinds, c.Kind)
			if c.Kind == "observe" {
				observe = c.ID
			}
		}
		return kinds
	}
	if got := poll(`{"instance_id":"i-1","capacity":{"commands":2,"builds":0}}`); len(got) != 1 || got[0] != "observe" {
		t.Fatalf("poll without a build slot = %v, want only the observe command", got)
	}
	// 받은 명령을 실행 중이라고 알리지 않으면 응답이 유실된 것으로 보고 다시 넘기므로, 에이전트처럼 알린다.
	if got := poll(`{"instance_id":"i-1","running":["` + observe + `"]}`); len(got) != 1 || got[0] != "build" {
		t.Fatalf("poll without capacity = %v, want the build", got)
	}
}
