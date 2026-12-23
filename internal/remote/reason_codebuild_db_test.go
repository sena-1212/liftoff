//go:build liftoff_test

package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	et "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/sena-1212/liftoff/internal/awsbuild"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// fakeCodeBuild는 CodeBuild SDK 가짜다. 시작한 빌드는 바로 끝나고 outcome의 결과를 알린다.
type fakeCodeBuild struct {
	outcome codeBuildOutcome
	// running이 있으면 빌드가 끝나기 전에 그 빌드의 ID와 요청으로 부른다.
	running func(string, *codebuild.StartBuildInput)

	mu     sync.Mutex
	inputs map[string]*codebuild.StartBuildInput
}

func (f *fakeCodeBuild) StartBuild(_ context.Context, in *codebuild.StartBuildInput, _ ...func(*codebuild.Options)) (*codebuild.StartBuildOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("liftoff:%d", len(f.inputs)+1)
	f.inputs[id] = in
	return &codebuild.StartBuildOutput{Build: &cb.Build{Id: aws.String(id)}}, nil
}

func requestEnv(in *codebuild.StartBuildInput, name string) string {
	for _, v := range in.EnvironmentVariablesOverride {
		if aws.ToString(v.Name) == name {
			return aws.ToString(v.Value)
		}
	}
	return ""
}

func (f *fakeCodeBuild) BatchGetBuilds(_ context.Context, in *codebuild.BatchGetBuildsInput, _ ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := in.Ids[0]
	start, ok := f.inputs[id]
	if !ok {
		return &codebuild.BatchGetBuildsOutput{BuildsNotFound: []string{id}}, nil
	}
	if f.running != nil {
		f.running(id, start)
	}
	end := time.Now()
	build := cb.Build{Id: aws.String(id), BuildComplete: true, BuildStatus: cb.StatusTypeSucceeded,
		StartTime: aws.Time(end.Add(-30 * time.Second)), EndTime: aws.Time(end)}
	env := map[string]string{"LIFTOFF_RESULT": "succeeded", "LIFTOFF_COMMIT": requestEnv(start, "LIFTOFF_REQUEST_COMMIT")}
	switch {
	case f.outcome.broken:
		build.BuildStatus, env = cb.StatusTypeFailed, nil
		build.Phases = []cb.BuildPhase{{PhaseType: cb.BuildPhaseTypeBuild, PhaseStatus: cb.StatusTypeFailed}}
	case f.outcome.env != nil:
		env = f.outcome.env
	}
	for name, value := range env {
		build.ExportedEnvironmentVariables = append(build.ExportedEnvironmentVariables, cb.ExportedEnvironmentVariable{Name: aws.String(name), Value: aws.String(value)})
	}
	return &codebuild.BatchGetBuildsOutput{Builds: []cb.Build{build}}, nil
}

func (f *fakeCodeBuild) StopBuild(context.Context, *codebuild.StopBuildInput, ...func(*codebuild.Options)) (*codebuild.StopBuildOutput, error) {
	return &codebuild.StopBuildOutput{}, nil
}

// fakeECR은 ECR SDK 가짜다. 저장소는 있고, 어떤 태그를 물어도 같은 다이제스트로 답한다.
type fakeECR struct{}

func (fakeECR) DescribeRepositories(context.Context, *ecr.DescribeRepositoriesInput, ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error) {
	return &ecr.DescribeRepositoriesOutput{Repositories: []et.Repository{{ImageTagMutability: et.ImageTagMutabilityImmutable}}}, nil
}

func (fakeECR) DescribeImages(context.Context, *ecr.DescribeImagesInput, ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error) {
	return &ecr.DescribeImagesOutput{ImageDetails: []et.ImageDetail{{ImageDigest: aws.String("sha256:" + strings.Repeat("b", 64))}}}, nil
}

func (fakeECR) CreateRepository(context.Context, *ecr.CreateRepositoryInput, ...func(*ecr.Options)) (*ecr.CreateRepositoryOutput, error) {
	return nil, errors.New("not used")
}

func (fakeECR) DeleteRepository(context.Context, *ecr.DeleteRepositoryInput, ...func(*ecr.Options)) (*ecr.DeleteRepositoryOutput, error) {
	return nil, errors.New("not used")
}

func (fakeECR) BatchDeleteImage(context.Context, *ecr.BatchDeleteImageInput, ...func(*ecr.Options)) (*ecr.BatchDeleteImageOutput, error) {
	return nil, errors.New("not used")
}

// codeBuilder는 SDK 가짜를 연결한 실제 CodeBuild 빌더다. 빌드 제한 시간은 로컬 Docker 방식의 시험과 같은 20분이다.
func codeBuilder(t *testing.T, outcome codeBuildOutcome) *awsbuild.Builder {
	t.Helper()
	b, err := awsbuild.NewWithClients(&fakeCodeBuild{outcome: outcome, inputs: map[string]*codebuild.StartBuildInput{}}, fakeECR{},
		"ap-southeast-2", "liftoff", testRegistryHost+"/liftoff-apps", 20*time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 기준 10~14·16(CodeBuild 방식): TestUserAPIReasonsLocalDocker와 같은 실패를 CodeBuild 응답으로 만들면 같은 코드·같은 가린 출력이다.
// 시작·전환·빌드 전 확인은 두 방식이 같은 에이전트와 GitHub를 쓴다.
func TestUserAPIReasonsCodeBuild(t *testing.T) {
	for _, c := range reasonCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runReasonCase(t, c, codeBuilder(t, c.codebuild))
		})
	}
}

func TestStoredBuildSecretsCodeBuild(t *testing.T) {
	raw := "docker build failed: x" + testAccount + "x " + base64Text(testAccount) + "\nlast error"
	checkStoredBuildSecrets(t, codeBuilder(t, scriptFailure(raw, deploy.BuildFailed)), nil, testAccount)
}

// 7단위 기준 2·16: 러너가 시작한 사용자 앱의 CodeBuild 빌드에는 자격 증명을 받을 주소가 있고, 그 빌드 ID는 빌드가 도는 동안만 그 앱의
// 저장소를 가리킨다. 배포가 끝나면 받을 수 없다.
func TestCodeBuildSource(t *testing.T) {
	type seen struct {
		id, url string
		check   store.AccessCheck
		err     error
	}
	var st atomic.Pointer[store.Store]
	polled := make(chan seen, 10)
	builds := &fakeCodeBuild{inputs: map[string]*codebuild.StartBuildInput{}, running: func(id string, in *codebuild.StartBuildInput) {
		check, err := st.Load().ExternalSourceBuild(context.Background(), id)
		polled <- seen{id, requestEnv(in, "LIFTOFF_SOURCE_URL"), check, err}
	}}
	b, err := awsbuild.NewWithClients(builds, fakeECR{}, "ap-southeast-2", "liftoff", testRegistryHost+"/liftoff-apps", 20*time.Minute,
		slog.New(slog.NewTextHandler(io.Discard, nil)), awsbuild.WithPublicURL("https://liftoff.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	f := startUserRunner(t, false, func(r *Runner) { r.Builder = b })
	st.Store(f.st)
	owner, _ := f.user(1, "owner")
	app := f.userApp(owner, "site")
	got := <-polled
	if got.err != nil || got.url == "" || got.check.AppID != app.ID || got.check.RepoID == 0 {
		t.Fatalf("source while building = %+v, want the repository of app %d", got, app.ID)
	}
	f.eventually("the first deployment serves", func() bool { return f.deployment(app.Last.ID).Status == store.StatusSucceeded })
	if _, err := f.st.ExternalSourceBuild(t.Context(), got.id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("source after the deployment = %v, want %v", err, store.ErrNotFound)
	}
}
