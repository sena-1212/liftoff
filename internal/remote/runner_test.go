package remote

import "testing"

// 요구 7: 자리는 상한만큼만 차지할 수 있고, 돌려준 만큼 다시 차지할 수 있다. 차지하지 않은 자리를 돌려주면 프로그램 오류다.
func TestSlots(t *testing.T) {
	s := newSlots(2)
	for i := 0; i < 2; i++ {
		if !s.tryAcquire() {
			t.Fatalf("could not take slot %d of 2", i+1)
		}
	}
	if s.tryAcquire() {
		t.Fatal("took a slot beyond the limit")
	}
	s.release()
	if !s.tryAcquire() {
		t.Fatal("could not take a slot that was given back")
	}
	s.release()
	s.release()
	defer func() {
		if recover() == nil {
			t.Fatal("giving back a slot that was not held did not panic")
		}
	}()
	s.release()
}
