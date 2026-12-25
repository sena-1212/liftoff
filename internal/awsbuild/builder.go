package awsbuild

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/smithy-go"
	"github.com/sena-1212/liftoff/internal/autobuild"
	"github.com/sena-1212/liftoff/internal/buildscript"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/gitref"
	"github.com/sena-1212/liftoff/internal/logship"
)

// 공통 빌드 스크립트(internal/buildscript)가 부르는 AWS 부분.
var (
	//go:embed identity_adapter.sh
	identityAdapter string
	//go:embed start_adapter.sh
	startAdapter string
	//go:embed build_adapter.sh
	buildAdapter string
)

// 단계별 명령. 빌드 절차는 처리기 이미지에서 꺼내 실행하고 요청에는 싣지 않는다.
var phases = map[string]any{
	"pre_build":  map[string]any{"commands": []string{buildscript.Prepare(identityAdapter + startAdapter)}},
	"build":      map[string]any{"commands": []string{buildscript.Build(identityAdapter + buildAdapter)}},
	"post_build": map[string]any{"commands": []string{buildscript.Finish()}},
}

const (
	pollInterval = 5 * time.Second
	pollDeadline = 10 * time.Minute
	// CodeBuild 한도로 시작하지 못하는 동안 경고를 남기는 간격.
	limitWarnInterval = 10 * time.Minute
	// 첫 요청이 도착한 시각을 모르므로 토큰 유효 기간(5분)보다 먼저 보낸다.
	startDeadline = 5*time.Minute - 5*time.Second
)

var _ deploy.Builder = (*Builder)(nil)

func (b *Builder) Build(ctx context.Context, req deploy.BuildRequest) (result deploy.BuildResult, err error) {
	return b.BuildTracked(ctx, req, nil)
}

func (b *Builder) BuildTracked(ctx context.Context, req deploy.BuildRequest, tracker deploy.BuildTracker) (deploy.BuildResult, error) {
	return b.run(ctx, "", req, tracker)
}

func (b *Builder) ResumeBuild(ctx context.Context, id string, req deploy.BuildRequest, tracker deploy.BuildTracker) (deploy.BuildResult, error) {
	return b.run(ctx, id, req, tracker)
}

// run은 빌드 id의 결과를 기다린다. id가 비면 먼저 시작한다.
func (b *Builder) run(ctx context.Context, id string, req deploy.BuildRequest, tracker deploy.BuildTracker) (result deploy.BuildResult, err error) {
	defer func() {
		if ctx.Err() != nil {
			result.Image = ""
			err = fmt.Errorf("CodeBuild interrupted: %w", ctx.Err())
		}
	}()

	repo, err := b.registry.repository(req.AppID, req.AppName)
	if err != nil {
		return result, b.failure(ctx, req, "invalid ECR repository", err)
	}
	// 원격 빌드는 호스트의 경로를 열 수 없다.
	if !strings.HasPrefix(req.RepoURL, "https://") && !strings.HasPrefix(req.RepoURL, "http://") {
		return result, deploy.Failf("CodeBuild requires an HTTP or HTTPS repository URL")
	}
	if req.CommitSHA != "" && !gitref.IsCommitSHA(req.CommitSHA) {
		return result, deploy.Failf("invalid commit SHA")
	}
	image := b.registry.host + "/" + repo
	if id == "" {
		// 예약이 먼저 끝나지 않게 예약 시간도 저장소 준비 한도에 넣는다.
		prepare, cancel := context.WithTimeout(ctx, callTimeout)
		if tracker != nil {
			if err := tracker.Reserve(prepare, callTimeout); err != nil {
				cancel()
				return result, err
			}
		}
		err = b.ensureRepository(prepare, repo)
		cancel()
		if err != nil {
			return result, b.failure(ctx, req, "could not prepare ECR repository", err)
		}
		// 대기열에서 만료돼 다시 시작해도 같은 시도이므로 로그는 한 번만 시작한다.
		b.startLog(ctx, req, tracker)
	} else {
		b.log.Info("waiting for the CodeBuild build started earlier", "deployment_id", req.DeploymentID, "build_id", id)
	}
	for ctx.Err() == nil {
		tag := ""
		if id == "" {
			var input *codebuild.StartBuildInput
			if input, tag, err = b.startInput(req, image); err != nil {
				return result, b.failure(ctx, req, "could not prepare CodeBuild request", err)
			}
			if id, err = b.start(ctx, input, req.DeploymentID, tracker); err != nil {
				return result, b.failure(ctx, req, "could not start CodeBuild", err)
			}
			if tracker != nil {
				if err := tracker.Record(ctx, id); err != nil {
					b.stop(ctx, id)
					return result, fmt.Errorf("could not record external build: %w", err)
				}
			}
			b.log.Info("CodeBuild started", "deployment_id", req.DeploymentID, "build_id", id)
		}
		build, err := b.wait(ctx, id, tracker != nil)
		if err != nil {
			return result, b.failure(ctx, req, "could not read CodeBuild status for 10 minutes", err)
		}
		if queueExpired(build) {
			if tracker != nil {
				if err := tracker.Record(ctx, ""); err != nil {
					return result, err
				}
			}
			b.log.Info("CodeBuild queue timed out; starting again", "deployment_id", req.DeploymentID, "build_id", id)
			id = ""
			continue
		}
		if tag == "" {
			if tag = imageTag(build, image); tag == "" {
				return result, fmt.Errorf("%w: CodeBuild %s has no image name", deploy.ErrBuildLost, id)
			}
		}
		if build.BuildStatus == cb.StatusTypeStopped {
			if !stoppedAfterBuild(build) || exported(build, "LIFTOFF_RESULT") == "" {
				return result, fmt.Errorf("%w: CodeBuild %s was stopped", deploy.ErrBuildLost, id)
			}
			build.BuildStatus = cb.StatusTypeSucceeded
		}
		result, err = b.readResult(build, req)
		result.Timing = buildTiming(build, err)
		if err != nil {
			return result, err
		}
		digest, err := b.imageDigest(ctx, repo, tag)
		if err != nil {
			result.Timing.Waived = true
			return result, b.failure(ctx, req, "could not read ECR image digest", err)
		}
		result.Image = image + "@" + digest
		return result, nil
	}
	return result, ctx.Err()
}

// startLog는 빌드 로그를 시작해, 빌드가 토큰을 받지 못해도 화면에 로그를 받지 못했다고 보이게 한다. 실패하면 경고만 남긴다.
func (b *Builder) startLog(ctx context.Context, req deploy.BuildRequest, tracker deploy.BuildTracker) {
	logs, ok := tracker.(deploy.BuildLogTracker)
	if b.logURL == "" || !ok {
		return
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := logs.StartLog(call); err != nil {
		b.log.Warn("could not start the build log", "deployment_id", req.DeploymentID, "error", err)
	}
}

// imageTag는 startInput이 빌드에 준 이미지 태그를 읽는다. 다른 저장소의 이미지면 빈 값이다.
func imageTag(build cb.Build, image string) string {
	if build.Environment == nil {
		return ""
	}
	for _, v := range build.Environment.EnvironmentVariables {
		if tag, ok := strings.CutPrefix(aws.ToString(v.Value), image+":"); ok && aws.ToString(v.Name) == "LIFTOFF_IMAGE" {
			return tag
		}
	}
	return ""
}

func exported(build cb.Build, name string) string {
	for _, v := range build.ExportedEnvironmentVariables {
		if aws.ToString(v.Name) == name {
			return aws.ToString(v.Value)
		}
	}
	return ""
}

// trackError는 빌드가 아니라 서버의 기록에서 난 오류다. 빌드의 실패로 확정하지 않는다.
type trackError struct{ error }

func (e trackError) Unwrap() error { return e.error }

func (b *Builder) failure(ctx context.Context, req deploy.BuildRequest, reason string, err error) error {
	var track trackError
	if ctx.Err() != nil || errors.Is(err, deploy.ErrBuildLost) || errors.As(err, &track) {
		return err // 취소로 멈췄거나 결과를 잃은 것은 실패가 아니다.
	}
	b.log.Warn(reason, "deployment_id", req.DeploymentID, "error", err)
	return deploy.Failf("%s", reason)
}

// startInput은 StartBuild 요청을 만든다.
// 빌드의 환경 변수는 콘솔에 보이므로 비밀값과 앱의 환경 변수를 넣지 않는다. 빌드가 신원을 증명하고 받는다(VerifyBuild).
func (b *Builder) startInput(req deploy.BuildRequest, image string) (*codebuild.StartBuildInput, string, error) {
	if req.HasEnv && b.logURL == "" {
		return nil, "", errors.New("the build needs LIFTOFF_PUBLIC_URL to receive the environment variables")
	}
	exported := []string{"LIFTOFF_COMMIT", "LIFTOFF_FAILURE", "LIFTOFF_FAILURE_CODE", "LIFTOFF_RESULT",
		"LIFTOFF_FAILURE_CLASSIFIED", "LIFTOFF_LOG_HELPER_FAILURE", "LIFTOFF_PACKAGES"}
	spec, err := json.Marshal(map[string]any{
		"version": 0.2,
		"env":     map[string]any{"shell": "bash", "exported-variables": exported},
		"phases":  phases,
	})
	if err != nil {
		return nil, "", err
	}
	var random [16]byte
	rand.Read(random[:])
	token := hex.EncodeToString(random[:])
	tag := fmt.Sprintf("%d-%s", req.DeploymentID, token[:8])
	env := []cb.EnvironmentVariable{
		plainEnv("LIFTOFF_REPO_URL", req.RepoURL),
		plainEnv("LIFTOFF_BRANCH", req.Branch),
		plainEnv("LIFTOFF_REQUEST_COMMIT", req.CommitSHA),
		plainEnv("LIFTOFF_IMAGE", image+":"+tag),
		plainEnv("LIFTOFF_REGISTRY_HOST", b.registry.host),
		plainEnv("LIFTOFF_APP_NAME", req.AppName),
		plainEnv("LIFTOFF_APP_ID", strconv.FormatInt(req.AppID, 10)),
		plainEnv("LIFTOFF_DEPLOYMENT_ID", strconv.FormatInt(req.DeploymentID, 10)),
		plainEnv("LIFTOFF_BUILD_SECONDS", strconv.FormatFloat(b.timeout.Seconds(), 'f', -1, 64)+"s"),
		plainEnv("LIFTOFF_BUILD_DURATION", b.timeout.String()),
		plainEnv("LIFTOFF_LOG_HELPER_IMAGE", b.helperImage),
	}
	if b.logURL != "" {
		env = append(env, plainEnv("LIFTOFF_LOG_URL", b.logURL))
	}
	if req.NeedsSourceCredential && b.logURL != "" {
		env = append(env, plainEnv("LIFTOFF_SOURCE_URL", b.logURL+"/source-credential"))
	}
	if req.HasEnv {
		env = append(env, plainEnv("LIFTOFF_ENV_URL", b.logURL+"/env"))
	}
	if len(req.Packages) > 0 {
		packages, err := json.Marshal(req.Packages)
		if err != nil {
			return nil, "", err
		}
		env = append(env, plainEnv("LIFTOFF_PREVIOUS_PACKAGES", string(packages)))
	}
	return &codebuild.StartBuildInput{
		ProjectName: aws.String(b.project), SourceTypeOverride: cb.SourceTypeNoSource,
		BuildspecOverride: aws.String(string(spec)), EnvironmentVariablesOverride: env,
		IdempotencyToken: aws.String(token), QueuedTimeoutInMinutesOverride: aws.Int32(480),
		TimeoutInMinutesOverride: aws.Int32(int32(math.Ceil(float64(b.timeout+buildAllowance) / float64(time.Minute)))), // #nosec G115 -- New에서 CodeBuild 상한을 검사한다.
	}, tag, nil
}

func plainEnv(name, value string) cb.EnvironmentVariable {
	return cb.EnvironmentVariable{Name: aws.String(name), Value: aws.String(value), Type: cb.EnvironmentVariableTypePlaintext}
}

func (b *Builder) start(ctx context.Context, input *codebuild.StartBuildInput, deploymentID int64, tracker deploy.BuildTracker) (string, error) {
	delay := time.Second
	var warned time.Time
	for ctx.Err() == nil {
		if tracker != nil {
			// StartBuild의 대기·실행 한도와 재시도 시간을 합친다.
			// https://docs.aws.amazon.com/codebuild/latest/APIReference/API_StartBuild.html
			within := startDeadline + (time.Duration(aws.ToInt32(input.QueuedTimeoutInMinutesOverride))+time.Duration(aws.ToInt32(input.TimeoutInMinutesOverride)))*time.Minute
			if err := tracker.Reserve(ctx, within); err != nil {
				return "", trackError{err}
			}
		}
		id, limited, err := b.startAttempt(ctx, input, deploymentID, tracker)
		if !limited {
			return id, err
		}
		if tracker != nil {
			if err := tracker.Record(ctx, ""); err != nil {
				return "", trackError{err}
			}
		}
		// 한도가 풀리지 않으면 배포가 끝없이 기다리므로 이유를 남긴다.
		if time.Since(warned) >= limitWarnInterval {
			b.log.Warn("CodeBuild limit reached; waiting to start", "deployment_id", deploymentID, "error", err)
			warned = time.Now()
		}
		if err := pause(ctx, delay); err != nil {
			return "", err
		}
		delay = min(2*delay, 30*time.Second)
	}
	return "", ctx.Err()
}

func (b *Builder) startAttempt(ctx context.Context, input *codebuild.StartBuildInput, deploymentID int64, tracker deploy.BuildTracker) (string, bool, error) {
	resolve, cancel := context.WithTimeout(context.WithoutCancel(ctx), startDeadline)
	defer cancel()
	var ambiguous bool
	delay := time.Second
	for {
		call, done := context.WithTimeout(resolve, callTimeout)
		// SDK가 첫 실패를 숨기면 거절과 응답 유실을 구별할 수 없다.
		out, err := b.builds.StartBuild(call, input, func(o *codebuild.Options) { o.Retryer = aws.NopRetryer{} })
		done()
		if err == nil && out != nil && out.Build != nil && aws.ToString(out.Build.Id) != "" {
			id := *out.Build.Id
			if ambiguous {
				b.log.Info("CodeBuild start recovered", "deployment_id", deploymentID, "build_id", id)
			}
			return id, false, nil
		}
		if err == nil {
			err = errors.New("StartBuild returned no build ID")
		}
		if !ambiguous {
			var apiErr smithy.APIError
			if errors.As(err, &apiErr) {
				code := apiErr.ErrorCode()
				_, throttle := retry.DefaultThrottleErrorCodes[code]
				if throttle || code == "AccountLimitExceededException" {
					return "", true, err
				}
				if apiErr.ErrorFault() == smithy.FaultClient && code != "RequestTimeout" && code != "RequestTimeoutException" {
					if tracker != nil {
						if recordErr := tracker.Record(ctx, ""); recordErr != nil {
							return "", false, trackError{recordErr}
						}
					}
					return "", false, err
				}
			}
		}
		// 뒤늦은 한도 응답은 앞선 요청이 수락됐는지 알려 주지 않는다.
		ambiguous = true
		b.log.Warn("CodeBuild start response unavailable", "deployment_id", deploymentID, "error", err)
		if waitErr := pause(resolve, delay); waitErr != nil {
			return "", false, err
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (b *Builder) stop(ctx context.Context, id string) {
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer cancel()
	if _, err := b.builds.StopBuild(call, &codebuild.StopBuildInput{Id: aws.String(id)}); err != nil {
		b.log.Warn("could not stop CodeBuild", "build_id", id, "error", err)
	}
}

// wait는 빌드가 끝나기를 기다린다. pollDeadline 동안 조회가 실패하면 그 오류를, 빌드가 없다고 답하면 ErrBuildLost를 돌려준다.
// keep이면 다른 서버가 이어받았을 수 있으므로 어떤 경우에도 빌드를 중지하지 않는다.
func (b *Builder) wait(ctx context.Context, id string, keep bool) (cb.Build, error) {
	interrupted := func(err error) (cb.Build, error) {
		if !keep {
			b.stop(ctx, id)
		}
		return cb.Build{}, err
	}
	var missingSince time.Time
	deadline := time.Now().Add(pollDeadline)
	for {
		if err := pause(ctx, min(pollInterval, time.Until(deadline))); err != nil {
			return interrupted(err)
		}
		call, cancel := context.WithDeadline(ctx, minTime(deadline, time.Now().Add(callTimeout)))
		out, err := b.builds.BatchGetBuilds(call, &codebuild.BatchGetBuildsInput{Ids: []string{id}})
		cancel()
		if ctx.Err() != nil {
			return interrupted(ctx.Err())
		}
		if err == nil && out != nil && len(out.Builds) == 1 && aws.ToString(out.Builds[0].Id) == id {
			build := out.Builds[0]
			if build.BuildComplete {
				return build, nil
			}
			deadline, missingSince = time.Now().Add(pollDeadline), time.Time{}
		} else if err == nil && out != nil && slices.Contains(out.BuildsNotFound, id) {
			if missingSince.IsZero() {
				missingSince = time.Now()
				b.log.Warn("CodeBuild does not know the build", "build_id", id)
			}
			if time.Since(missingSince) >= pollDeadline {
				return cb.Build{}, fmt.Errorf("%w: CodeBuild does not know %s", deploy.ErrBuildLost, id)
			}
			deadline = time.Now().Add(pollDeadline)
		} else {
			if err == nil {
				err = errors.New("BatchGetBuilds returned no matching build")
			}
			b.log.Warn("could not poll CodeBuild", "build_id", id, "error", err)
			if !time.Now().Before(deadline) {
				return interrupted(err)
			}
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func pause(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

// queueExpired는 시작하지 못하고 대기열에서 만료됐는지다. CodeBuild는 전체 상태를 FAILED로 알린다.
func queueExpired(build cb.Build) bool {
	return slices.ContainsFunc(build.Phases, func(p cb.BuildPhase) bool {
		return p.PhaseType == cb.BuildPhaseTypeQueued && p.PhaseStatus == cb.StatusTypeTimedOut
	})
}

func (b *Builder) readResult(build cb.Build, req deploy.BuildRequest) (deploy.BuildResult, error) {
	values := map[string]string{}
	for _, v := range build.ExportedEnvironmentVariables {
		values[aws.ToString(v.Name)] = aws.ToString(v.Value)
	}
	if reason := values["LIFTOFF_LOG_HELPER_FAILURE"]; reason != "" {
		b.warnLogHelper(build, req.DeploymentID, reason)
	}
	var result deploy.BuildResult
	if sha := values["LIFTOFF_COMMIT"]; gitref.IsCommitSHA(sha) {
		result.CommitSHA = sha
	}
	if build.BuildStatus == cb.StatusTypeSucceeded {
		switch values["LIFTOFF_RESULT"] {
		case "succeeded":
			if result.CommitSHA != "" && (req.CommitSHA == "" || result.CommitSHA == req.CommitSHA) {
				var packages map[string]string
				if raw := values["LIFTOFF_PACKAGES"]; raw != "" && json.Unmarshal([]byte(raw), &packages) == nil && packages != nil {
					result.Packages = autobuild.Languages(packages)
				}
				return result, nil
			}
		case "failed":
			if reason, err := base64.StdEncoding.DecodeString(values["LIFTOFF_FAILURE"]); err == nil && len(reason) > 0 && len(reason) <= 2200 {
				var secrets deploy.Secrets
				secrets.AddRegistry(b.registry.host, b.registry.account)
				b.log.Warn("CodeBuild script failed", "deployment_id", req.DeploymentID)
				code := deploy.ReasonCode(values["LIFTOFF_FAILURE_CODE"])
				if code == "" && string(reason) == deploy.SourceCredentialUnreachable {
					return result, fmt.Errorf("%w: %s", deploy.ErrBuildLost, reason)
				}
				if code == deploy.BuildFailed {
					if values["LIFTOFF_FAILURE_CLASSIFIED"] != "1" {
						return result, secrets.BuildError(strings.TrimPrefix(string(reason), dockerBuildFailed+": "))
					}
					// 처리기가 원문으로 정한 코드를 그대로 쓴다. 가린 요약으로 다시 분류하면 결과가 바뀔 수 있다.
					output := ""
					if rest, ok := strings.CutPrefix(string(reason), dockerBuildFailed+": "); ok {
						output = secrets.Redact(rest)
					}
					f := deploy.Failf("%s", dockerBuildFailed)
					if output != "" {
						f = deploy.Failf("%s: %s", dockerBuildFailed, output)
					}
					f.Code, f.Detail = code, &deploy.ReasonDetail{Output: output}
					return result, f
				}
				f := deploy.Failf("%s", secrets.Redact(string(reason)))
				switch code {
				case deploy.BuildTimeout:
					f.Code, f.Detail = code, &deploy.ReasonDetail{TimeoutSeconds: int(b.timeout.Seconds())}
				case deploy.BranchMissing, deploy.DockerfileMissing, deploy.BuildMethodMissing, deploy.StartCommandMissing,
					deploy.AccessLost, deploy.GitHubUnavailable, deploy.Liftoff:
					f.Code = code
				}
				return result, f
			}
		}
	}
	b.log.Warn("CodeBuild did not return a build result", "deployment_id", req.DeploymentID, "build_id", aws.ToString(build.Id))
	phase, status := aws.ToString(build.CurrentPhase), build.BuildStatus
	for i := len(build.Phases) - 1; i >= 0; i-- {
		p := build.Phases[i]
		switch p.PhaseStatus {
		case cb.StatusTypeFailed, cb.StatusTypeFault, cb.StatusTypeTimedOut, cb.StatusTypeStopped:
			phase = string(p.PhaseType)
		default:
			continue
		}
		break
	}
	if !slices.Contains(cb.BuildPhaseType("").Values(), cb.BuildPhaseType(phase)) {
		phase = "UNKNOWN"
	}
	if !slices.Contains(cb.StatusType("").Values(), status) {
		status = "UNKNOWN"
	}
	return result, deploy.Failf("CodeBuild %s: %s", phase, status)
}

// warnLogHelper는 처리기를 쓰지 못해 실패했거나 로그가 서버에 다 가지 못한 빌드를 경고로 남긴다.
// 처리기를 쓰지 못한 실패는 면제되므로 운영자가 봐야 한다.
func (b *Builder) warnLogHelper(build cb.Build, deploymentID int64, reason string) {
	if deploymentID == 0 && build.Environment != nil {
		for _, v := range build.Environment.EnvironmentVariables {
			if aws.ToString(v.Name) == "LIFTOFF_DEPLOYMENT_ID" {
				deploymentID, _ = strconv.ParseInt(aws.ToString(v.Value), 10, 64)
			}
		}
	}
	if slices.Contains(logship.CutReasons, reason) {
		b.log.Warn("build log incomplete", "deployment_id", deploymentID, "build_id", aws.ToString(build.Id), "reason", reason)
		return
	}
	if !slices.Contains([]string{"fetch_failed", "fetch_timeout", "prepare_failed", "not_prepared", "run_failed"}, reason) {
		reason = "unknown"
	}
	b.log.Warn("build helper failed", "deployment_id", deploymentID, "build_id", aws.ToString(build.Id), "reason", reason)
}

func (b *Builder) StopBuild(ctx context.Context, id string) error {
	_, err := b.builds.StopBuild(ctx, &codebuild.StopBuildInput{Id: aws.String(id)})
	return err
}

func (b *Builder) BuildFinished(ctx context.Context, id string) (bool, *deploy.BuildTiming, error) {
	out, err := b.builds.BatchGetBuilds(ctx, &codebuild.BatchGetBuildsInput{Ids: []string{id}})
	if err != nil {
		return false, nil, err
	}
	if out != nil && slices.Contains(out.BuildsNotFound, id) {
		return true, nil, nil
	}
	if out == nil || len(out.Builds) != 1 || aws.ToString(out.Builds[0].Id) != id {
		return false, nil, errors.New("BatchGetBuilds returned no matching build")
	}
	build := out.Builds[0]
	if !build.BuildComplete {
		return false, nil, nil
	}
	var failure error
	switch {
	case build.BuildStatus != cb.StatusTypeStopped:
		_, failure = b.readResult(build, deploy.BuildRequest{})
	case stoppedAfterBuild(build):
		// post_build에서 멈춘 빌드는 build 단계의 결과로 판정한다. 결과를 모르면 사용자 실패로 보지 않는다.
		build.BuildStatus = cb.StatusTypeSucceeded
		_, failure = b.readResult(build, deploy.BuildRequest{})
	}
	return true, buildTiming(build, failure), nil
}

func stoppedAfterBuild(build cb.Build) bool {
	return slices.ContainsFunc(build.Phases, func(p cb.BuildPhase) bool {
		return p.PhaseType == cb.BuildPhaseTypeBuild && p.PhaseStatus == cb.StatusTypeSucceeded
	})
}

// buildTiming은 빌드 사용량 구간이다. pre_build가 끝난 때부터 build 단계가 끝난 때까지다.
// pre_build의 끝을 모르면 시작에서 QUEUED 시간을 뺀다.
func buildTiming(build cb.Build, err error) *deploy.BuildTiming {
	t := &deploy.BuildTiming{StartedAt: aws.ToTime(build.StartTime), FinishedAt: aws.ToTime(build.EndTime)}
	var failure *deploy.Failure
	t.Waived = err != nil && (!errors.As(err, &failure) || failure.Code.WaivesBuild())
	if end := phaseEnd(build, cb.BuildPhaseTypeBuild); end != nil && !t.FinishedAt.IsZero() && !end.After(t.FinishedAt) &&
		!end.Before(t.StartedAt) {
		t.FinishedAt = *end
	}
	if start := phaseEnd(build, cb.BuildPhaseTypePreBuild); start != nil && !t.StartedAt.IsZero() && !start.Before(t.StartedAt) &&
		!start.After(t.FinishedAt) {
		t.StartedAt = *start
		return t
	}
	for _, p := range build.Phases {
		if p.PhaseType != cb.BuildPhaseTypeQueued {
			continue
		}
		if p.StartTime != nil && p.EndTime != nil {
			if t.StartedAt.IsZero() || p.EndTime.Before(*p.StartTime) {
				t.Waived = true
				continue
			}
			start := *p.StartTime
			if t.StartedAt.After(start) {
				start = t.StartedAt
			}
			if p.EndTime.After(start) {
				t.StartedAt = t.StartedAt.Add(p.EndTime.Sub(start))
			}
		} else if p.DurationInSeconds != nil && !t.StartedAt.IsZero() {
			t.StartedAt = t.StartedAt.Add(time.Duration(*p.DurationInSeconds) * time.Second)
		} else {
			t.Waived = true
		}
	}
	return t
}

// phaseEnd는 단계가 끝난 시각이다. 모르면 nil이다.
func phaseEnd(build cb.Build, phase cb.BuildPhaseType) *time.Time {
	for _, p := range build.Phases {
		if p.PhaseType == phase {
			return p.EndTime
		}
	}
	return nil
}

const dockerBuildFailed = "docker build failed"
