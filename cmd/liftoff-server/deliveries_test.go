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

// 시작할 때 바로 지우고 하루마다 다시 지운다. 한 번 실패해도 다음 날 다시 하고, 서버가 멈추면 끝난다.
func TestPruneDeliveriesRunsAtStartAndDaily(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls atomic.Int64
		done := make(chan struct{})
		go func() {
			defer close(done)
			pruneDeliveries(ctx, discardLogger(), func(_ context.Context, olderThan time.Duration) (int64, bool, error) {
				n := calls.Add(1)
				if olderThan != store.DeliveryRetention {
					t.Errorf("olderThan = %s, want %s", olderThan, store.DeliveryRetention)
				}
				if n == 1 {
					return 0, false, errors.New("db is down")
				}
				return 0, true, nil
			})
		}()

		synctest.Wait()
		if n := calls.Load(); n != 1 {
			t.Fatalf("calls at start = %d, want 1", n)
		}
		time.Sleep(48 * time.Hour)
		synctest.Wait()
		if n := calls.Load(); n != 3 {
			t.Fatalf("calls after two days = %d, want 3", n)
		}
		cancel()
		<-done
	})
}
