package remote

import (
	"errors"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
)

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

// 에이전트와 주고받는 형식에는 컨테이너가 하나만 들어간다. 둘 이상이면 명령을 만들기 전에 확실한 실패로 끝나야
// 그 앱이 확인 중에 걸리지 않는다. Queue가 없으므로 명령을 만들려 하면 이 시험은 패닉으로 실패한다.
func TestSwitchToSeveralContainersFailsBeforeACommand(t *testing.T) {
	exec := For(nil, queue.Job{AppName: "blog"})
	req := deploy.SwitchRequest{AppName: "blog", Containers: []string{"n1", "p2"}, Added: []string{"n1"}}
	var failure *deploy.Failure
	if err := exec.Switch(t.Context(), req); !errors.As(err, &failure) {
		t.Errorf("Switch error = %v, want a deploy.Failure", err)
	}
	if _, err := exec.Register(t.Context(), req); !errors.As(err, &failure) {
		t.Errorf("Register error = %v, want a deploy.Failure", err)
	}
}
