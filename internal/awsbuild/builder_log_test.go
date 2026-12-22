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

// readerTracker는 저장한 로그의 끝부분도 주는 추적기다.
type readerTracker struct {
	logTracker
	tail string
	ok   bool
	head string
}

func (r *readerTracker) LogTail(_ context.Context, head string) (string, bool, error) {
	r.head = head
	return r.tail, r.ok, nil
}

// failedBuild는 빌드 스크립트가 reason과 code로 실패한 CodeBuild 빌드를 돌려준다.
func failedBuild(code, reason string) fakeBuilds {
	return fakeBuilds{
		start: func(context.Context, *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
			return accepted("built"), nil
		},
		poll: func(context.Context, string) (cb.Build, error) {
			return cb.Build{BuildComplete: true, BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
				{Name: aws.String("LIFTOFF_COMMIT"), Value: aws.String(testSHA)},
				{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("failed")},
				{Name: aws.String("LIFTOFF_FAILURE_CODE"), Value: aws.String(code)},
				{Name: aws.String("LIFTOFF_FAILURE"), Value: aws.String(base64.StdEncoding.EncodeToString([]byte(reason)))},
			}}, nil
		},
	}
}

// 실패 요약은 끝까지 받은 로그가 있으면 서버가 가린 로그의 끝부분이고, 없으면 빌더가 보낸 끝부분을 서버가 가린 것이다.
// 가렸다고 보장할 수 없으면 출력 없이 실패 이유만 보인다. 분류는 언제나 빌더가 보낸 원문으로 한다.
func TestBuildFailureSummary(t *testing.T) {
	const exit = "ERROR: process \"/bin/sh -c make\" did not complete successfully: exit code: 2"
	body := strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n", 10)
	for _, tc := range []struct {
		name     string
		reason   string
		tracker  deploy.BuildTracker
		code     deploy.ReasonCode
		want     string
		wantHead string
	}{
		{"stored log", "docker build failed: ...en=hunter22\n" + exit, &readerTracker{tail: "step [redacted]\n" + exit, ok: true},
			deploy.BuildFailed, "step [redacted]\n" + exit, "==> docker build"},
		{"stored log not complete", "docker build failed: ...en=hunter22\nstep token=abcdef\n" + exit, &readerTracker{},
			deploy.BuildFailed, "...step [redacted]\n" + exit, "==> docker build"},
		{"key end without begin", "docker build failed: ...QIBAD\n" + body + "-----END PRIVATE KEY-----\n" + exit, nil,
			deploy.BuildFailed, "...[redacted]\n" + exit, ""},
		{"key body without markers", "docker build failed: ...QIBAD\n" + body, nil, deploy.BuildFailed, "", ""},
		{"platform problem behind a format rule", "docker build failed: token=connection refused", nil, "", "[redacted] refused", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := testBuilder(failedBuild("build_failed", tc.reason), fakeImages{})
				tracker := tc.tracker
				if tracker == nil {
					tracker = &logTracker{}
				}
				_, err := b.BuildTracked(t.Context(), testRequest, tracker)
				var f *deploy.Failure
				if !errors.As(err, &f) || f.Code != tc.code {
					t.Fatalf("error = %v, want code %q", err, tc.code)
				}
				wantReason := "docker build failed"
				if tc.want != "" {
					wantReason += ": " + tc.want
				}
				output := ""
				if f.Detail != nil {
					output = f.Detail.Output
				}
				if f.Reason != wantReason || (tc.code == deploy.BuildFailed && output != tc.want) {
					t.Fatalf("reason %q, output %q; want %q", f.Reason, output, tc.want)
				}
				if r, ok := tc.tracker.(*readerTracker); ok && r.head != tc.wantHead {
					t.Fatalf("read the log after %q", r.head)
				}
			})
		})
	}
}

// post_build의 시각이 없어도 로그를 마저 보내는 시간은 사용량에 넣지 않는다. 시간을 알 수 없으면 면제한다.
func TestBuildTimingWithoutPostBuildTimes(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) *time.Time { v := start.Add(time.Duration(s) * time.Second); return &v }
	build := func(post cb.BuildPhase) cb.Build {
		post.PhaseType = cb.BuildPhaseTypePostBuild
		return cb.Build{StartTime: at(0), EndTime: at(70), Phases: []cb.BuildPhase{
			{PhaseType: cb.BuildPhaseTypeBuild, StartTime: at(2), EndTime: at(55)}, post}}
	}
	if got := buildTiming(build(cb.BuildPhase{DurationInSeconds: aws.Int64(15)}), nil); got.Waived || got.Minutes() != 1 {
		t.Fatalf("duration only: %+v (%d minutes)", got, got.Minutes())
	}
	if got := buildTiming(build(cb.BuildPhase{StartTime: at(55)}), nil); !got.Waived {
		t.Fatalf("unknown post_build time: %+v, want waived", got)
	}
}
