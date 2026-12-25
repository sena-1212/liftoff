package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

// fakePruner는 부른 횟수를 세고, 각각 첫 번째 호출만 실패한다.
type fakePruner struct {
	t                          *testing.T
	deliveries, sessions, envs atomic.Int64
}

func (p *fakePruner) PruneDeliveries(_ context.Context, olderThan time.Duration) (int64, bool, error) {
	if olderThan != store.DeliveryRetention {
		p.t.Errorf("olderThan = %s, want %s", olderThan, store.DeliveryRetention)
	}
	if p.deliveries.Add(1) == 1 {
		return 0, false, errors.New("db is down")
	}
	return 0, true, nil
}

func (p *fakePruner) PruneDeletedEnv(context.Context) (int64, error) {
	if p.envs.Add(1) == 1 {
		return 0, errors.New("db is down")
	}
	return 1, nil
}

func (p *fakePruner) PruneSessions(context.Context) (int64, error) {
	if p.sessions.Add(1) == 1 {
		return 0, errors.New("db is down")
	}
	return 0, nil
}

// 시작할 때 바로 지우고 하루마다 다시 지운다. 한 번 실패해도 다른 것은 지우고 다음 날 다시 하며, 서버가 멈추면 끝난다.
func TestPruneRunsAtStartAndDaily(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &fakePruner{t: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			pruneDaily(ctx, discardLogger(), p)
		}()

		synctest.Wait()
		if d, s, e := p.deliveries.Load(), p.sessions.Load(), p.envs.Load(); d != 1 || s != 1 || e != 1 {
			t.Fatalf("calls at start = %d, %d and %d, want 1 each", d, s, e)
		}
		time.Sleep(48 * time.Hour)
		synctest.Wait()
		if d, s, e := p.deliveries.Load(), p.sessions.Load(), p.envs.Load(); d != 3 || s != 3 || e != 3 {
			t.Fatalf("calls after two days = %d, %d and %d, want 3 each", d, s, e)
		}
		cancel()
		<-done
	})
}
