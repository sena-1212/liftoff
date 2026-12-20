package remote

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
)

type trackedBuild struct {
	builder deploy.ExternalBuilder
	q       RunnerQueue
	job     queue.Job
}

func (b trackedBuild) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	return b.builder.BuildTracked(ctx, req, b)
}

func (b trackedBuild) Reserve(ctx context.Context, within time.Duration) error {
	return b.q.ReserveBuild(ctx, b.job, within)
}

func (b trackedBuild) Record(ctx context.Context, id string) error {
	return b.q.RecordBuild(context.WithoutCancel(ctx), b.job.DeploymentID, id)
}

// stopBuilds는 중지 요청이 성공해도 다음 조회에서 종료를 확인하기 전까지 기다린다.
func (r *Runner) stopBuilds(ctx context.Context, turn queue.Turn) error {
	ids, starting, err := r.Queue.ExternalBuilds(ctx, turn)
	if err != nil {
		return err
	}
	builder, ok := r.Builder.(deploy.ExternalBuilder)
	call, cancel := context.WithTimeout(ctx, r.pruneImagesWithin)
	defer cancel()
	waiting := starting
	for dep, id := range ids {
		if !ok {
			return errors.New("external builder unavailable")
		}
		done, err := builder.BuildFinished(call, id)
		if err != nil {
			return errors.New("could not check external build")
		}
		if !done {
			if err := builder.StopBuild(call, id); err != nil {
				return errors.New("could not stop external build")
			}
			waiting = true
		} else if err := r.Queue.RecordBuild(ctx, dep, ""); err != nil {
			return err
		}
	}
	if waiting {
		return errors.New("waiting for external builds")
	}
	return nil
}

func (e *Executor) retire(ctx context.Context, p protocol.RetirePayload) (protocol.RetireResult, error) {
	cmd, err := e.run(ctx, queue.CommandRetire, p)
	var result *protocol.RetireResult
	if err != nil || json.Unmarshal(cmd.Result, &result) != nil || result == nil {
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
		if ctx.Err() == nil {
			log.Warn("app cleanup deferred", "error", err)
		}
		r.release(log, turn, -1, retryDelay, "waiting for app cleanup")
		return
	}
	r.release(log, turn, r.CheckInterval, 0, "")
}

func (r *Runner) retireApp(ctx context.Context, turn queue.Turn, exec *Executor) (bool, error) {
	state, err := r.Queue.Removal(ctx, turn)
	if err != nil || !state.Wanted() {
		return false, err
	}
	if err := r.stopBuilds(ctx, turn); err != nil {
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
		if err != nil || result.Offline() {
			return false, err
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
		return false, errors.New("proxy targets or containers remain")
	}
	state, err = r.Queue.MarkOffline(ctx, turn)
	if err != nil || !state.Deleting {
		return false, err
	}
	// 내리기를 보낸 사이 풀고 삭제했으면 삭제용 명령을 다시 보낸다.
	if !p.RemoveImages || !result.Clean() {
		return false, errors.New("app resources remain")
	}
	if r.Images != nil {
		call, cancel := context.WithTimeout(ctx, r.pruneImagesWithin)
		defer cancel()
		if err := r.Images.RemoveRepository(call, turn.AppID, turn.AppName); err != nil {
			return false, errors.New("could not remove image repository")
		}
	} else if r.Builder != nil {
		return false, errors.New("image registry unavailable")
	}
	err = r.Queue.FinishDelete(ctx, turn)
	return err == nil, err
}
