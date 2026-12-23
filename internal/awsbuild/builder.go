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
	"github.com/sena-1212/liftoff/internal/buildscript"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/gitref"
	"github.com/sena-1212/liftoff/internal/logship"
)

// startAdapter·buildAdapter는 공통 빌드 스크립트(internal/buildscript)가 부르는 AWS 부분이다.
var (
	//go:embed start_adapter.sh
	startAdapter string
	//go:embed build_adapter.sh
	buildAdapter string
)

// startScript·buildScript·finishScript는 pre_build·build·post_build 단계의 명령이다. 로그를 끈 빌드는 build만 쓴다.
var (
	startScript  = buildscript.StartLogs(startAdapter)
	buildScript  = buildscript.Build(buildAdapter)
	finishScript = buildscript.FinishLogs()
)

const (
	pollInterval = 5 * time.Second
	pollDeadline = 10 * time.Minute
	// limitWarnInterval은 CodeBuild 한도로 시작하지 못하는 동안 경고를 남기는 간격이다.
	limitWarnInterval = 10 * time.Minute
	// 첫 요청이 도착한 시각을 모르므로 토큰 유효 기간(5분)보다 먼저 보낸다.
	startDeadline = 5*time.Minute - 5*time.Second
)

var _ deploy.Builder = (*Builder)(nil)

func (b *Builder) Build(ctx context.Context, req deploy.BuildRequest) (result deploy.BuildResult, err error) {
	return b.BuildTracked(ctx, req, nil)
}

func (b *Builder) BuildTracked(ctx context.Context, req deploy.BuildRequest, tracker deploy.BuildTracker) (result deploy.BuildResult, err error) {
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
	// 로컬 저장소는 에이전트 개발용이다. 원격 빌드가 호스트의 경로를 열 수 없다.
	if !strings.HasPrefix(req.RepoURL, "https://") && !strings.HasPrefix(req.RepoURL, "http://") {
		return result, deploy.Failf("CodeBuild requires an HTTP or HTTPS repository URL")
	}
	if req.CommitSHA != "" && !gitref.IsCommitSHA(req.CommitSHA) {
		return result, deploy.Failf("invalid commit SHA")
	}
	// 예약에 걸린 시간도 저장소 준비 한도에 넣어 예약이 먼저 끝나지 않게 한다.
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
	image := b.registry.host + "/" + repo
	// 대기열에서 만료돼 다시 시작해도 같은 시도이므로 토큰과 로그 번호를 그대로 쓴다.
	logToken := b.logToken(ctx, req, tracker)
	for ctx.Err() == nil {
		input, tag, err := b.startInput(req, image, logToken)
		if err != nil {
			return result, b.failure(ctx, req, "could not prepare CodeBuild request", err)
		}
		id, err := b.start(ctx, input, req.DeploymentID, tracker)
		if err != nil {
			return result, b.failure(ctx, req, "could not start CodeBuild", err)
		}
		if tracker != nil {
			if err := tracker.Record(ctx, id); err != nil {
				b.stop(ctx, id)
				return result, errors.New("could not record external build")
			}
		}
		b.log.Info("CodeBuild started", "deployment_id", req.DeploymentID, "build_id", id)
		build, err := b.wait(ctx, id)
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
			continue
		}
		result, err = b.readResultFor(build, req, logToken)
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

// logToken은 빌드 로그를 보낼 토큰을 받는다. 로그를 끄거나(공개 주소 없음) 처리기 이미지가 없거나 토큰을 받지 못하면 ""다.
// 공개 주소가 있으면 토큰이 없어도 로그를 켠 빌드로 시작해 가리기 전 출력을 남기지 않는다(startInput).
func (b *Builder) logToken(ctx context.Context, req deploy.BuildRequest, tracker deploy.BuildTracker) string {
	logs, ok := tracker.(deploy.BuildLogTracker)
	if b.logURL == "" || b.helper.Image == "" || !ok {
		return ""
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	token, err := logs.LogToken(call)
	if err != nil {
		b.log.Warn("building without logs; could not start the build log", "deployment_id", req.DeploymentID, "error", err)
		return ""
	}
	return token
}

func (b *Builder) failure(ctx context.Context, req deploy.BuildRequest, reason string, err error) error {
	if ctx.Err() != nil {
		return err // 취소로 멈춘 것은 실패가 아니다.
	}
	b.log.Warn(reason, "deployment_id", req.DeploymentID, "error", err)
	return deploy.Failf("%s", reason)
}

// startInput은 StartBuild 요청을 만든다. 로그를 끈 빌드(공개 주소 없음)는 build 단계만 있는 기존 요청이다. 로그를 켠 빌드는
// 로그 주소와 처리기 이미지를 넘기고, 처리기를 받아 전송 프로세스를 띄우는 pre_build와 로그를 마저 보내는 post_build를
// 더한다(둘 다 빌드 사용량 구간 밖이다, buildTiming). 로그 토큰은 환경 변수라 BatchGetBuilds와 콘솔에 보이므로,
// 이 시도의 로그에 덧붙이는 데만 쓸 수 있고 배포가 끝난 뒤 곧 만료된다. 저장소 자격 증명은 받을 주소만 넘기고, 빌드가 자기
// 역할로 신원을 증명해 받는다(VerifyBuild). 주소가 없으면 인증 없이 받으므로 공개 저장소만 빌드된다.
func (b *Builder) startInput(req deploy.BuildRequest, image, logToken string) (*codebuild.StartBuildInput, string, error) {
	exported := []string{"LIFTOFF_COMMIT", "LIFTOFF_FAILURE", "LIFTOFF_FAILURE_CODE", "LIFTOFF_RESULT"}
	phases := map[string]any{"build": map[string]any{"commands": []string{buildScript}}}
	if b.logURL != "" {
		exported = append(exported, "LIFTOFF_FAILURE_CLASSIFIED", "LIFTOFF_LOG_HELPER_FAILURE")
		phases["pre_build"] = map[string]any{"commands": []string{startScript}}
		phases["post_build"] = map[string]any{"commands": []string{finishScript}}
	}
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
	}
	if b.logURL != "" {
		env = append(env, plainEnv("LIFTOFF_LOG_URL", b.logURL))
		if b.helper.Image != "" {
			env = append(env, plainEnv("LIFTOFF_LOG_HELPER_IMAGE", b.helper.Image), plainEnv("LIFTOFF_LOG_HELPER_SHA256", b.helper.SHA256))
		}
		if logToken != "" {
			env = append(env, plainEnv("LIFTOFF_LOG_TOKEN", logToken))
		}
	}
	if req.NeedsSourceCredential && b.logURL != "" {
		env = append(env, plainEnv("LIFTOFF_SOURCE_URL", b.logURL+"/source-credential"))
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
			// AWS StartBuild의 대기·실행 한도와 응답 유실 재시도 시간을 합친다.
			// https://docs.aws.amazon.com/codebuild/latest/APIReference/API_StartBuild.html
			within := startDeadline + (time.Duration(aws.ToInt32(input.QueuedTimeoutInMinutesOverride))+time.Duration(aws.ToInt32(input.TimeoutInMinutesOverride)))*time.Minute
			if err := tracker.Reserve(ctx, within); err != nil {
				return "", err
			}
		}
		id, limited, err := b.startAttempt(ctx, input, deploymentID, tracker)
		if !limited {
			return id, err
		}
		if tracker != nil {
			if err := tracker.Record(ctx, ""); err != nil {
				return "", err
			}
		}
		// 한도가 풀리지 않으면 배포가 끝없이 기다리므로 이유를 로그에 남긴다.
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
							return "", false, recordErr
						}
					}
					return "", false, err
				}
			}
		}
		// 뒤늦은 한도 응답은 앞선 요청의 수락 여부를 알려주지 않는다.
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

func (b *Builder) wait(ctx context.Context, id string) (cb.Build, error) {
	deadline := time.Now().Add(pollDeadline)
	for {
		if err := pause(ctx, min(pollInterval, time.Until(deadline))); err != nil {
			b.stop(ctx, id)
			return cb.Build{}, err
		}
		call, cancel := context.WithDeadline(ctx, minTime(deadline, time.Now().Add(callTimeout)))
		out, err := b.builds.BatchGetBuilds(call, &codebuild.BatchGetBuildsInput{Ids: []string{id}})
		cancel()
		if ctx.Err() != nil {
			b.stop(ctx, id)
			return cb.Build{}, ctx.Err()
		}
		if err == nil && out != nil && len(out.Builds) == 1 && aws.ToString(out.Builds[0].Id) == id {
			build := out.Builds[0]
			if build.BuildComplete {
				return build, nil
			}
			deadline = time.Now().Add(pollDeadline)
		} else {
			if err == nil {
				err = errors.New("BatchGetBuilds returned no matching build")
			}
			b.log.Warn("could not poll CodeBuild", "build_id", id, "error", err)
			if !time.Now().Before(deadline) {
				b.stop(ctx, id)
				return cb.Build{}, err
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

// queueExpired는 시작하지 못하고 대기열에서 만료됐는지다. 이때 CodeBuild는 빌드 전체 상태를 FAILED로 알리므로 단계로 판정한다.
func queueExpired(build cb.Build) bool {
	return slices.ContainsFunc(build.Phases, func(p cb.BuildPhase) bool {
		return p.PhaseType == cb.BuildPhaseTypeQueued && p.PhaseStatus == cb.StatusTypeTimedOut
	})
}

func (b *Builder) readResult(build cb.Build, req deploy.BuildRequest) (deploy.BuildResult, error) {
	return b.readResultFor(build, req, "")
}

// readResultFor는 readResult와 같고, 이 시도의 로그 토큰도 실패 사유에서 가린다.
func (b *Builder) readResultFor(build cb.Build, req deploy.BuildRequest, logToken string) (deploy.BuildResult, error) {
	values := map[string]string{}
	for _, v := range build.ExportedEnvironmentVariables {
		values[aws.ToString(v.Name)] = aws.ToString(v.Value)
	}
	if reason := values["LIFTOFF_LOG_HELPER_FAILURE"]; reason != "" {
		b.warnWithoutLogHelper(build, req.DeploymentID, reason)
	}
	var result deploy.BuildResult
	if sha := values["LIFTOFF_COMMIT"]; gitref.IsCommitSHA(sha) {
		result.CommitSHA = sha
	}
	if build.BuildStatus == cb.StatusTypeSucceeded {
		switch values["LIFTOFF_RESULT"] {
		case "succeeded":
			if result.CommitSHA != "" && (req.CommitSHA == "" || result.CommitSHA == req.CommitSHA) {
				return result, nil
			}
		case "failed":
			if reason, err := base64.StdEncoding.DecodeString(values["LIFTOFF_FAILURE"]); err == nil && len(reason) > 0 && len(reason) <= 2200 {
				var secrets deploy.Secrets
				secrets.AddRegistry(b.registry.host, b.registry.account)
				secrets.Add(logToken)
				b.log.Warn("CodeBuild script failed", "deployment_id", req.DeploymentID)
				code := deploy.ReasonCode(values["LIFTOFF_FAILURE_CODE"])
				if code == deploy.BuildFailed {
					if values["LIFTOFF_FAILURE_CLASSIFIED"] != "1" {
						return result, secrets.BuildError(strings.TrimPrefix(string(reason), dockerBuildFailed+": "))
					}
					// 로그를 켠 빌드는 로그 처리기가 빌더 안에서 원문 끝부분으로 분류했고, 출력은 가린 요약이다. 가린 요약으로
					// 다시 분류하면 결과가 바뀔 수 있으므로 코드는 그대로 두고 출력만 다시 가린다.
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
				case deploy.BranchMissing, deploy.DockerfileMissing, deploy.AccessLost, deploy.GitHubUnavailable:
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

// warnWithoutLogHelper는 로그를 켠 빌드가 로그 처리기 없이(또는 처리기가 도중에 죽어) 돌았거나, 빌드가 끝날 때 로그가
// 서버에 다 가지 못했음(logship.CutReasons: 전송 프로세스가 없거나 죽었거나 멈춤, 로그를 끊음, 줄을 버림, 보내지 못함)을
// 알린다. 빌드 결과에는 영향이 없지만 로그가 빠지고 처리기가 없으면 실패가 면제되므로 운영자가 봐야 한다. BuildFinished는
// 배포 번호를 모르므로 빌드에 넘긴 환경 변수에서 읽는다.
func (b *Builder) warnWithoutLogHelper(build cb.Build, deploymentID int64, reason string) {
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
	if !slices.Contains([]string{"fetch_failed", "fetch_timeout", "hash_mismatch", "prepare_failed", "not_prepared", "run_failed"}, reason) {
		reason = "unknown"
	}
	b.log.Warn("build ran without log helper", "deployment_id", deploymentID, "build_id", aws.ToString(build.Id), "reason", reason)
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
		// build 단계가 끝난 뒤(post_build에서 로그를 마저 보내는 동안) 멈췄다. build 단계가 정한 결과로 판정하고, 결과를
		// 읽지 못하면 Liftoff 쪽 실패로 보아 면제한다. 사용자 실패가 아닌 빌드를 사용자 실패로 과금하지 않는다.
		build.BuildStatus = cb.StatusTypeSucceeded
		_, failure = b.readResult(build, deploy.BuildRequest{})
	}
	return true, buildTiming(build, failure), nil
}

// stoppedAfterBuild는 build 단계가 성공으로 끝난 뒤 멈춘 빌드인지다.
func stoppedAfterBuild(build cb.Build) bool {
	return slices.ContainsFunc(build.Phases, func(p cb.BuildPhase) bool {
		return p.PhaseType == cb.BuildPhaseTypeBuild && p.PhaseStatus == cb.StatusTypeSucceeded
	})
}

// buildTiming은 빌드 사용량 구간이다. 시작은 pre_build가 끝난 때(로그를 켠 빌드는 처리기를 받아 띄운 뒤), 끝은 build 단계가
// 끝난 때다. 로그를 마저 보내는 post_build는 넣지 않는다. 두 시각은 실제 시각이라 사용량의 월은 실제로 빌드가 끝난 때를
// 따른다. pre_build 끝을 모르면 기존처럼 시작에서 QUEUED 시간을 뺀다.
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
