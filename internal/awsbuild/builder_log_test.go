package awsbuild

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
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

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/logship"
)

const (
	testPublicURL = "https://liftoff.example.com"
	testLogURL    = testPublicURL + "/build/v1"
)

// testHelper는 빌드가 받아 쓰는 로그 처리기 이미지다(태그는 바이너리의 SHA-256).
var testHelper = logship.Helper{Image: testHelperRepository + ":" + testHelperSHA, SHA256: testHelperSHA}

const (
	testHelperRepository = "123456789012.dkr.ecr.ap-northeast-2.amazonaws.com/liftoff-buildlog"
	testHelperSHA        = "28f3b5a6288d4af6cab5a22397b674200dcd83833247d874ce1928358dcb2d13"
)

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

// withOptions는 New가 받는 선택 설정을 시험용 빌더에 적용한다.
func withOptions(t *testing.T, b *Builder, opts ...Option) *Builder {
	t.Helper()
	for _, opt := range opts {
		if err := opt(b); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// 로그 토큰은 시도마다 한 번 받고, 대기열에서 만료돼 다시 시작해도 같은 토큰으로 이어 보낸다. 빌드에는 로그 API 주소와
// 로그 처리기 이미지와 그 바이너리의 SHA-256을 함께 넘긴다.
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
		b := withOptions(t, testBuilder(builds, fakeImages{}), WithPublicURL(testPublicURL), WithLogHelper(testHelper))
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
			if envValue(in, "LIFTOFF_LOG_URL") != testLogURL || token == "" || envValue(in, "LIFTOFF_LOG_TOKEN") != token ||
				envValue(in, "LIFTOFF_LOG_HELPER_IMAGE") != testHelper.Image || envValue(in, "LIFTOFF_LOG_HELPER_SHA256") != testHelperSHA {
				t.Fatalf("build %d log settings = %q %q %q %q, want %q, the same token, %q and %q", i, envValue(in, "LIFTOFF_LOG_URL"),
					envValue(in, "LIFTOFF_LOG_TOKEN"), envValue(in, "LIFTOFF_LOG_HELPER_IMAGE"), envValue(in, "LIFTOFF_LOG_HELPER_SHA256"),
					testLogURL, testHelper.Image, testHelperSHA)
			}
		}
		if strings.Contains(f.Reason, token) || (f.Detail != nil && strings.Contains(f.Detail.Output, token)) {
			t.Fatalf("failure exposes the log token: %+v", f)
		}
	})
}

// 공개 주소가 없으면(로그를 끔) 기존과 같은 빌드다: build 단계만 있고 로그 설정을 넘기지 않는다. 공개 주소가 있으면
// 로그 처리기 이미지가 없거나 토큰을 받지 못해도 로그를 켠 빌드로 시작해 가리기 전 출력을 남기지 않는다. 토큰이 없어도
// 처리기는 받아 실패를 분류하고 가린 요약을 남긴다.
func TestBuildWithoutLogToken(t *testing.T) {
	for _, tc := range []struct {
		name     string
		opts     []Option
		tracker  deploy.BuildTracker
		intended bool
		helper   bool
	}{
		{"no public URL", []Option{WithLogHelper(testHelper)}, &logTracker{}, false, false},
		{"no log helper", []Option{WithPublicURL(testPublicURL), WithLogHelper(logship.Helper{})}, &logTracker{}, true, false},
		{"token unavailable", []Option{WithPublicURL(testPublicURL), WithLogHelper(testHelper)}, &logTracker{err: errors.New("database unavailable")}, true, true},
		{"tracker without logs", []Option{WithPublicURL(testPublicURL), WithLogHelper(testHelper)}, &slowReservation{}, true, true},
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
				b := withOptions(t, testBuilder(builds, img), tc.opts...)
				got, err := b.BuildTracked(t.Context(), testRequest, tc.tracker)
				if err != nil || got.CommitSHA != testSHA {
					t.Fatalf("BuildTracked = %+v, %v", got, err)
				}
				var logEnv []string
				for _, v := range input.EnvironmentVariablesOverride {
					if name := aws.ToString(v.Name); strings.HasPrefix(name, "LIFTOFF_LOG_") {
						logEnv = append(logEnv, name+"="+aws.ToString(v.Value))
					}
				}
				var spec struct {
					Env struct {
						ExportedVariables []string `json:"exported-variables"`
					}
					Phases map[string]any
				}
				if err := json.Unmarshal([]byte(aws.ToString(input.BuildspecOverride)), &spec); err != nil {
					t.Fatal(err)
				}
				phases := slices.Sorted(maps.Keys(spec.Phases))
				wantEnv, wantPhases := []string(nil), []string{"build"}
				wantExported := []string{"LIFTOFF_COMMIT", "LIFTOFF_FAILURE", "LIFTOFF_FAILURE_CODE", "LIFTOFF_RESULT"}
				if tc.intended {
					wantEnv, wantPhases = []string{"LIFTOFF_LOG_URL=" + testLogURL}, []string{"build", "post_build", "pre_build"}
					wantExported = append(wantExported, "LIFTOFF_FAILURE_CLASSIFIED", "LIFTOFF_LOG_HELPER_FAILURE")
				}
				if tc.helper {
					wantEnv = append(wantEnv, "LIFTOFF_LOG_HELPER_IMAGE="+testHelper.Image, "LIFTOFF_LOG_HELPER_SHA256="+testHelperSHA)
				}
				if !slices.Equal(logEnv, wantEnv) || !slices.Equal(phases, wantPhases) || !slices.Equal(spec.Env.ExportedVariables, wantExported) {
					t.Fatalf("log settings %q, phases %q, exported %q; want %q, %q, %q", logEnv, phases, spec.Env.ExportedVariables,
						wantEnv, wantPhases, wantExported)
				}
			})
		})
	}
}

// 공개 주소는 경로 없는 https 주소만 받는다.
func TestWithPublicURL(t *testing.T) {
	for _, value := range []string{"http://liftoff.example.com", "https://liftoff.example.com/app", "https://liftoff.example.com?x=1",
		"liftoff.example.com", "https://user@liftoff.example.com", "https://"} {
		if err := WithPublicURL(value)(&Builder{}); err == nil {
			t.Fatalf("WithPublicURL(%q) accepted an address that is not https without a path", value)
		}
	}
	for _, value := range []string{"", testPublicURL, testPublicURL + "/"} {
		if err := WithPublicURL(value)(&Builder{}); err != nil {
			t.Fatalf("WithPublicURL(%q) = %v", value, err)
		}
	}
}

// scriptFailure는 빌드 스크립트가 reason과 code로 실패한 CodeBuild 빌드다. classified는 LIFTOFF_FAILURE_CLASSIFIED다.
func scriptFailure(code, reason string, classified ...string) cb.Build {
	build := cb.Build{BuildStatus: cb.StatusTypeSucceeded, ExportedEnvironmentVariables: []cb.ExportedEnvironmentVariable{
		{Name: aws.String("LIFTOFF_RESULT"), Value: aws.String("failed")},
		{Name: aws.String("LIFTOFF_FAILURE_CODE"), Value: aws.String(code)},
		{Name: aws.String("LIFTOFF_FAILURE"), Value: aws.String(base64.StdEncoding.EncodeToString([]byte(reason)))},
	}}
	for _, v := range classified {
		build.ExportedEnvironmentVariables = append(build.ExportedEnvironmentVariables,
			cb.ExportedEnvironmentVariable{Name: aws.String("LIFTOFF_FAILURE_CLASSIFIED"), Value: aws.String(v)})
	}
	return build
}

// 로그를 켠 빌드의 실패: 로그 처리기가 원문으로 분류해 코드를 정하고 가린 요약을 보낸다. 서버는 그 코드를 쓰고 요약은
// 다시 가린다. 처리기가 분류하지 못한 빌드는 출력 없이, 코드 없이(면제) 보낸다.
func TestBuildFailureFromLogHelper(t *testing.T) {
	for _, tc := range []struct {
		name, code, reason string
		wantCode           deploy.ReasonCode
		wantReason, output string
	}{
		{"user failure", "build_failed", "docker build failed: step [redacted]\nERROR: exit code: 2", deploy.BuildFailed,
			"docker build failed: step [redacted]\nERROR: exit code: 2", "step [redacted]\nERROR: exit code: 2"},
		{"user failure whose summary looks like a platform problem", "build_failed", "docker build failed: connection refused [redacted] a non-zero code 1",
			deploy.BuildFailed, "docker build failed: connection refused [redacted] a non-zero code 1", "connection refused [redacted] a non-zero code 1"},
		{"platform problem behind a format rule", "", "docker build failed: [redacted] refused", "", "docker build failed: [redacted] refused", ""},
		{"summary redacted again", "build_failed", "docker build failed: step token=abcdef", deploy.BuildFailed,
			"docker build failed: step [redacted]", "step [redacted]"},
		{"user failure without a summary", "build_failed", "docker build failed", deploy.BuildFailed, "docker build failed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := testBuilder(fakeBuilds{}, fakeImages{}).readResult(scriptFailure(tc.code, tc.reason, "1"), testRequest)
			var f *deploy.Failure
			if !errors.As(err, &f) || f.Code != tc.wantCode || f.Reason != tc.wantReason {
				t.Fatalf("failure = %+v, want code %q reason %q", f, tc.wantCode, tc.wantReason)
			}
			if tc.wantCode == deploy.BuildFailed && (f.Detail == nil || f.Detail.Output != tc.output) {
				t.Fatalf("detail = %+v, want output %q", f.Detail, tc.output)
			}
		})
	}
	// 처리기가 없거나 도중에 끝나 분류하지 못한 실패는 Liftoff 쪽 실패로 면제한다.
	_, err := testBuilder(fakeBuilds{}, fakeImages{}).readResult(scriptFailure("", "docker build failed"), testRequest)
	var f *deploy.Failure
	if !errors.As(err, &f) || f.Code != "" || buildTiming(cb.Build{}, err).Waived != true {
		t.Fatalf("unclassified failure = %+v, want it exempt", f)
	}
}

// build 단계가 끝난 뒤(post_build에서 로그를 마저 보내는 동안) 멈춘 빌드는 build 단계의 결과로 사용량을 정한다. 결과를
// 읽지 못하거나 Liftoff 쪽 실패면 면제하고, 사용자 실패면 build 단계까지의 시간을 쓴다.
func TestBuildStoppedDuringPostBuild(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) *time.Time { v := start.Add(time.Duration(s) * time.Second); return &v }
	stopped := func(exported cb.Build) cb.Build {
		exported.Id, exported.BuildComplete, exported.BuildStatus = aws.String("build"), true, cb.StatusTypeStopped
		exported.StartTime, exported.EndTime = at(0), at(130)
		exported.Phases = []cb.BuildPhase{
			{PhaseType: cb.BuildPhaseTypeBuild, PhaseStatus: cb.StatusTypeSucceeded, StartTime: at(2), EndTime: at(120)},
			{PhaseType: cb.BuildPhaseTypePostBuild, PhaseStatus: cb.StatusTypeStopped, StartTime: at(120), EndTime: at(130)},
		}
		return exported
	}
	for _, tc := range []struct {
		name   string
		build  cb.Build
		waived bool
	}{
		{"platform failure", stopped(scriptFailure("", "docker build failed: Cannot connect to the Docker daemon")), true},
		{"no result", stopped(cb.Build{}), true},
		{"user failure", stopped(scriptFailure("build_failed", "docker build failed: ERROR: exit code: 2")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := testBuilder(fakeBuilds{poll: func(context.Context, string) (cb.Build, error) { return tc.build, nil }}, fakeImages{})
			done, timing, err := b.BuildFinished(t.Context(), "build")
			if err != nil || !done || timing.Waived != tc.waived || !timing.FinishedAt.Equal(*at(120)) {
				t.Fatalf("timing = %+v, %v; want waived %v until the build phase ended", timing, err, tc.waived)
			}
		})
	}
}

// 빌드 사용량 구간은 pre_build가 끝난 때부터 build 단계가 끝난 때까지다. 처리기를 받는 시간과 로그를 마저 보내는 시간은
// 넣지 않고, 사용량의 월은 build 단계가 실제로 끝난 때를 따른다. pre_build 끝을 모르면 기존처럼 QUEUED 시간만 뺀다.
func TestBuildTimingUsesBuildPhaseInterval(t *testing.T) {
	// 한국 시간 2026-01-01 00:00:20에 build 단계가 끝났고, 처리기를 받는 데 40초가 걸렸다.
	start := time.Date(2025, 12, 31, 14, 58, 0, 0, time.UTC)
	at := func(s int) *time.Time { v := start.Add(time.Duration(s) * time.Second); return &v }
	build := cb.Build{StartTime: at(0), EndTime: at(160), Phases: []cb.BuildPhase{
		{PhaseType: cb.BuildPhaseTypeQueued, StartTime: at(0), EndTime: at(30)},
		{PhaseType: cb.BuildPhaseTypePreBuild, StartTime: at(40), EndTime: at(80)},
		{PhaseType: cb.BuildPhaseTypeBuild, StartTime: at(80), EndTime: at(140)},
		{PhaseType: cb.BuildPhaseTypePostBuild, StartTime: at(140), EndTime: at(150)},
	}}
	got := buildTiming(build, nil)
	if got.Waived || !got.StartedAt.Equal(*at(80)) || !got.FinishedAt.Equal(*at(140)) || got.Minutes() != 1 {
		t.Fatalf("timing = %+v (%d minutes), want from the end of pre_build to the end of the build phase", got, got.Minutes())
	}
	// 시각 없는 단계만 있으면 기존 계산이다.
	build.Phases = []cb.BuildPhase{{PhaseType: cb.BuildPhaseTypeQueued, StartTime: at(0), EndTime: at(30)},
		{PhaseType: cb.BuildPhaseTypePreBuild}, {PhaseType: cb.BuildPhaseTypeBuild}}
	if got := buildTiming(build, nil); got.Waived || !got.StartedAt.Equal(*at(30)) || !got.FinishedAt.Equal(*at(160)) {
		t.Fatalf("timing without phase times = %+v, want the queue time left out", got)
	}
}

// 로그를 켠 빌드가 처리기 없이 돌았다고 알리면 서버는 배포 번호와 까닭을 담은 경고를 한 번 남기고, 그렇지 않으면 남기지
// 않는다. 빌드 결과는 경고와 상관없다.
func TestBuildWarnsWithoutLogHelper(t *testing.T) {
	withHelperFailure := func(build cb.Build, reason string) cb.Build {
		if reason != "" {
			build.ExportedEnvironmentVariables = append(build.ExportedEnvironmentVariables,
				cb.ExportedEnvironmentVariable{Name: aws.String("LIFTOFF_LOG_HELPER_FAILURE"), Value: aws.String(reason)})
		}
		build.Id = aws.String("build-1")
		return build
	}
	for _, tc := range []struct{ name, exported, want string }{
		{"helper ran", "", ""},
		{"fetch timed out", "fetch_timeout", "fetch_timeout"},
		{"helper died", "run_failed", "run_failed"},
		{"unexpected value", "secret output", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			b := testBuilder(fakeBuilds{}, fakeImages{})
			b.log = slog.New(slog.NewJSONHandler(&log, nil))
			if _, err := b.readResult(withHelperFailure(completed(), tc.exported), testRequest); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if strings.Contains(log.String(), "build ran without log helper") {
					t.Fatalf("unexpected warning: %s", log.String())
				}
				return
			}
			var record struct {
				Level, Msg, Reason string
				DeploymentID       int64  `json:"deployment_id"`
				BuildID            string `json:"build_id"`
			}
			if err := json.Unmarshal(log.Bytes(), &record); err != nil {
				t.Fatalf("want one record, got %q: %v", log.String(), err)
			}
			if record.Level != "WARN" || record.Msg != "build ran without log helper" || record.Reason != tc.want ||
				record.DeploymentID != testRequest.DeploymentID || record.BuildID != "build-1" {
				t.Fatalf("record = %+v, want reason %q", record, tc.want)
			}
		})
	}
}

// 7단위 기준 17·20: 주인이 있는 앱의 빌드에는 자격 증명을 받을 주소만 넘긴다. 콘솔에 보이는 환경 변수에는 자격 증명도, 그것을 받을 수
// 있는 토큰도 없다. 로그 처리기가 없어도 넘기고, 공개 주소가 없거나 자격 증명이 필요 없는 앱(토큰 API)이면 넘기지 않는다.
func TestBuildPassesSourceURL(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opts  []Option
		needs bool
		want  string
	}{
		{"with logs", []Option{WithPublicURL(testPublicURL), WithLogHelper(testHelper)}, true, testPublicURL + "/build/v1/source-credential"},
		{"no log helper", []Option{WithPublicURL(testPublicURL)}, true, testPublicURL + "/build/v1/source-credential"},
		{"no public URL", nil, true, ""},
		{"not needed", []Option{WithPublicURL(testPublicURL)}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var input *codebuild.StartBuildInput
				builds := fakeBuilds{
					start: func(_ context.Context, in *codebuild.StartBuildInput) (*codebuild.StartBuildOutput, error) {
						input = in
						return accepted("built"), nil
					},
					poll: func(context.Context, string) (cb.Build, error) {
						build := scriptFailure("access_lost", "repository access lost", "")
						build.BuildComplete = true
						return build, nil
					},
				}
				req := testRequest
				req.NeedsSourceCredential = tc.needs
				req.SourceCredential = func(context.Context) (string, error) { return "source-credential", nil }
				_, err := withOptions(t, testBuilder(builds, fakeImages{}), tc.opts...).BuildTracked(t.Context(), req, &logTracker{})
				var f *deploy.Failure
				if !errors.As(err, &f) || f.Code != deploy.AccessLost {
					t.Fatalf("BuildTracked error = %v, want access lost", err)
				}
				if got := envValue(input, "LIFTOFF_SOURCE_URL"); got != tc.want {
					t.Errorf("source URL = %q, want %q", got, tc.want)
				}
				for _, v := range input.EnvironmentVariablesOverride {
					name := aws.ToString(v.Name)
					if strings.Contains(aws.ToString(v.Value), "source-credential") && name != "LIFTOFF_SOURCE_URL" ||
						strings.Contains(name, "TOKEN") && name != "LIFTOFF_LOG_TOKEN" {
						t.Errorf("the build environment has %s", name)
					}
				}
			})
		})
	}
}
