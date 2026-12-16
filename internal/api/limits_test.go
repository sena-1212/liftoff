package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// 요구 13: 롤백할 수 없는 이미지로 적힌 기록으로 롤백을 요청하면 409 image_not_retained이고 아무것도 바뀌지 않는다.
func TestRollbackToRetiredImageIsConflict(t *testing.T) {
	srv, dsn, _ := newAuthServer(t)
	execSQL(t, dsn, actionSetup["rollback"]+`;
		INSERT INTO retired_images (app_id, image) SELECT app_id, image FROM deployments WHERE id = 1`)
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
	srv, dsn, agentToken := newAuthServer(t)
	execSQL(t, dsn, `
		INSERT INTO commands (machine_id, app_id, generation, kind, payload, created_at)
		SELECT m.id, a.id, a.generation, k.kind, '{}', now() + k.n * interval '1 second'
		FROM machines m, apps a, (VALUES ('build', 0), ('observe', 1)) AS k (kind, n)
		WHERE m.name = 'edge' AND a.name = 'blog'`)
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
