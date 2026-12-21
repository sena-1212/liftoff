package remote

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

const (
	// canceledStartWait는 취소되거나 실패한 배포가 허락받은 컨테이너 실행이 끝나기를 기다리는 한도다.
	canceledStartWait = 30 * time.Second
	// retryDelay는 아직 확정하거나 점검할 수 없었던 앱을 다시 손보기까지 쉬는 시간이다.
	retryDelay = 2 * time.Second
	// checkCommandsKept는 점검과 확정이 만든 명령을 남겨 두는 시간이다.
	checkCommandsKept = time.Hour
	// maintenanceDeliverWithin은 확정·점검·정리가 보낸 명령을 에이전트가 가져가기를 기다리는 한도다. 에이전트가 자리가 없어
	// 가져가지 않는 동안 그 차례들이 이 서버의 유지보수 자리를 모두 쥐어 다른 머신의 점검·복구까지 막지 않게 한다.
	maintenanceDeliverWithin = 30 * time.Second
	// postDeployPruneDeliverWithin은 배포 뒤 정리 명령의 전달 한도다. 방금 자리를 확인했으므로 그 안에 안 가져가면 포기한다.
	// 덤인 정리 때문에 같은 앱의 다음 대기 배포가 maintenanceDeliverWithin만큼 밀리지 않게 한다.
	postDeployPruneDeliverWithin = 3 * time.Second
	// imagesPruneWithin은 레지스트리 정리 한 번의 한도다. 그동안 앱의 차례를 쥐고 있어 같은 앱의 다음 배포와 롤백이 기다린다.
	imagesPruneWithin = 30 * time.Second
	// undeliveredRetry는 명령이 전달되지 않아 놓은 앱을 다시 손보기까지 쉬는 시간이다.
	undeliveredRetry = 30 * time.Second
	// openRestartRecheck는 결과가 오지 않은 restart의 확정 기한을 기다리는 동안 그 앱을 다시 보는 최대 간격이다.
	// 에이전트의 확실한 결과가 늦게 와도 배포가 확정 기한까지 기다리지 않게 한다. 기한 전의 확인은 쿼리 하나다.
	openRestartRecheck = 15 * time.Second
	// undeliveredReason은 그때 대기 중인 기록에 보이는 대기 사유다.
	undeliveredReason = "the agent did not take a maintenance command in time; it may be at its command limit"

	DefaultCheckInterval  = 30 * time.Second
	DefaultGrace          = 2 * time.Minute
	DefaultMaxDeployments = 16
	DefaultMaxMaintenance = 16
	// DefaultImageRetain은 서비스 중인 이미지 말고 롤백용으로 남기는 이전 이미지 수다(Kamal의 보관 관례).
	DefaultImageRetain = 5
)

// Runner는 앱마다 작업 차례를 잡아 대기 중인 배포 기록을 실행하고, 중단된 작업의 결과를 확정하고,
// 프록시가 기록대로인지 점검하고, 쓰지 않는 이미지를 정리한다. 앱이 다르면 동시에 하되, 이 서버 인스턴스에서
// 동시에 하는 배포와 확정·점검·정리의 수는 각 상한을 넘지 않는다.
type Runner struct {
	Gate  Gate
	Queue RunnerQueue
	// RenewInterval은 앱 작업 차례의 임대 갱신 주기다. 0이면 큐 임대 시간의 1/3이다.
	RenewInterval time.Duration
	// RestartRetry는 재시작을 보류한 이유와 함께 기록할 재시도 간격이다.
	RestartRetry time.Duration
	Log          *slog.Logger
	// AppDomain은 전환과 재등록에 쓰는 앱 도메인이다. 비어 있으면 localhost를 쓴다.
	AppDomain string
	// Interval은 손볼 것이 없을 때 다시 찾기까지 기다리는 시간이다.
	Interval time.Duration
	// CheckInterval은 할 일이 없는 앱의 프록시를 점검하는 주기다.
	CheckInterval time.Duration
	// Grace는 종료 신호를 받은 뒤 진행 중인 배포와 롤백이 끝나기를 기다리는 한도다.
	// 넘기면 그 작업을 멈추고 확인 중으로 둔다.
	Grace time.Duration
	// MaxDeployments는 동시에 진행하는 자동 배포·최신 배포·롤백·다시 배포 수의 상한이다. 0 이하면 DefaultMaxDeployments다.
	MaxDeployments int
	// MaxMaintenance는 동시에 하는 확정·점검·정리 수의 상한이다. 0 이하면 DefaultMaxMaintenance다.
	// 배포와 따로 세므로, 배포가 상한을 다 써도 다른 앱의 확정·점검·정리는 계속된다.
	MaxMaintenance int
	// ImageRetain은 서비스 중인 이미지 말고 롤백용으로 남기는 이전 이미지 수다. 0이면 서비스 중인 것만 남긴다.
	ImageRetain int
	// RestartEnabled는 호환 버전의 서버와 에이전트를 배치한 뒤 자동 재시작 명령을 발행한다.
	RestartEnabled bool
	// Builder는 배포할 이미지를 만든다. nil이면 앱이 배치된 머신의 에이전트가 빌드한다.
	Builder deploy.Builder
	// Images는 에이전트 정리 뒤에 함께 정리할 레지스트리다. nil이면 정리하지 않는다.
	Images ImageStore

	deploys     slots
	maintenance slots
	// 차례 후보를 찾는 동안 임시로 잡은 자리를 배포 뒤 정리에서 사용 중인 자리로 보지 않는다.
	claimMu sync.Mutex
	// deliverWithin은 확정·점검·정리 명령의 전달 한도다. 0이면 maintenanceDeliverWithin이다(시험이 줄인다).
	deliverWithin time.Duration
	// restartRecheck는 확정 기한 전의 restart를 다시 보는 최대 간격이다. 0이면 openRestartRecheck다(시험이 줄인다).
	restartRecheck time.Duration
	// pruneImagesWithin은 레지스트리 정리의 한도다. 0이면 imagesPruneWithin이다(시험이 줄인다).
	pruneImagesWithin time.Duration
	// turnStarted는 잡은 차례를 처리하기 시작할 때 부르고, 돌려준 함수는 그 차례의 처리가 끝난 뒤(차례를 놓은 뒤)에 부른다.
	// 운영에서는 nil이다. 차례를 놓는 때는 밖에서 볼 수 없어 시험이 이것으로 맞춘다.
	turnStarted func(queue.Turn) (done func())
}

// ImageStore는 앱 이미지를 보관하는 레지스트리다.
type ImageStore interface {
	RemoveRepository(context.Context, int64, string) error
	// Prune은 그 앱의 쓰지 않는 이미지를 지우고 지운 것을 돌려준다. keep은 지우지 않는다. retired는 롤백할 수 없게 정한
	// 이미지 전부라, 이미 지웠거나 레지스트리에 올린 적이 없는 이미지도 들어 있다.
	Prune(ctx context.Context, appID int64, appName string, keep, retired []string) (removed []string, err error)
}

// slots는 한 종류의 일에 쓰는 자리다. 서버 인스턴스 안에서만 센다(전체 머신의 상한은 에이전트가 지킨다).
type slots chan struct{}

func newSlots(n int) slots { return make(slots, n) }

// tryAcquire는 자리가 있으면 하나 차지하고 true를 돌려준다. 기다리지 않는다.
func (s slots) tryAcquire() bool {
	select {
	case s <- struct{}{}:
		return true
	default:
		return false
	}
}

// release는 차지한 자리 하나를 돌려준다. 차지하지 않은 자리를 돌려주는 것은 프로그램 오류다.
func (s slots) release() {
	select {
	case <-s:
	default:
		panic("remote: released a slot that was not held")
	}
}

// claim은 남은 자리 안에서 작업 차례 하나를 잡는다. 잡으면 그 목적의 자리 하나를 차지한 채로 돌려준다
// (배포는 배포 자리, 확정·점검·정리는 유지보수 자리). 자리를 먼저 차지한 뒤 잡으므로, 그 사이에 다른 차례가
// 자리를 가져가 상한을 넘는 일이 없다. 잡지 못하면 차지한 자리를 모두 돌려주고 nil이다.
func (r *Runner) claim(ctx context.Context) *queue.Turn {
	r.claimMu.Lock()
	defer r.claimMu.Unlock()
	work := r.deploys.tryAcquire()
	maintenance := r.maintenance.tryAcquire()
	if !work && !maintenance {
		return nil
	}
	turn, err := r.Queue.ClaimTurn(ctx, queue.ClaimFilter{Work: work, Maintenance: maintenance})
	if err != nil {
		if ctx.Err() == nil {
			r.Log.Error("claim failed", "error", err)
		}
		turn = nil
	}
	keepWork := turn != nil && turn.Purpose == queue.PurposeWork
	keepMaintenance := turn != nil && !keepWork
	if work && !keepWork {
		r.deploys.release()
	}
	if maintenance && !keepMaintenance {
		r.maintenance.release()
	}
	return turn
}

func (r *Runner) tryMaintenance() bool {
	r.claimMu.Lock()
	defer r.claimMu.Unlock()
	return r.maintenance.tryAcquire()
}

// housekeeping은 만료된 작업 차례를 넘겨받고 대기 사유를 고친다.
func (r *Runner) housekeeping(ctx context.Context) {
	for {
		took, err := r.Queue.TakeOverExpired(ctx)
		if err != nil {
			if ctx.Err() == nil {
				r.Log.Error("takeover failed", "error", err)
			}
			break
		}
		if !took {
			break
		}
		r.Log.Warn("took over an expired app turn; a deployment it was running is now verifying")
	}
	if err := r.Queue.UpdateWaitingReasons(ctx); err != nil && ctx.Err() == nil {
		r.Log.Error("updating waiting reasons failed", "error", err)
	}
}

// keepLease는 job의 작업 차례 임대를 주기적으로 갱신한다. 임대를 잃으면 cancel을 불러 하던 일을 멈춘다.
func (r *Runner) keepLease(ctx context.Context, job queue.Job, cancel context.CancelFunc) {
	ticker := time.NewTicker(r.RenewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		err := r.Queue.Renew(ctx, job)
		if errors.Is(err, queue.ErrLost) {
			r.Log.Warn("lost the app turn; stopping this run", "app", job.AppName, "generation", job.Generation)
			cancel()
			return
		}
		if err != nil && ctx.Err() == nil {
			// DB에 닿지 못했다. 다음 주기에 다시 해 보고, 그 사이 임대가 만료되면 Renew가 ErrLost를 준다.
			r.Log.Error("lease renewal failed", "app", job.AppName, "error", err)
		}
	}
}

// Run은 ctx가 끝날 때까지(종료 신호) 돈다. 그 뒤에는 새 작업을 가져가지 않고, 진행 중인 배포와 롤백이
// 끝나기를 Grace까지 기다린다. 확정과 점검은 기다리지 않고 멈춘다. 한도를 넘긴 작업은 멈추고 확인 중으로 둔다.
// 갱신 주기가 임대 시간보다 짧지 않으면 작업을 받기 전에 오류를 돌려준다.
func (r *Runner) Run(ctx context.Context) error {
	lease := r.Queue.LeaseDuration()
	if r.RenewInterval == 0 {
		r.RenewInterval = lease / 3
	}
	if r.RenewInterval <= 0 || r.RenewInterval >= lease {
		return fmt.Errorf("renew interval %s must be positive and shorter than lease %s", r.RenewInterval, lease)
	}

	// 첫 차례를 잡기 전에 실제 빌더에 맞춰 머신의 빌드 자리 예약 여부를 정한다.
	r.Queue.SetExternalBuilds(r.Builder != nil)
	interval := r.Interval
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	if r.CheckInterval <= 0 {
		r.CheckInterval = DefaultCheckInterval
	}
	if r.Grace <= 0 {
		r.Grace = DefaultGrace
	}
	if r.MaxDeployments <= 0 {
		r.MaxDeployments = DefaultMaxDeployments
	}
	if r.MaxMaintenance <= 0 {
		r.MaxMaintenance = DefaultMaxMaintenance
	}
	if r.deliverWithin <= 0 {
		r.deliverWithin = maintenanceDeliverWithin
	}
	if r.restartRecheck <= 0 {
		r.restartRecheck = openRestartRecheck
	}
	if r.pruneImagesWithin <= 0 {
		r.pruneImagesWithin = imagesPruneWithin
	}
	if r.RestartRetry <= 0 {
		r.RestartRetry = queue.DefaultRestartRetry
	}
	r.deploys = newSlots(r.MaxDeployments)
	r.maintenance = newSlots(r.MaxMaintenance)
	// work는 종료 신호 뒤에도 한도까지 이어 가는 배포와 롤백의 ctx다.
	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWork()

	var wg sync.WaitGroup
	for ctx.Err() == nil {
		// 자리가 모두 차도 만료된 차례의 인계와 대기 사유 갱신은 계속한다.
		r.housekeeping(ctx)
		turn := r.claim(ctx)
		if turn == nil {
			select {
			case <-ctx.Done():
			case <-time.After(interval):
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.handle(ctx, work, *turn)
		}()
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(r.Grace):
		r.Log.Warn("shutdown limit reached; stopping the work in progress, which stays as verifying", "limit", r.Grace)
		stopWork()
		<-done
	}
	return nil
}

// handle은 잡은 차례로 할 일을 한다. stop은 종료 신호, work는 배포와 롤백이 쓰는 ctx다.
// claim이 차지한 그 목적의 자리는 끝날 때 돌려준다.
func (r *Runner) handle(stop, work context.Context, turn queue.Turn) {
	if r.turnStarted != nil {
		defer r.turnStarted(turn)()
	}
	holdsDeploy := turn.Purpose == queue.PurposeWork
	holdsMaintenance := !holdsDeploy
	defer func() {
		if holdsDeploy {
			r.deploys.release()
		}
		if holdsMaintenance {
			r.maintenance.release()
		}
	}()
	log := r.Log.With("app", turn.AppName, "generation", turn.Generation)
	// 임대를 잃으면 하던 일을 멈춘다. 그 뒤로는 세대가 달라 이 실행이 명령을 만들거나 기록을 바꿀 수 없다.
	leased, cancel := context.WithCancel(work)
	defer cancel()
	go r.keepLease(leased, turn.Job(), cancel)
	// 확정과 점검은 종료 신호를 받으면 바로 멈춘다.
	quick, cancelQuick := context.WithCancel(leased)
	defer cancelQuick()
	defer context.AfterFunc(stop, cancelQuick)()

	exec := For(r.Queue, turn.Job())
	if turn.Purpose != queue.PurposeWork {
		// 확정·점검·정리의 명령은 에이전트가 한도 안에 가져가지 않으면 무효로 하고 차례를 놓는다(releaseUndelivered).
		// 배포는 에이전트의 자리를 기다리는 것이 정상이므로 한도를 두지 않는다.
		exec.deliverWithin = r.deliverWithin
	}
	if turn.Purpose == queue.PurposeSettle {
		settled, after := r.settle(quick, log, turn, exec)
		switch {
		case exec.Undelivered():
			r.releaseUndelivered(quick, log, turn)
		case settled:
			// 확정했으면 바로 점검해 남은 컨테이너를 정리한다. 이전 대상이 드레인 중일 수 있으면 그 시간만큼 미룬다.
			r.release(log, turn, after, 0, "")
		default:
			// 기한이 정해진 것(restart)을 기다리면 그때 다시 손본다.
			r.release(log, turn, -1, cmp.Or(after, retryDelay), "waiting for an interrupted operation to be confirmed")
		}
		return
	}

	if turn.Purpose == queue.PurposeOffline {
		r.offline(quick, log, turn, exec)
		return
	}
	// 이전 서버에서 시작한 retire가 새 컨테이너를 지우지 못하게 한다.
	if turn.OwnerID != 0 {
		if open, err := r.Queue.CommandsOpen(quick, turn); err != nil || open {
			if err != nil {
				log.Error("could not check earlier agent commands", "error", err)
			} else {
				log.Warn("waiting for earlier agent commands before deployment")
			}
			r.release(log, turn, -1, retryDelay, "waiting for earlier agent commands")
			return
		}
	}

	// 대기 중인 기록을 실행하기 전에, 그리고 할 일이 없는 앱은 주기적으로, 프록시가 기록대로인지 본다.
	state := r.checkProxy(quick, log, turn, exec)
	switch {
	case exec.Undelivered():
		r.releaseUndelivered(quick, log, turn)
		return
	case state == proxyUnsettled:
		// 재등록이나 재시작이 끝났는지 모른다. 확정 절차가 확인할 때까지 이 앱의 다음 작업과 정리를 시작하지 않는다.
		r.release(log, turn, -1, retryDelay, "waiting for an interrupted operation to be confirmed")
		return
	case state == proxyUnread && turn.Purpose == queue.PurposeWork:
		// 프록시에 대상이 없는지 알 수 없다. 복구가 대기 중인 작업보다 먼저이므로(요구 17) 읽힐 때까지 시작하지 않는다.
		r.release(log, turn, -1, retryDelay, "the proxy could not be read")
		return
	case state == proxyUnread:
		r.release(log, turn, r.CheckInterval, 0, "")
		return
	}
	// 점검 차례에도 그 사이 접수된 기록이 있으면 시작한다. 다만 배포 자리를 얻었을 때만이다. 못 얻으면 시작하지 않고
	// 점검만 마쳐 다음 점검 기한으로 놓으므로, 같은 앱을 곧바로 다시 잡지 않고 대기 중인 기록은 다른 서버나
	// 자리가 난 이 서버가 work로 잡는다.
	if stop.Err() == nil && !holdsDeploy {
		holdsDeploy = r.deploys.tryAcquire()
	}
	if stop.Err() == nil && holdsDeploy {
		job, released, err := r.startNext(quick, turn)
		if released {
			return
		}
		switch {
		case errors.Is(err, queue.ErrLost):
			return
		case err != nil:
			// 시작이 DB에 반영됐는지 알 수 없다(커밋은 됐는데 응답만 잃었을 수 있다). 차례를 놓으면 진행 중으로
			// 바뀐 기록이 담당 없이 남아 다시 잡히지 않으므로, 놓지 않고 임대가 만료되게 둔다. 넘겨받는 쪽이
			// 진행 중인 기록을 확인 중으로 바꿔 확정하고, 기록이 그대로 대기 중이면 다시 시작한다.
			if quick.Err() == nil {
				log.Error("could not start the next deployment; leaving the turn to expire", "error", err)
			}
			return
		case job != nil:
			// 이제 배포다. 점검 차례로 차지한 유지보수 자리는 돌려준다.
			if holdsMaintenance {
				r.maintenance.release()
				holdsMaintenance = false
			}
			if !r.run(leased, *job) {
				return
			}
			r.deploys.release()
			holdsDeploy = false
			// 방금 끝난 기록은 마지막 정리보다 새롭다. 대기가 이어져도 정리할 수 있게 차례를 놓기 전에 한다.
			if quick.Err() == nil && r.tryMaintenance() {
				holdsMaintenance = true
				available, err := r.Queue.HasFreeCommands(quick, turn.MachineID)
				if err != nil && quick.Err() == nil {
					log.Warn("could not check agent command slots for post-deployment prune", "error", err)
				}
				if available && err == nil {
					pruner := For(r.Queue, turn.Job())
					pruner.deliverWithin = min(r.deliverWithin, postDeployPruneDeliverWithin)
					r.prune(quick, log, turn, pruner)
					r.pruneCheckCommands(quick, log, turn)
				}
			}
			// 배포 뒤 정리를 못 했어도 다음 대기 배포에 재시도 간격을 걸지 않는다.
			r.release(log, turn, r.CheckInterval, 0, "")
			return
		}
	}
	if holdsDeploy {
		r.deploys.release()
		holdsDeploy = false
	}
	if !holdsMaintenance {
		// 차례를 잡은 뒤 빌드 자리가 찼다면 남은 일은 유지보수 자리로만 한다.
		holdsMaintenance = r.tryMaintenance()
		if !holdsMaintenance {
			r.release(log, turn, r.CheckInterval, 0, "")
			return
		}
		exec.deliverWithin = r.deliverWithin
	}
	if state == proxyOK {
		r.sweep(quick, log, turn, exec)
	}
	// 이미지 정리는 컨테이너 정리 후보가 없거나 드레인 유예 중이어도 한다. 에이전트는 컨테이너가 쓰는 이미지를 지우지 않는다.
	if turn.PruneDue && !exec.Undelivered() {
		r.prune(quick, log, turn, exec)
	}
	if exec.Undelivered() {
		r.releaseUndelivered(quick, log, turn)
		return
	}
	r.pruneCheckCommands(quick, log, turn)
	r.release(log, turn, r.CheckInterval, 0, "")
}

// pruneCheckCommands는 점검과 확정이 만든 끝난 명령 가운데 오래된 것을 지운다.
func (r *Runner) pruneCheckCommands(ctx context.Context, log *slog.Logger, turn queue.Turn) {
	if err := r.Queue.PruneCheckCommands(ctx, turn, checkCommandsKept); err != nil && ctx.Err() == nil {
		log.Warn("could not prune old check commands", "error", err)
	}
}

// releaseUndelivered는 확정·점검·정리 명령을 에이전트가 한도 안에 가져가지 않아 무효로 한 뒤 차례를 놓는다.
// 점검 기한은 그대로 두고 undeliveredRetry 뒤에 다시 손본다. 이미 가져간 명령은 보고 침묵 규칙(ErrAgentLost)을 따른다.
// 이 경로가 되풀이돼도 무효로 한 명령이 쌓이지 않게 오래된 것을 지운다.
func (r *Runner) releaseUndelivered(ctx context.Context, log *slog.Logger, turn queue.Turn) {
	log.Warn("the agent did not take a maintenance command in time; trying again later", "after", undeliveredRetry)
	r.pruneCheckCommands(ctx, log, turn)
	r.release(log, turn, -1, undeliveredRetry, undeliveredReason)
}

// release는 작업 차례를 놓는다. waitReason은 대기 중인 작업을 시작하지 못한 까닭이고, 이력의 대기 사유로 보인다.
func (r *Runner) release(log *slog.Logger, turn queue.Turn, nextCheck, retryAfter time.Duration, waitReason string) {
	// 종료 중이거나 차례의 ctx가 끝났어도 놓는다.
	if err := r.Queue.ReleaseTurn(context.Background(), turn, nextCheck, retryAfter, waitReason); err != nil {
		log.Error("could not release the app turn", "error", err)
	}
}

// run은 배포 기록 한 건을 실행한다. 결과가 정해졌으면 true를 돌려준다.
func (r *Runner) run(ctx context.Context, job queue.Job) bool {
	log := r.Log.With("deployment", job.DeploymentID, "app", job.AppName, "generation", job.Generation)
	log.Info("deployment started", "commit", job.CommitSHA, "kind", job.Kind)

	exec := For(r.Queue, job)
	var builder deploy.Builder = exec
	if external, ok := r.Builder.(deploy.ExternalBuilder); ok {
		builder = trackedBuild{external, r.Queue, job}
	} else if r.Builder != nil {
		builder = r.Builder
	}
	res := deploy.Flow{Builder: builder, Runtime: exec, Proxy: exec}.Run(ctx, job.DeployJob(r.AppDomain), exec)
	if res.Outcome != deploy.Unknown {
		log.Info("deployment finished", "commit", cmp.Or(res.CommitSHA, job.CommitSHA), "outcome", res.Outcome, "stage", res.Stage, "reason", res.Reason)
		r.removeCanceled(ctx, log, job, exec)
		return true
	}

	// 결과를 알 수 없다. 다시 실행하지 않고 확인 중으로 둔다. 확정은 차례를 다시 잡은 서버가 한다.
	reason := "outcome unknown at stage " + string(res.Stage)
	if res.Err != nil {
		reason += ": " + res.Err.Error()
	}
	// 종료 한도를 넘겨 ctx가 끝났어도 기록한다.
	err := r.Queue.MarkVerifying(context.WithoutCancel(ctx), job, reason)
	switch {
	case errors.Is(err, queue.ErrLost):
		// 롤백이 이 배포를 취소했거나 다른 서버가 넘겨받았다. 기록은 그쪽이 이미 바꿨다.
		log.Info("this run no longer owns the deployment; nothing recorded")
	case err != nil:
		log.Error("could not mark deployment as verifying", "error", err)
	default:
		log.Warn("deployment outcome unknown; now verifying", "stage", res.Stage, "error", res.Err)
	}
	return false
}

// waitStartSettled는 그 기록이 허락받은 컨테이너 실행이 끝나기를 잠깐 기다린다.
// 그 전에 컨테이너를 지우면 뒤늦게 만들어진 컨테이너가 남는다.
func (r *Runner) waitStartSettled(ctx context.Context, deploymentID int64) {
	deadline := time.Now().Add(canceledStartWait)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if settled, err := r.Queue.StartSettled(ctx, deploymentID); err != nil || settled {
			return
		}
		sleepCtx(ctx, 200*time.Millisecond)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// removeCanceled는 job(롤백)이 접수될 때 취소한 배포의 컨테이너를 지운다.
// 여기서 지우지 못한 컨테이너는 주기 점검이 정리한다.
func (r *Runner) removeCanceled(ctx context.Context, log *slog.Logger, job queue.Job, exec *Executor) {
	canceled, err := r.Queue.CanceledBy(ctx, job)
	if err != nil {
		log.Error("could not list the deployments this rollback canceled", "error", err)
		return
	}
	for _, d := range canceled {
		r.waitStartSettled(ctx, d.ID)
		for _, name := range d.Containers {
			if err := exec.Remove(ctx, name, deploy.WithStopTimeout(d.StopTimeout)); err != nil {
				log.Warn("could not remove the container of a canceled deployment", "container", name, "error", err)
			}
		}
	}
}

// proxyState는 프록시 점검의 결과다.
type proxyState int

const (
	proxyOK         proxyState = iota // 프록시의 대상이 기록과 같다(또는 서비스 중인 버전이 아직 없다)
	proxyMismatch                     // 대상이 기록과 다르다. 바꾸지 않고 표시만 한다
	proxyUnread                       // 조회하지 못했다. 아무것도 바꾸지 않았다
	proxyUnrepaired                   // 대상이 없는데 다시 등록하지 못했다
	proxyUnsettled                    // 재등록 호출이나 재시작이 끝났는지 모른다
)

// checkProxy는 프록시에 그 앱의 대상이 기록상 서비스 중인 컨테이너인지 본다(요구 17·18).
// 대상이 없으면 기록된 버전으로 다시 등록하고, 다르면 바꾸지 않고 불일치만 적는다. 조회에 실패하면 아무것도 바꾸지 않는다.
func (r *Runner) checkProxy(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) proxyState {
	serving := turn.ServingContainers
	if len(serving) == 0 {
		return proxyOK
	}
	// 조회하면서 프록시가 서비스 중인 컨테이너의 앱 네트워크에 닿게 한다. 프록시가 다시 만들어져 연결을 잃었어도
	// 대상 등록이 남아 있으면 이것으로, 등록까지 사라졌으면 아래 재등록으로 새 배포 없이 복구된다.
	// 컨테이너 상태는 읽혔으면 언제나 적는다. 다시 시작은 프록시가 그 컨테이너로 보낼 때만
	// 한다. 대상이 없거나 다르거나 모르면 그 컨테이너가 서비스 중이라는 근거가 없다(되살리면 큐 소비자 같은 일이 다시 돈다).
	obs, err := exec.CheckTarget(ctx, serving[0])
	if err != nil || !obs.TargetKnown {
		if err == nil {
			r.checkContainers(ctx, log, turn, exec, obs.Container, false)
		}
		if ctx.Err() == nil {
			log.Warn("proxy check: the target could not be read; nothing changed", "error", err)
		}
		return proxyUnread
	}
	record := func(mismatch bool) {
		if err := r.Queue.RecordProxyCheck(ctx, turn, mismatch); err != nil && ctx.Err() == nil {
			log.Warn("could not record the proxy check", "error", err)
		}
	}
	targets := obs.Observation().Targets
	switch {
	case deploy.SameContainers(serving, targets):
		restartOpen := r.checkContainers(ctx, log, turn, exec, obs.Container, true)
		record(false)
		if restartOpen {
			return proxyUnsettled
		}
		return proxyOK
	case len(targets) == 0:
		r.checkContainers(ctx, log, turn, exec, obs.Container, false)
		log.Warn("the proxy has no target for the app; registering the serving version again", "containers", serving)
		judgement, err := exec.Register(ctx, deploy.SwitchRequest{
			DeploymentID:  turn.ServingID,
			AppName:       turn.AppName,
			Host:          deploy.AppHost(turn.AppName, r.AppDomain),
			Containers:    serving,
			Added:         serving,
			Port:          turn.Port,
			HealthPath:    turn.HealthPath,
			DeployTimeout: turn.ServingDeployTimeout,
		})
		var failure *deploy.Failure
		switch {
		case errors.As(err, &failure):
			// 등록 호출을 시작하지 못했다. 다음 점검에서 다시 한다.
			log.Warn("registration was not started", "reason", failure.Reason)
			return proxyUnrepaired
		case err != nil:
			if ctx.Err() == nil {
				log.Warn("registration result is unknown", "error", err)
			}
			return proxyUnsettled
		case judgement.Verdict == deploy.SwitchSucceeded:
			log.Info("the serving version is registered with the proxy again")
			record(false)
			return proxyOK
		case judgement.Verdict == deploy.SwitchUndetermined:
			// 등록 호출이 끝났는지 모른다. 늦게 끝나면 그 사이에 한 배포의 대상을 덮어쓰므로 대기 작업을 시작하지 않는다.
			log.Warn("registration is not determined yet", "reason", judgement.Reason)
			return proxyUnsettled
		default:
			log.Warn("registration did not take effect", "reason", judgement.Reason)
			return proxyUnrepaired
		}
	default:
		r.checkContainers(ctx, log, turn, exec, obs.Container, false)
		log.Warn("proxy target differs from the serving record; leaving it as it is",
			"targets", targets, "recorded", serving)
		record(true)
		return proxyMismatch
	}
}

// checkContainers는 서비스 중인 컨테이너마다 checkContainer를 한다. first는 대상과 함께 읽은 첫 컨테이너의 상태이고,
// 나머지는 하나씩 조회한다. 다시 시작했는데 끝났는지 모르는 것이 생기면 거기서 멈추고 true를 돌려준다.
func (r *Runner) checkContainers(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor, first *protocol.ContainerStatus, restartable bool) (restartOpen bool) {
	for i, container := range turn.ServingContainers {
		seen := first
		if i > 0 {
			obs, _, err := exec.ObserveContainer(ctx, container)
			if err != nil {
				if ctx.Err() == nil {
					log.Warn("could not read the state of a serving container", "container", container, "error", err)
				}
				continue
			}
			seen = obs.Container
		}
		if r.checkContainer(ctx, log, turn, exec, container, seen, restartable) {
			return true
		}
	}
	return false
}

// checkContainer는 주기 점검이 읽은 서비스 중인 컨테이너의 상태를 그대로 적고, 멈춰 있고 restartable이면 다시 시작한다.
// 일시 정지(끝났는지 모르는 전환을 막으려고 abort가 건 것일 수 있다)와 Docker가 다시 시작하는 중인 것은 그대로 둔다.
// 없거나 지울 수만 있는 컨테이너는 새로 만들지 않고 경고만 남긴다. 상태를 알리지 않은 옛 에이전트면 아무것도 하지 않는다.
// 다시 시작했는데 끝났는지 모르면 true를 돌려준다.
func (r *Runner) checkContainer(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor, container string, seen *protocol.ContainerStatus, restartable bool) (restartOpen bool) {
	if seen == nil || seen.State == "" {
		return false
	}
	log = log.With("container", container)
	r.recordContainer(ctx, log, turn, container, seen.State)
	switch seen.State {
	case protocol.ContainerStopped:
		if !restartable {
			log.Warn("the serving container is stopped, but the proxy target is not it or could not be read; not starting it")
			return false
		}
		switch {
		case !r.RestartEnabled:
		case turn.Purpose == queue.PurposeWork:
			// 대기 중인 배포·롤백이 컨테이너를 바꾸거나 다시 서비스하므로 먼저다(허락도 같은 기준으로 거절한다).
			log.Warn("the serving container is stopped; the queued deployment runs instead of a restart")
		default:
			return r.restartContainer(ctx, log, turn, exec, container)
		}
	case protocol.ContainerMissing, protocol.ContainerRemoving:
		log.Warn("the serving container does not exist or is being removed; it is not recreated automatically. Redeploy or roll back the app",
			"state", seen.State)
	case protocol.ContainerDead:
		log.Warn("the serving container is dead and Docker can only remove it; remove it and redeploy, or roll back the app")
	case protocol.ContainerRestarting:
		log.Warn("the serving container is being restarted by Docker")
	}
	return false
}

func (r *Runner) recordContainer(ctx context.Context, log *slog.Logger, turn queue.Turn, container, state string) {
	if err := r.Queue.RecordContainerState(ctx, turn, container, state); err != nil && ctx.Err() == nil && !errors.Is(err, queue.ErrLost) {
		log.Warn("could not record the container state", "error", err)
	}
}

// restartContainer는 멈춘 서비스 중인 컨테이너를 다시 시작한다. 마지막 재시작 허락에서 간격이 지나지 않았으면
// 명령을 만들지 않는다(간격은 허락이 다시 확인한다). 명령이 상태를 새로 읽었으면 그 상태를 적고, 읽지 못했으면
// 점검이 읽은 멈춤 상태를 그대로 둔다. 확실한 실패가 아닌 오류면 허락받고 결과가 없는 restart가 남았는지 DB로 보고,
// 남았으면(읽지 못해도) 시작이 계속될 수 있으므로 true를 돌려준다.
func (r *Runner) restartContainer(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor, container string) (open bool) {
	due, err := r.Queue.RestartDue(ctx, turn)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("could not read the last restart attempt", "error", err)
		}
		return false
	}
	if !due {
		log.Warn("the serving container is stopped; waiting before starting it again", "retry_interval", r.RestartRetry)
		return false
	}
	log.Warn("the serving container is stopped; starting it again")
	res, err := exec.Restart(ctx, container)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("could not confirm the serving container restart", "error", err)
		}
		var failure *deploy.Failure
		if errors.As(err, &failure) {
			return false
		}
		// 무효가 됐거나, 허락 전에 에이전트를 잃었거나, 명령을 만들지 못했으면 아무것도 시작되지 않았다.
		open, err := r.Queue.RestartOpen(ctx, turn)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("could not read whether the restart is still open; treating it as open", "error", err)
			}
			return true
		}
		return open
	}
	if res.State != "" {
		r.recordContainer(ctx, log, turn, container, res.State)
	}
	if res.Started {
		log.Info("the serving container was started again", "state", res.State)
	} else {
		log.Info("the agent did not restart the serving container", "state", res.State)
	}
	return false
}

// sweep은 끝난 것이 기록으로 확인된 그 앱의 남은 컨테이너를 지운다(실패하거나 취소된 작업, 밀려난 버전, 중단된 정리가 남긴 것).
// 에이전트가 지웠다고 답한 컨테이너와, 컨테이너 실행 결과가 확실한데 이미 없다고 답한 컨테이너의 기록에는 표시해
// 다음부터 보내지 않는다.
func (r *Runner) sweep(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) {
	plan, err := r.Queue.SweepPlan(ctx, turn)
	if errors.Is(err, queue.ErrSweepLater) {
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("could not plan the container sweep", "error", err)
		}
		return
	}
	if plan.Empty() {
		return
	}
	res, err := exec.Sweep(ctx, plan)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("container sweep failed", "error", err)
		}
		return
	}
	if len(res.Removed) > 0 {
		log.Info("removed leftover containers", "containers", res.Removed)
	}
	if err := r.Queue.MarkContainersRemoved(ctx, turn, plan, res.Removed, res.Absent); err != nil && ctx.Err() == nil {
		log.Warn("could not record the swept containers", "error", err)
	}
}

// prune은 그 앱의 이미지 가운데 남길 것을 정하고(롤백할 수 없게 될 이미지를 함께 적는다) 나머지를 에이전트에게 지우게 한 뒤
// 레지스트리에서도 지운다. 둘 가운데 하나가 실패하거나 에이전트가 모르는 명령이어도 정리한 것으로 적어 정리 주기 뒤에 다시 한다.
// 지우지 못한 이미지는 다음 정리 때 다시 해 본다. 종료 신호나 차례를 잃어 멈추면 적지 않는다.
func (r *Runner) prune(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) {
	keep, retired, err := r.Queue.PrunePlan(ctx, turn, r.ImageRetain)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, queue.ErrLost) {
			log.Warn("could not plan the image prune", "error", err)
		}
		return
	}
	res, err := exec.Prune(ctx, keep)
	// 에이전트가 명령을 가져가지 않았으면 아무것도 하지 않았으므로 정리한 것으로 적지 않는다(차례를 놓고 곧 다시 한다).
	if ctx.Err() != nil || errors.Is(err, queue.ErrLost) || errors.Is(err, queue.ErrNotDelivered) {
		return
	}
	switch {
	case err != nil:
		log.Warn("image prune failed; trying again after the prune interval", "error", err)
	case len(res.Removed) > 0 || len(res.InUse) > 0:
		log.Info("pruned images", "removed", res.Removed, "in_use", res.InUse)
	}
	if r.Images != nil && !r.pruneImages(ctx, log, turn, keep, retired) {
		return
	}
	if err := r.Queue.MarkPruned(ctx, turn); err != nil && ctx.Err() == nil && !errors.Is(err, queue.ErrLost) {
		log.Warn("could not record the image prune", "error", err)
	}
}

// pruneImages는 레지스트리에서 그 앱의 쓰지 않는 이미지를 지운다. 실패는 로그로만 남긴다.
// 차례를 잃었거나 종료 신호로 멈췄으면 false다.
func (r *Runner) pruneImages(ctx context.Context, log *slog.Logger, turn queue.Turn, keep, retired []string) bool {
	// 에이전트 명령과 달리 레지스트리는 차례를 확인하지 않는다. 차례를 잃은 뒤의 keep은 낡았을 수 있으므로 부르기 전에 확인한다.
	if err := r.Queue.Renew(ctx, turn.Job()); err != nil {
		if ctx.Err() == nil && !errors.Is(err, queue.ErrLost) {
			log.Warn("could not confirm the app turn before the registry prune", "error", err)
		}
		return false
	}
	limited, cancel := context.WithTimeout(ctx, r.pruneImagesWithin)
	defer cancel()
	removed, err := r.Images.Prune(limited, turn.AppID, turn.AppName, keep, retired)
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		log.Warn("registry image prune failed; trying again after the prune interval", "error", err)
	}
	if len(removed) > 0 {
		log.Info("pruned registry images", "removed", removed)
	}
	return true
}

// settle은 중단된 작업의 결과를 확정한다(요구 15). 다시 실행하지 않고, 에이전트가 조회한 프록시의 상태로
// 이미 보낸 프록시 호출이 끝났거나 더는 효력을 낼 수 없음을 확인한 뒤, 전환됐으면 성공으로 아니면 실패로 기록한다.
// 아직 정할 수 없으면 false를 돌려준다. 그때는 앞서 확정한 restart와 프록시 호출 말고는 아무것도 바꾸지 않았다.
// after는 확정했으면 다음 점검(남은 컨테이너 정리)을 미룰 시간이고, 못 했으면 다시 손보기까지 기다릴 시간이다(0이면 정하지 않음).
func (r *Runner) settle(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) (settled bool, after time.Duration) {
	pending, err := r.Queue.Unsettled(ctx, turn)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("could not read what needs settling", "error", err)
		}
		return false, 0
	}

	// 0. 결과가 오지 않은 restart를 확정한다. 기한 전에는 Docker가 늦게 시작할 수 있으므로 그 앱에서 아무것도 하지 않고
	// 다시 손본다(에이전트의 결과가 늦게 올 수 있으므로 기한보다 자주 본다).
	var wait time.Duration
	for _, open := range pending.OpenRestarts {
		wait = max(wait, open.Wait)
	}
	if wait > 0 {
		log.Info("settle: waiting before settling a container restart whose result did not arrive", "deadline_in", wait)
		return false, min(wait, r.restartRecheck)
	}
	for _, open := range pending.OpenRestarts {
		if !r.settleRestart(ctx, log, turn, exec, open.Command) {
			return false, 0
		}
	}

	// observed는 호출을 조회해 판정한다. 정할 수 없으면 ok가 false다.
	type result struct {
		judgement deploy.Judgement
		raw       queue.Command
	}
	observed := func(call queue.Command) (result, bool) {
		obs, obsCmd, err := exec.Observe(ctx, call.ID, call.Handle)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("settle: could not observe the proxy call", "command", call.ID, "error", err)
			}
			return result{}, false
		}
		if call.Kind == queue.CommandRetire {
			// 경로는 이름으로 지운다. 옛 호출이 늦게 시작하거나 계속 실행되는 동안 복원하거나 이름을 풀지 않는다.
			switch obs.Call {
			case deploy.CallSucceeded, deploy.CallRejected, deploy.CallLost, deploy.CallMissing:
				return result{raw: obsCmd}, true
			case deploy.CallNotStarted:
				return result{raw: obsCmd}, call.GrantedAt != nil && !obsCmd.CreatedAt.Before(call.GrantedAt.Add(deploy.GrantTimeout))
			default:
				return result{}, false
			}
		}
		judgement, err := JudgeObserved(call, obs, obsCmd.CreatedAt)
		if err != nil {
			log.Error("settle: cannot judge the proxy call", "command", call.ID, "error", err)
			return result{}, false
		}
		if call.Kind == queue.CommandSwitch {
			grant, _, err := grantOf(call)
			if err != nil {
				log.Error("settle: cannot read the grant of the switch", "command", call.ID, "error", err)
				return result{}, false
			}
			var ok bool
			if judgement, ok = r.confirmSwitch(ctx, log, turn, exec, call.ID, grant, judgement); !ok {
				return result{}, false
			}
		}
		if judgement.Verdict == deploy.SwitchUndetermined {
			log.Info("settle: not determined yet", "command", call.ID, "reason", judgement.Reason)
			return result{}, false
		}
		return result{judgement: judgement, raw: obsCmd}, true
	}

	// 1. 허락받고 결과가 없는 프록시 호출이 끝났는지 확인한다. 끝나기 전에는 그 앱에서 아무것도 하지 않는다.
	results := map[string]result{}
	for _, call := range pending.OpenCalls {
		res, ok := observed(call)
		if !ok {
			return false, 0
		}
		if _, err := r.Queue.SettleCommand(ctx, turn, call.ID, res.raw.Result); err != nil {
			if ctx.Err() == nil {
				log.Error("settle: could not record the settled proxy call", "command", call.ID, "error", err)
			}
			return false, 0
		}
		log.Info("settled a proxy call", "command", call.ID, "kind", call.Kind, "verdict", res.judgement.Verdict)
		results[call.ID] = res
	}

	// 2. 확인 중인 기록의 결과를 정한다.
	dep := pending.Deployment
	if dep == nil {
		return true, 0
	}

	log = log.With("deployment", dep.ID)
	// 일부만 교체하고 중단된 배포는 여기서 다루지 않는다. 지금은 배포마다 컨테이너가 하나라(queue의 containersOf) 생기지 않는다.
	outcome := deploy.Result{Image: dep.Image, Containers: dep.Containers}
	var drainGrace time.Duration // 이전 컨테이너를 지우기 전에 기다릴 시간. 드레인이 끝났다는 근거가 있으면 0이다
	if sw := pending.Switch; sw != nil && sw.GrantedAt != nil {
		res, ok := results[sw.ID]
		if !ok {
			if res, ok = observed(*sw); !ok {
				return false, 0
			}
		}
		if res.judgement.Verdict == deploy.SwitchSucceeded {
			outcome.Outcome = deploy.Succeeded
			if !res.judgement.Drained {
				// 이전 대상이 드레인 중일 수 있다. 성공은 바로 기록하고, 이전 컨테이너는 드레인 시간이 지난 뒤의 점검이 지운다.
				_, info, _ := grantOf(*sw)
				drainGrace = info.DrainTimeout + deploy.SwitchMargin
			}
		} else {
			outcome.Outcome = deploy.Failed
			outcome.Stage = deploy.StageSwitch
			outcome.Reason = res.judgement.Reason
			outcome.Code, outcome.Detail = res.judgement.Code, res.judgement.Detail
			if outcome.Code == "" {
				if original, err := Judge(*sw); err == nil && original.Verdict == deploy.SwitchFailed {
					outcome.Code, outcome.Detail = original.Code, original.Detail
				}
			}
			outcome.KeepContainer = res.judgement.KeepContainer
		}
	} else {
		// 전환을 허락받은 적이 없다. 세대가 올랐으므로 이 작업의 전환은 앞으로도 허락받지 못한다.
		// 그래도 기록이 아니라 프록시의 실제 대상으로 정한다.
		obs, _, err := exec.Observe(ctx, "", "")
		if err != nil || !obs.TargetKnown {
			if ctx.Err() == nil {
				log.Warn("settle: could not read the proxy target", "error", err)
			}
			return false, 0
		}
		if deploy.SameContainers(dep.Containers, obs.Targets) {
			outcome.Outcome = deploy.Succeeded
		} else {
			outcome.Outcome = deploy.Failed
			outcome.Stage = stageAfter(dep.CompletedStage)
			outcome.Reason = "interrupted before traffic was switched (" + dep.Reason + ")"
		}
	}
	if err := r.Queue.FinishVerifying(ctx, turn, dep.ID, outcome, drainGrace); err != nil {
		if ctx.Err() == nil {
			log.Error("settle: could not record the outcome", "error", err)
		}
		return false, 0
	}
	log.Info("deployment settled", "outcome", outcome.Outcome, "stage", outcome.Stage, "reason", outcome.Reason,
		"keep_container", outcome.KeepContainer)

	// 3. 결과를 기록했으므로 서비스 중이 아닌 쪽의 컨테이너를 지운다. 못 지운 것은 점검이 정리한다.
	switch {
	case outcome.Outcome == deploy.Succeeded:
		for _, prev := range turn.ServingContainers {
			if slices.Contains(dep.Containers, prev) {
				continue
			}
			if drainGrace > 0 {
				log.Info("the previous container is left to drain; the next check removes it", "container", prev, "after", drainGrace)
				return true, drainGrace
			}
			if err := exec.Remove(ctx, prev, deploy.WithStopTimeout(turn.ServingStopTimeout)); err != nil && ctx.Err() == nil {
				log.Warn("could not remove the previous container", "container", prev, "error", err)
			}
		}
	case !outcome.KeepContainer:
		r.waitStartSettled(ctx, dep.ID)
		for _, name := range dep.Containers {
			if err := exec.Remove(ctx, name, deploy.WithStopTimeout(dep.StopTimeout)); err != nil && ctx.Err() == nil {
				log.Warn("could not remove the container of the failed deployment", "container", name, "error", err)
			}
		}
	}
	return true, 0
}

// settleRestart는 결과가 오지 않고 확정 기한이 지난 restart를 끝난 것으로 적는다. 기한이 지났으므로 늦은 시작은 없다고
// 보고, 컨테이너 상태를 읽어 결과로 남긴다. 읽지 못해도 확정한다. 늦은 시작이 없다는 근거는 읽은 상태가 아니라 시간이고,
// 읽힐 때까지 막으면 프록시나 에이전트가 고쳐질 때까지 배포가 멈춘다. 확정했으면 true다.
func (r *Runner) settleRestart(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor, cmd queue.Command) bool {
	var payload protocol.RestartPayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		log.Warn("settle: the restart command has no container", "command", cmd.ID, "error", err)
	}
	log = log.With("command", cmd.ID, "container", payload.Container)
	var observation json.RawMessage
	state := ""
	obs, obsCmd, err := exec.ObserveContainer(ctx, payload.Container)
	switch {
	case ctx.Err() != nil:
		return false
	case err != nil:
		log.Warn("settle: could not read the state of the container whose restart result did not arrive; settling without it", "error", err)
	default:
		observation = obsCmd.Result
		if obs.Container != nil {
			state = obs.Container.State
		}
		if state != "" && slices.Contains(turn.ServingContainers, payload.Container) {
			r.recordContainer(ctx, log, turn, payload.Container, state)
		}
	}
	settled, err := r.Queue.SettleCommand(ctx, turn, cmd.ID, observation)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, queue.ErrLost) {
			log.Error("settle: could not record the settled restart", "error", err)
		}
		return false
	}
	if settled {
		log.Warn("settled a container restart whose result did not arrive", "state", state)
	} else {
		log.Info("settle: the agent reported the restart result first; nothing settled")
	}
	return true
}

// confirmSwitch는 조회로 얻은 전환 판정(observed)을 에이전트의 abort로 마무리한다. abort는 새 컨테이너를 일시 정지해
// 더는 전환될 수 없게 한 뒤 프록시의 대상을 다시 읽는다.
//   - 끝났다는 근거가 없는 판정(Unconfirmed)이면 기한을 기다리지 않고 abort로 바로 정한다. 에이전트가 아무것도
//     바꾸지 못했다고 답하면 조회로 얻은 판정대로 하고(미정이면 다음에 다시 시도한다), 결과를 모르면 정하지 않는다.
//   - 성공 판정인데 앞선 abort가 있었으면, 새 컨테이너가 정지된 채로 남았을 수 있다. abort로 정지가 풀린 것을
//     확인하기 전에는 성공으로 정하지 않는다(ok가 false).
//
// 이 전환이 새로 넣는 컨테이너(grant.Added)만 abort한다. 함께 대상이 되는 나머지는 이미 서비스 중인 이전 컨테이너다.
func (r *Runner) confirmSwitch(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor, callID string, grant deploy.SwitchGrant, observed deploy.Judgement) (deploy.Judgement, bool) {
	added := slices.DeleteFunc(slices.Clone(grant.Added), func(name string) bool {
		return slices.Contains(turn.ServingContainers, name)
	})
	if len(added) == 0 {
		return observed, true
	}
	mustConfirm := false
	switch {
	case observed.Unconfirmed:
	case observed.Verdict == deploy.SwitchSucceeded:
		for _, name := range added {
			attempted, err := r.Queue.AbortAttempted(ctx, turn, name)
			if err != nil {
				if ctx.Err() == nil {
					log.Error("settle: could not read earlier abort commands", "command", callID, "error", err)
				}
				return observed, false
			}
			mustConfirm = mustConfirm || attempted
		}
		if !mustConfirm {
			return observed, true
		}
	default:
		return observed, true
	}
	switched := false
	for _, name := range added {
		var err error
		if switched, err = exec.Abort(ctx, name); err != nil {
			if ctx.Err() == nil {
				log.Warn("settle: could not stop the container of an unconfirmed switch", "command", callID, "container", name, "error", err)
			}
			// 에이전트가 아무것도 바꾸지 않았다고 답한 때만 조회로 얻은 판정을 쓴다. 정지했는지, 풀었는지 모르면
			// 서비스 중인 컨테이너가 멈춰 있을 수 있으므로 정하지 않고 다음에 다시 시도한다.
			var nothingChanged *deploy.Failure
			return observed, errors.As(err, &nothingChanged) && !mustConfirm
		}
		if !switched {
			// 프록시는 대상이 모두 건강할 때만 전환하므로 하나를 정지하면 이 전환은 일어날 수 없다.
			break
		}
	}
	switch {
	case switched && observed.Verdict == deploy.SwitchSucceeded:
		return observed, true
	case switched:
		// 이전 대상의 드레인이 끝났다는 근거는 없다.
		return deploy.Judgement{Verdict: deploy.SwitchSucceeded}, true
	}
	reason := "switch call was lost before it finished; the new container was stopped before it could take traffic"
	if observed.Verdict == deploy.SwitchFailed {
		reason = observed.Reason
	}
	return deploy.Judgement{Verdict: deploy.SwitchFailed, Reason: reason}, true
}

// stageAfter는 끝낸 단계의 다음 단계다. 중단된 작업이 어느 단계에서 멈췄는지 적을 때 쓴다.
func stageAfter(completed deploy.Stage) deploy.Stage {
	switch completed {
	case "":
		return deploy.StageBuild
	case deploy.StageBuild:
		return deploy.StageStart
	default:
		return deploy.StageSwitch
	}
}

type Gate interface {
	BeforeBuild(context.Context, queue.Pending) (queue.Decision, error)
}

func (r *Runner) startNext(ctx context.Context, turn queue.Turn) (*queue.Job, bool, error) {
	if turn.OwnerID == 0 || (r.Gate == nil && !turn.Restoring) {
		job, err := r.Queue.StartNext(ctx, turn)
		return job, false, err
	}
	p, err := r.Queue.Pending(ctx, turn)
	if err != nil || p == nil {
		return nil, false, err
	}
	if p.Kind == store.KindRestore || r.Gate == nil {
		job, err := r.Queue.StartChecked(ctx, turn, p.DeploymentID, "", "")
		return job, false, err
	}
	d, err := r.Gate.BeforeBuild(ctx, *p)
	if err != nil {
		return nil, false, err
	}
	if d.RetryAfter > 0 || d.Failure != "" || d.Skip {
		err = r.Queue.DeferOrFinish(ctx, turn, p.DeploymentID, d)
		return nil, err == nil, err
	}
	job, err := r.Queue.StartChecked(ctx, turn, p.DeploymentID, d.SHA, d.Message)
	return job, false, err
}
