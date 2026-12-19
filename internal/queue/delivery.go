package queue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// 교체 중에는 기한이 없는 명령만 구버전의 유실 판정을 쓴다. 시각이 같아도 ACK를 받은 건은 제외한다.
// 새 형식은 같은 에이전트에 보낸 미확인 명령의 기한만 검사한다.
const redeliveryCandidates = `
		SELECT id, created_at, ack_deadline FROM commands
		WHERE machine_id = $1 AND agent_instance_id = $2
		  AND status = 'delivered' AND granted_at IS NULL AND acknowledged IS NOT TRUE
		  AND reported_at >= coalesce($3::timestamptz, statement_timestamp()) - make_interval(secs => $4)
		  AND ((ack_deadline IS NULL AND reported_at = delivered_at)
		       OR (acknowledged IS FALSE AND ack_deadline <= coalesce($3::timestamptz, statement_timestamp())))`

// lostCommands는 Poll이 머신을 잠그고 이번 보고를 반영한 뒤 부른다.
// 빌드와 나머지를 자리만큼만 잠그고, 실제로 돌려줄 명령만 재임대한다.
// reported_at을 그대로 두므로 응답이 계속 유실돼도 WaitCommand의 침묵 한도는 늘어나지 않는다.
func (q *Queue) lostCommands(ctx context.Context, tx pgx.Tx, machineID int64, instanceID string, limit, builds int) ([]Command, error) {
	lease := min(2*time.Second, q.CommandSilence/2)
	rows, err := tx.Query(ctx, `
		WITH builds AS (`+redeliveryCandidates+`
		  AND kind = 'build' ORDER BY created_at, id LIMIT $5 FOR UPDATE SKIP LOCKED
		), others AS (`+redeliveryCandidates+`
		  AND kind <> 'build' ORDER BY created_at, id LIMIT $6 FOR UPDATE SKIP LOCKED
		), picked AS (
		  SELECT * FROM builds UNION ALL SELECT * FROM others
		  ORDER BY created_at, id LIMIT $6
		), renewed AS (
		  UPDATE commands SET ack_deadline = coalesce($3::timestamptz, statement_timestamp()) + make_interval(secs => $7)
		  WHERE id IN (SELECT id FROM picked WHERE ack_deadline IS NOT NULL)
		  RETURNING *
		), delivered AS (
		  SELECT * FROM renewed
		  UNION ALL
		  SELECT * FROM commands WHERE id IN (SELECT id FROM picked WHERE ack_deadline IS NULL)
		)
		SELECT `+commandColumns+` FROM delivered ORDER BY delivered.created_at, delivered.id`,
		machineID, instanceID, q.st.Now(), q.CommandSilence.Seconds(), builds, limit, lease.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Command, error) { return scanCommand(row) })
}
