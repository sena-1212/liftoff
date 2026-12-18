package storetest

import (
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

func TestClock(t *testing.T) {
	st := new(store.Store)
	if st.Now() != nil {
		t.Fatal("a store without a clock must use database time")
	}
	var clock Clock
	st.Clock = &clock
	if st.Now() != nil {
		t.Fatal("an unset clock must use database time")
	}
	start := time.Unix(0, 123456789)
	clock.Set(start)
	first := st.Now()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { clock.Advance(time.Microsecond + time.Nanosecond) })
	}
	wg.Wait()
	want := start.Truncate(time.Microsecond)
	if !first.Equal(want) || !st.Now().Equal(want.Add(8*time.Microsecond)) {
		t.Fatalf("first = %v, now = %v", first, st.Now())
	}
}

func TestClockRequiresSetBeforeAdvance(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Advance before Set did not panic")
		}
	}()
	new(Clock).Advance(time.Second)
}
