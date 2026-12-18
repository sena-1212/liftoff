package storetest

import (
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

// Clock은 PostgreSQL과 같은 마이크로초 정밀도로 시각을 고정한다.
type Clock struct {
	mu  sync.Mutex
	now *time.Time
}

// Freeze는 시험 데이터를 만들기 전에 Store에 고정 시계를 연결한다.
// 시각이 멈춰 있어 이어서 만든 행의 생성 시각이 같다. 만든 순서가 중요한 행 사이에는 Advance한다.
// Store를 서버나 다른 고루틴이 쓰기 시작한 뒤에는 부르지 않는다.
func Freeze(st *store.Store) *Clock {
	c := NewClock()
	st.Clock = c
	return c
}

// NewClock은 고정 시각에 멈춘 시계를 만든다. Store를 직접 만들지 않는 시험이 서버를 띄우기 전에 넣을 때 쓴다.
func NewClock() *Clock {
	c := new(Clock)
	c.Set(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return c
}

func (c *Clock) Now() *time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now == nil {
		return nil
	}
	t := *c.now
	return &t
}

func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t = t.Truncate(time.Microsecond)
	c.now = &t
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now == nil {
		panic("storetest: call Set before Advance")
	}
	*c.now = c.now.Add(d).Truncate(time.Microsecond)
}
