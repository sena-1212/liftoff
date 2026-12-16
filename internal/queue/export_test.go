package queue

import "time"

// SetCallTimeouts는 DB 호출의 제한 시간을 줄인다.
func (q *Queue) SetCallTimeouts(call, leaseCall time.Duration) {
	q.callTimeout, q.leaseCallTimeout = call, leaseCall
}
