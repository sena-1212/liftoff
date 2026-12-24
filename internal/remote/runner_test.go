package remote

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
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
		q := queue.New(new(store.Store), "server-1")
		q.Lease = time.Second
		r := Runner{Queue: q, RenewInterval: tc.interval}
		if err := r.Run(ctx); (err != nil) != tc.wantErr {
			t.Errorf("Run with 1s lease and %s interval: %v, want error: %t", tc.interval, err, tc.wantErr)
		}
	}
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

// user-onboarding-4 완료 기준 15: 대기 중인 사용자 앱 배포는 빌드 시작 전 확인에서 거절되면 확인 단계의 실패로 끝나고,
// 시작하지 않았으므로 시작 시각이 없고, 빌드하지 않는다.
func TestGateBeforeStart(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.Gate = rejectGate{} })
	ctx := t.Context()
	u, err := f.st.SignInUser(ctx, 1, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	// 사용자 앱은 기본 머신(시험용 에이전트의 머신)에 배치되고, 만들 때 첫 배포가 대기한다.
	created, err := f.st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "user", Branch: "main", Port: 8080}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	app, err := f.st.AppByName(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.apps = append(f.apps, app)
	f.mu.Unlock()
	ds, err := f.st.ListDeployments(ctx, created.ID, 0, 1)
	if err != nil || len(ds) != 1 {
		t.Fatalf("deployments of the new app = %+v, %v; want the first one", ds, err)
	}
	id := ds[0].ID
	f.eventually("the rejected deployment fails", func() bool { return f.status(id) == "failed" })
	f.waitReleased(app)
	if d := f.deployment(id); d.FailureStage == nil || *d.FailureStage != "check" || d.StartedAt != nil {
		t.Fatalf("rejected deployment = %+v, want a failure at the check stage that never started", d)
	}
	if got := f.agent.commandsOf(queue.CommandBuild, app.Name); len(got) != 0 {
		t.Fatalf("the agent was asked to build the rejected deployment: %+v", got)
	}
}
