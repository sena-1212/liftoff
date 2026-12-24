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

// ReportPlan은 머신의 보고를 비교할 앱을 읽는 조회문을 실행하고 그 계획을 JSON으로 돌려준다.
func (q *Queue) ReportPlan(ctx context.Context, machineID int64) (plan []byte, err error) {
	err = q.pool.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+sqlExpectedApps, machineID, []int64(nil)).Scan(&plan)
	return plan, err
}
