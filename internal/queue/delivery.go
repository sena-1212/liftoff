package queue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// 같은 에이전트에 보낸 미확인 명령 가운데 전달 기한이 지난 것만 다시 넘길 후보다.
// 기한 없이 전달된 명령(A가 최초 전달한 것)은 확인 여부를 알 수 없으므로 후보가 아니다.
// 그 명령의 보고·허락·결과는 그대로 받고, 실제로 유실됐으면 침묵 한도 뒤 WaitCommand가 ErrAgentLost로 넘긴다.
const redeliveryCandidates = `
		SELECT id, created_at FROM commands
		WHERE machine_id = $1 AND agent_instance_id = $2
		  AND status = 'delivered' AND granted_at IS NULL AND acknowledged IS NOT TRUE
		  AND ack_deadline <= coalesce($3::timestamptz, statement_timestamp())
		  AND reported_at >= coalesce($3::timestamptz, statement_timestamp()) - make_interval(secs => $4)`

// ackLease는 전달한 명령의 수신 확인을 기다리는 시간이다. 이 안에 확인이 없으면 같은 ID로 다시 넘긴다.
func (q *Queue) ackLease() time.Duration { return min(2*time.Second, q.CommandSilence/2) }

// lostCommands는 Poll이 머신을 잠그고 이번 보고를 반영한 뒤 부른다.
// 빌드와 나머지를 자리만큼만 잠그고, 실제로 돌려줄 명령만 재임대한다.
// reported_at을 그대로 두므로 응답이 계속 유실돼도 WaitCommand의 침묵 한도는 늘어나지 않는다.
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
