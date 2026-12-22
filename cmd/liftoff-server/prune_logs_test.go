package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakeLogPruner는 부른 횟수를 세고, 첫 번째 호출만 실패한다.
type fakeLogPruner struct{ calls atomic.Int64 }

func (p *fakeLogPruner) PruneBuildLogs(context.Context) (int64, bool, error) {
	if p.calls.Add(1) == 1 {
		return 0, false, errors.New("db is down")
	}
	return 3, true, nil
}

// 시작할 때 바로 지우고 1시간마다 다시 지운다. 실패해도 다음 차례에 다시 하며, 서버가 멈추면 끝난다.
func TestPruneBuildLogsHourly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &fakeLogPruner{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			pruneLogsHourly(ctx, discardLogger(), p)
		}()
		synctest.Wait()
		if n := p.calls.Load(); n != 1 {
			t.Fatalf("calls at start = %d, want 1", n)
		}
		time.Sleep(3 * time.Hour)
		synctest.Wait()
		if n := p.calls.Load(); n != 4 {
			t.Fatalf("calls after three hours = %d, want 4", n)
		}
		cancel()
		<-done
	})
}
