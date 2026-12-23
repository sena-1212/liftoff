package awsbuild

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	et "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// recordTracker는 기록한 빌드 ID를 모은다. err이 있으면 기록하지 못한다.
type recordTracker struct {
	logTracker
	ids []string
	err error
}

func (r *recordTracker) Record(_ context.Context, id string) error {
	r.ids = append(r.ids, id)
	return r.err
}

// startedBuild는 startInput이 넘긴 이미지 이름까지 담은 빌드다.
func startedBuild(t *testing.T, b *Builder, build cb.Build, tag string) cb.Build {
	t.Helper()
	repo, err := b.registry.repository(testRequest.AppID, testRequest.AppName)
	if err != nil {
		t.Fatal(err)
	}
	build.Environment = &cb.ProjectEnvironment{EnvironmentVariables: []cb.EnvironmentVariable{
		{Name: aws.String("LIFTOFF_IMAGE"), Value: aws.String(testRegistry.host + "/" + repo + ":" + tag)},
	}}
	return build
}

// 이어받은 빌드는 새로 시작하지 않고, 그 빌드가 올린 태그의 다이제스트를 쓴다. 결과가 오지 않는 빌드만 ErrBuildLost다.
func TestResumeBuild(t *testing.T) {
	stopped := func(build cb.Build, phases ...cb.BuildPhase) cb.Build {
		build.BuildComplete, build.BuildStatus, build.Phases = true, cb.StatusTypeStopped, phases
		return build
	}
	built := cb.BuildPhase{PhaseType: cb.BuildPhaseTypeBuild, PhaseStatus: cb.StatusTypeSucceeded}
	unreachable := scriptFailure("", deploy.SourceCredentialUnreachable)
	broken := scriptFailure("dockerfile_missing", "no Dockerfile")
	for _, tc := range []struct {
		name  string
		build cb.Build
		image bool
		lost  bool
	}{
		{name: "succeeded", build: completed(), image: true},
		{name: "stopped before the result", build: stopped(cb.Build{}), lost: true},
		{name: "stopped while building", build: stopped(cb.Build{}, cb.BuildPhase{PhaseType: cb.BuildPhaseTypeBuild, PhaseStatus: cb.StatusTypeStopped}), lost: true},
		{name: "stopped after the build phase", build: stopped(completed(), built), image: true},
		{name: "server unreachable", build: unreachable, lost: true},
		{name: "user failure", build: broken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var asked []string
				var b *Builder
				b = testBuilder(fakeBuilds{poll: func(_ context.Context, id string) (cb.Build, error) {
					asked = append(asked, id)
					build := startedBuild(t, b, tc.build, "tag-of-the-first-server")
					build.BuildComplete = true
					return build, nil
				}}, fakeImages{list: func(in *ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
					if got := aws.ToString(in.ImageIds[0].ImageTag); got != "tag-of-the-first-server" {
						t.Errorf("looked up tag %q", got)
					}
					return &ecr.DescribeImagesOutput{ImageDetails: []et.ImageDetail{{ImageDigest: aws.String(testDigest)}}}, nil
				}})
				got, err := b.ResumeBuild(t.Context(), "build", testRequest, &recordTracker{})
				if errors.Is(err, deploy.ErrBuildLost) != tc.lost || (err == nil) != tc.image || (got.Image != "") != tc.image {
					t.Fatalf("ResumeBuild = %+v, %v; want image %v, lost %v", got, err, tc.image, tc.lost)
				}
				if !slices.Equal(asked, []string{"build"}) {
					t.Fatalf("asked for %v, want the resumed build once", asked)
				}
			})
		})
	}
}

// ID를 기록하는 서버가 멈추거나 차례를 잃어도 빌드는 계속된다. 기록하지 못한 빌드는 아무도 이어받을 수 없으므로 중지한다.
func TestTrackedBuildOutlivesServer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record error
		stops  []string
	}{
		{name: "recorded"},
		{name: "not recorded", record: errors.New("lost"), stops: []string{"build"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var stops []string
				b := testBuilder(fakeBuilds{
					start: func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
						return accepted("build"), nil
					},
					poll: func(context.Context, string) (cb.Build, error) {
						cancel()
						return cb.Build{}, nil
					},
					stop: func(_ context.Context, id string) { stops = append(stops, id) },
				}, fakeImages{})
				tracker := &recordTracker{err: tc.record}
				_, err := b.BuildTracked(ctx, testRequest, tracker)
				want := context.Canceled
				if tc.record != nil {
					want = tc.record
				}
				var failure *deploy.Failure
				if !errors.Is(err, want) || errors.As(err, &failure) || !slices.Equal(stops, tc.stops) || !slices.Equal(tracker.ids, []string{"build"}) {
					t.Fatalf("BuildTracked = %v, stopped %v, recorded %v; want %v and %v stopped", err, stops, tracker.ids, want, tc.stops)
				}
			})
		})
	}
}

type unknownBuilds struct {
	fakeBuilds
	found func() bool // 참이면 그 조회에는 빌드가 있다
}

func (u unknownBuilds) BatchGetBuilds(ctx context.Context, in *codebuild.BatchGetBuildsInput, _ ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error) {
	if u.found() {
		return u.fakeBuilds.BatchGetBuilds(ctx, in)
	}
	return &codebuild.BatchGetBuildsOutput{BuildsNotFound: in.Ids}, nil
}

// CodeBuild가 빌드를 모른다는 답이 한도까지 이어질 때만 잃은 것으로 본다. 조회 자체의 실패는 잃은 것이 아니라 Liftoff 쪽 실패다.
func TestResumeUnknownBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, seen := time.Now(), false
		builds := unknownBuilds{fakeBuilds{poll: func(context.Context, string) (cb.Build, error) { return cb.Build{}, nil }}, func() bool {
			found := !seen && time.Since(start) > pollDeadline/2 // 도중에 한 번 보이면 한도를 새로 잰다
			seen = seen || found
			return found
		}}
		_, err := testBuilder(builds, fakeImages{}).ResumeBuild(t.Context(), "gone", testRequest, &recordTracker{})
		if elapsed := time.Since(start); !errors.Is(err, deploy.ErrBuildLost) || elapsed < pollDeadline*3/2 || elapsed > pollDeadline*3/2+2*time.Minute {
			t.Fatalf("ResumeBuild = %v after %s, want ErrBuildLost %s after the build was last seen", err, elapsed, pollDeadline)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		var stops []string
		b := testBuilder(fakeBuilds{
			poll: func(context.Context, string) (cb.Build, error) { return cb.Build{}, io.ErrUnexpectedEOF },
			stop: func(_ context.Context, id string) { stops = append(stops, id) },
		}, fakeImages{})
		_, err := b.ResumeBuild(t.Context(), "build", testRequest, &recordTracker{})
		requireFailure(t, err, "could not read CodeBuild status for 10 minutes")
		if len(stops) != 0 {
			t.Fatalf("stopped %v, want the build left to the server that holds the turn", stops)
		}
	})
}
