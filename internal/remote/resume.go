package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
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
// 자동 빌드가 쓴 언어 버전은 배포 흐름을 거치지 않고, 이미지와 함께 기록하도록 exec에 남긴다.
func (b *jobBuild) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	req.Packages = b.exec.job.PreviousPackages
	res, err := b.build(ctx, req)
	if err == nil {
		b.exec.job.Packages = res.Packages
	}
	return res, err
}

func (b *jobBuild) build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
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

// interrupted는 실패로 끝난 실행·전환 명령이 중단 때문에 하지 못한 것인지다.
// 이 값을 알리지 않던 에이전트(2e48429 이전)의 실패는 문구로 알아본다.
func interrupted(cmd queue.Command) bool {
	var result protocol.Interruption
	if json.Unmarshal(cmd.Result, &result) == nil && result.Interrupted {
		return true
	}
	for _, prefix := range []string{deploy.NotStarted, "switch could not attach proxy to app network", "switch could not be prepared", "proxy is not available"} {
		if strings.HasPrefix(cmd.Reason, prefix) {
			return true
		}
	}
	switch {
	case strings.HasPrefix(cmd.Reason, "create container "):
		return strings.Contains(cmd.Reason, "is already in use by container")
	case strings.HasPrefix(cmd.Reason, "pull image "), strings.HasPrefix(cmd.Reason, "prepare app network "):
		return strings.HasSuffix(cmd.Reason, "context canceled")
	}
	return false
}

// continuation은 전환되지 않은 배포를 이어갈 방법이다. lost면 다시 시도로 세고 컨테이너를 새로 띄운다.
type continuation struct {
	from deploy.Stage
	lost bool
}

// unswitched는 전환을 허락한 적이 없는 배포를 어떻게 이어갈지 정한다. 확정된 실패면 그 이유를, 더 기다려야 하면 둘 다 nil을 돌려준다.
func unswitched(pending queue.Unsettled, container *protocol.ContainerStatus) (*continuation, *deploy.Failure) {
	relaunch := &continuation{from: deploy.StageStart, lost: true}
	for _, cmd := range []*queue.Command{pending.Switch, pending.Start} {
		if cmd == nil || cmd.Outcome != queue.OutcomeFailed {
			continue
		}
		if interrupted(*cmd) {
			return relaunch, nil
		}
		return nil, startFailure(*cmd)
	}
	if pending.Starting || container == nil || container.State == "" {
		return nil, nil
	}
	started := pending.Start != nil && pending.Start.GrantedAt != nil
	switch {
	case !started && container.State == protocol.ContainerMissing:
		return &continuation{from: deploy.StageStart}, nil
	case started && isUp(container.State):
		return &continuation{from: deploy.StageSwitch}, nil
	}
	return relaunch, nil
}

// isUp은 컨테이너가 떠 있는지다. 다시 시작을 되풀이하는 것은 헬스체크로 가린다.
func isUp(state string) bool {
	return state == protocol.ContainerRunning || state == protocol.ContainerRestarting
}

// continueDeployment는 확인 중인 배포를 되돌려 이어가게 한다. 되돌리기 전에 멈췄거나 그사이 일시 중지·삭제한 앱이면 unsettled다.
func (r *Runner) continueDeployment(ctx context.Context, log *slog.Logger, turn queue.Turn, exec *Executor, dep *queue.Verifying, next continuation) settleResult {
	// 새 배포처럼 프록시의 복구가 먼저다. 프록시가 대상을 잃었으면 이어가는 동안 서비스 중이던 버전이 답하지 못한다.
	switch r.checkProxy(ctx, log, turn, exec) {
	case proxyUnread, proxyUnsettled:
		return unsettled
	}
	if next.lost {
		// 다음 시도를 기다리는 동안 쓰지 않는 컨테이너를 남기지 않는다. 지우지 못한 것은 이어갈 때 다시 지운다.
		if err := r.removeContainers(ctx, exec, dep.ID, dep.Containers, dep.StopTimeout); err != nil && ctx.Err() == nil {
			log.Warn("could not remove the container of the interrupted deployment", "error", err)
		}
	}
	if ctx.Err() != nil {
		return unsettled
	}
	continued, err := r.Queue.Continue(ctx, turn, dep.ID, next.from, next.lost)
	switch {
	case err != nil:
		// 되돌린 것이 반영됐을 수 있다. 차례를 비우면 이전 버전의 서버가 진행 중인 기록을 정리하지 못한다.
		log.Error("could not continue the interrupted deployment; leaving the turn to expire", "error", err)
	case !continued:
		return unsettled
	default:
		log.Warn("traffic was not switched; continuing the interrupted deployment", "from", next.from, "retry", next.lost, "reason", dep.Reason)
	}
	return settleKept
}

// removeContainers는 허락한 실행이 끝나기를 기다린 뒤 배포의 컨테이너를 지운다. 이미 없으면 성공이다.
func (r *Runner) removeContainers(ctx context.Context, exec *Executor, deploymentID int64, containers []string, stop time.Duration) error {
	r.Queue.WaitStartSettled(ctx, deploymentID, canceledStartWait)
	var errs []error
	for _, name := range containers {
		if err := exec.Remove(ctx, name, deploy.WithStopTimeout(stop)); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// startedRuntime은 컨테이너가 이미 떠 있어 실행을 건너뛰는 Runtime이다.
type startedRuntime struct{ deploy.Runtime }

func (startedRuntime) Start(context.Context, deploy.ContainerSpec) error { return nil }

// resumeRuntime은 빌드가 끝난 배포를 이어가기 전에 컨테이너를 맞추고, 그 배포가 쓸 Runtime을 돌려준다.
// 실행부터면 남은 컨테이너를 지우고, 전환부터면 떠 있는지 본다. 오류면 다시 확인 중으로 두어야 한다.
func (r *Runner) resumeRuntime(ctx context.Context, job queue.Job, exec *Executor, resume *queue.Resume) (deploy.Runtime, error) {
	if resume == nil || resume.From == "" {
		return exec, nil
	}
	if resume.From == deploy.StageStart {
		return exec, r.removeContainers(ctx, exec, job.DeploymentID, job.Containers, job.StopTimeout)
	}
	for _, name := range job.Containers {
		obs, _, err := exec.ObserveContainer(ctx, name)
		if err != nil {
			return nil, err
		}
		if obs.Container == nil || !isUp(obs.Container.State) {
			return nil, fmt.Errorf("container %s is not running any more", name)
		}
	}
	return startedRuntime{exec}, nil
}
