package remote

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// ExecutionQueue는 배포 하나를 실행하며 명령과 결과를 주고받는 큐다.
type ExecutionQueue interface {
	CreateCommand(ctx context.Context, job queue.Job, kind queue.CommandKind, payload any) (string, error)
	WaitCommandWithin(ctx context.Context, id string, deliverWithin time.Duration) (queue.Command, error)
	StageCompleted(ctx context.Context, job queue.Job, stage deploy.Stage, res deploy.Result) error
	Finish(ctx context.Context, job queue.Job, res deploy.Result) error
}

// RunnerQueue는 Runner가 작업 차례를 관리하는 큐다.
type RunnerQueue interface {
	Removal(context.Context, queue.Turn) (queue.Removal, error)
	BeginOffline(context.Context, queue.Turn) (queue.Removal, error)
	MarkOffline(context.Context, queue.Turn) (queue.Removal, error)
	FinishDelete(context.Context, queue.Turn) error
	CommandsOpen(context.Context, queue.Turn) (bool, error)
	ReserveBuild(context.Context, queue.Job, time.Duration) error
	RecordBuild(context.Context, queue.Job, string) error
	CompleteBuild(ctx context.Context, id, attempt int64, timing *deploy.BuildTiming) error
	HandOffBuild(context.Context, queue.Job) error
	RetryBuild(ctx context.Context, job queue.Job, buildID string) (retrying bool, err error)
	BuildOverdue(context.Context, queue.Job) (bool, error)
	StartExternalLog(context.Context, queue.Job) error
	InterruptedBuilds(context.Context) (map[int64]string, error)
	ExternalBuilds(context.Context, queue.Turn) (map[int64]string, bool, error)

	SetExternalBuilds(enabled bool)
	// Subscribe는 신호가 올 때 깨우는 채널과 그만 받는 함수를 돌려준다. 신호를 놓칠 수 있어 늘 시간을 정해 함께 기다린다.
	Subscribe(store.Signal) (<-chan struct{}, func())
	// NextDue는 빈손으로 끝난 찾기를 다시 할 때까지 남은 시간이다. most보다 길지 않다.
	NextDue(ctx context.Context, started time.Time, filter queue.ClaimFilter, most time.Duration) (time.Duration, error)
	ExecutionQueue
	ClaimTurn(context.Context, queue.ClaimFilter) (*queue.Turn, error)
	LeaseDuration() time.Duration
	Renew(context.Context, queue.Job) error
	ReleaseTurn(ctx context.Context, turn queue.Turn, nextCheck, retryAfter time.Duration, waitReason string) error
	// ReleaseChecked는 차례를 놓으며 점검할 앱인지를 적는다.
	ReleaseChecked(ctx context.Context, turn queue.Turn, nextCheck time.Duration, wanted bool) error
	DeferRemoval(ctx context.Context, turn queue.Turn, first, most time.Duration, waitReason string) error
	HousekeepingDue(context.Context) (bool, error)
	TakeOverExpired(context.Context) (bool, error)
	UpdateWaitingReasons(context.Context) error
	HasFreeCommands(context.Context, int64) (bool, error)

	StartNext(context.Context, queue.Turn) (*queue.Job, error)
	Pending(context.Context, queue.Turn) (*queue.Pending, error)
	DeferOrFinish(context.Context, queue.Turn, int64, queue.Decision) error
	StartChecked(context.Context, queue.Turn, int64, string, string) (*queue.Job, error)
	MarkVerifying(context.Context, queue.Job, string) error
	WaitStartSettled(ctx context.Context, deploymentID int64, within time.Duration)
	CanceledBy(context.Context, queue.Job) ([]queue.CanceledDeployment, error)

	Unsettled(context.Context, queue.Turn) (queue.Unsettled, error)
	SettleCommand(context.Context, queue.Turn, string, json.RawMessage) (bool, error)
	AbortAttempted(ctx context.Context, turn queue.Turn, deploymentID int64, container string) (bool, error)
	Continue(ctx context.Context, turn queue.Turn, deploymentID int64, from deploy.Stage, lost bool) (bool, error)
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
