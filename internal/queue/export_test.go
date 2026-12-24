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
