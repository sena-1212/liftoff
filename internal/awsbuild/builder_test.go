package awsbuild

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	et "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"
	"github.com/sena-1212/liftoff/internal/deploy"
)

var (
	testRegistry = registry{host: "123456789012.dkr.ecr.ap-southeast-2.amazonaws.com", account: "123456789012", prefix: "liftoff-apps"}
	testRequest  = deploy.BuildRequest{AppID: 42, AppName: "7--app", DeploymentID: 19, RepoURL: "https://example.com/$(literal)", Branch: "main"}
	testSHA      = strings.Repeat("a", 40)
	testDigest   = "sha256:" + strings.Repeat("b", 64)
)

type fakeBuilds struct {
	start func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error)
	poll  func(context.Context, string) (cb.Build, error)
	stop  func(context.Context, string)
}

func (f fakeBuilds) StartBuild(ctx context.Context, in *codebuild.StartBuildInput, _ ...func(*codebuild.Options)) (*codebuild.StartBuildOutput, error) {
	return f.start(ctx, in)
}

func (f fakeBuilds) BatchGetBuilds(ctx context.Context, in *codebuild.BatchGetBuildsInput, _ ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error) {
	build, err := f.poll(ctx, in.Ids[0])
	if err != nil {
		return nil, err
	}
	build.Id = aws.String(in.Ids[0])
	return &codebuild.BatchGetBuildsOutput{Builds: []cb.Build{build}}, nil
}

func (f fakeBuilds) StopBuild(ctx context.Context, in *codebuild.StopBuildInput, _ ...func(*codebuild.Options)) (*codebuild.StopBuildOutput, error) {
	f.stop(ctx, aws.ToString(in.Id))
	return &codebuild.StopBuildOutput{}, nil
}

type fakeImages struct {
	remove   func(*ecr.DeleteRepositoryInput) error
	describe func(*ecr.DescribeRepositoriesInput) (*ecr.DescribeRepositoriesOutput, error)
	create   func(*ecr.CreateRepositoryInput) (*ecr.CreateRepositoryOutput, error)
	list     func(*ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error)
	delete   func(*ecr.BatchDeleteImageInput) (*ecr.BatchDeleteImageOutput, error)
}

func (f fakeImages) DeleteRepository(_ context.Context, in *ecr.DeleteRepositoryInput, _ ...func(*ecr.Options)) (*ecr.DeleteRepositoryOutput, error) {
	return nil, f.remove(in)
}

func (f fakeImages) DescribeRepositories(_ context.Context, in *ecr.DescribeRepositoriesInput, _ ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error) {
	if f.describe != nil {
		return f.describe(in)
	}
	return &ecr.DescribeRepositoriesOutput{Repositories: []et.Repository{{ImageTagMutability: et.ImageTagMutabilityImmutable}}}, nil
}

func (f fakeImages) CreateRepository(_ context.Context, in *ecr.CreateRepositoryInput, _ ...func(*ecr.Options)) (*ecr.CreateRepositoryOutput, error) {
	return f.create(in)
}

func (f fakeImages) DescribeImages(_ context.Context, in *ecr.DescribeImagesInput, _ ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error) {
	return f.list(in)
}

func (f fakeImages) BatchDeleteImage(_ context.Context, in *ecr.BatchDeleteImageInput, _ ...func(*ecr.Options)) (*ecr.BatchDeleteImageOutput, error) {
	return f.delete(in)
}

func testBuilder(builds buildAPI, images imageAPI) *Builder {
	return &Builder{
		builds: builds, images: images, registry: testRegistry, timeout: DefaultBuildTimeout,
		project: "liftoff", log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func accepted(id string) *codebuild.StartBuildOutput {
	return &codebuild.StartBuildOutput{Build: &cb.Build{Id: aws.String(id)}}
}

func completed() cb.Build {
	return cb.Build{BuildComplete: true, BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
		{Name: aws.String("LIFTOFF_COMMIT"), Value: aws.String(testSHA)},
		{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("succeeded")},
	}}
}

// envValue는 빌드 요청에 실은 환경 변수의 값이다.
func envValue(input *codebuild.StartBuildInput, name string) string {
	for _, v := range input.EnvironmentVariablesOverride {
		if aws.ToString(v.Name) == name {
			return aws.ToString(v.Value)
		}
	}
	return ""
}

func requireFailure(t *testing.T, err error, reason string) {
	t.Helper()
	var failure *deploy.Failure
	if !errors.As(err, &failure) || !strings.Contains(failure.Reason, reason) {
		t.Fatalf("error = %v, want build failure containing %q", err, reason)
	}
}

func TestStartWarnsWhileLimitPersists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := testBuilder(fakeBuilds{start: func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
			return nil, &cb.AccountLimitExceededException{}
		}}, fakeImages{})
		var log strings.Builder
		b.log = slog.New(slog.NewTextHandler(&log, nil))
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Minute)
		defer cancel()
		if _, err := b.Build(ctx, testRequest); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Build error = %v, want the wait to end with the context", err)
		}
		// 첫 거절과 그 뒤 10분마다, 25분 동안 세 번이다.
		if n := strings.Count(log.String(), "CodeBuild limit reached"); n != 3 {
			t.Fatalf("%d limit warnings in 25 minutes, want 3:\n%s", n, log.String())
		}
	})
}

func TestBuildRetriesQueueAndPublishesDigest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var inputs []*codebuild.StartBuildInput
		var starts []time.Time
		var polls int
		builds := fakeBuilds{
			start: func(_ context.Context, input *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
				inputs = append(inputs, input)
				starts = append(starts, time.Now())
				switch len(inputs) {
				case 1:
					return nil, &cb.AccountLimitExceededException{}
				case 2:
					return nil, &smithy.GenericAPIError{Code: "ThrottlingException", Fault: smithy.FaultClient}
				case 3:
					return accepted("queued"), nil
				default:
					return accepted("built"), nil
				}
			},
			poll: func(_ context.Context, id string) (cb.Build, error) {
				polls++
				if id == "queued" {
					// CodeBuild는 대기열에서 만료된 빌드의 전체 상태를 FAILED로 알린다(2026-12-16 실제 응답).
					return cb.Build{BuildComplete: true, BuildStatus: cb.StatusTypeFailed, CurrentPhase: aws.String("COMPLETED"),
						Phases: []cb.BuildPhase{{PhaseType: cb.BuildPhaseTypeSubmitted, PhaseStatus: cb.StatusTypeSucceeded},
							{PhaseType: cb.BuildPhaseTypeQueued, PhaseStatus: cb.StatusTypeTimedOut}, {PhaseType: cb.BuildPhaseTypeCompleted}}}, nil
				}
				if polls == 2 {
					return cb.Build{}, io.ErrUnexpectedEOF
				}
				return completed(), nil
			},
		}
		var created bool
		img := fakeImages{
			describe: func(*ecr.DescribeRepositoriesInput) (*ecr.DescribeRepositoriesOutput, error) {
				return nil, &et.RepositoryNotFoundException{}
			},
			create: func(in *ecr.CreateRepositoryInput) (*ecr.CreateRepositoryOutput, error) {
				created = true
				if aws.ToString(in.RepositoryName) != "liftoff-apps/42-7--app" || aws.ToString(in.RegistryId) != testRegistry.account ||
					in.ImageTagMutability != et.ImageTagMutabilityImmutable {
					t.Fatalf("CreateRepository = %+v", in)
				}
				return &ecr.CreateRepositoryOutput{}, nil
			},
			list: func(in *ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
				// 다이제스트는 마지막 빌드가 올리라고 받은 태그에서 읽는다.
				published := envValue(inputs[len(inputs)-1], "LIFTOFF_IMAGE")
				if len(in.ImageIds) != 1 || published != testRegistry.host+"/liftoff-apps/42-7--app:"+aws.ToString(in.ImageIds[0].ImageTag) {
					t.Fatalf("DescribeImages = %+v, want the tag of %s", in, published)
				}
				return &ecr.DescribeImagesOutput{ImageDetails: []et.ImageDetail{{ImageDigest: aws.String(testDigest)}}}, nil
			},
		}
		b := testBuilder(builds, img)
		got, err := b.Build(t.Context(), testRequest)
		wantImage := b.registry.host + "/liftoff-apps/42-7--app@" + testDigest
		if err != nil || got.Image != wantImage || got.CommitSHA != testSHA || !created {
			t.Fatalf("Build = %+v, %v; created = %t", got, err, created)
		}
		// 한도로 거절된 요청은 멱등 키까지 같은 요청을 다시 보내고, 대기열에서 만료된 빌드는 새 요청으로 시작한다.
		if len(inputs) != 4 || !reflect.DeepEqual(inputs[0], inputs[1]) || !reflect.DeepEqual(inputs[1], inputs[2]) ||
			aws.ToString(inputs[2].IdempotencyToken) == aws.ToString(inputs[3].IdempotencyToken) {
			t.Fatalf("start inputs = %+v", inputs)
		}
		if !starts[1].After(starts[0]) || !starts[2].After(starts[1]) {
			t.Fatalf("rejected requests were sent again without waiting: %v", starts)
		}
		in := inputs[3]
		var spec struct {
			Env struct {
				Shell   string
				Exports []string `json:"exported-variables"`
			}
			Phases map[string]struct{ Commands []string }
		}
		if err := json.Unmarshal([]byte(aws.ToString(in.BuildspecOverride)), &spec); err != nil {
			t.Fatal(err)
		}
		if in.SourceTypeOverride != cb.SourceTypeNoSource || aws.ToInt32(in.QueuedTimeoutInMinutesOverride) != 480 ||
			aws.ToInt32(in.TimeoutInMinutesOverride) != 40 || spec.Env.Shell != "bash" ||
			!slices.Equal(spec.Env.Exports, []string{"LIFTOFF_COMMIT", "LIFTOFF_FAILURE", "LIFTOFF_FAILURE_CODE", "LIFTOFF_RESULT"}) ||
			!slices.Equal(spec.Phases["build"].Commands, []string{buildScript}) ||
			envValue(in, "LIFTOFF_REPO_URL") != testRequest.RepoURL {
			t.Fatalf("unexpected build configuration: %+v", in.EnvironmentVariablesOverride)
		}
	})
}

func TestBuildStopsOnLostResponseAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var first *codebuild.StartBuildInput
		var stopped string
		builds := fakeBuilds{
			start: func(ctx context.Context, in *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
				if ctx.Err() != nil {
					t.Fatalf("StartBuild context = %v", ctx.Err())
				}
				if first == nil {
					first = in
					cancel()
					return nil, io.ErrUnexpectedEOF
				}
				if !reflect.DeepEqual(in, first) {
					t.Fatal("start was retried with a different request")
				}
				return accepted("accepted-before-cancel"), nil
			},
			stop: func(ctx context.Context, id string) {
				if ctx.Err() != nil {
					t.Fatalf("StopBuild context = %v", ctx.Err())
				}
				stopped = id
			},
		}
		_, err := testBuilder(builds, fakeImages{}).Build(ctx, testRequest)
		if !errors.Is(err, context.Canceled) || stopped != "accepted-before-cancel" {
			t.Fatalf("Build = %v; stopped %q", err, stopped)
		}
	})
}

func TestBuildStopsWhilePolling(t *testing.T) {
	for _, tc := range []struct{ cancel, success bool }{{}, {cancel: true}, {cancel: true, success: true}} {
		t.Run(fmt.Sprintf("%+v", tc), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var stopCount int
				start := time.Now()
				builds := fakeBuilds{
					start: func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
						return accepted("build"), nil
					},
					poll: func(_ context.Context, _ string) (cb.Build, error) {
						if tc.cancel {
							cancel()
						}
						if tc.success {
							return completed(), nil
						}
						return cb.Build{}, io.ErrUnexpectedEOF
					},
					stop: func(_ context.Context, id string) {
						if id != "build" {
							t.Fatal(id)
						}
						stopCount++
					},
				}
				got, err := testBuilder(builds, fakeImages{}).Build(ctx, testRequest)
				if tc.cancel {
					if !errors.Is(err, context.Canceled) || got.Image != "" {
						t.Fatalf("Build = %+v, %v, want context cancellation", got, err)
					}
				} else {
					requireFailure(t, err, "could not read CodeBuild status for 10 minutes")
					if elapsed := time.Since(start); elapsed != pollDeadline {
						t.Fatalf("elapsed = %s", elapsed)
					}
				}
				if stopCount != 1 {
					t.Fatalf("stop count = %d", stopCount)
				}
			})
		})
	}
}

func TestFailedBuildResults(t *testing.T) {
	const (
		kept = "docker build failed: npm ERR! 404 https://registry.npmjs.org/missing http://example.com/a?b=1 " +
			"[redacted] arn:aws:s3:::public-bucket/file "
		wantOutput = kept + "https://[registry]/v2/ arn:aws:iam::[redacted]:role/build [redacted] [redacted]"
	)
	scriptOutput := strings.Replace(kept, "[redacted]", "210987654321", 1) + "https://" + testRegistry.host + "/v2/ arn:aws:iam::" + testRegistry.account + ":role/build " +
		"AKIA" + strings.Repeat("A", 16) + " ASIA" + strings.Repeat("B", 16)
	for _, tc := range []struct {
		name      string
		build     cb.Build
		want, sha string
	}{
		{"script", cb.Build{BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
			{Name: aws.String("LIFTOFF_COMMIT"), Value: aws.String(testSHA)},
			{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("failed")},
			{Name: aws.String("LIFTOFF_FAILURE"), Value: aws.String(base64.StdEncoding.EncodeToString([]byte(scriptOutput)))},
		}}, wantOutput, testSHA},
		{"timeout", cb.Build{BuildStatus: cb.StatusTypeTimedOut, CurrentPhase: aws.String("COMPLETED"),
			Phases: []cb.BuildPhase{{PhaseType: cb.BuildPhaseTypeBuild, PhaseStatus: cb.StatusTypeTimedOut}}}, "CodeBuild BUILD: TIMED_OUT", ""},
		{"missing exports", cb.Build{BuildStatus: cb.StatusTypeFailed, CurrentPhase: aws.String("INSTALL")}, "CodeBuild INSTALL: FAILED", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				builds := fakeBuilds{
					start: func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
						return accepted("build"), nil
					},
					poll: func(context.Context, string) (cb.Build, error) {
						build := tc.build
						build.BuildComplete = true
						return build, nil
					},
				}
				got, err := testBuilder(builds, fakeImages{}).Build(t.Context(), testRequest)
				requireFailure(t, err, tc.want)
				if got.CommitSHA != tc.sha || got.Image != "" {
					t.Fatalf("result = %+v", got)
				}
			})
		})
	}
}

func TestBuildRetriesDigestLookup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		fails  int // 이 횟수만큼 실패한 뒤 성공한다. 0이면 계속 실패한다.
		cancel bool
	}{
		{name: "recovers", err: io.ErrUnexpectedEOF, fails: 2},
		{name: "keeps failing", err: errors.New(testRegistry.host)},
		{name: "access denied", err: &smithy.GenericAPIError{Code: "AccessDeniedException", Message: testRegistry.host, Fault: smithy.FaultClient}},
		{name: "canceled", err: io.ErrUnexpectedEOF, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// 끝없이 다시 시도하면 이 시간(가짜 시계)이 지나 시험이 실패한다.
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				builds := fakeBuilds{
					start: func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
						return accepted("done"), nil
					},
					poll: func(context.Context, string) (cb.Build, error) { return completed(), nil },
				}
				calls := 0
				images := fakeImages{
					list: func(*ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
						calls++
						if tc.cancel {
							cancel()
						}
						if tc.fails > 0 && calls > tc.fails {
							return &ecr.DescribeImagesOutput{ImageDetails: []et.ImageDetail{{ImageDigest: aws.String(testDigest)}}}, nil
						}
						return nil, tc.err
					},
				}
				got, err := testBuilder(builds, images).Build(ctx, testRequest)
				switch {
				case tc.fails > 0:
					if err != nil || !strings.HasSuffix(got.Image, "@"+testDigest) {
						t.Fatalf("Build = %+v, %v", got, err)
					}
				case tc.cancel:
					if !errors.Is(err, context.Canceled) || got.Image != "" {
						t.Fatalf("Build = %+v, %v, want context cancellation", got, err)
					}
				default:
					requireFailure(t, err, "could not read ECR image digest")
					if got.CommitSHA != testSHA || strings.Contains(err.Error(), testRegistry.account) {
						t.Fatalf("result = %+v, %v", got, err)
					}
					var apiErr smithy.APIError
					if errors.As(tc.err, &apiErr) && calls != 1 {
						t.Fatalf("a denied lookup was tried %d times, want once", calls)
					}
				}
			})
		})
	}
}

func TestStopBuild(t *testing.T) {
	stopped := ""
	b := testBuilder(fakeBuilds{stop: func(_ context.Context, id string) { stopped = id }, poll: func(_ context.Context, id string) (cb.Build, error) {
		return cb.Build{BuildComplete: id == stopped}, nil
	}}, fakeImages{})
	ctx := t.Context()
	if done, _, err := b.BuildFinished(ctx, "build"); err != nil || done {
		t.Fatalf("running build: finished = %t, %v", done, err)
	}
	if err := b.StopBuild(ctx, "build"); err != nil {
		t.Fatal(err)
	}
	if done, _, err := b.BuildFinished(ctx, "build"); err != nil || !done {
		t.Fatalf("stopped build: finished = %t, %v", done, err)
	}
}

// 앱의 저장소만 이미지까지 지우고, 이미 없으면 성공이다.
func TestRemoveRepository(t *testing.T) {
	repositories := map[string]bool{"liftoff-apps/42-blog": true, "liftoff-apps/43-blog": true}
	b := testBuilder(nil, fakeImages{remove: func(in *ecr.DeleteRepositoryInput) error {
		name := aws.ToString(in.RepositoryName)
		if aws.ToString(in.RegistryId) != testRegistry.account {
			t.Errorf("registry ID = %q", aws.ToString(in.RegistryId))
		}
		if !repositories[name] {
			return &et.RepositoryNotFoundException{}
		}
		if !in.Force { // ECR은 이미지가 남은 저장소를 force 없이 지우지 않는다.
			return &et.RepositoryNotEmptyException{}
		}
		delete(repositories, name)
		return nil
	}})
	for _, attempt := range []string{"existing repository", "already removed"} {
		if err := b.RemoveRepository(t.Context(), 42, "blog"); err != nil {
			t.Fatalf("%s: %v", attempt, err)
		}
		if want := map[string]bool{"liftoff-apps/43-blog": true}; !maps.Equal(repositories, want) {
			t.Fatalf("%s: repositories left = %v, want %v", attempt, repositories, want)
		}
	}
}

type missingBuilds struct{ fakeBuilds }

func (missingBuilds) BatchGetBuilds(context.Context, *codebuild.BatchGetBuildsInput, ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error) {
	return &codebuild.BatchGetBuildsOutput{BuildsNotFound: []string{"gone"}}, nil
}
func TestMissingBuildIsFinished(t *testing.T) {
	b := testBuilder(missingBuilds{}, fakeImages{})
	if done, _, err := b.BuildFinished(t.Context(), "gone"); err != nil || !done {
		t.Fatal(done, err)
	}
	if done, _, err := b.BuildFinished(t.Context(), "other"); err == nil || done {
		t.Fatal(done, err)
	}
}

// 예약을 기록하는 데 걸린 시간만큼 ECR 호출에 쓸 수 있는 시간이 줄어든다.
type slowReservation struct{ until time.Time }

func (s *slowReservation) Reserve(_ context.Context, within time.Duration) error {
	s.until = time.Now().Add(within)
	time.Sleep(time.Second)
	return nil
}
func (*slowReservation) Record(context.Context, string) error { return nil }

type waitingRegistry struct{ fakeImages }

func (waitingRegistry) DescribeRepositories(ctx context.Context, _ *ecr.DescribeRepositoriesInput, _ ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestPrepareRepositoryWithinReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tracker := &slowReservation{}
		b := testBuilder(fakeBuilds{}, waitingRegistry{})
		if _, err := b.BuildTracked(t.Context(), testRequest, tracker); err == nil || time.Now().After(tracker.until) {
			t.Fatalf("ECR request ended at %v, reservation ends %v: %v", time.Now(), tracker.until, err)
		}
	})
}

func TestBuildFailureDetail(t *testing.T) {
	raw := "docker build failed: syntax error 123456789012.dkr.ecr.us-east-1.amazonaws.com AKIAAAAAAAAAAAAAAAAA 123456789012"
	build := cb.Build{BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
		{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("failed")},
		{Name: aws.String("LIFTOFF_FAILURE_CODE"), Value: aws.String("build_failed")},
		{Name: aws.String("LIFTOFF_FAILURE"), Value: aws.String(base64.StdEncoding.EncodeToString([]byte(raw)))},
	}}
	_, err := testBuilder(fakeBuilds{}, fakeImages{}).readResult(build, testRequest)
	var f *deploy.Failure
	if !errors.As(err, &f) || f.Code != deploy.BuildFailed || f.Detail == nil || f.Detail.Output != "syntax error [registry] [redacted] [redacted]" || strings.Contains(f.Reason, "123456789012") {
		t.Fatalf("build failure = %+v", f)
	}
}

func TestStoppedBuildExcludesQueueTime(t *testing.T) {
	start := time.Date(2026, 1, 31, 14, 55, 0, 0, time.UTC)
	end := start.Add(5*time.Minute + time.Second)
	b := testBuilder(fakeBuilds{poll: func(context.Context, string) (cb.Build, error) {
		return cb.Build{BuildComplete: true, BuildStatus: cb.StatusTypeStopped, StartTime: &start, EndTime: &end, Phases: []cb.BuildPhase{{PhaseType: cb.BuildPhaseTypeQueued, StartTime: &start, EndTime: aws.Time(start.Add(4 * time.Minute))}}}, nil
	}}, fakeImages{})
	done, timing, err := b.BuildFinished(t.Context(), "build")
	if err != nil || !done || timing.Minutes() != 2 || !timing.FinishedAt.Equal(end) {
		t.Fatalf("stopped build = %v %+v %v", done, timing, err)
	}
}

func TestCodeBuildClassifiesOriginalOutput(t *testing.T) {
	for _, tc := range []struct {
		output string
		code   deploy.ReasonCode
	}{
		{"token=connection refused", ""},
		{"connection refused token=returned a non-zero code 1", deploy.BuildFailed},
	} {
		raw := "docker build failed: " + tc.output + " " + base64.StdEncoding.EncodeToString([]byte(testRegistry.host)) + " x" + testRegistry.account + "x"
		build := cb.Build{BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
			{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("failed")},
			{Name: aws.String("LIFTOFF_FAILURE_CODE"), Value: aws.String("build_failed")},
			{Name: aws.String("LIFTOFF_FAILURE"), Value: aws.String(base64.StdEncoding.EncodeToString([]byte(raw)))},
		}}
		_, err := testBuilder(fakeBuilds{}, fakeImages{}).readResult(build, testRequest)
		var f *deploy.Failure
		if !errors.As(err, &f) || f.Code != tc.code || !strings.HasSuffix(f.Reason, "[registry] x[redacted]x") {
			t.Errorf("%q: failure = %+v, want %q", tc.output, f, tc.code)
		}
	}
}
