// Package deploy는 배포 흐름이다: 빌드, 새 컨테이너 실행, 헬스체크 뒤 트래픽 전환, 정리.
//
// 흐름은 Builder, Runtime, Proxy 인터페이스에만 기대므로, 빌드 방식·컨테이너 실행 환경·프록시는
// 이 패키지를 고치지 않고 구현을 추가해 바꿀 수 있다.
package deploy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sena-1212/liftoff/internal/gitref"
)

// 앱마다 정할 수 있는 시간의 기본값과 상한이다. 값을 정하지 않은 앱은 기본값(에이전트의 설정이 있으면 그 값)을 쓴다.
const (
	// DefaultDeployTimeout은 새 컨테이너가 헬스체크를 통과하기를 기다리는 기본 시간이다(kamal-proxy의 기본값).
	DefaultDeployTimeout = 30 * time.Second
	// DefaultStopTimeout은 이전 컨테이너에 종료 신호를 보낸 뒤 강제로 끝내기까지 기다리는 기본 시간이다(Docker의 기본값).
	DefaultStopTimeout = 10 * time.Second
	// MaxDeployTimeout은 헬스체크 대기의 상한이다. Railway의 헬스체크 기본 대기(300초)와 같다.
	// 전환의 판정 기한(SwitchDeadline)과 에이전트의 전환 제한 시간이 이 값을 따라 늘어나므로 다른 제한과 부딪히지 않는다.
	// 서버의 작업 차례 임대는 일하는 동안 갱신하고, 명령을 실행 중이라는 알림은 폴링마다 하므로 길이와 상관없다.
	MaxDeployTimeout = 5 * time.Minute
	// MaxStopTimeout은 종료 대기의 상한이다. AWS ECS Fargate의 stopTimeout 상한(120초)과 같다.
	// 에이전트는 컨테이너를 지우는 호출에 이 대기를 더한 시간을 준다(agent의 removeTimeout).
	MaxStopTimeout = 2 * time.Minute
)

// Stage는 배포의 단계다. 실패 기록과 끝낸 단계 기록에 쓴다.
type Stage string

const (
	StageBuild  Stage = "build"  // 저장소를 받아 이미지를 만든다
	StageStart  Stage = "start"  // 새 컨테이너를 띄운다
	StageSwitch Stage = "switch" // 헬스체크를 통과하면 트래픽을 넘긴다
)

// Failure는 그 단계가 확실히 실패했고 서비스에 영향을 남기지 않았다는 오류다.
// 구현이 Failure가 아닌 오류를 돌려주면 흐름은 결과를 알 수 없다고 보고 멈춘다.
type Failure struct {
	Code      ReasonCode
	Detail    *ReasonDetail
	Permanent bool // 같은 이미지로 다시 시도해도 안 되는 실패다.
	Reason    string
	// KeepContainer가 true면 실패했더라도 새 컨테이너를 지우면 안 된다(JudgeSwitch 참고).
	KeepContainer bool
}

func (f *Failure) Error() string { return f.Reason }

// Failf는 Failure를 만든다.
func Failf(format string, args ...any) *Failure {
	return &Failure{Reason: fmt.Sprintf(format, args...)}
}

// ErrCanceled는 작업이 취소되어 더 진행하면 안 될 때 Recorder나 구현이 돌려준다.
var ErrCanceled = errors.New("deploy: canceled")

// BuildRequest는 한 커밋의 이미지를 만드는 데 필요한 값이다.
type BuildRequest struct {
	DeploymentID int64
	AppID        int64 // 에이전트가 이미지를 앱별로 묶어 정리할 때 쓴다
	AppName      string
	RepoURL      string
	Branch       string
	CommitSHA    string // 비어 있으면 빌드가 등록 브랜치의 HEAD를 정한다.
	// Log는 빌드 출력을 단계별로 받는다. nil이면 버린다. 에이전트에게 보내는 명령에는 넣지 않는다.
	Log BuildLog `json:"-"`
	// NeedsSourceCredential은 사용자 앱이라 저장소 자격 증명으로 소스를 받아야 한다는 표시다. 이 값을 모르는 옛 에이전트는
	// 인증 없이 받는다. 명령은 DB에 남으므로 자격 증명 자체는 요청에 넣지 않는다.
	NeedsSourceCredential bool `json:",omitempty"`
	// SourceCredential은 소스를 받기 직전에 자격 증명(SourceUser의 암호)을 새로 받는다. 빈 값이면 인증 없이 받는다.
	SourceCredential func(context.Context) (string, error) `json:"-"`
}

// SourceUser는 저장소 자격 증명을 쓸 때 git에 주는 사용자 이름이다.
const SourceUser = "x-access-token"

// BuildTiming은 서비스 대기를 뺀 실제 실행 구간이다. 종료 시각으로 사용 월을 정한다.
type BuildTiming struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Waived     bool      `json:"waived,omitempty"`
}

func (b *BuildTiming) Minutes() int {
	if b == nil || b.Waived || b.StartedAt.IsZero() || !b.FinishedAt.After(b.StartedAt) {
		return 0
	}
	return int((b.FinishedAt.Sub(b.StartedAt)-1)/time.Minute) + 1
}

// BuildResult는 만든 이미지와 빌드에 쓴 커밋이다. 빌드가 실패해도 정해진 커밋은 돌려줄 수 있다.
type BuildResult struct {
	Timing    *BuildTiming  `json:"timing,omitempty"`
	Code      ReasonCode    `json:"code,omitempty"`
	Detail    *ReasonDetail `json:"detail,omitempty"`
	Image     string        `json:"image"`
	CommitSHA string        `json:"commit_sha,omitempty"`
}

// Builder는 저장소의 한 커밋으로 이미지를 만든다.
// 요청의 CommitSHA가 비어 있으면 refs/heads/<Branch>를 받는 시점의 커밋을 빌드한다. 같은 이름의 태그는 대상에서 제외한다.
// 성공하면 전체 커밋 SHA를 돌려준다. *Failure와 함께 돌려준 SHA는 실패 기록에 남는다.
// 요청에 CommitSHA가 있으면 흐름은 결과의 SHA를 사용하지 않는다.
type Builder interface {
	Build(ctx context.Context, req BuildRequest) (BuildResult, error)
}

// ExternalBuilder는 서버가 재시작한 뒤에도 중지하고 종료를 확인할 수 있는 빌더다.
type ExternalBuilder interface {
	Builder
	BuildTracked(context.Context, BuildRequest, BuildTracker) (BuildResult, error)
	StopBuild(context.Context, string) error
	BuildFinished(context.Context, string) (bool, *BuildTiming, error)
}

// BuildTracker는 시작 전에 자리를 잡고, 시작한 ID와 종료를 알린다. 빈 ID는 실행 없이 예약만 해제한다. 실행 종료는 BuildResult의 Timing으로 알린다.
type BuildTracker interface {
	Reserve(context.Context, time.Duration) error
	Record(context.Context, string) error
}

// BuildLogTracker는 빌드 로그도 받는 BuildTracker다. LogToken은 이 시도의 빌드 로그를 서버에 덧붙일 수 있는 토큰을
// 돌려준다. 구현하지 않았거나 실패하면 빌더는 로그 없이 빌드한다.
type BuildLogTracker interface {
	BuildTracker
	LogToken(context.Context) (string, error)
}

// ErrBuildIdentity는 증명에 서명한 것이 지금 도는 빌드가 아닐 때 돌려준다.
var ErrBuildIdentity = errors.New("not a running build")

// BuildVerifier는 빌드가 자기 신원을 증명할 수 있는 외부 빌더다. VerifyBuild는 빌드가 서버에 보낸 증명을 확인하고 그 빌드의
// ID(BuildTracker.Record에 넘긴 값)를 돌려준다. 확인하지 못했으면 ErrBuildIdentity가 아닌 오류다.
type BuildVerifier interface {
	VerifyBuild(ctx context.Context, proof string) (string, error)
}

// ContainerSpec은 띄울 컨테이너다.
type ContainerSpec struct {
	Port         int
	Name         string
	Image        string
	AppID        int64
	AppName      string
	DeploymentID int64
}

// Runtime은 컨테이너를 띄우고 지운다.
type Runtime interface {
	// Start는 컨테이너를 띄운다. 프로세스가 비정상 종료되면 같은 이미지로 다시 시작되어야 한다.
	Start(ctx context.Context, spec ContainerSpec) error
	// Remove는 컨테이너를 멈추고 지운다. 이미 없으면 성공이다.
	Remove(ctx context.Context, name string, opts ...RemoveOption) error
}

// RemoveOptions는 Runtime.Remove의 선택 값이다.
type RemoveOptions struct {
	// StopTimeout은 종료 신호를 보낸 뒤 강제로 끝내기까지 기다리는 시간이다. 0이면 구현의 기본값을 쓴다.
	StopTimeout time.Duration
}

// RemoveOption은 Remove의 선택 값을 정한다.
type RemoveOption func(*RemoveOptions)

// WithStopTimeout은 종료 대기 시간을 정한다. 0 이하면 구현의 기본값을 쓴다.
func WithStopTimeout(d time.Duration) RemoveOption {
	return func(o *RemoveOptions) { o.StopTimeout = max(d, 0) }
}

// ResolveRemoveOptions는 opts를 적용한 값을 돌려준다. Runtime 구현이 쓴다.
func ResolveRemoveOptions(opts []RemoveOption) RemoveOptions {
	var o RemoveOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// SwitchRequest는 한 앱의 트래픽을 새 대상으로 넘기는 요청이다.
type SwitchRequest struct {
	DeploymentID int64
	AppName      string
	Host         string // 앱 주소의 호스트 이름
	// Containers는 전환한 뒤의 프록시 대상 전체다. 하나씩 교체하는 중에는 새 컨테이너와 이전 컨테이너가 섞인다.
	Containers []string
	// Added는 Containers 가운데 이 전환이 새로 넣는 컨테이너다.
	Added      []string
	Port       int
	HealthPath string
	// DeployTimeout은 새 대상의 헬스체크를 기다리는 시간이다. 0이면 프록시 구현의 기본값을 쓴다.
	// 이 필드를 모르는 옛 에이전트는 무시하고 자기 설정을 쓴다.
	DeployTimeout time.Duration
}

// Proxy는 새 대상이 헬스체크를 통과하면 그 앱의 트래픽만 새 대상으로 넘긴다.
type Proxy interface {
	// Switch는 전환과 이전 대상의 드레인이 끝난 뒤 돌아온다.
	// 헬스체크에 실패해 전환하지 않았으면 Failure를 돌려준다.
	Switch(ctx context.Context, req SwitchRequest) error
}

// Job은 배포 기록 한 건을 실행하는 데 필요한 값이다.
type Job struct {
	DeploymentID int64
	AppID        int64
	AppName      string
	Host         string
	RepoURL      string
	Branch       string
	CommitSHA    string
	Port         int
	HealthPath   string
	// DeployTimeout은 이 배포의 헬스체크 대기다. 0이면 에이전트의 설정을 쓴다.
	DeployTimeout time.Duration
	// StopTimeout은 이 배포가 만든 컨테이너의 종료 대기, PreviousStopTimeout은 이전 컨테이너의 종료 대기다. 컨테이너를 멈출 때는
	// 그 컨테이너를 만든 배포가 시작할 때 정한 값을 쓴다(그래서 둘이 다를 수 있다). 0이면 에이전트의 설정을 쓴다.
	StopTimeout         time.Duration
	PreviousStopTimeout time.Duration
	// Image가 있으면 빌드하지 않고 그 이미지를 쓴다(롤백).
	Image string
	// Containers는 이 배포가 띄울 컨테이너의 이름이다. 하나 이상이어야 한다.
	Containers []string
	// PreviousContainers는 지금 서비스 중인 컨테이너다. 첫 배포면 비어 있다.
	PreviousContainers []string
}

// Outcome은 흐름이 어떻게 끝났는지다.
type Outcome string

const (
	Succeeded Outcome = "succeeded"
	Failed    Outcome = "failed"
	Canceled  Outcome = "canceled"
	// Unknown은 어떤 단계의 결과를 알 수 없어 흐름을 멈췄다는 뜻이다.
	// 이때 흐름은 아무것도 정리하지 않으며, 실제 상태를 확인해 확정하는 일은 호출한 쪽이 맡는다.
	Unknown Outcome = "unknown"
)

// Result는 흐름의 결과다.
type Result struct {
	Code      ReasonCode
	Detail    *ReasonDetail
	Permanent bool
	Outcome   Outcome
	Stage     Stage  // 실패했거나 결과를 알 수 없는 단계
	Reason    string // 실패 이유
	Image     string // 쓴 이미지
	CommitSHA string // 빌드가 정한 커밋
	// Containers는 실행을 시도한 새 컨테이너다. 띄우기 전이면 비어 있다.
	Containers []string
	// KeepContainer가 true면 실패했지만 새 컨테이너를 남겨 두었다.
	KeepContainer bool
	Err           error // Unknown일 때의 원인
}

// Recorder는 흐름의 진행과 결과를 남긴다.
type Recorder interface {
	// StageCompleted는 단계가 끝날 때마다 불린다. ErrCanceled를 돌려주면 흐름은 취소로 끝난다.
	StageCompleted(ctx context.Context, stage Stage, result Result) error
	// Finished는 결과가 정해졌을 때, 컨테이너를 정리하기 전에 불린다.
	// 오류를 돌려주면 흐름은 정리하지 않고 끝난다(기록되지 않은 결과로 컨테이너를 지우지 않는다).
	Finished(ctx context.Context, result Result) error
}

// ContainerName은 배포 기록의 컨테이너 이름이다. 프록시가 이 이름으로 대상을 찾는다.
func ContainerName(appName string, deploymentID int64) string {
	return fmt.Sprintf("liftoff-%s-%d", appName, deploymentID)
}

// Flow는 배포 흐름이다.
type Flow struct {
	Builder Builder
	Runtime Runtime
	Proxy   Proxy
}

// Run은 job을 실행하고 결과를 돌려준다. 결과는 돌려주기 전에 rec에도 남긴다.
func (f Flow) Run(ctx context.Context, job Job, rec Recorder) Result {
	res := Result{Image: job.Image}

	if res.Image == "" {
		built, err := f.Builder.Build(ctx, BuildRequest{
			DeploymentID: job.DeploymentID,
			AppID:        job.AppID,
			AppName:      job.AppName,
			RepoURL:      job.RepoURL,
			Branch:       job.Branch,
			CommitSHA:    job.CommitSHA,
		})
		if job.CommitSHA == "" && (err == nil || built.CommitSHA != "") {
			if !gitref.IsCommitSHA(built.CommitSHA) {
				return f.stop(ctx, rec, job, res, StageBuild, Failf("build returned an invalid commit SHA for deploy latest"))
			}
			res.CommitSHA = built.CommitSHA
		}
		if err != nil {
			return f.stop(ctx, rec, job, res, StageBuild, err)
		}
		res.Image = built.Image
	}
	if err := rec.StageCompleted(ctx, StageBuild, res); err != nil {
		return f.stop(ctx, rec, job, res, StageBuild, err)
	}

	if len(job.Containers) == 0 {
		return f.stop(ctx, rec, job, res, StageStart, Failf("the deployment has no container to start"))
	}
	// 교체하는 동안 새것과 이전 것을 모두 띄워 두지 않도록 컨테이너를 하나씩 교체한다.
	previous := slices.DeleteFunc(slices.Clone(job.PreviousContainers), func(name string) bool {
		return slices.Contains(job.Containers, name)
	})
	last := len(job.Containers) - 1
	for i, container := range job.Containers {
		// 첫 전환이 끝난 뒤에는 새것과 이전 것이 함께 서비스 중이다. 그때 멈추면 어떤 오류든 결과를 알 수 없는 것으로 끝낸다.
		stop := func(stage Stage, err error) Result {
			if i == 0 {
				return f.stop(ctx, rec, job, res, stage, err)
			}
			res.Outcome, res.Stage, res.Err = Unknown, stage, err
			return res
		}

		err := f.Runtime.Start(ctx, ContainerSpec{
			Port:         job.Port,
			Name:         container,
			Image:        res.Image,
			AppID:        job.AppID,
			AppName:      job.AppName,
			DeploymentID: job.DeploymentID,
		})
		// 실행이 실패했어도 컨테이너가 만들어졌을 수 있으므로 이름을 남겨 정리 대상에 넣는다.
		res.Containers = append(res.Containers, container)
		if err != nil {
			return stop(StageStart, err)
		}
		if err := rec.StageCompleted(ctx, StageStart, res); err != nil {
			return stop(StageStart, err)
		}

		// 이번에 빠지는 이전 컨테이너는 같은 자리의 하나다. 남는 이전 컨테이너는 마지막 전환에서 모두 뺀다.
		targets := slices.Clone(job.Containers[:i+1])
		if i < last {
			targets = append(targets, previous[min(i+1, len(previous)):]...)
		}
		err = f.Proxy.Switch(ctx, SwitchRequest{
			DeploymentID:  job.DeploymentID,
			AppName:       job.AppName,
			Host:          job.Host,
			Containers:    targets,
			Added:         []string{container},
			Port:          job.Port,
			HealthPath:    job.HealthPath,
			DeployTimeout: job.DeployTimeout,
		})
		if err != nil {
			return stop(StageSwitch, err)
		}
		if i < last && i < len(previous) {
			_ = f.Runtime.Remove(ctx, previous[i], WithStopTimeout(job.PreviousStopTimeout))
		}
	}

	res.Outcome = Succeeded
	if err := rec.Finished(ctx, res); err != nil {
		// 전환은 됐지만 기록하지 못했다. 이전 컨테이너를 지우지 않고 확인을 맡긴다.
		return Result{Outcome: Unknown, Stage: StageSwitch, Image: res.Image, Containers: res.Containers, Err: err}
	}
	// 전환과 드레인이 끝났고 결과도 기록했으므로 마지막 전환에서 빠진 이전 컨테이너를 지운다.
	// 지우지 못해도 배포는 성공이다. 남은 컨테이너는 점검에서 정리한다.
	for _, name := range previous[min(last, len(previous)):] {
		_ = f.Runtime.Remove(ctx, name, WithStopTimeout(job.PreviousStopTimeout))
	}
	return res
}

// stop은 단계가 오류로 끝났을 때 결과를 정하고, 기록한 뒤 새 컨테이너를 정리한다.
func (f Flow) stop(ctx context.Context, rec Recorder, job Job, res Result, stage Stage, err error) Result {
	res.Stage = stage
	var failure *Failure
	switch {
	case errors.Is(err, ErrCanceled):
		res.Outcome = Canceled
	case errors.As(err, &failure):
		res.Outcome = Failed
		res.Reason = failure.Reason
		res.Code, res.Detail = failure.Code, failure.Detail
		res.Permanent = failure.Permanent
		res.KeepContainer = failure.KeepContainer
	default:
		// 결과를 알 수 없다. 전환이 진행 중일 수 있으므로 아무것도 지우지 않는다.
		res.Outcome = Unknown
		res.Err = err
		return res
	}
	if recErr := rec.Finished(ctx, res); recErr != nil {
		return Result{Outcome: Unknown, Stage: stage, Image: res.Image, Containers: res.Containers, Err: recErr}
	}
	// 실패하거나 취소된 배포의 새 컨테이너는 남기지 않는다.
	if !res.KeepContainer {
		for _, name := range res.Containers {
			_ = f.Runtime.Remove(ctx, name, WithStopTimeout(job.StopTimeout))
		}
	}
	return res
}
