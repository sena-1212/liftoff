// Package awsbuild는 CodeBuild로 이미지를 만들고 ECR에서 보관한다.
package awsbuild

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/sena-1212/liftoff/internal/logship"
)

const (
	DefaultBuildTimeout = 20 * time.Minute
	buildAllowance      = 20 * time.Minute // 소스 받기, 게시, 로그인과 환경 준비 시간이다.
	MaxBuildTimeout     = 2160*time.Minute - buildAllowance
	callTimeout         = 30 * time.Second
)

type buildAPI interface {
	StartBuild(context.Context, *codebuild.StartBuildInput, ...func(*codebuild.Options)) (*codebuild.StartBuildOutput, error)
	BatchGetBuilds(context.Context, *codebuild.BatchGetBuildsInput, ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error)
	StopBuild(context.Context, *codebuild.StopBuildInput, ...func(*codebuild.Options)) (*codebuild.StopBuildOutput, error)
}

type imageAPI interface {
	DeleteRepository(context.Context, *ecr.DeleteRepositoryInput, ...func(*ecr.Options)) (*ecr.DeleteRepositoryOutput, error)
	DescribeRepositories(context.Context, *ecr.DescribeRepositoriesInput, ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error)
	CreateRepository(context.Context, *ecr.CreateRepositoryInput, ...func(*ecr.Options)) (*ecr.CreateRepositoryOutput, error)
	DescribeImages(context.Context, *ecr.DescribeImagesInput, ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error)
	BatchDeleteImage(context.Context, *ecr.BatchDeleteImageInput, ...func(*ecr.Options)) (*ecr.BatchDeleteImageOutput, error)
}

type Builder struct {
	builds   buildAPI
	images   imageAPI
	log      *slog.Logger
	project  string
	registry registry
	timeout  time.Duration
	// logURL은 빌드가 로그 토큰을 받아 조각을 보내고 저장소 자격 증명을 받는 서버의 빌드 API 주소(https://<서버>/build/v1)다. 비어 있으면
	// 로그를 끈 빌드이고, 저장소를 인증 없이 받는다.
	logURL string
	// stsURL은 빌드의 신원을 묻는 AWS STS 주소다.
	stsURL string
	// helper는 빌드가 pre_build에서 받아 쓰는 로그 처리기 이미지다. 비어 있으면 로그를 켠 빌드도 처리기 없이 돈다(로그를
	// 보내지 않고 가리기 전 출력을 남기지 않는다).
	helper logship.Helper
}

// Option은 New의 선택 설정이다.
type Option func(*Builder) error

// WithPublicURL은 CodeBuild가 빌드 로그를 보내고 저장소 자격 증명을 받을 Liftoff 서버의 공개 주소(https, 경로 없음)다. 모든
// 인스턴스에 같은 값을 넣는다. 비어 있으면 빌드 로그를 보내지 않고 비공개 저장소를 받지 못한다.
func WithPublicURL(publicURL string) Option {
	return func(b *Builder) error {
		if publicURL == "" {
			return nil
		}
		u, err := url.Parse(publicURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
			return fmt.Errorf("LIFTOFF_PUBLIC_URL must be an https address without a path")
		}
		b.logURL = "https://" + u.Host + "/build/v1"
		return nil
	}
}

// WithLogHelper는 CodeBuild가 받아 쓰는 빌드 로그 처리기 이미지다(cmd/liftoff-buildlog, linux/amd64). pre_build가 ECR에서
// 받아 바이너리를 꺼내고 helper.SHA256으로 확인한다. 비어 있으면 빌드 로그를 보내지 않는다.
func WithLogHelper(helper logship.Helper) Option {
	return func(b *Builder) error {
		b.helper = helper
		return nil
	}
}

var (
	registryHost   = regexp.MustCompile(`^([0-9]{12})\.dkr\.ecr\.([a-z0-9]+(?:-[a-z0-9]+)+)\.amazonaws\.com$`)
	repositoryName = regexp.MustCompile(`^[a-z][a-z0-9]*(?:(?:\.|__?|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|__?|-+)[a-z0-9]+)*)*$`)
	appNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)
)

type registry struct {
	host, account, prefix string
}

func parseRegistry(value, region string) (registry, error) {
	host, prefix, _ := strings.Cut(value, "/")
	match := registryHost.FindStringSubmatch(host)
	// 가장 긴 앱 ID와 이름도 256자 안에 들어가야 한다.
	if match == nil || match[2] != region || !repositoryName.MatchString(prefix) || len(prefix) > 256-1-19-1-32 {
		return registry{}, fmt.Errorf("LIFTOFF_AWS_APP_REGISTRY must be an ECR registry in AWS_REGION with a valid repository prefix")
	}
	return registry{host: host, account: match[1], prefix: prefix}, nil
}

func (r registry) repository(appID int64, appName string) (string, error) {
	if appID <= 0 || !appNamePattern.MatchString(appName) {
		return "", fmt.Errorf("invalid app ID or name for ECR")
	}
	return fmt.Sprintf("%s/%d-%s", r.prefix, appID, appName), nil
}

// New는 AWS 클라이언트를 구성한다. 자격 증명은 첫 호출부터 SDK가 읽고 갱신한다.
func New(ctx context.Context, region, project, appRegistry string, timeout time.Duration, log *slog.Logger, opts ...Option) (*Builder, error) {
	if region == "" || strings.TrimSpace(region) != region {
		return nil, fmt.Errorf("AWS_REGION is required")
	}
	if strings.TrimSpace(project) == "" || strings.TrimSpace(project) != project {
		return nil, fmt.Errorf("LIFTOFF_AWS_BUILD_PROJECT is required")
	}
	if timeout < time.Second || timeout > MaxBuildTimeout {
		return nil, fmt.Errorf("LIFTOFF_BUILD_TIMEOUT must be between 1s and %s", MaxBuildTimeout)
	}
	reg, err := parseRegistry(appRegistry, region)
	if err != nil {
		return nil, err
	}
	cfg, err := loadAWSConfig(ctx, region)
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	b := &Builder{
		builds: codebuild.NewFromConfig(cfg), images: ecr.NewFromConfig(cfg), log: log,
		project: project, registry: reg, timeout: timeout, stsURL: "https://sts." + region + ".amazonaws.com/",
	}
	for _, opt := range opts {
		if err := opt(b); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func loadAWSConfig(ctx context.Context, region string, optFns ...func(*config.LoadOptions) error) (aws.Config, error) {
	return config.LoadDefaultConfig(ctx, append(optFns, config.WithRegion(region))...)
}
