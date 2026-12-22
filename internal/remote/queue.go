package remote

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
)

// ExecutionQueue는 한 배포를 실행하며 명령과 결과를 주고받는 경계다.
type ExecutionQueue interface {
	CreateCommand(ctx context.Context, job queue.Job, kind queue.CommandKind, payload any) (string, error)
	WaitCommandWithin(ctx context.Context, id string, deliverWithin time.Duration) (queue.Command, error)
	StageCompleted(ctx context.Context, job queue.Job, stage deploy.Stage, res deploy.Result) error
	Finish(ctx context.Context, job queue.Job, res deploy.Result) error
}

// RunnerQueue는 Runner가 작업 차례를 관리하고 그 차례에 사용하는 작업들이다.
type RunnerQueue interface {
	Removal(context.Context, queue.Turn) (queue.Removal, error)
	BeginOffline(context.Context, queue.Turn) (queue.Removal, error)
	MarkOffline(context.Context, queue.Turn) (queue.Removal, error)
	FinishDelete(context.Context, queue.Turn) error
	CommandsOpen(context.Context, queue.Turn) (bool, error)
	ReserveBuild(context.Context, queue.Job, time.Duration) error
	RecordBuild(context.Context, int64, string) error
	CompleteBuild(context.Context, int64, *deploy.BuildTiming) error
	BuildLogToken(context.Context, queue.Job) (string, error)
	BuildLogTail(context.Context, queue.Job, string) (string, bool, error)
	InterruptedBuilds(context.Context) (map[int64]string, error)
	ExternalBuilds(context.Context, queue.Turn) (map[int64]string, bool, error)

	SetExternalBuilds(enabled bool)
	ExecutionQueue
	ClaimTurn(context.Context, queue.ClaimFilter) (*queue.Turn, error)
	LeaseDuration() time.Duration
	Renew(context.Context, queue.Job) error
	ReleaseTurn(ctx context.Context, turn queue.Turn, nextCheck, retryAfter time.Duration, waitReason string) error
	DeferRemoval(ctx context.Context, turn queue.Turn, first, most time.Duration, waitReason string) error
	TakeOverExpired(context.Context) (bool, error)
	UpdateWaitingReasons(context.Context) error
	HasFreeCommands(context.Context, int64) (bool, error)

	StartNext(context.Context, queue.Turn) (*queue.Job, error)
	Pending(context.Context, queue.Turn) (*queue.Pending, error)
	DeferOrFinish(context.Context, queue.Turn, int64, queue.Decision) error
	StartChecked(context.Context, queue.Turn, int64, string, string) (*queue.Job, error)
	MarkVerifying(context.Context, queue.Job, string) error
	StartSettled(context.Context, int64) (bool, error)
	CanceledBy(context.Context, queue.Job) ([]queue.CanceledDeployment, error)

	Unsettled(context.Context, queue.Turn) (queue.Unsettled, error)
	SettleCommand(context.Context, queue.Turn, string, json.RawMessage) (bool, error)
	AbortAttempted(context.Context, queue.Turn, string) (bool, error)
	FinishVerifying(context.Context, queue.Turn, int64, deploy.Result, time.Duration) error
	RecordProxyCheck(context.Context, queue.Turn, bool) error
	RecordContainerState(ctx context.Context, turn queue.Turn, container, state string) error
	RestartDue(context.Context, queue.Turn) (bool, error)
	RestartOpen(context.Context, queue.Turn) (bool, error)

	SweepPlan(context.Context, queue.Turn) (queue.Sweep, error)
	MarkContainersRemoved(ctx context.Context, turn queue.Turn, plan queue.Sweep, removed, absent []string) error
	PruneCheckCommands(context.Context, queue.Turn, time.Duration) error
	PrunePlan(context.Context, queue.Turn, int) (keep, retired []string, err error)
	MarkPruned(context.Context, queue.Turn) error
}
