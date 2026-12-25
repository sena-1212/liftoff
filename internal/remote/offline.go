package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// interruptedBuildsInterval은 알림을 놓쳐도 멈출 외부 빌드를 찾는 간격이다.
const interruptedBuildsInterval = time.Minute

// cleanupWarnInterval은 같은 배포의 외부 빌드 정리가 같은 까닭으로 계속 실패할 때 다시 경고하는 간격이다.
const cleanupWarnInterval = 10 * time.Minute

// errBuildsStopping은 중지를 요청한 외부 빌드가 아직 끝나지 않았다는 뜻이다. 실패가 아니다.
var errBuildsStopping = errors.New("waiting for external builds")

// trackedBuild는 서버의 빌더로 빌드하며 외부 빌드의 ID와 실행 시간을 큐에 적는다.
type trackedBuild struct {
	builder deploy.Builder
	q       RunnerQueue
	job     queue.Job
	// id는 기다리는 외부 빌드다. 이어받은 빌드면 처음부터 있다.
	id string
}

func (b *trackedBuild) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	req.NeedsSourceCredential, req.HasEnv = b.job.OwnerID != 0, b.job.HasEnv
	var result deploy.BuildResult
	var err error
	if external, ok := b.builder.(deploy.ExternalBuilder); ok {
		if b.id != "" {
			result, err = external.ResumeBuild(ctx, b.id, req, b)
		} else {
			result, err = external.BuildTracked(ctx, req, b)
		}
	} else {
		started := time.Now()
		result, err = b.builder.Build(ctx, req)
		if result.Timing == nil {
			result.Timing = &deploy.BuildTiming{StartedAt: started, FinishedAt: time.Now()}
		}
	}
	if ctx.Err() != nil || errors.Is(err, deploy.ErrBuildLost) {
		return result, err // 이어받는 서버나 새 빌드가 시간을 적는다.
	}
	var failure *deploy.Failure
	if result.Timing != nil && err != nil && (!errors.As(err, &failure) || failure.Code.WaivesBuild()) {
		result.Timing.Waived = true
	}
	if result.Timing != nil {
		if recordErr := b.q.CompleteBuild(context.WithoutCancel(ctx), req.DeploymentID, b.job.BuildGeneration, result.Timing); recordErr != nil {
			return result, recordErr
		}
	}
	return result, err
}

func (b *trackedBuild) Reserve(ctx context.Context, within time.Duration) error {
	return b.q.ReserveBuild(ctx, b.job, within)
}

func (b *trackedBuild) Record(ctx context.Context, id string) error {
	b.id = id
	return b.q.RecordBuild(context.WithoutCancel(ctx), b.job, id)
}

// StartLog는 외부 빌더가 덧붙일 빌드 로그를 시작한다.
func (b *trackedBuild) StartLog(ctx context.Context) error {
	return b.q.StartExternalLog(ctx, b.job)
}

// 외부 서비스의 오류 원문에는 자격 증명이 있을 수 있어 작업과 오류 코드만 남긴다.
func cleanupError(operation string, err error) error {
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		return fmt.Errorf("%s: %s", operation, coded.ErrorCode())
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return fmt.Errorf("%s: %T", operation, err)
}

// stopBuilds는 외부 빌드에 중지를 요청한다. 다음 조회에서 종료를 확인할 때까지 끝난 것으로 보지 않는다.
func (r *Runner) stopBuilds(ctx context.Context, turn queue.Turn) error {
	ids, starting, err := r.Queue.ExternalBuilds(ctx, turn)
	if err != nil {
		return err
	}
	return r.stopExternal(ctx, ids, starting)
}
func (r *Runner) stopExternal(ctx context.Context, ids map[int64]string, starting bool) error {
	builder, ok := r.Builder.(deploy.ExternalBuilder)
	call, cancel := context.WithTimeout(ctx, r.pruneImagesWithin)
	defer cancel()
	waiting := starting
	for dep, id := range ids {
		if !ok {
			return errors.New("external builder unavailable")
		}
		done, timing, err := builder.BuildFinished(call, id)
		if err != nil {
			return cleanupError("check external build", err)
		}
		if !done {
			if err := builder.StopBuild(call, id); err != nil {
				return cleanupError("stop external build", err)
			}
			waiting = true
		} else if err := r.Queue.CompleteBuild(ctx, dep, 0, timing); err != nil {
			return err
		}
	}
	if waiting {
		return errBuildsStopping
	}
	return nil
}

// stopAfterRetire는 치운 앱의 외부 빌드를 멈춘다. 일시 중지한 앱은 실패해도 cleanInterrupted가 이어서 멈춘다.
func (r *Runner) stopAfterRetire(ctx context.Context, turn queue.Turn, state queue.Removal) error {
	err := r.stopBuilds(ctx, turn)
	if err != nil && !state.Deleting {
		r.Log.WarnContext(ctx, "external build cleanup left to the interrupted build loop", "app", turn.AppName, "error", err)
		return nil
	}
	return err
}

func (e *Executor) retire(ctx context.Context, p protocol.RetirePayload) (protocol.RetireResult, error) {
	cmd, err := e.run(ctx, queue.CommandRetire, p)
	var result *protocol.RetireResult
	if err != nil {
		return protocol.RetireResult{}, fmt.Errorf("retire app: %w", err)
	}
	if json.Unmarshal(cmd.Result, &result) != nil || result == nil {
		return protocol.RetireResult{}, errors.New("could not confirm agent retirement")
	}
	return *result, nil
}

func (r *Runner) offline(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor) {
	finished, err := r.retireApp(ctx, turn, exec)
	if finished {
		return // FinishDelete가 차례도 놓았다.
	}
	if exec.Undelivered() {
		r.releaseUndelivered(ctx, log, turn)
		return
	}
	r.pruneCheckCommands(ctx, log, turn)
	if err != nil {
		if ctx.Err() != nil {
			// 서버를 차례로 바꾸는 동안 간격이 늘지 않게, 종료 신호로 끊긴 것은 실패로 세지 않는다.
			r.release(log, turn, -1, retryDelay, "waiting for app cleanup")
			return
		}
		log.Warn("app cleanup deferred", "error", err)
		// 연달아 미룬 횟수로 간격을 늘린다.
		if err := r.Queue.DeferRemoval(context.Background(), turn, retryDelay, 5*time.Minute, "waiting for app cleanup"); err != nil {
			log.Error("could not release the app turn", "error", err)
		}
		return
	}
	r.releaseChecked(log, turn, r.CheckInterval, false)
}

func (r *Runner) retireApp(ctx context.Context, turn queue.Turn, exec *Executor) (bool, error) {
	state, err := r.Queue.Removal(ctx, turn)
	if err != nil || !state.Wanted() {
		return false, err
	}
	open, err := r.Queue.CommandsOpen(ctx, turn)
	if err != nil {
		return false, err
	}
	if open {
		return false, errors.New("waiting for earlier agent commands")
	}
	p := protocol.RetirePayload{AppID: turn.AppID, AppName: turn.AppName}
	if state.Offline && !state.Deleting {
		p.DryRun = true
		result, err := exec.retire(ctx, p)
		if err != nil {
			return false, err
		}
		if result.Offline() {
			return false, r.stopAfterRetire(ctx, turn, state)
		}
		p.DryRun = false
	}
	state, err = r.Queue.BeginOffline(ctx, turn)
	if err != nil || !state.Wanted() {
		return false, err
	}
	plan, err := r.Queue.SweepPlan(ctx, turn)
	if err != nil {
		return false, err
	}
	p.StopTimeouts = plan.StopTimeouts
	p.RemoveImages = state.Deleting
	result, err := exec.retire(ctx, p)
	if err != nil {
		return false, err
	}
	if !result.Offline() {
		return false, remainError(result)
	}
	state, err = r.Queue.MarkOffline(ctx, turn)
	if err != nil || !state.Wanted() {
		return false, err
	}
	// 외부 빌드는 VM의 경로와 컨테이너를 건드리지 않아, 저장소를 지우기 전에만 기다린다.
	if err := r.stopAfterRetire(ctx, turn, state); err != nil || !state.Deleting {
		return false, err
	}
	// 일시 중지를 보낸 사이 재개하고 삭제했으면 삭제용 명령을 다시 보낸다.
	if !p.RemoveImages {
		return false, errors.New("delete requested during takedown retire; retrying with image removal")
	}
	if !result.Clean() {
		// 외부 태그가 붙었거나 다른 컨테이너가 쓰는 이미지는 남는다. 운영팀이 찾을 수 있게 적는다.
		return false, remainError(result)
	}
	if r.Images != nil {
		call, cancel := context.WithTimeout(ctx, r.pruneImagesWithin)
		defer cancel()
		if err := r.Images.RemoveRepository(call, turn.AppID, turn.AppName); err != nil {
			return false, cleanupError("remove image repository", err)
		}
	} else if r.Builder != nil {
		return false, errors.New("image registry unavailable")
	}
	err = r.Queue.FinishDelete(ctx, turn)
	return err == nil, err
}

// remainError는 retire 뒤 머신에 남은 것의 이름과 ID를 적은 오류다.
func remainError(r protocol.RetireResult) error {
	return fmt.Errorf("app resources remain: targets=%v containers=%v images=%v networks=%v",
		r.Targets, r.Containers, r.Images, r.Networks)
}

// cleanInterrupted는 중단된 외부 빌드를 회수한다. 알림을 받으면 바로, 없어도 interruptedBuildsInterval마다 찾는다. 에이전트가 오프라인이어도 동작한다.
func (r *Runner) cleanInterrupted(ctx context.Context) {
	found, unsubscribe := r.Queue.Subscribe(store.SignalBuilds)
	defer unsubscribe()
	warned := cleanupWarnings{}
	for ctx.Err() == nil {
		wait := r.buildsInterval
		if r.stopInterrupted(ctx, warned) {
			wait = retryDelay
		}
		select {
		case <-ctx.Done():
		case <-found:
		case <-time.After(wait):
		}
	}
}

// cleanupWarnings는 배포와 실패한 까닭마다 마지막으로 경고한 시각이다.
type cleanupWarnings map[cleanupFailure]time.Time

type cleanupFailure struct {
	deployment int64
	cause      string
}

// due는 지금 경고할 때인지 보고, 그러면 시각을 적는다.
func (w cleanupWarnings) due(deployment int64, err error) bool {
	failure := cleanupFailure{deployment, err.Error()}
	if last, ok := w[failure]; ok && time.Since(last) < cleanupWarnInterval {
		return false
	}
	w[failure] = time.Now()
	return true
}

// stopInterrupted는 멈춰야 할 외부 빌드에 모두 중지를 요청한다. 남았거나 읽지 못했으면 true다.
func (r *Runner) stopInterrupted(ctx context.Context, warned cleanupWarnings) (remain bool) {
	ids, err := r.Queue.InterruptedBuilds(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.Log.Error("read interrupted builds", "error", err)
		}
		return true
	}
	maps.DeleteFunc(warned, func(f cleanupFailure, _ time.Time) bool { return ids[f.deployment] == "" })
	for dep, id := range ids {
		err := r.stopExternal(ctx, map[int64]string{dep: id}, false)
		if ctx.Err() != nil {
			return true
		}
		if err == nil {
			continue
		}
		remain = true
		if errors.Is(err, errBuildsStopping) {
			r.Log.Debug("external build cleanup pending", "deployment", dep, "error", err)
		} else if warned.due(dep, err) {
			r.Log.Warn("external build cleanup failed", "deployment", dep, "error", err)
		}
	}
	return remain
}
