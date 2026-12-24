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

// MaxHold는 폴링 하나를 붙잡아도 되는 시간이다.
// 그다음 폴링이 에이전트의 제한 시간(10초)까지 멈췄다가 실패해도 침묵 한도 안에 다시 보고할 수 있다.
func (q *Queue) MaxHold() time.Duration { return q.CommandSilence / 4 }

// ackLease 안에 수신 확인이 없으면 같은 명령을 다시 넘긴다.
func (q *Queue) ackLease() time.Duration { return min(2*time.Second, q.CommandSilence/2) }

// nextRedelivery는 넘긴 명령의 수신 확인 기한 가운데 가장 이른 것까지 남은 시간이다. 없으면 0이다.
// 기한이 이미 지난 것은 세지 않으므로 lostCommands보다 먼저 부른다. 자리가 없어 못 넘기는 명령을 쉬지 않고 찾지 않게 한다.
func (q *Queue) nextRedelivery(ctx context.Context, tx pgx.Tx, machineID int64, instanceID string, builds bool) (time.Duration, error) {
	var seconds *float64
	err := tx.QueryRow(ctx, `
		SELECT extract(epoch FROM min(ack_deadline) - coalesce($3::timestamptz, statement_timestamp()))::float8 FROM commands
		WHERE machine_id = $1 AND agent_instance_id = $2
		  AND status = 'delivered' AND granted_at IS NULL AND acknowledged IS NOT TRUE
		  AND ack_deadline > coalesce($3::timestamptz, statement_timestamp()) AND ($4 OR kind <> 'build')`,
		machineID, instanceID, q.st.Now(), builds).Scan(&seconds)
	if err != nil || seconds == nil {
		return 0, err
	}
	return time.Duration(*seconds * float64(time.Second)), nil
}

// lostCommands는 다시 넘길 명령을 자리만큼 돌려준다. deliver가 머신을 잠근 뒤 부른다.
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
