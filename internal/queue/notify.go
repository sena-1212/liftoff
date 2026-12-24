package queue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/store"
)

// notifyChanged는 update가 행을 바꿨을 때만 할 일을 알리는 문장이다. 그때 RowsAffected는 1이다.
func notifyChanged(update string) string {
	return `WITH changed AS (` + update + ` RETURNING 1)
	SELECT ` + store.NotifySQL(`'`+string(store.SignalWork)+`'`) + ` FROM changed LIMIT 1`
}

// notifyBuilds는 이 트랜잭션이 바꾼 앱에 멈춰야 할 외부 빌드가 있으면 알린다.
func notifyBuilds(ctx context.Context, tx pgx.Tx, appID int64) error {
	_, err := tx.Exec(ctx, `SELECT `+store.NotifySQL(`'`+string(store.SignalBuilds)+`'`)+
		` WHERE EXISTS (SELECT 1`+sqlInterruptedBuilds+` AND a.id=$1)`, appID)
	return err
}

// notifyRemoval은 앱의 일시 중지·삭제를 알린다. 빌드 중이던 에이전트와 외부 빌드도 멈춰야 한다.
func notifyRemoval(ctx context.Context, tx pgx.Tx, appID int64) error {
	if err := notifyBuilds(ctx, tx, appID); err != nil {
		return err
	}
	var machineID int64
	if err := tx.QueryRow(ctx, `SELECT machine_id FROM apps WHERE id=$1`, appID).Scan(&machineID); err != nil {
		return err
	}
	return store.Notify(ctx, tx, store.SignalWork, store.SignalMachine(machineID))
}

// Subscribe는 신호를 받는 채널과 그만 받는 함수를 돌려준다(store.Store.Subscribe).
func (q *Queue) Subscribe(sig store.Signal) (<-chan struct{}, func()) { return q.st.Subscribe(sig) }

// ListenLost는 신호를 받는 연결이 끊기면 닫히는 채널이다(store.Store.ListenLost).
func (q *Queue) ListenLost() <-chan struct{} { return q.st.ListenLost() }

const (
	// dueMargin은 찾기를 시작한 DB 시각을 어림하는 오차다.
	dueMargin = 100 * time.Millisecond
	// lockedRetry는 잡을 수 있는 일을 다른 트랜잭션이 잠가 빈손으로 끝났을 때 다시 찾기까지의 간격이다.
	lockedRetry = 500 * time.Millisecond
)

// sqlNextDue는 잡을 수 있는 일이 남았는지와 다음 예정 시각까지의 초를 읽는 조회문이다. $6은 찾기를 시작한 뒤 지난 시간(초)이다.
func (q *Queue) sqlNextDue() string {
	return `
		WITH clock AS (SELECT coalesce($3::timestamptz, now()) AS now)
		SELECT EXISTS (SELECT 1` + sqlTurnFrom + q.turnCandidate() + `)
		       OR $5 AND EXISTS (SELECT 1` + sqlResumeFrom + q.resumeCandidate() + `)
		       OR EXISTS (SELECT 1 FROM apps a WHERE ` + sqlExpired + `),
		       (SELECT extract(epoch FROM min(t.at) - (SELECT now FROM clock))::float8 FROM (
			SELECT turn_expires_at AS at FROM apps WHERE turn_holder IS NOT NULL
			UNION ALL SELECT retry_after FROM apps WHERE turn_holder IS NULL AND delete_finished_at IS NULL
			UNION ALL SELECT greatest(a.next_check_at, CASE WHEN NOT a.check_wanted THEN m.reports_until END)
				FROM apps a JOIN machines m ON m.id = a.machine_id
				WHERE $4 AND a.turn_holder IS NULL AND a.delete_finished_at IS NULL
			UNION ALL SELECT restore_after FROM deployments WHERE status = 'queued'
			UNION ALL SELECT retry_at FROM deployments WHERE status IN ('running', 'verifying')
			UNION ALL SELECT external_build_until FROM deployments WHERE build_started_at IS NOT NULL AND build_finished_at IS NULL
			UNION ALL SELECT c.reported_at + make_interval(secs => $1) FROM deployments d JOIN commands c ON c.deployment_id = d.id
				WHERE d.build_started_at IS NOT NULL AND d.build_finished_at IS NULL AND d.status <> 'running'
				  AND c.kind = 'build' AND c.status = 'started'
			UNION ALL SELECT agent_seen_at + make_interval(secs => $1) FROM machines
		       ) t WHERE t.at > (SELECT now FROM clock) - make_interval(secs => $6))`
}

// NextDue는 started에 시작한 찾기가 빈손으로 끝난 뒤, 다시 찾아야 할 때까지 남은 시간이다. 정해진 때가 없으면 most다.
// 찾기의 조회문이 지금 시각과 비교하는 값 가운데 started 뒤의 가장 이른 것을 고른다. 그 전에 지난 것은 다른 까닭으로 막힌 일이라 세지 않는다.
// 지금 잡을 수 있는 일이 남아 있으면 찾는 동안 잠겨 있었던 것이므로 lockedRetry 안에 다시 찾게 한다.
func (q *Queue) NextDue(ctx context.Context, started time.Time, filter ClaimFilter, most time.Duration) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	// 풀을 기다린 시간도 지난 시간에 넣는다.
	conn, err := q.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()
	var (
		locked bool
		due    *float64
	)
	err = conn.QueryRow(ctx, q.sqlNextDue(),
		q.CommandSilence.Seconds(), q.PruneInterval.Seconds(), q.st.Now(), filter.Maintenance, filter.Work,
		(time.Since(started)+dueMargin).Seconds()).Scan(&locked, &due)
	if err != nil {
		return 0, err
	}
	wait := most
	if due != nil {
		wait = min(wait, max(0, time.Duration(*due*float64(time.Second))))
	}
	if locked {
		wait = min(wait, lockedRetry)
	}
	return wait, nil
}
