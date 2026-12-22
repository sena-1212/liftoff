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
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/gitref"
)

var (
	//go:embed build_log.sh
	buildLogShell string
	//go:embed build.sh
	buildShell string
	//go:embed finish_logs.sh
	finishShell string

	// buildScript·finishScript는 build·post_build 단계의 명령이다. 두 단계가 다른 셸에서 돌아도 되게 로그 함수를 각각
	// 앞에 붙인다.
	buildScript  = buildLogShell + buildShell
	finishScript = buildLogShell + finishShell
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
		b.summaryFromLog(ctx, tracker, err)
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

// logToken은 빌드 로그를 보낼 토큰을 받는다. 로그를 끄거나 토큰을 받지 못하면 로그 없이 빌드한다.
func (b *Builder) logToken(ctx context.Context, req deploy.BuildRequest, tracker deploy.BuildTracker) string {
	logs, ok := tracker.(deploy.BuildLogTracker)
	if b.logURL == "" || !ok {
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

// startInput은 StartBuild 요청을 만든다. logToken이 있으면 로그 주소와 함께 넘긴다. 환경 변수라 BatchGetBuilds와 콘솔에
// 보이므로, 토큰은 이 시도의 로그에 덧붙이기만 할 수 있고 배포가 끝난 뒤 곧 만료된다.
func (b *Builder) startInput(req deploy.BuildRequest, image, logToken string) (*codebuild.StartBuildInput, string, error) {
	spec, err := json.Marshal(map[string]any{
		"version": 0.2,
		"env": map[string]any{
			"shell":              "bash",
			"exported-variables": []string{"LIFTOFF_COMMIT", "LIFTOFF_FAILURE", "LIFTOFF_FAILURE_CODE", "LIFTOFF_RESULT"},
		},
		// 로그를 마저 보내는 대기는 post_build에서 해 빌드 사용량에서 뺀다(buildTiming).
		"phases": map[string]any{
			"build":      map[string]any{"commands": []string{buildScript}},
			"post_build": map[string]any{"commands": []string{finishScript}},
		},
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
	if logToken != "" {
		env = append(env, plainEnv("LIFTOFF_LOG_URL", b.logURL), plainEnv("LIFTOFF_LOG_TOKEN", logToken))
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
					// 분류는 빌더가 보낸 원문으로 한다. 가린 문구로 분류하면 플랫폼 오류 문구가 가려져 사용자 실패가 된다.
					raw := strings.TrimPrefix(string(reason), dockerBuildFailed+": ")
					f := secrets.BuildError(raw)
					output, ok := safeOutput(secrets, raw)
					setOutput(f, dockerBuildFailed, output, ok)
					return result, f
				}
				f := deploy.Failf("%s", safeReason(secrets, string(reason)))
				switch code {
				case deploy.BuildTimeout:
					f.Code, f.Detail = code, &deploy.ReasonDetail{TimeoutSeconds: int(b.timeout.Seconds())}
				case deploy.BranchMissing, deploy.DockerfileMissing:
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
	if build.BuildStatus != cb.StatusTypeStopped {
		_, failure = b.readResult(build, deploy.BuildRequest{})
	}
	return true, buildTiming(build, failure), nil
}

// QUEUED 시간은 사용자가 실행한 빌드에 들지 않는다. 서비스 시작 시각은 대기 전일 수도 있다.
func buildTiming(build cb.Build, err error) *deploy.BuildTiming {
	t := &deploy.BuildTiming{StartedAt: aws.ToTime(build.StartTime), FinishedAt: aws.ToTime(build.EndTime)}
	var failure *deploy.Failure
	t.Waived = err != nil && (!errors.As(err, &failure) || failure.Code == "" || failure.Code == deploy.Liftoff)
	for _, p := range build.Phases {
		// post_build는 빌드 로그를 마저 보내기만 한다. 로그 전송이 느려도 사용량이 늘지 않게 빼고, 시간을 모르면 면제한다.
		if p.PhaseType == cb.BuildPhaseTypePostBuild {
			switch {
			case p.StartTime != nil && p.EndTime != nil:
				if p.EndTime.After(*p.StartTime) {
					t.FinishedAt = t.FinishedAt.Add(-p.EndTime.Sub(*p.StartTime))
				}
			case p.DurationInSeconds != nil:
				t.FinishedAt = t.FinishedAt.Add(-time.Duration(*p.DurationInSeconds) * time.Second)
			default:
				t.Waived = true
			}
			continue
		}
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

const dockerBuildFailed = "docker build failed"

// summaryFromLog는 docker build 실패의 출력을 끝까지 받은 저장 로그(서버가 가린 줄)의 끝부분으로 바꾼다. 로그를 읽지
// 못하거나 끝나지 않았으면 빌더가 보낸 끝부분을 가린 것을 그대로 둔다.
func (b *Builder) summaryFromLog(ctx context.Context, tracker deploy.BuildTracker, err error) {
	var f *deploy.Failure
	logs, ok := tracker.(deploy.BuildLogReader)
	if !ok || !errors.As(err, &f) || !strings.HasPrefix(f.Reason, dockerBuildFailed) {
		return
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if tail, complete, err := logs.LogTail(call, "==> docker build"); err == nil && complete {
		setOutput(f, dockerBuildFailed, tail, true)
	}
}

// safeOutput은 빌더가 보낸 출력 끝부분(앞이 잘렸으면 ...로 시작)을 보일 수 있게 가린다.
func safeOutput(secrets deploy.Secrets, raw string) (string, bool) {
	tail, truncated := strings.CutPrefix(raw, "...")
	text, ok := deploy.SafeOutput(tail, truncated)
	if !ok {
		return "", false
	}
	text = secrets.Redact(text)
	switch {
	case text == "":
		return "(no output)", true
	case truncated:
		return "..." + text, true
	}
	return text, true
}

// setOutput은 실패 이유와 세부값의 출력을 바꾼다. 보일 수 없으면(ok가 false) 출력 없이 prefix만 남긴다.
func setOutput(f *deploy.Failure, prefix, output string, ok bool) {
	if !ok {
		f.Reason = prefix
		if f.Detail != nil {
			f.Detail = &deploy.ReasonDetail{}
		}
		return
	}
	f.Reason = prefix + ": " + output
	if f.Detail != nil {
		f.Detail.Output = output
	}
}

// safeReason은 "<명령> failed: <출력>" 꼴의 실패 이유를 가린다. 출력이 없는 이유는 비밀값과 형식 규칙으로만 가린다.
func safeReason(secrets deploy.Secrets, reason string) string {
	i := strings.Index(reason, " failed: ")
	if i < 0 {
		return secrets.Redact(reason)
	}
	prefix := secrets.Redact(reason[:i+len(" failed")])
	if output, ok := safeOutput(secrets, reason[i+len(" failed: "):]); ok {
		return prefix + ": " + output
	}
	return prefix
}
