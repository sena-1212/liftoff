package remote

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 종료 신호가 이미 온 상태에서 실행해 DB 작업 없이 설정에 따른 시작 결과만 확인한다.
func TestRunnerLeaseValidation(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	stop()
	for _, tc := range []struct {
		interval time.Duration
		wantErr  bool
	}{
		{0, false}, // 기본 임대의 1/3인 5초보다 짧은 임대도 기본 주기로 시작할 수 있다.
		{time.Second / 2, false},
		{time.Second, true},
		{2 * time.Second, true},
	} {
		r := Runner{Queue: &queue.Queue{Lease: time.Second}, RenewInterval: tc.interval}
		if err := r.Run(ctx); (err != nil) != tc.wantErr {
			t.Errorf("Run with 1s lease and %s interval: %v, want error: %t", tc.interval, err, tc.wantErr)
		}
	}
}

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

type rejectGate struct{}

func (rejectGate) BeforeBuild(context.Context, queue.Pending) (queue.Decision, error) {
	return queue.Decision{Failure: "승인 취소"}, nil
}

func TestGateBeforeStart(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	u, err := st.SignInUser(ctx, 1, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "user", Branch: "main", Port: 8080}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "other")
	// 사용자 앱은 기본 머신에 배치된다.
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = q.Poll(ctx, machine, "agent", nil, &queue.Capacity{Commands: 1, Builds: 1}); err != nil {
		t.Fatal(err)
	}
	q.SetExternalBuilds(true)
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		t.Fatal(turn, err)
	}
	r := Runner{Queue: q, Gate: rejectGate{}}
	job, released, err := r.startNext(ctx, *turn)
	if err != nil || job != nil || !released {
		t.Fatal(job, released, err)
	}
	ds, err := st.ListDeployments(ctx, a.ID, 0, 1)
	if err != nil || ds[0].Status != store.StatusFailed || *ds[0].FailureStage != "check" || ds[0].StartedAt != nil {
		t.Fatal(ds, err)
	}
}
