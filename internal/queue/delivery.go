package queue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// 전달 기한 안에 확인되지 않아 다시 넘길 명령. 기한 없이 전달된 명령은 확인 여부를 알 수 없어 뺀다.
const redeliveryCandidates = `
		SELECT id, created_at FROM commands
		WHERE machine_id = $1 AND agent_instance_id = $2
		  AND status = 'delivered' AND granted_at IS NULL AND acknowledged IS NOT TRUE
		  AND ack_deadline <= coalesce($3::timestamptz, statement_timestamp())
		  AND reported_at >= coalesce($3::timestamptz, statement_timestamp()) - make_interval(secs => $4)`

// ackLease 안에 수신 확인이 없으면 같은 명령을 다시 넘긴다.
func (q *Queue) ackLease() time.Duration { return min(2*time.Second, q.CommandSilence/2) }

// lostCommands는 다시 넘길 명령을 자리만큼 돌려준다. Poll이 머신을 잠근 뒤 부른다.
// reported_at은 그대로 둬, 응답이 계속 유실돼도 침묵 한도가 늘지 않는다.
func (q *Queue) lostCommands(ctx context.Context, tx pgx.Tx, machineID int64, instanceID string, limit, builds int) ([]Command, error) {
	rows, err := tx.Query(ctx, `
		WITH builds AS (`+redeliveryCandidates+`
		  AND kind = 'build' ORDER BY created_at, id LIMIT $5 FOR UPDATE SKIP LOCKED
		), others AS (`+redeliveryCandidates+`
		  AND kind <> 'build' ORDER BY created_at, id LIMIT $6 FOR UPDATE SKIP LOCKED
		), picked AS (
		  SELECT id FROM (SELECT * FROM builds UNION ALL SELECT * FROM others) c
		  ORDER BY created_at, id LIMIT $6
		), delivered AS (
		  UPDATE commands SET ack_deadline = coalesce($3::timestamptz, statement_timestamp()) + make_interval(secs => $7)
		  WHERE id IN (SELECT id FROM picked)
		  RETURNING *
		)
		SELECT `+commandColumns+` FROM delivered ORDER BY delivered.created_at, delivered.id`,
		machineID, instanceID, q.st.Now(), q.CommandSilence.Seconds(), builds, limit, q.ackLease().Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Command, error) { return scanCommand(row) })
}
