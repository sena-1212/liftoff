package remote

import (
	"context"
	"errors"
	"log/slog"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
)

// jobBuild는 배포 하나의 빌드다. 새로 시작하거나, 이어받은 빌드의 결과를 기다린다.
type jobBuild struct {
	stop    context.Context
	exec    *Executor
	tracked *trackedBuild // nil이면 에이전트가 빌드한다
	resume  *queue.Resume
}

func (r *Runner) newBuild(stop context.Context, exec *Executor, job queue.Job, resume *queue.Resume) *jobBuild {
	b := &jobBuild{stop: stop, exec: exec, resume: resume}
	if r.Builder != nil {
		b.tracked = &trackedBuild{builder: r.Builder, q: r.Queue, job: job}
		if resume != nil {
			b.tracked.id = resume.BuildID
		}
	}
	return b
}

// Build는 종료 신호를 받으면 기다리기를 멈춘다. 빌드는 그대로 두고 다른 서버가 이어받는다.
func (b *jobBuild) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.stop, cancel)()
	switch {
	case b.resume != nil && b.resume.Lost:
		return deploy.BuildResult{}, deploy.ErrBuildLost
	case b.resume != nil && b.resume.CommandID != "":
		return b.exec.waitBuild(ctx, b.resume.CommandID)
	case b.tracked != nil:
		return b.tracked.Build(ctx, req)
	case b.resume != nil && b.resume.BuildID != "":
		// 외부 빌더를 끈 서버는 그 결과를 읽을 수 없다.
		return deploy.BuildResult{}, deploy.ErrBuildLost
	default:
		return b.exec.Build(ctx, req)
	}
}

// externalID는 기다리던 외부 빌드의 ID다. 없으면 빈 값이다.
func (b *jobBuild) externalID() string {
	switch {
	case b.tracked != nil:
		return b.tracked.id
	case b.resume != nil:
		return b.resume.BuildID
	}
	return ""
}

// leaveBuild는 결과를 기록하지 못한 빌드를 넘기거나 새로 빌드하게 한다. 다시 시도를 다 썼으면 실패로 끝내고 true다.
func (r *Runner) leaveBuild(ctx context.Context, log *slog.Logger, build *jobBuild, exec *Executor, job queue.Job, cause error) (deploy.Result, bool) {
	// 종료 한도를 넘겨 ctx가 끝났어도 기록한다.
	record := context.WithoutCancel(ctx)
	lost := errors.Is(cause, deploy.ErrBuildLost)
	switch {
	case errors.Is(cause, queue.ErrLost):
		log.Info("this run no longer owns the deployment; nothing recorded")
		return deploy.Result{}, false
	case lost:
	case ctx.Err() != nil || build.stop.Err() != nil || errors.Is(cause, queue.ErrAgentLost):
		log.Info("leaving the build for the next server", "cause", cause)
		if err := r.Queue.HandOffBuild(record, job); err != nil {
			log.Error("could not hand off the build; leaving the turn to expire", "error", err)
		}
		return deploy.Result{}, false
	default:
		// DB 오류처럼 기다리면 풀리는 것이 많아 임대가 만료된 뒤 다시 이어받는다.
		log.Error("could not finish the build; leaving the turn to expire", "error", cause)
		overdue, err := r.Queue.BuildOverdue(record, job)
		if err != nil || !overdue {
			return deploy.Result{}, false
		}
	}
	retrying, err := r.Queue.RetryBuild(record, job, build.externalID())
	switch {
	case errors.Is(err, queue.ErrLost):
		log.Info("this run no longer owns the deployment; nothing recorded")
	case err != nil:
		log.Error("could not retry the build; leaving the turn to expire", "error", err)
	case retrying:
		log.Warn("the build was lost; building the same deployment again", "cause", cause)
	default:
		res := deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "the build was interrupted too many times"}
		if err := exec.Finished(record, res); err != nil {
			log.Error("could not record the failed build; leaving the turn to expire", "error", err)
			return deploy.Result{}, false
		}
		return res, true
	}
	return deploy.Result{}, false
}
