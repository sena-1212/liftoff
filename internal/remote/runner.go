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
	// 취소되거나 실패한 배포가 허락받은 컨테이너 실행이 끝나기를 기다리는 한도.
	canceledStartWait = 30 * time.Second
	// 아직 확정하거나 점검할 수 없었던 앱을 다시 손보기까지 쉬는 시간.
	retryDelay = 2 * time.Second
	// 점검과 확정이 만든 명령을 남겨 두는 시간.
	checkCommandsKept = time.Hour
	// 확정·점검·정리 명령을 에이전트가 가져가기를 기다리는 한도.
	// 자리가 없는 머신 하나가 이 서버의 유지보수 자리를 모두 쥐지 않게 한다.
	maintenanceDeliverWithin = 30 * time.Second
	// 배포 뒤 정리 명령의 전달 한도. 같은 앱의 다음 배포가 밀리지 않게 더 짧다.
	postDeployPruneDeliverWithin = 3 * time.Second
	// 레지스트리 정리 한 번의 한도. 그동안 같은 앱의 다음 배포와 롤백이 기다린다.
	imagesPruneWithin = 30 * time.Second
	// 명령이 전달되지 않아 놓은 앱을 다시 손보기까지 쉬는 시간.
	undeliveredRetry = 30 * time.Second
	// 결과가 오지 않은 restart를 기한 전에 다시 보는 최대 간격. 늦게 온 결과를 배포가 오래 기다리지 않게 한다.
	openRestartRecheck = 15 * time.Second
	// 대기 중인 기록에 보이는 대기 사유.
	undeliveredReason = "the agent did not take a maintenance command in time; it may be at its command limit"

	// 알림을 놓쳐도 새 일을 찾는 예비 조회의 간격.
	defaultInterval = 15 * time.Second
	// 빈손으로 끝난 찾기 사이의 최소 간격. 알림이 몰려도 이보다 자주 찾지 않는다.
	searchRest = 100 * time.Millisecond
	// 찾기가 실패한 뒤 다시 하기까지의 간격.
	searchRetry = 500 * time.Millisecond

	DefaultCheckInterval  = queue.DefaultCheckInterval
	DefaultGrace          = 2 * time.Minute
	DefaultMaxDeployments = 16
	DefaultMaxMaintenance = 16
	// DefaultImageRetain은 롤백용으로 남기는 이전 이미지 수다(Kamal의 기본값).
	DefaultImageRetain = 5
)

// Runner는 앱마다 작업 차례를 잡아 배포, 중단된 작업의 확정, 프록시 점검, 이미지 정리를 한다.
// 다른 앱은 동시에 하되, 서버 인스턴스마다 배포와 유지보수(확정·점검·정리)의 상한을 따로 둔다.
type Runner struct {
	Gate  Gate
	Queue RunnerQueue
	// 앱 작업 차례의 임대 갱신 주기. 0이면 임대 시간의 1/3이다.
	RenewInterval time.Duration
	// 재시작을 보류한 이유와 함께 기록할 재시도 간격.
	RestartRetry time.Duration
	Log          *slog.Logger
	// 전환과 재등록에 쓰는 앱 도메인. 비어 있으면 localhost다.
	AppDomain string
	// 알림도 예정된 일도 없을 때 다시 찾는 간격(예비 조회). 0이거나 임대 시간보다 길면 줄인다.
	Interval time.Duration
	// 상태를 보고하지 않는 머신의 앱을 점검하는 주기이고, 같은 앱을 다시 점검하기까지의 간격이다.
	CheckInterval time.Duration
	// 종료 신호 뒤 진행 중인 배포와 롤백을 기다리는 한도. 넘기면 멈추고 확인 중으로 둔다.
	Grace time.Duration
	// 동시에 하는 배포와 롤백의 상한. 0 이하면 DefaultMaxDeployments다.
	MaxDeployments int
	// 동시에 하는 확정·점검·정리의 상한. 0 이하면 DefaultMaxMaintenance다.
	MaxMaintenance int
	// 롤백용으로 남기는 이전 이미지 수. 0이면 서비스 중인 것만 남긴다.
	ImageRetain int
	// 자동 재시작 명령을 보낼지. 서버와 에이전트가 모두 지원하는 버전일 때 켠다.
	RestartEnabled bool
	// nil이면 앱이 배치된 머신의 에이전트가 빌드한다.
	Builder deploy.Builder
	// 함께 정리할 레지스트리. nil이면 정리하지 않는다.
	Images ImageStore

	deploys     slots
	maintenance slots
	// 차례를 찾는 동안 임시로 잡은 자리를 배포 뒤 정리가 사용 중으로 보지 않게 한다.
	claimMu sync.Mutex
	// 이 서버의 자리가 비면 다시 찾게 한다.
	freed chan struct{}
	// 아래 네 값은 시험이 바꾼다. 0이면 위 상수를 쓴다.
	deliverWithin     time.Duration
	restartRecheck    time.Duration
	pruneImagesWithin time.Duration
	buildsInterval    time.Duration
	// 시험이 차례의 처리를 기다릴 때 쓴다. 돌려준 함수는 차례를 놓은 뒤에 부른다. 운영에서는 nil이다.
	turnStarted func(queue.Turn) (done func())
}

// ImageStore는 앱 이미지를 보관하는 레지스트리다.
type ImageStore interface {
	RemoveRepository(context.Context, int64, string) error
	// Prune은 앱의 쓰지 않는 이미지를 지우고 지운 것을 돌려준다. keep은 지우지 않는다.
	// retired에는 이미 지웠거나 레지스트리에 올린 적이 없는 이미지도 있다.
	Prune(ctx context.Context, appID int64, appName string, keep, retired []string) (removed []string, err error)
}

// slots는 한 종류의 일에 쓰는 이 서버 인스턴스의 자리다.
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

// release는 차지한 자리 하나를 돌려준다. 차지하지 않았으면 panic이다.
func (s slots) release() {
	select {
	case <-s:
	default:
		panic("remote: released a slot that was not held")
	}
}

// claim은 자리를 먼저 차지한 뒤 작업 차례 하나를 잡는다. 잡으면 그 목적의 자리를 쥔 채 돌려준다.
// 잡지 못하면 자리를 모두 돌려주고 nil이다. filter는 찾을 때 비어 있던 자리다.
func (r *Runner) claim(ctx context.Context) (_ *queue.Turn, filter queue.ClaimFilter, err error) {
	r.claimMu.Lock()
	defer r.claimMu.Unlock()
	work := r.deploys.tryAcquire()
	maintenance := r.maintenance.tryAcquire()
	filter = queue.ClaimFilter{Work: work, Maintenance: maintenance}
	if !work && !maintenance {
		return nil, filter, nil
	}
	turn, err := r.Queue.ClaimTurn(ctx, filter)
	if err != nil {
		if ctx.Err() == nil {
			r.Log.Error("claim failed", "error", err)
		}
		turn = nil
	}
	keepWork := turn != nil && holdsDeploySlot(turn.Purpose)
	keepMaintenance := turn != nil && !keepWork
	if work && !keepWork {
		r.deploys.release()
	}
	if maintenance && !keepMaintenance {
		r.maintenance.release()
	}
	return turn, filter, err
}

// free는 일을 마친 자리를 돌려주고, 그 자리를 기다리던 일을 다시 찾게 한다.
func (r *Runner) free(s slots) {
	s.release()
	select {
	case r.freed <- struct{}{}:
	default:
	}
}

// holdsDeploySlot은 유지보수 자리가 아니라 배포 자리를 쓰는 차례인지다.
func holdsDeploySlot(p queue.Purpose) bool {
	return p == queue.PurposeWork || p == queue.PurposeResume
}

func (r *Runner) tryMaintenance() bool {
	r.claimMu.Lock()
	defer r.claimMu.Unlock()
	return r.maintenance.tryAcquire()
}

// housekeeping은 만료된 작업 차례를 넘겨받고 대기 사유를 고친다. 하나라도 실패하면 오류다.
func (r *Runner) housekeeping(ctx context.Context) error {
	due, failed := r.Queue.HousekeepingDue(ctx)
	if failed != nil && ctx.Err() == nil {
		r.Log.Error("reading the housekeeping work failed", "error", failed)
	}
	if !due {
		return failed
	}
	for {
		took, err := r.Queue.TakeOverExpired(ctx)
		if err != nil {
			if ctx.Err() == nil {
				r.Log.Error("takeover failed", "error", err)
			}
			failed = err
			break
		}
		if !took {
			break
		}
		r.Log.Warn("took over an expired app turn; a deployment it was running is now verifying")
	}
	if err := r.Queue.UpdateWaitingReasons(ctx); err != nil {
		if ctx.Err() == nil {
			r.Log.Error("updating waiting reasons failed", "error", err)
		}
		failed = err
	}
	return failed
}

// search는 차례 하나를 찾는다. 찾지 못했으면 다시 찾을 때까지의 시간을 돌려준다.
func (r *Runner) search(ctx context.Context, most time.Duration) (*queue.Turn, time.Duration, error) {
	started := time.Now()
	// 자리가 모두 차도 만료된 차례의 인계와 대기 사유 갱신은 계속한다.
	failed := r.housekeeping(ctx)
	turn, filter, err := r.claim(ctx)
	if turn != nil {
		return turn, 0, nil
	}
	if err = cmp.Or(failed, err); err != nil {
		return nil, 0, err
	}
	wait, err := r.Queue.NextDue(ctx, started, filter, most)
	if err != nil && ctx.Err() == nil {
		r.Log.Error("reading the next due time failed", "error", err)
	}
	return nil, wait, err
}

// keepLease는 작업 차례의 임대를 주기적으로 갱신한다. 임대를 잃으면 cancel로 하던 일을 멈춘다.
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
			// DB에 닿지 못했다. 다음 주기에 다시 하고, 그사이 만료되면 Renew가 ErrLost를 준다.
			r.Log.Error("lease renewal failed", "app", job.AppName, "error", err)
		}
	}
}

// Run은 ctx가 끝날 때까지(종료 신호) 돈다. 그 뒤에는 빌드를 기다리던 배포를 넘기고, 나머지 진행 중인 배포와 롤백만 Grace까지 기다린다.
// 갱신 주기가 임대 시간보다 짧지 않으면 바로 오류다.
func (r *Runner) Run(ctx context.Context) error {
	lease := r.Queue.LeaseDuration()
	if r.RenewInterval == 0 {
		r.RenewInterval = lease / 3
	}
	if r.RenewInterval <= 0 || r.RenewInterval >= lease {
		return fmt.Errorf("renew interval %s must be positive and shorter than lease %s", r.RenewInterval, lease)
	}

	// 첫 차례를 잡기 전에 머신의 빌드 자리를 예약할지 정한다.
	r.Queue.SetExternalBuilds(r.Builder != nil)
	interval := r.Interval
	if interval <= 0 {
		interval = defaultInterval
	}
	// 쉬는 동안 다른 서버가 잡은 차례도 만료되기 전에 한 번은 본다.
	interval = min(interval, lease)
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
	if r.buildsInterval <= 0 {
		r.buildsInterval = interruptedBuildsInterval
	}
	if r.RestartRetry <= 0 {
		r.RestartRetry = queue.DefaultRestartRetry
	}
	r.deploys = newSlots(r.MaxDeployments)
	r.maintenance = newSlots(r.MaxMaintenance)
	r.freed = make(chan struct{}, 1)
	found, unsubscribe := r.Queue.Subscribe(store.SignalWork)
	defer unsubscribe()
	// 종료 신호 뒤에도 한도까지 이어 가는 배포와 롤백의 ctx.
	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWork()

	var wg sync.WaitGroup
	if _, ok := r.Builder.(deploy.ExternalBuilder); ok {
		wg.Go(func() { r.cleanInterrupted(ctx) })
	}
	for ctx.Err() == nil {
		// 이미 온 신호는 이번 찾기가 본다.
		drain(found)
		drain(r.freed)
		turn, wait, err := r.search(ctx, interval)
		if err != nil {
			sleepCtx(ctx, searchRetry)
			continue
		}
		if turn == nil {
			// 쉬는 동안 온 신호는 채널에 남아 바로 깨운다.
			sleepCtx(ctx, searchRest)
			select {
			case <-ctx.Done():
			case <-found:
			case <-r.freed:
			case <-time.After(wait - searchRest):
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

// handle은 잡은 차례로 할 일을 하고, claim이 차지한 자리를 끝날 때 돌려준다.
// stop은 종료 신호, work는 배포와 롤백이 쓰는 ctx다.
func (r *Runner) handle(stop, work context.Context, turn queue.Turn) {
	if r.turnStarted != nil {
		defer r.turnStarted(turn)()
	}
	holdsDeploy := holdsDeploySlot(turn.Purpose)
	holdsMaintenance := !holdsDeploy
	defer func() {
		if holdsDeploy {
			r.free(r.deploys)
		}
		if holdsMaintenance {
			r.free(r.maintenance)
		}
	}()
	log := r.Log.With("app", turn.AppName, "generation", turn.Generation)
	// 임대를 잃으면 멈춘다. 그 뒤로는 세대가 달라 명령을 만들거나 기록을 바꿀 수 없다.
	leased, cancel := context.WithCancel(work)
	defer cancel()
	go r.keepLease(leased, turn.Job(), cancel)
	// 확정과 점검은 종료 신호를 받으면 바로 멈춘다.
	quick, cancelQuick := context.WithCancel(leased)
	defer cancelQuick()
	defer context.AfterFunc(stop, cancelQuick)()

	// finish는 배포 하나를 끝까지 하고 차례를 놓는다. 결과를 정하지 못했으면 차례는 run이 넘겼거나 만료된다.
	finish := func(job queue.Job, resume *queue.Resume) {
		if !r.run(stop, leased, job, resume) {
			return
		}
		r.free(r.deploys)
		holdsDeploy = false
		// 대기가 이어져도 정리할 수 있게 차례를 놓기 전에 한다.
		if quick.Err() == nil && r.tryMaintenance() {
			holdsMaintenance = true
			r.pruneAfterDeploy(quick, log, turn)
		}
		// 배포 뒤 정리를 못 했어도 다음 대기 배포에 재시도 간격을 걸지 않는다. 남은 컨테이너는 다음 점검이 지운다.
		r.releaseChecked(log, turn, r.CheckInterval, true)
	}
	if turn.Purpose == queue.PurposeResume {
		finish(turn.Resume.Job, turn.Resume)
		return
	}

	exec := For(r.Queue, turn.Job())
	if turn.Purpose != queue.PurposeWork {
		// 배포는 에이전트의 자리를 기다리는 것이 정상이라 한도를 두지 않는다.
		exec.deliverWithin = r.deliverWithin
	}
	if turn.Purpose == queue.PurposeSettle {
		result, after := r.settle(quick, log, turn, exec)
		switch {
		case result == settleKept:
		case exec.Undelivered():
			r.releaseUndelivered(quick, log, turn)
		case result == settled:
			// 바로 점검해 남은 컨테이너를 정리한다. 이전 대상이 드레인 중일 수 있으면 그만큼 미룬다.
			r.releaseChecked(log, turn, after, true)
		default:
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

	state := r.checkProxy(quick, log, turn, exec)
	switch {
	case exec.Undelivered():
		r.releaseUndelivered(quick, log, turn)
		return
	case state == proxyUnsettled:
		// 재등록이나 재시작이 끝났는지 모른다. 확정할 때까지 이 앱의 다음 작업을 시작하지 않는다.
		r.release(log, turn, -1, retryDelay, "waiting for an interrupted operation to be confirmed")
		return
	case state == proxyUnread && turn.Purpose == queue.PurposeWork:
		// 프록시의 복구가 대기 중인 작업보다 먼저이므로 읽힐 때까지 시작하지 않는다.
		r.release(log, turn, -1, retryDelay, "the proxy could not be read")
		return
	case state == proxyUnread:
		r.release(log, turn, r.CheckInterval, 0, "")
		return
	}
	// 점검하는 사이 접수된 기록도 배포 자리를 얻으면 시작한다. 못 얻으면 점검만 마치고 놓는다.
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
			// 시작이 DB에 반영됐는지 모른다. 차례를 놓으면 진행 중인 기록이 담당 없이 남을 수 있어,
			// 놓지 않고 임대가 만료되게 둔다. 넘겨받은 쪽이 확정한다.
			if quick.Err() == nil {
				log.Error("could not start the next deployment; leaving the turn to expire", "error", err)
			}
			return
		case job != nil:
			// 배포를 시작하므로 점검용 유지보수 자리는 돌려준다.
			if holdsMaintenance {
				r.free(r.maintenance)
				holdsMaintenance = false
			}
			finish(*job, nil)
			return
		}
	}
	if holdsDeploy {
		r.free(r.deploys)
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
	// 에이전트는 컨테이너가 쓰는 이미지를 지우지 않으므로 드레인 유예 중이어도 정리한다.
	if turn.PruneDue && !exec.Undelivered() {
		r.prune(quick, log, turn, exec)
	}
	if exec.Undelivered() {
		r.releaseUndelivered(quick, log, turn)
		return
	}
	r.pruneCheckCommands(quick, log, turn)
	r.releaseChecked(log, turn, r.CheckInterval, false)
}

// pruneAfterDeploy는 에이전트에 자리가 있으면 배포 뒤 이미지를 정리한다.
func (r *Runner) pruneAfterDeploy(ctx context.Context, log *slog.Logger, turn queue.Turn) {
	available, err := r.Queue.HasFreeCommands(ctx, turn.MachineID)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("could not check agent command slots for post-deployment prune", "error", err)
		}
		return
	}
	if available {
		pruner := For(r.Queue, turn.Job())
		pruner.deliverWithin = min(r.deliverWithin, postDeployPruneDeliverWithin)
		r.prune(ctx, log, turn, pruner)
		r.pruneCheckCommands(ctx, log, turn)
	}
}

// pruneCheckCommands는 점검과 확정이 만든 오래된 명령을 지운다.
func (r *Runner) pruneCheckCommands(ctx context.Context, log *slog.Logger, turn queue.Turn) {
	if err := r.Queue.PruneCheckCommands(ctx, turn, checkCommandsKept); err != nil && ctx.Err() == nil {
		log.Warn("could not prune old check commands", "error", err)
	}
}

// releaseUndelivered는 에이전트가 명령을 가져가지 않아 무효로 한 뒤 차례를 놓는다. undeliveredRetry 뒤에 다시 손본다.
func (r *Runner) releaseUndelivered(ctx context.Context, log *slog.Logger, turn queue.Turn) {
	log.Warn("the agent did not take a maintenance command in time; trying again later", "after", undeliveredRetry)
	r.pruneCheckCommands(ctx, log, turn)
	r.release(log, turn, -1, undeliveredRetry, undeliveredReason)
}

// release는 작업 차례를 놓는다. waitReason은 이력에 대기 사유로 보인다.
func (r *Runner) release(log *slog.Logger, turn queue.Turn, nextCheck, retryAfter time.Duration, waitReason string) {
	// 종료 중이거나 차례의 ctx가 끝났어도 놓는다.
	if err := r.Queue.ReleaseTurn(context.Background(), turn, nextCheck, retryAfter, waitReason); err != nil {
		log.Error("could not release the app turn", "error", err)
	}
}

// releaseChecked는 점검이나 배포를 마친 차례를 놓는다. wanted면 nextCheck 뒤에 다시 점검한다.
func (r *Runner) releaseChecked(log *slog.Logger, turn queue.Turn, nextCheck time.Duration, wanted bool) {
	if err := r.Queue.ReleaseChecked(context.Background(), turn, nextCheck, wanted); err != nil {
		log.Error("could not release the app turn", "error", err)
	}
}

// run은 배포 기록 하나를 실행한다. resume이 있으면 중단된 곳부터 이어간다. 결과가 정해졌으면 true다.
// 종료 신호(stop)는 빌드를 기다리는 것만 끝낸다. 컨테이너 실행과 전환은 ctx가 끝날 때까지 한다.
func (r *Runner) run(stop, ctx context.Context, job queue.Job, resume *queue.Resume) bool {
	log := r.Log.With("deployment", job.DeploymentID, "app", job.AppName, "generation", job.Generation)
	log.Info("deployment started", "commit", job.CommitSHA, "kind", job.Kind, "resumed", resume != nil)

	exec := For(r.Queue, job)
	build := r.newBuild(stop, exec, job, resume)
	var res deploy.Result
	if runtime, err := r.resumeRuntime(ctx, job, exec, resume); err != nil {
		res = deploy.Result{Outcome: deploy.Unknown, Stage: resume.From, Err: err}
	} else {
		res = deploy.Flow{Builder: build, Runtime: runtime, Proxy: exec}.Run(ctx, job.DeployJob(r.AppDomain), exec)
	}
	if res.Outcome == deploy.Unknown && res.Stage == deploy.StageBuild && job.Image == "" {
		var ended bool
		if res, ended = r.leaveBuild(ctx, log, build, exec, job, res.Err); !ended {
			return false
		}
	}
	if res.Outcome != deploy.Unknown {
		log.Info("deployment finished", "commit", cmp.Or(res.CommitSHA, job.CommitSHA), "outcome", res.Outcome, "stage", res.Stage, "reason", res.Reason)
		r.removeCanceled(ctx, log, job, exec)
		return true
	}

	// 결과를 모르면 다시 실행하지 않고 확인 중으로 둔다. 확정은 차례를 다시 잡은 서버가 한다.
	reason := "outcome unknown at stage " + string(res.Stage)
	if res.Err != nil {
		reason += ": " + res.Err.Error()
	}
	// 종료 한도를 넘겨 ctx가 끝났어도 기록한다.
	err := r.Queue.MarkVerifying(context.WithoutCancel(ctx), job, reason)
	switch {
	case errors.Is(err, queue.ErrLost):
		// 롤백이 취소했거나 다른 서버가 넘겨받았다. 기록은 그쪽이 이미 바꿨다.
		log.Info("this run no longer owns the deployment; nothing recorded")
	case err != nil:
		log.Error("could not mark deployment as verifying", "error", err)
	default:
		log.Warn("deployment outcome unknown; now verifying", "stage", res.Stage, "error", res.Err)
	}
	return false
}

func drain(c <-chan struct{}) {
	select {
	case <-c:
	default:
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// removeCanceled는 롤백이 취소한 배포의 컨테이너를 지운다. 지우지 못한 것은 주기 점검이 정리한다.
func (r *Runner) removeCanceled(ctx context.Context, log *slog.Logger, job queue.Job, exec *Executor) {
	canceled, err := r.Queue.CanceledBy(ctx, job)
	if err != nil {
		log.Error("could not list the deployments this rollback canceled", "error", err)
		return
	}
	for _, d := range canceled {
		// 먼저 지우면 뒤늦게 만들어진 컨테이너가 남는다.
		r.Queue.WaitStartSettled(ctx, d.ID, canceledStartWait)
		for _, name := range d.Containers {
			if err := exec.Remove(ctx, name, deploy.WithStopTimeout(d.StopTimeout)); err != nil {
				log.Warn("could not remove the container of a canceled deployment", "container", name, "error", err)
			}
		}
	}
}

type proxyState int

const (
	proxyOK         proxyState = iota // 프록시의 대상이 기록과 같거나 서비스 중인 버전이 아직 없다
	proxyMismatch                     // 대상이 기록과 다르다
	proxyUnread                       // 조회하지 못했다
	proxyUnrepaired                   // 대상이 없는데 다시 등록하지 못했다
	proxyUnsettled                    // 재등록이나 재시작이 끝났는지 모른다
)

// checkProxy는 프록시의 대상이 기록상 서비스 중인 컨테이너인지 본다.
// 대상이 없으면 다시 등록하고, 다르면 바꾸지 않고 불일치만 적는다. 조회에 실패하면 아무것도 바꾸지 않는다.
func (r *Runner) checkProxy(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) proxyState {
	serving := turn.ServingContainers
	if len(serving) == 0 {
		return proxyOK
	}
	// 조회하면서 프록시를 앱 네트워크에 다시 붙인다. 컨테이너 상태는 읽혔으면 적는다.
	// 재시작은 프록시가 그 컨테이너로 보낼 때만 한다. 아니면 서비스 중이라는 근거가 없다.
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
			Port:          turn.ServingPort,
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
			// 등록이 늦게 끝나면 그 사이에 한 배포의 대상을 덮어쓰므로 대기 작업을 시작하지 않는다.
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

// checkContainers는 서비스 중인 컨테이너마다 checkContainer를 한다. first는 이미 읽은 첫 컨테이너의 상태다.
// 다시 시작이 끝났는지 모르는 것이 생기면 멈추고 true를 돌려준다.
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

// checkContainer는 읽은 상태를 적고, 멈춰 있고 restartable이면 다시 시작한다. 끝났는지 모르면 true다.
// 일시 정지는 abort가 건 것일 수 있어 두고, 없어진 컨테이너는 새로 만들지 않고 경고만 남긴다.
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

// restartContainer는 멈춘 컨테이너를 다시 시작한다. 마지막 재시작에서 간격이 지나지 않았으면 하지 않는다.
// 시작이 계속될 수 있으면(결과가 없는 restart가 남았거나 확인하지 못하면) true다.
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
		// 허락받지 못했거나 명령을 만들지 못했으면 아무것도 시작되지 않았다.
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

// sweep은 끝난 것이 기록으로 확인된 남은 컨테이너를 지우고, 지웠거나 이미 없는 것은 다음부터 보내지 않게 표시한다.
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

// prune은 남길 이미지를 정하고 나머지를 에이전트와 레지스트리에서 지운다.
// 실패해도 정리한 것으로 적어 다음 주기에 다시 한다. 종료 신호나 차례를 잃어 멈추면 적지 않는다.
func (r *Runner) prune(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) {
	keep, retired, err := r.Queue.PrunePlan(ctx, turn, r.ImageRetain)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, queue.ErrLost) {
			log.Warn("could not plan the image prune", "error", err)
		}
		return
	}
	res, err := exec.Prune(ctx, keep)
	// 에이전트가 명령을 가져가지 않았으면 정리한 것으로 적지 않고 곧 다시 한다.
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

// pruneImages는 레지스트리에서 앱의 쓰지 않는 이미지를 지운다. 실패는 로그로만 남긴다.
// 차례를 잃었거나 종료 신호로 멈췄으면 false다.
func (r *Runner) pruneImages(ctx context.Context, log *slog.Logger, turn queue.Turn, keep, retired []string) bool {
	// 레지스트리는 차례를 확인하지 않는다. 낡은 keep으로 지우지 않게 부르기 전에 확인한다.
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

// settleResult는 확정 차례의 결과다.
type settleResult int

const (
	unsettled  settleResult = iota // 아직 정할 수 없다. 차례를 놓고 다시 본다
	settled                        // 확정했다
	settleKept                     // 배포를 이어가게 되돌렸거나, 되돌렸는지 모른다. 차례를 놓지 않고 만료에 맡긴다
)

// settle은 중단된 작업의 결과를 프록시를 조회해 확정한다. 전환되지 않은 배포를 이어갈지 실패로 끝낼지도 여기서만 정한다.
// after는 확정했으면 다음 점검을, 못 했으면 다시 손보기를 미룰 시간이다. 0이면 정하지 않는다.
func (r *Runner) settle(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) (_ settleResult, after time.Duration) {
	pending, err := r.Queue.Unsettled(ctx, turn)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("could not read what needs settling", "error", err)
		}
		return unsettled, 0
	}

	// 0. 결과가 오지 않은 restart를 확정한다. 기한 전에는 Docker가 늦게 시작할 수 있어 기다린다.
	var wait time.Duration
	for _, open := range pending.OpenRestarts {
		wait = max(wait, open.Wait)
	}
	if wait > 0 {
		log.Info("settle: waiting before settling a container restart whose result did not arrive", "deadline_in", wait)
		return unsettled, min(wait, r.restartRecheck)
	}
	for _, open := range pending.OpenRestarts {
		if !r.settleRestart(ctx, log, turn, exec, open.Command) {
			return unsettled, 0
		}
	}

	removal, err := r.Queue.Removal(ctx, turn)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, queue.ErrLost) {
			log.Error("settle: could not read whether the app is taken down", "error", err)
		}
		return unsettled, 0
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
			// 경로는 이름으로 지운다. 옛 호출이 실행될 수 있는 동안 복원하거나 이름을 풀지 않는다.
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
		// 기한 전에는 프록시 안에서 전환이 끝날 수 있어 새 컨테이너를 멈추지 않고 기다린다.
		if call.Kind == queue.CommandSwitch && (judgement.Verdict != deploy.SwitchUndetermined || removal.Wanted()) {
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

	// 1. 허락받고 결과가 없는 프록시 호출이 끝났는지 확인한다. 끝나기 전에는 아무것도 하지 않는다.
	results := map[string]result{}
	for _, call := range pending.OpenCalls {
		res, ok := observed(call)
		if !ok {
			return unsettled, 0
		}
		if _, err := r.Queue.SettleCommand(ctx, turn, call.ID, res.raw.Result); err != nil {
			if ctx.Err() == nil {
				log.Error("settle: could not record the settled proxy call", "command", call.ID, "error", err)
			}
			return unsettled, 0
		}
		log.Info("settled a proxy call", "command", call.ID, "kind", call.Kind, "verdict", res.judgement.Verdict)
		results[call.ID] = res
	}

	// 2. 확인 중인 기록의 결과를 정한다.
	dep := pending.Deployment
	if dep == nil {
		return settled, 0
	}

	log = log.With("deployment", dep.ID)
	// 배포마다 컨테이너가 하나라, 일부만 교체하고 중단된 배포는 생기지 않는다.
	outcome := deploy.Result{Image: dep.Image, Containers: dep.Containers}
	var next *continuation
	var drainGrace time.Duration // 이전 컨테이너를 지우기 전에 기다릴 시간. 드레인이 끝났으면 0이다
	if sw := pending.Switch; sw != nil && sw.GrantedAt != nil {
		res, ok := results[sw.ID]
		if !ok {
			if res, ok = observed(*sw); !ok {
				return unsettled, 0
			}
		}
		if res.judgement.Verdict == deploy.SwitchSucceeded {
			outcome.Outcome = deploy.Succeeded
			if !res.judgement.Drained {
				// 이전 대상이 드레인 중일 수 있어, 이전 컨테이너는 드레인 시간이 지난 뒤의 점검이 지운다.
				_, info, _ := grantOf(*sw)
				drainGrace = info.DrainTimeout + deploy.SwitchMargin
			}
		} else {
			failed := res.judgement
			// 에이전트가 이미 확정된 실패를 알렸으면, 지금 호출의 정보가 사라졌어도 그 이유를 쓴다.
			if original, err := Judge(*sw); err == nil && original.Verdict == deploy.SwitchFailed && !original.Lost {
				failed = original
			}
			if failed.Code == deploy.HealthFailed {
				// Liftoff가 멈춘 컨테이너의 헬스체크 실패는 앱의 문제가 아니다.
				aborted, err := r.Queue.AbortAttempted(ctx, turn, dep.ID, dep.Containers[0])
				if err != nil {
					if ctx.Err() == nil {
						log.Error("settle: could not read earlier abort commands", "error", err)
					}
					return unsettled, 0
				}
				failed.Lost = failed.Lost || aborted
			}
			outcome.Outcome = deploy.Failed
			outcome.Stage = deploy.StageSwitch
			outcome.Reason = failed.Reason
			outcome.Code, outcome.Detail = failed.Code, failed.Detail
			outcome.KeepContainer = failed.KeepContainer
			if failed.Lost {
				next = &continuation{from: deploy.StageStart, lost: true}
			}
		}
	} else {
		// 전환을 허락받은 적이 없고 앞으로도 허락받지 못한다. 그래도 프록시의 실제 대상으로 정한다.
		obs, _, err := exec.ObserveContainer(ctx, dep.Containers[0])
		if err != nil || !obs.TargetKnown {
			if ctx.Err() == nil {
				log.Warn("settle: could not read the proxy target", "error", err)
			}
			return unsettled, 0
		}
		if deploy.SameContainers(dep.Containers, obs.Observation().Targets) {
			outcome.Outcome = deploy.Succeeded
		} else {
			outcome.Outcome = deploy.Failed
			outcome.Stage = stageAfter(dep.CompletedStage)
			outcome.Reason = "interrupted before traffic was switched (" + dep.Reason + ")"
		}
		if outcome.Outcome == deploy.Failed && !removal.Wanted() {
			var failure *deploy.Failure
			if next, failure = unswitched(pending, obs.Container); failure != nil {
				outcome.Reason, outcome.Code, outcome.Permanent = failure.Reason, failure.Code, failure.Permanent
			} else if next == nil {
				log.Info("settle: waiting for the start of the container to finish or its state to be read")
				return unsettled, 0
			}
		}
	}
	switch {
	case removal.Wanted() || next == nil:
	case next.lost && dep.Retries >= queue.MaxRetries:
		outcome.Reason = "the deployment was interrupted too many times: " + outcome.Reason
		outcome.Code, outcome.Detail = deploy.Liftoff, nil
	default:
		return r.continueDeployment(ctx, log, turn, exec, dep, *next), 0
	}
	if err := r.Queue.FinishVerifying(ctx, turn, dep.ID, outcome, drainGrace); err != nil {
		if ctx.Err() == nil {
			log.Error("settle: could not record the outcome", "error", err)
		}
		return unsettled, 0
	}
	log.Info("deployment settled", "outcome", outcome.Outcome, "stage", outcome.Stage, "reason", outcome.Reason,
		"keep_container", outcome.KeepContainer)

	// 3. 서비스 중이 아닌 쪽의 컨테이너를 지운다. 못 지운 것은 점검이 정리한다.
	switch {
	case outcome.Outcome == deploy.Succeeded:
		for _, prev := range turn.ServingContainers {
			if slices.Contains(dep.Containers, prev) {
				continue
			}
			if drainGrace > 0 {
				log.Info("the previous container is left to drain; the next check removes it", "container", prev, "after", drainGrace)
				return settled, drainGrace
			}
			if err := exec.Remove(ctx, prev, deploy.WithStopTimeout(turn.ServingStopTimeout)); err != nil && ctx.Err() == nil {
				log.Warn("could not remove the previous container", "container", prev, "error", err)
			}
		}
	case !outcome.KeepContainer:
		if err := r.removeContainers(ctx, exec, dep.ID, dep.Containers, dep.StopTimeout); err != nil && ctx.Err() == nil {
			log.Warn("could not remove the container of the failed deployment", "error", err)
		}
	}
	return settled, 0
}

// settleRestart는 확정 기한이 지난 restart를 끝난 것으로 적고 컨테이너 상태를 결과로 남긴다. 확정했으면 true다.
// 늦은 시작이 없다는 근거는 시간이므로, 상태를 읽지 못해도 확정해 배포가 막히지 않게 한다.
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

// confirmSwitch는 조회로 얻은 전환 판정(observed)을 abort로 마무리한다. 정할 수 없으면 ok가 false다.
// abort는 새로 넣는 컨테이너를 일시 정지해 더는 전환될 수 없게 한 뒤 프록시의 대상을 다시 읽는다.
// 성공 판정이어도 앞선 abort가 있었으면 정지가 풀린 것을 확인한 뒤에 성공으로 정한다.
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
			attempted, err := r.Queue.AbortAttempted(ctx, turn, grant.DeploymentID, name)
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
			// 정지했는지 풀었는지 모르면 서비스 중인 컨테이너가 멈춰 있을 수 있어 다음에 다시 시도한다.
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
	return deploy.Judgement{Verdict: deploy.SwitchFailed, Reason: reason, Lost: true}, true
}

// stageAfter는 끝낸 단계의 다음 단계다. 중단된 단계를 적을 때 쓴다.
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
	if !p.Kind.NeedsAccessCheck() || r.Gate == nil {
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
