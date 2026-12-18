package store_test

import (
	"context"
	"testing"

	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 토큰을 바꾸면 예전 토큰의 에이전트가 남긴 연결 기록도 지운다. 남아 있으면 새 에이전트가 붙기 전에 연결된 것으로 보인다.
func TestIssueMachineTokenClearsAgentPresence(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := context.Background()
	token, err := st.IssueMachineToken(ctx, "edge")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := queue.New(st, "server").Poll(ctx, machine, "old-agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.IssueMachineToken(ctx, "edge"); err != nil {
		t.Fatal(err)
	}
	var cleared bool
	if err := st.Pool().QueryRow(ctx,
		`SELECT agent_instance_id IS NULL AND agent_seen_at IS NULL FROM machines WHERE name = 'edge'`).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("agent presence was kept after the token changed: %v, %v", cleared, err)
	}
}
