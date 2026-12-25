package queue

import (
	"context"
	"time"
)

// SetCallTimeouts는 DB 호출의 제한 시간을 줄인다.
func (q *Queue) SetCallTimeouts(call, leaseCall time.Duration) {
	q.callTimeout, q.leaseCallTimeout = call, leaseCall
}

func (q *Queue) OpenStart(ctx context.Context, deploymentID int64) (string, error) {
	return q.openStart(ctx, deploymentID)
}

// SearchPlans는 할 일을 찾는 조회문을 실행하고 그 계획을 JSON으로 돌려준다.
func (q *Queue) SearchPlans(ctx context.Context, filter ClaimFilter) ([][]byte, error) {
	args := []any{q.CommandSilence.Seconds(), q.PruneInterval.Seconds(), q.st.Now(), filter.Maintenance, filter.Work}
	var plans [][]byte
	for sql, args := range map[string][]any{q.sqlClaim(): args, q.sqlNextDue(): append(args, 1.0), sqlHousekeeping: {q.st.Now()}} {
		var plan []byte
		if err := q.pool.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+sql, args...).Scan(&plan); err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

// ReportPlans는 머신의 보고를 비교할 앱을 읽는 조회문과, 그 앱이 모두 바뀌었을 때 since 뒤의 보고를 쓸 수 있는 앱을 고르는 조회문을
// 실행하고 그 계획을 JSON으로 돌려준다.
func (q *Queue) ReportPlans(ctx context.Context, machineID int64, since time.Time) (compare, current []byte, err error) {
	const explain = "EXPLAIN (ANALYZE, FORMAT JSON) "
	if err = q.pool.QueryRow(ctx, explain+sqlExpectedApps, machineID, []int64(nil)).Scan(&compare); err != nil {
		return nil, nil, err
	}
	var ids []int64
	if err = q.pool.QueryRow(ctx, `SELECT array_agg(id) FROM apps WHERE machine_id = $1`, machineID).Scan(&ids); err != nil {
		return nil, nil, err
	}
	err = q.pool.QueryRow(ctx, explain+sqlCurrentApps, ids, since).Scan(&current)
	return compare, current, err
}
