package remote

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
)

const (
	// canceledStartWait는 취소되거나 실패한 배포가 허락받은 컨테이너 실행이 끝나기를 기다리는 한도다.
	canceledStartWait = 30 * time.Second
	// retryDelay는 아직 확정하거나 점검할 수 없었던 앱을 다시 손보기까지 쉬는 시간이다.
	retryDelay = 2 * time.Second
	// checkCommandsKept는 점검과 확정이 만든 명령을 남겨 두는 시간이다.
	checkCommandsKept = time.Hour

	DefaultCheckInterval = 30 * time.Second
	DefaultGrace         = 2 * time.Minute
)

// Runner는 앱마다 작업 차례를 잡아 대기 중인 배포 기록을 실행하고, 중단된 작업의 결과를 확정하고,
// 프록시가 기록대로인지 점검한다. 앱이 다르면 동시에 한다.
type Runner struct {
	Queue *queue.Queue
	Log   *slog.Logger
	// Interval은 손볼 것이 없을 때 다시 찾기까지 기다리는 시간이다.
	Interval time.Duration
	// CheckInterval은 할 일이 없는 앱의 프록시를 점검하는 주기다.
	CheckInterval time.Duration
	// Grace는 종료 신호를 받은 뒤 진행 중인 배포와 롤백이 끝나기를 기다리는 한도다.
	// 넘기면 그 작업을 멈추고 확인 중으로 둔다.
	Grace time.Duration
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
	ticker := time.NewTicker(r.Queue.Lease / 3)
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
func (r *Runner) Run(ctx context.Context) {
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
	// work는 종료 신호 뒤에도 한도까지 이어 가는 배포와 롤백의 ctx다.
	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWork()

	var wg sync.WaitGroup
	for ctx.Err() == nil {
		r.housekeeping(ctx)
		turn, err := r.Queue.ClaimTurn(ctx)
		if err != nil {
			if ctx.Err() == nil {
				r.Log.Error("claim failed", "error", err)
			}
			turn = nil
		}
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
}

// handle은 잡은 차례로 할 일을 한다. stop은 종료 신호, work는 배포와 롤백이 쓰는 ctx다.
func (r *Runner) handle(stop, work context.Context, turn queue.Turn) {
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
	if turn.Purpose == queue.PurposeSettle {
		if settled, checkAfter := r.settle(quick, log, turn, exec); settled {
			// 확정했으면 바로 점검해 남은 컨테이너를 정리한다. 이전 대상이 드레인 중일 수 있으면 그 시간만큼 미룬다.
			r.release(log, turn, checkAfter, 0, "")
		} else {
			r.release(log, turn, -1, retryDelay, "waiting for an interrupted operation to be confirmed")
		}
		return
	}

	// 대기 중인 기록을 실행하기 전에, 그리고 할 일이 없는 앱은 주기적으로, 프록시가 기록대로인지 본다.
	state := r.checkProxy(quick, log, turn, exec)
	switch {
	case state == proxyUnsettled:
		// 재등록 호출이 끝났는지 모른다. 확정 절차가 확인할 때까지 이 앱의 다음 작업을 시작하지 않는다.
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
	if stop.Err() == nil {
		job, err := r.Queue.StartNext(quick, turn)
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
			r.run(leased, turn, *job)
			return
		}
	}
	if state == proxyOK {
		r.sweep(quick, log, turn, exec)
	}
	if err := r.Queue.PruneCheckCommands(quick, turn, checkCommandsKept); err != nil && quick.Err() == nil {
		log.Warn("could not prune old check commands", "error", err)
	}
	r.release(log, turn, r.CheckInterval, 0, "")
}

// release는 작업 차례를 놓는다. waitReason은 대기 중인 작업을 시작하지 못한 까닭이고, 이력의 대기 사유로 보인다.
func (r *Runner) release(log *slog.Logger, turn queue.Turn, nextCheck, retryAfter time.Duration, waitReason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Queue.ReleaseTurn(ctx, turn, nextCheck, retryAfter, waitReason); err != nil {
		log.Error("could not release the app turn", "error", err)
	}
}

// run은 배포 기록 한 건을 실행한다.
func (r *Runner) run(ctx context.Context, turn queue.Turn, job queue.Job) {
	log := r.Log.With("deployment", job.DeploymentID, "app", job.AppName, "generation", job.Generation)
	log.Info("deployment started", "commit", job.CommitSHA, "kind", job.Kind)

	exec := For(r.Queue, job)
	res := deploy.Flow{Builder: exec, Runtime: exec, Proxy: exec}.Run(ctx, job.DeployJob(), exec)
	if res.Outcome != deploy.Unknown {
		log.Info("deployment finished", "outcome", res.Outcome, "stage", res.Stage, "reason", res.Reason)
		r.removeCanceled(ctx, log, job, exec)
		// 결과 기록과 컨테이너 정리가 끝났으므로 작업 차례를 놓는다. 방금 전환했거나 그대로 뒀으므로 점검은 한 주기 뒤에 한다.
		r.release(log, turn, r.CheckInterval, 0, "")
		return
	}

	// 결과를 알 수 없다. 다시 실행하지 않고 확인 중으로 둔다. 확정은 차례를 다시 잡은 서버가 한다.
	reason := "outcome unknown at stage " + string(res.Stage)
	if res.Err != nil {
		reason += ": " + res.Err.Error()
	}
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := r.Queue.MarkVerifying(markCtx, job, reason)
	switch {
	case errors.Is(err, queue.ErrLost):
		// 롤백이 이 배포를 취소했거나 다른 서버가 넘겨받았다. 기록은 그쪽이 이미 바꿨다.
		log.Info("this run no longer owns the deployment; nothing recorded")
	case err != nil:
		log.Error("could not mark deployment as verifying", "error", err)
	default:
		log.Warn("deployment outcome unknown; now verifying", "stage", res.Stage, "error", res.Err)
	}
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
	ids, err := r.Queue.CanceledBy(ctx, job)
	if err != nil {
		log.Error("could not list the deployments this rollback canceled", "error", err)
		return
	}
	for _, id := range ids {
		r.waitStartSettled(ctx, id)
		name := deploy.ContainerName(job.AppName, id)
		if err := exec.Remove(ctx, name); err != nil {
			log.Warn("could not remove the container of a canceled deployment", "container", name, "error", err)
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
	proxyUnsettled                    // 재등록 호출이 끝났는지 모른다
)

// checkProxy는 프록시에 그 앱의 대상이 기록상 서비스 중인 컨테이너인지 본다(요구 17·18).
// 대상이 없으면 기록된 버전으로 다시 등록하고, 다르면 바꾸지 않고 불일치만 적는다. 조회에 실패하면 아무것도 바꾸지 않는다.
func (r *Runner) checkProxy(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) proxyState {
	if turn.ServingContainer == "" {
		return proxyOK
	}
	obs, _, err := exec.Observe(ctx, "", "")
	if err != nil || !obs.TargetKnown {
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
	switch obs.Target {
	case turn.ServingContainer:
		record(false)
		return proxyOK
	case "":
		log.Warn("the proxy has no target for the app; registering the serving version again", "container", turn.ServingContainer)
		judgement, err := exec.Register(ctx, deploy.SwitchRequest{
			DeploymentID: turn.ServingID,
			AppName:      turn.AppName,
			Host:         turn.AppName + ".localhost",
			Container:    turn.ServingContainer,
			Port:         turn.Port,
			HealthPath:   turn.HealthPath,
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
		log.Warn("proxy target differs from the serving record; leaving it as it is",
			"target", obs.Target, "recorded", turn.ServingContainer)
		record(true)
		return proxyMismatch
	}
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

// settle은 중단된 작업의 결과를 확정한다(요구 15). 다시 실행하지 않고, 에이전트가 조회한 프록시의 상태로
// 이미 보낸 프록시 호출이 끝났거나 더는 효력을 낼 수 없음을 확인한 뒤, 전환됐으면 성공으로 아니면 실패로 기록한다.
// 아직 정할 수 없으면 false를 돌려주며, 그때는 아무것도 바꾸지 않았다.
// checkAfter는 확정한 뒤 다음 점검(남은 컨테이너 정리)을 미룰 시간이다.
func (r *Runner) settle(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) (settled bool, checkAfter time.Duration) {
	pending, err := r.Queue.Unsettled(ctx, turn)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("could not read what needs settling", "error", err)
		}
		return false, 0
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
		judgement, err := JudgeObserved(call, obs, obsCmd.CreatedAt)
		if err != nil {
			log.Error("settle: cannot judge the proxy call", "command", call.ID, "error", err)
			return result{}, false
		}
		if call.Kind == queue.CommandSwitch {
			var ok bool
			if judgement, ok = r.confirmSwitch(ctx, log, turn, exec, call, judgement); !ok {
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
		if err := r.Queue.SettleCommand(ctx, turn, call.ID, res.raw.Result); err != nil {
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
	container := deploy.ContainerName(turn.AppName, dep.ID)
	outcome := deploy.Result{Image: dep.Image, Container: container}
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
		if obs.Target == container {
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
		if prev := turn.ServingContainer; prev != "" && prev != container {
			if drainGrace > 0 {
				log.Info("the previous container is left to drain; the next check removes it", "container", prev, "after", drainGrace)
				return true, drainGrace
			}
			if err := exec.Remove(ctx, prev); err != nil && ctx.Err() == nil {
				log.Warn("could not remove the previous container", "container", prev, "error", err)
			}
		}
	case !outcome.KeepContainer:
		r.waitStartSettled(ctx, dep.ID)
		if err := exec.Remove(ctx, container); err != nil && ctx.Err() == nil {
			log.Warn("could not remove the container of the failed deployment", "container", container, "error", err)
		}
	}
	return true, 0
}

// confirmSwitch는 조회로 얻은 전환 판정(observed)을 에이전트의 abort로 마무리한다. abort는 새 컨테이너를 일시 정지해
// 더는 전환될 수 없게 한 뒤 프록시의 대상을 다시 읽는다.
//   - 끝났다는 근거가 없는 판정(Unconfirmed)이면 기한을 기다리지 않고 abort로 바로 정한다. 에이전트가 아무것도
//     바꾸지 못했다고 답하면 조회로 얻은 판정대로 하고(미정이면 다음에 다시 시도한다), 결과를 모르면 정하지 않는다.
//   - 성공 판정인데 앞선 abort가 있었으면, 새 컨테이너가 정지된 채로 남았을 수 있다. abort로 정지가 풀린 것을
//     확인하기 전에는 성공으로 정하지 않는다(ok가 false).
func (r *Runner) confirmSwitch(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor, call queue.Command, observed deploy.Judgement) (deploy.Judgement, bool) {
	grant, _, err := grantOf(call)
	if err != nil || grant.Container == "" || grant.Container == turn.ServingContainer {
		return observed, true
	}
	mustConfirm := false
	switch {
	case observed.Unconfirmed:
	case observed.Verdict == deploy.SwitchSucceeded:
		if mustConfirm, err = r.Queue.AbortAttempted(ctx, turn, grant.Container); err != nil {
			if ctx.Err() == nil {
				log.Error("settle: could not read earlier abort commands", "command", call.ID, "error", err)
			}
			return observed, false
		}
		if !mustConfirm {
			return observed, true
		}
	default:
		return observed, true
	}
	switched, err := exec.Abort(ctx, grant.Container)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("settle: could not stop the container of an unconfirmed switch", "command", call.ID, "container", grant.Container, "error", err)
		}
		// 에이전트가 아무것도 바꾸지 않았다고 답한 때만 조회로 얻은 판정을 쓴다. 정지했는지, 풀었는지 모르면
		// 서비스 중인 컨테이너가 멈춰 있을 수 있으므로 정하지 않고 다음에 다시 시도한다.
		var nothingChanged *deploy.Failure
		return observed, errors.As(err, &nothingChanged) && !mustConfirm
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
