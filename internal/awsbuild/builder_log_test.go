package awsbuild

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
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

const testLogURL = "https://liftoff.example.com/build/v1/logs"

// logTracker는 빌드 로그 토큰을 주는 추적기다. 부를 때마다 새 토큰을 준다.
type logTracker struct {
	issued int
	err    error
}

func (*logTracker) Reserve(context.Context, time.Duration) error { return nil }
func (*logTracker) Record(context.Context, string) error         { return nil }
func (l *logTracker) LogToken(context.Context) (string, error) {
	if l.err != nil {
		return "", l.err
	}
	l.issued++
	return "log-token-" + strings.Repeat("x", l.issued), nil
}

// 로그 토큰은 시도마다 한 번 받고, 대기열에서 만료돼 다시 시작해도 같은 토큰으로 이어 보낸다.
func TestBuildPassesLogToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var inputs []*codebuild.StartBuildInput
		builds := fakeBuilds{
			start: func(_ context.Context, in *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
				inputs = append(inputs, in)
				if len(inputs) == 1 {
					return accepted("queued"), nil
				}
				return accepted("built"), nil
			},
			poll: func(_ context.Context, id string) (cb.Build, error) {
				if id == "queued" {
					return cb.Build{BuildComplete: true, BuildStatus: cb.StatusTypeFailed,
						Phases: []cb.BuildPhase{{PhaseType: cb.BuildPhaseTypeQueued, PhaseStatus: cb.StatusTypeTimedOut}}}, nil
				}
				token := envValue(inputs[len(inputs)-1], "LIFTOFF_LOG_TOKEN")
				// 빌드 출력에 토큰이 섞여 실패 요약에 들어온 경우다.
				reason := "docker build failed: step 1 " + token + "\nlast error"
				return cb.Build{BuildComplete: true, BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
					{Name: aws.String("LIFTOFF_COMMIT"), Value: aws.String(testSHA)},
					{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("failed")},
					{Name: aws.String("LIFTOFF_FAILURE_CODE"), Value: aws.String("build_failed")},
					{Name: aws.String("LIFTOFF_FAILURE"), Value: aws.String(base64.StdEncoding.EncodeToString([]byte(reason)))},
				}}, nil
			},
		}
		b := testBuilder(builds, fakeImages{})
		b.logURL = testLogURL
		_, err := b.BuildTracked(t.Context(), testRequest, &logTracker{})
		var f *deploy.Failure
		if !errors.As(err, &f) || f.Code != deploy.BuildFailed {
			t.Fatalf("BuildTracked error = %v, want the build failure", err)
		}
		if len(inputs) != 2 {
			t.Fatalf("%d builds started, want the expired one and its restart", len(inputs))
		}
		token := envValue(inputs[0], "LIFTOFF_LOG_TOKEN")
		for i, in := range inputs {
			if envValue(in, "LIFTOFF_LOG_URL") != testLogURL || token == "" || envValue(in, "LIFTOFF_LOG_TOKEN") != token {
				t.Fatalf("build %d log settings = %q %q, want %q and the same token", i, envValue(in, "LIFTOFF_LOG_URL"), envValue(in, "LIFTOFF_LOG_TOKEN"), testLogURL)
			}
		}
		if strings.Contains(f.Reason, token) || (f.Detail != nil && strings.Contains(f.Detail.Output, token)) {
			t.Fatalf("failure exposes the log token: %+v", f)
		}
	})
}

// 로그를 켜지 않았거나 토큰을 받지 못하면 로그 없이 빌드한다.
func TestBuildWithoutLogToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		logURL  string
		tracker deploy.BuildTracker
	}{
		{"no public URL", "", &logTracker{}},
		{"token unavailable", testLogURL, &logTracker{err: errors.New("database unavailable")}},
		{"tracker without logs", testLogURL, &slowReservation{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var input *codebuild.StartBuildInput
				builds := fakeBuilds{
					start: func(_ context.Context, in *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
						input = in
						return accepted("built"), nil
					},
					poll: func(context.Context, string) (cb.Build, error) { return completed(), nil },
				}
				img := fakeImages{list: func(*ecr.DescribeImagesInput) (*ecr.DescribeImagesOutput, error) {
					return &ecr.DescribeImagesOutput{ImageDetails: []et.ImageDetail{{ImageDigest: aws.String(testDigest)}}}, nil
				}}
				b := testBuilder(builds, img)
				b.logURL = tc.logURL
				got, err := b.BuildTracked(t.Context(), testRequest, tc.tracker)
				if err != nil || got.CommitSHA != testSHA {
					t.Fatalf("BuildTracked = %+v, %v", got, err)
				}
				for _, name := range []string{"LIFTOFF_LOG_URL", "LIFTOFF_LOG_TOKEN"} {
					for _, v := range input.EnvironmentVariablesOverride {
						if aws.ToString(v.Name) == name {
							t.Fatalf("build was given %s without a log token", name)
						}
					}
				}
			})
		})
	}
}

func TestWithPublicURL(t *testing.T) {
	for value, want := range map[string]string{
		"":                             "",
		"https://liftoff.example.com":  testLogURL,
		"https://liftoff.example.com/": testLogURL,
	} {
		b := &Builder{}
		if err := WithPublicURL(value)(b); err != nil || b.logURL != want {
			t.Fatalf("WithPublicURL(%q) = %q, %v; want %q", value, b.logURL, err, want)
		}
	}
	for _, value := range []string{"http://liftoff.example.com", "https://liftoff.example.com/app", "https://liftoff.example.com?x=1",
		"liftoff.example.com", "https://user@liftoff.example.com", "https://"} {
		if err := WithPublicURL(value)(&Builder{}); err == nil {
			t.Fatalf("WithPublicURL(%q) accepted an address that is not https without a path", value)
		}
	}
}
