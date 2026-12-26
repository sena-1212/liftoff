// Package deploy는 배포 흐름이다: 빌드, 새 컨테이너 실행, 헬스체크 뒤 트래픽 전환, 정리.
// Builder, Runtime, Proxy 구현은 이 패키지를 고치지 않고 바꿀 수 있다.
package deploy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sena-1212/liftoff/internal/gitref"
)

// 앱마다 정할 수 있는 시간의 기본값과 상한.
const (
	// 헬스체크 대기의 기본값(kamal-proxy와 같다).
	DefaultDeployTimeout = 30 * time.Second
	// 종료 신호 뒤 강제로 끝내기까지의 기본값(Docker와 같다).
	DefaultStopTimeout = 10 * time.Second
	// Railway의 헬스체크 기본 대기(300초)와 같다.
	MaxDeployTimeout = 5 * time.Minute
	// AWS ECS Fargate의 stopTimeout 상한과 같다.
	MaxStopTimeout = 2 * time.Minute
)

// Stage는 배포의 단계다.
type Stage string

const (
	StageBuild  Stage = "build"  // 저장소를 받아 이미지를 만든다
	StageStart  Stage = "start"  // 새 컨테이너를 띄운다
	StageSwitch Stage = "switch" // 헬스체크를 통과하면 트래픽을 넘긴다
)

// Failure는 그 단계가 확실히 실패했고 서비스에 영향을 남기지 않았다는 오류다.
// 다른 오류를 돌려주면 흐름은 결과를 알 수 없다고 보고 멈춘다.
type Failure struct {
	Code      ReasonCode
	Detail    *ReasonDetail
	Permanent bool // 같은 이미지로 다시 시도해도 안 되는 실패다.
	Reason    string
	// true면 실패했더라도 새 컨테이너를 지우면 안 된다(JudgeSwitch 참고).
	KeepContainer bool
	Interrupted   bool // 종료나 연결 끊김 같은 중단 때문에 하지 못했다. 다시 하면 될 수 있다.
}

func (f *Failure) Error() string { return f.Reason }

func Failf(format string, args ...any) *Failure {
	return &Failure{Reason: fmt.Sprintf(format, args...)}
}

// ErrCanceled는 작업이 취소돼 더 진행하면 안 된다는 뜻이다.
var ErrCanceled = errors.New("deploy: canceled")

// BuildRequest는 한 커밋의 이미지를 만드는 데 필요한 값이다.
// build 명령의 내용이기도 해서, 옛 서버·에이전트와 DB에 남은 JSON 이름을 바꾸지 않는다.
type BuildRequest struct {
	DeploymentID int64  `json:"DeploymentID"`
	AppID        int64  `json:"AppID"` // 에이전트가 이미지를 앱별로 정리할 때 쓴다
	AppName      string `json:"AppName"`
	RepoURL      string `json:"RepoURL"`
	Branch       string `json:"Branch"`
	CommitSHA    string `json:"CommitSHA"` // 비어 있으면 빌드가 등록 브랜치의 HEAD를 정한다.
	// nil이면 출력을 버린다. 에이전트에게 보내는 명령에는 넣지 않는다.
	Log BuildLog `json:"-"`
	// 저장소 자격 증명으로 소스를 받아야 한다는 표시다. 명령은 DB에 남으므로 자격 증명은 넣지 않는다.
	NeedsSourceCredential bool `json:"NeedsSourceCredential,omitempty"`
	// 소스를 받기 직전에 자격 증명(SourceUser의 암호)을 새로 받는다. 빈 값이면 인증 없이 받는다.
	SourceCredential func(context.Context) (string, error) `json:"-"`
	// 환경 변수가 있는 배포라는 표시다. 값은 명령에 넣지 않는다.
	HasEnv bool `json:"HasEnv,omitempty"`
	// 이미지를 만들기 직전에 환경 변수를 받는다. nil이면 변수가 없다.
	Env func(context.Context) ([]EnvVar, error) `json:"-"`
	// 이 앱의 마지막 자동 빌드가 쓴 언어 버전. 저장소에 버전을 적지 않은 언어는 이 버전으로 빌드한다.
	Packages map[string]string `json:"Packages,omitempty"`
}

// SourceUser는 자격 증명을 쓸 때 git에 주는 사용자 이름이다.
const SourceUser = "x-access-token"

// BuildTiming은 대기를 뺀 실제 실행 구간이다. 종료 시각으로 사용량 주기를 정한다.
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

// BuildResult는 만든 이미지와 빌드에 쓴 커밋이다. 실패해도 정해진 커밋은 돌려줄 수 있다.
type BuildResult struct {
	Timing    *BuildTiming  `json:"timing,omitempty"`
	Code      ReasonCode    `json:"code,omitempty"`
	Detail    *ReasonDetail `json:"detail,omitempty"`
	Image     string        `json:"image"`
	CommitSHA string        `json:"commit_sha,omitempty"`
	// 자동 빌드가 쓴 언어 버전. nil이면 자동 빌드가 아니거나 이 값을 모르는 이전 빌더다.
	Packages map[string]string `json:"packages,omitzero"`
}

// Builder는 저장소의 한 커밋으로 이미지를 만들고 전체 커밋 SHA를 돌려준다.
// 요청의 CommitSHA가 비어 있으면 받는 시점의 refs/heads/<Branch>를 빌드한다.
type Builder interface {
	Build(ctx context.Context, req BuildRequest) (BuildResult, error)
}

// ErrBuildLost는 빌드의 결과가 없고 앞으로도 오지 않는다는 뜻이다. 같은 커밋을 새로 빌드해야 한다.
var ErrBuildLost = errors.New("deploy: the build was lost")

// 서버가 다시 할 수 있는 실패를 알아보는 문구다. 이전 버전의 에이전트와 빌드 스크립트(build.sh)도 같은 문구를 쓰므로 바꾸지 않는다.
const (
	// SourceCredentialUnreachable은 서버에 닿지 못해 자격 증명을 받지 못한 빌드의 실패다.
	SourceCredentialUnreachable = "could not get the repository credential from the server"
	// NotStarted는 중단 때문에 시작하지 못한 명령의 실패가 시작하는 말이다. 뒤에 까닭이 붙는다.
	NotStarted = "not started: "
)

// ExternalBuilder는 서버와 따로 도는 빌더다. 서버가 재시작한 뒤에도 결과를 이어서 기다리거나 중지할 수 있다.
// tracker를 받은 호출은 ctx가 끝나도 빌드를 중지하지 않는다. 결과가 오지 않는 빌드면 ErrBuildLost다.
type ExternalBuilder interface {
	Builder
	BuildTracked(context.Context, BuildRequest, BuildTracker) (BuildResult, error)
	// ResumeBuild는 BuildTracked가 시작한 빌드의 결과를 이어서 기다린다. id는 BuildTracker.Record의 값이다.
	ResumeBuild(ctx context.Context, id string, req BuildRequest, tracker BuildTracker) (BuildResult, error)
	StopBuild(context.Context, string) error
	BuildFinished(context.Context, string) (bool, *BuildTiming, error)
}

// BuildTracker는 외부 빌드의 자리를 잡고, 시작한 ID를 기록한다. 빈 ID는 실행 없이 예약만 해제한다.
// Record가 오류면 그 빌드를 이어받을 수 없으므로 중지해야 한다.
type BuildTracker interface {
	Reserve(context.Context, time.Duration) error
	Record(context.Context, string) error
}

// BuildLogTracker는 빌드 로그도 받는 BuildTracker다. StartLog는 이 시도의 로그를 시작한다.
type BuildLogTracker interface {
	BuildTracker
	StartLog(context.Context) error
}

// ErrBuildIdentity는 증명에 서명한 것이 지금 도는 빌드가 아니라는 뜻이다.
var ErrBuildIdentity = errors.New("not a running build")

// BuildVerifier는 빌드가 보낸 신원 증명을 확인하고 그 빌드의 ID(BuildTracker.Record의 값)를 돌려준다.
// 확인하지 못했으면 ErrBuildIdentity가 아닌 오류다.
type BuildVerifier interface {
	VerifyBuild(ctx context.Context, proof string) (string, error)
}

// ContainerSpec은 띄울 컨테이너다. start 명령의 내용이기도 해서 JSON 이름은 BuildRequest처럼 바꾸지 않는다.
type ContainerSpec struct {
	Port         int    `json:"Port"`
	Name         string `json:"Name"`
	Image        string `json:"Image"`
	AppID        int64  `json:"AppID"`
	AppName      string `json:"AppName"`
	DeploymentID int64  `json:"DeploymentID"`
	// HasEnv는 환경 변수가 있는 배포라는 표시다. 값(Env)은 명령에 넣지 않고 띄우기 직전에 받는다.
	HasEnv bool     `json:"HasEnv,omitempty"`
	Env    []EnvVar `json:"-"`
}

// Runtime은 컨테이너를 띄우고 지운다.
type Runtime interface {
	// 프로세스가 비정상 종료되면 같은 이미지로 다시 시작되어야 한다.
	Start(ctx context.Context, spec ContainerSpec) error
	// 이미 없으면 성공이다.
	Remove(ctx context.Context, name string, opts ...RemoveOption) error
}

// RemoveOptions는 Runtime.Remove의 선택 값이다.
type RemoveOptions struct {
	// 종료 신호 뒤 강제로 끝내기까지의 시간. 0이면 구현의 기본값이다.
	StopTimeout time.Duration
}

type RemoveOption func(*RemoveOptions)

// WithStopTimeout은 종료 대기 시간을 정한다. 0 이하면 구현의 기본값이다.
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

// SwitchRequest는 앱의 트래픽을 새 대상으로 넘기는 요청이다.
type SwitchRequest struct {
	DeploymentID int64
	AppName      string
	Host         string
	// 전환한 뒤의 프록시 대상 전체. 하나씩 교체하는 중에는 이전 컨테이너가 섞인다.
	Containers []string
	// Containers 가운데 이 전환이 새로 넣는 컨테이너.
	Added      []string
	Port       int
	HealthPath string
	// 새 대상의 헬스체크를 기다리는 시간. 0이면 구현의 기본값이다.
	DeployTimeout time.Duration
}

// Proxy는 새 대상이 헬스체크를 통과하면 그 앱의 트래픽을 넘긴다.
type Proxy interface {
	// 전환과 이전 대상의 드레인이 끝난 뒤 돌아온다. 전환하지 않았으면 Failure다.
	Switch(ctx context.Context, req SwitchRequest) error
}

// Job은 배포 기록 하나를 실행하는 데 필요한 값이다.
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
	// 헬스체크 대기. 0이면 에이전트의 설정을 쓴다.
	DeployTimeout time.Duration
	// 종료 대기는 그 컨테이너를 만든 배포가 정한 값이라 둘이 다를 수 있다. 0이면 에이전트의 설정을 쓴다.
	StopTimeout         time.Duration
	PreviousStopTimeout time.Duration
	// 있으면 빌드하지 않고 이 이미지를 쓴다(롤백).
	Image string
	// 이 배포가 띄울 컨테이너의 이름. 하나 이상이어야 한다.
	Containers []string
	// 지금 서비스 중인 컨테이너. 첫 배포면 비어 있다.
	PreviousContainers []string
}

// Outcome은 흐름이 어떻게 끝났는지다.
type Outcome string

const (
	Succeeded Outcome = "succeeded"
	Failed    Outcome = "failed"
	Canceled  Outcome = "canceled"
	// 결과를 알 수 없어 멈췄다. 아무것도 정리하지 않으며, 호출한 쪽이 실제 상태를 확인해 확정한다.
	Unknown Outcome = "unknown"
)

// Result는 흐름의 결과다.
type Result struct {
	Code      ReasonCode
	Detail    *ReasonDetail
	Permanent bool
	Outcome   Outcome
	Stage     Stage // 실패했거나 결과를 알 수 없는 단계
	Reason    string
	Image     string
	CommitSHA string // 빌드가 정한 커밋
	// 실행을 시도한 새 컨테이너. 띄우기 전이면 비어 있다.
	Containers []string
	// true면 실패했지만 새 컨테이너를 남겨 두었다.
	KeepContainer bool
	Err           error // Unknown일 때의 원인
}

// Recorder는 흐름의 진행과 결과를 남긴다.
type Recorder interface {
	// 단계가 끝날 때마다 불린다. ErrCanceled를 돌려주면 흐름은 취소로 끝난다.
	StageCompleted(ctx context.Context, stage Stage, result Result) error
	// 결과가 정해지면 컨테이너를 정리하기 전에 불린다. 오류를 돌려주면 흐름은 정리하지 않고 끝난다.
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

// Run은 job을 실행하고 결과를 돌려준다. 돌려주기 전에 rec에도 남긴다.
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
	// 새것과 이전 것을 모두 띄워 두지 않도록 하나씩 교체한다.
	previous := slices.DeleteFunc(slices.Clone(job.PreviousContainers), func(name string) bool {
		return slices.Contains(job.Containers, name)
	})
	last := len(job.Containers) - 1
	for i, container := range job.Containers {
		// 첫 전환 뒤에는 새것과 이전 것이 함께 서비스 중이라, 멈추면 결과를 알 수 없는 것으로 끝낸다.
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
		// 실행이 실패했어도 컨테이너가 만들어졌을 수 있어 정리 대상에 넣는다.
		res.Containers = append(res.Containers, container)
		if err != nil {
			return stop(StageStart, err)
		}
		if err := rec.StageCompleted(ctx, StageStart, res); err != nil {
			return stop(StageStart, err)
		}

		// 이번에 빠지는 것은 같은 자리의 이전 컨테이너 하나다. 남는 것은 마지막 전환에서 모두 뺀다.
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
	// 지우지 못해도 배포는 성공이다. 남은 컨테이너는 점검이 정리한다.
	for _, name := range previous[min(last, len(previous)):] {
		_ = f.Runtime.Remove(ctx, name, WithStopTimeout(job.PreviousStopTimeout))
	}
	return res
}

// stop은 오류로 끝난 단계의 결과를 정해 기록하고 새 컨테이너를 정리한다.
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
		// 전환이 진행 중일 수 있어 아무것도 지우지 않는다.
		res.Outcome = Unknown
		res.Err = err
		return res
	}
	if recErr := rec.Finished(ctx, res); recErr != nil {
		return Result{Outcome: Unknown, Stage: stage, Image: res.Image, Containers: res.Containers, Err: recErr}
	}
	if !res.KeepContainer {
		for _, name := range res.Containers {
			_ = f.Runtime.Remove(ctx, name, WithStopTimeout(job.StopTimeout))
		}
	}
	return res
}
