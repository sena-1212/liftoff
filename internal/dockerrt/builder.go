package dockerrt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// Builder는 git으로 저장소를 받아 docker build로 이미지를 만든다. deploy.Builder를 구현한다.
type Builder struct {
	// CloneTimeout과 BuildTimeout을 넘기면 그 작업을 중단하고 빌드 단계 실패로 돌려준다.
	// 멈춘 빌드가 그 앱의 작업 차례를 계속 잡지 않게 한다.
	CloneTimeout time.Duration
	BuildTimeout time.Duration
	// WorkDir은 저장소를 받을 임시 폴더를 만드는 곳이다. 비어 있으면 시스템 임시 폴더를 쓴다.
	WorkDir string
}

var _ deploy.Builder = (*Builder)(nil)

const (
	defaultCloneTimeout = 5 * time.Minute
	defaultBuildTimeout = 20 * time.Minute
	outputTailBytes     = 2000
)

// queryTimeout은 빌드 안의 짧은 조회(이미지 확인, 커밋 확인) 한 번을 기다리는 시간이다(kubelet runtimeRequestTimeout의
// 기본값, 에이전트의 호출당 제한 시간과 같다). Docker 데몬이 응답하지 않아도 빌드 명령이 실행 중으로 계속 남지 않게 한다.
// 시험에서 줄일 수 있게 변수로 둔다.
var queryTimeout = 2 * time.Minute

// Build는 req의 커밋을 받아 그 안의 Dockerfile로 이미지를 만들고 이미지 ID를 돌려준다.
func (b *Builder) Build(ctx context.Context, req deploy.BuildRequest) (string, error) {
	dir, err := os.MkdirTemp(b.WorkDir, "liftoff-build-")
	if err != nil {
		return "", fmt.Errorf("create build directory: %w", err)
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "src")

	if err := b.fetchSource(ctx, req, src); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(src, "Dockerfile")); errors.Is(err, os.ErrNotExist) {
		return "", deploy.Failf("Dockerfile not found at commit %s", req.CommitSHA)
	} else if err != nil {
		return "", fmt.Errorf("stat Dockerfile: %w", err)
	}

	tag := fmt.Sprintf("liftoff-%s:%d", req.AppName, req.DeploymentID)
	if err := b.run(ctx, b.buildTimeout(), "docker build", "",
		"docker", "build", "--quiet",
		"--tag", tag,
		"--build-arg", "LIFTOFF_COMMIT_SHA="+req.CommitSHA,
		"--build-arg", "LIFTOFF_DEPLOYMENT_ID="+strconv.FormatInt(req.DeploymentID, 10),
		"--label", LabelApp+"="+req.AppName,
		"--label", LabelDeploymentID+"="+strconv.FormatInt(req.DeploymentID, 10),
		src); err != nil {
		return "", err
	}
	out, err := query(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", tag)
	if err != nil {
		return "", fmt.Errorf("inspect built image %s: %w", tag, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// gitProtocols는 등록 때 허용한 전송 방식(http, https, file)만 쓰게 하는 git 설정이다.
var gitProtocols = []string{
	"-c", "protocol.allow=never",
	"-c", "protocol.file.allow=always",
	"-c", "protocol.http.allow=always",
	"-c", "protocol.https.allow=always",
}

// fetchSource는 req의 브랜치를 src에 받고 req의 커밋으로 checkout한다.
func (b *Builder) fetchSource(ctx context.Context, req deploy.BuildRequest, src string) error {
	// 저장소 주소와 브랜치는 "--" 뒤의 독립 인자로 넘겨 옵션으로 읽히지 않게 한다.
	if err := b.run(ctx, b.cloneTimeout(), "fetch repository", "",
		"git", slices.Concat(gitProtocols, []string{
			"clone", "--quiet", "--no-checkout", "--single-branch", "--branch", req.Branch,
			"--", req.RepoURL, src})...); err != nil {
		return err
	}
	// 단일 브랜치 clone에는 지금 그 브랜치에서 닿는 커밋만 온다. 대기하는 동안 브랜치가 강제 푸시되면 배포할 커밋이
	// 빠지므로 그 커밋을 SHA로 더 받는다. 원격이 주지 않으면 git의 오류와 함께 빌드 단계 실패가 된다.
	if _, err := query(ctx, "git", "-C", src, "cat-file", "-e", req.CommitSHA+"^{commit}"); err != nil {
		// 제한 시간을 넘겼거나 중단됐으면 커밋이 없다는 뜻이 아니다.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return fmt.Errorf("check commit %s: %w", req.CommitSHA, err)
		}
		if err := b.run(ctx, b.cloneTimeout(), "fetch commit "+req.CommitSHA, src,
			"git", slices.Concat(gitProtocols, []string{
				"fetch", "--quiet", "--no-tags", "--", "origin", req.CommitSHA})...); err != nil {
			return err
		}
	}
	return b.run(ctx, b.cloneTimeout(), "check out commit "+req.CommitSHA, src,
		"git", "checkout", "--quiet", "--detach", req.CommitSHA, "--")
}

func (b *Builder) cloneTimeout() time.Duration {
	if b.CloneTimeout > 0 {
		return b.CloneTimeout
	}
	return defaultCloneTimeout
}

func (b *Builder) buildTimeout() time.Duration {
	if b.BuildTimeout > 0 {
		return b.BuildTimeout
	}
	return defaultBuildTimeout
}

// run은 명령을 제한 시간 안에서 실행한다. 명령이 실패하거나 시간을 넘기면 확실한 실패(deploy.Failure)로,
// 호출한 쪽이 중단했으면 일반 오류로 돌려준다.
func (b *Builder) run(ctx context.Context, timeout time.Duration, what, dir, name string, args ...string) error {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	cmd.WaitDelay = 5 * time.Second

	err := cmd.Run()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("%s interrupted: %w", what, ctx.Err())
	case runCtx.Err() != nil:
		return deploy.Failf("%s timed out after %s", what, timeout)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return deploy.Failf("%s failed: %s", what, tail(output.String()))
	}
	return fmt.Errorf("%s: %w", what, err) // 명령을 시작하지 못했다(git이나 docker가 없음)
}

// query는 아무것도 바꾸지 않는 조회 명령을 queryTimeout 안에서 실행하고 표준 출력을 돌려준다.
// 시간을 넘기거나 호출한 쪽이 중단했으면 그 context 오류를 돌려준다.
func query(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

// tail은 출력의 끝부분만 남긴다. 실패 이유로 기록한다.
func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > outputTailBytes {
		s = "..." + s[len(s)-outputTailBytes:]
	}
	if s == "" {
		return "(no output)"
	}
	return s
}
