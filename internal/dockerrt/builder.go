package dockerrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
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
	// SecretEnv에 등록한 설정은 자식 환경에서 빼고 실패 출력에서도 가린다.
	SecretEnv map[string]string
	// CloneTimeout과 BuildTimeout을 넘기면 그 작업을 중단하고 빌드 단계 실패로 돌려준다.
	// 멈춘 빌드가 그 앱의 작업 차례를 계속 잡지 않게 한다.
	CloneTimeout time.Duration
	BuildTimeout time.Duration
	// QueryTimeout은 빌드 안의 짧은 조회(커밋 확인) 한 번을 기다리는 시간이다. 조회가 돌아오지 않아도
	// 빌드 명령이 실행 중으로 계속 남지 않게 한다.
	QueryTimeout time.Duration
	// WorkDir은 저장소를 받을 임시 폴더를 만드는 곳이다. 비어 있으면 시스템 임시 폴더를 쓴다.
	WorkDir string
}

var _ deploy.Builder = (*Builder)(nil)

const (
	defaultCloneTimeout = 5 * time.Minute
	defaultBuildTimeout = 20 * time.Minute
	// kubelet runtimeRequestTimeout의 기본값, 에이전트의 호출당 제한 시간과 같다.
	defaultQueryTimeout = 2 * time.Minute
	// accessCheckTimeout은 소스를 받지 못했을 때 접근이 끊긴 것인지 확인하는 시간이다.
	accessCheckTimeout = 30 * time.Second
)

// Build는 커밋을 받아 그 안의 Dockerfile로 이미지를 만들고 이미지 ID와 커밋 SHA를 돌려준다.
func (b *Builder) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	dir, err := os.MkdirTemp(b.WorkDir, "liftoff-build-")
	if err != nil {
		return deploy.BuildResult{}, fmt.Errorf("create build directory: %w", err)
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "src")

	setStage(req.Log, deploy.LogStageSource)
	commitSHA, err := b.fetchSource(ctx, req, src)
	if err != nil {
		return deploy.BuildResult{}, err
	}
	result := deploy.BuildResult{CommitSHA: commitSHA}
	setStage(req.Log, deploy.LogStageBuild)
	if _, err := os.Stat(filepath.Join(src, "Dockerfile")); errors.Is(err, os.ErrNotExist) {
		return result, deploy.Failf("Dockerfile not found at commit %s", commitSHA).WithCode(deploy.DockerfileMissing)
	} else if err != nil {
		return result, fmt.Errorf("stat Dockerfile: %w", err)
	}

	// 같은 배포의 빌드가 둘 돌 수 있다(차례를 잃은 서버의 빌드가 에이전트에서 이어지는 동안 다시 시도한 빌드).
	// 태그는 빌드마다 새로 만들어 다른 빌드가 같은 태그를 옮기지 못하게 한다. Docker는 ID로 지울 때도 그 ID의 태그를
	// 이름으로 지우므로, 태그가 겹치면 정리가 다른 빌드의 새 이미지에서 태그를 뗄 수 있다.
	// 이미지 ID도 태그로 조회하지 않고 이 빌드가 --iidfile로 적은 파일에서 읽는다.
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return result, fmt.Errorf("generate image tag: %w", err)
	}
	tag := fmt.Sprintf("liftoff-%s:%d-%s", req.AppName, req.DeploymentID, hex.EncodeToString(suffix))
	iidFile := filepath.Join(dir, "image-id")
	args := []string{"build", "--progress=plain",
		"--tag", tag,
		"--iidfile", iidFile,
		"--build-arg", "LIFTOFF_COMMIT_SHA=" + commitSHA,
		"--build-arg", "LIFTOFF_DEPLOYMENT_ID=" + strconv.FormatInt(req.DeploymentID, 10),
		"--label", LabelApp + "=" + req.AppName,
		"--label", LabelDeploymentID + "=" + strconv.FormatInt(req.DeploymentID, 10),
	}
	// 옛 서버가 보내지 않은 앱 ID는 이미지에 기록하지 않는다.
	if req.AppID != 0 {
		args = append(args, "--label", LabelAppID+"="+strconv.FormatInt(req.AppID, 10))
	}
	for k, v := range resourceLabels(nil) {
		args = append(args, "--label", k+"="+v)
	}
	if err := b.runTo(ctx, req.Log, b.buildTimeout(), "docker build", "", "docker", append(args, src)...); err != nil {
		return result, err
	}
	data, err := os.ReadFile(iidFile) // #nosec G304 -- 이 빌드가 만든 임시 폴더 안의 경로다.
	if err != nil {
		return result, fmt.Errorf("read built image ID: %w", err)
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return result, fmt.Errorf("read built image ID: %s is empty", iidFile)
	}
	result.Image = id
	return result, nil
}

// gitProtocols는 등록 때 허용한 전송 방식(http, https, file)만 쓰게 하는 git 설정이다.
var gitProtocols = []string{
	"-c", "protocol.allow=never",
	"-c", "protocol.file.allow=always",
	"-c", "protocol.http.allow=always",
	"-c", "protocol.https.allow=always",
}

// fetchSource는 req의 브랜치를 src에 받고, 지정한 커밋이나 받은 브랜치의 HEAD로 checkout한다.
func (b *Builder) fetchSource(ctx context.Context, req deploy.BuildRequest, src string) (string, error) {
	access, err := newSourceAccess(ctx, req)
	if err != nil {
		return "", err
	}
	// 저장소 주소와 브랜치는 "--" 뒤의 독립 인자로 넘겨 옵션으로 읽히지 않게 한다.
	if err := b.runGit(ctx, req, access, "fetch repository", "",
		slices.Concat(gitProtocols, access.args, []string{
			"clone", "--quiet", "--no-checkout", "--single-branch", "--origin", "origin", "--branch", req.Branch,
			"--", req.RepoURL, src})...); err != nil {
		return "", err
	}
	commitSHA := req.CommitSHA
	if commitSHA == "" {
		// --branch는 같은 이름의 태그도 받으므로, 받은 브랜치의 원격 추적 ref로 확인한다.
		head, err := b.query(ctx, "git", "-C", src, "rev-parse", "--verify", "refs/remotes/origin/"+req.Branch+"^{commit}")
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return "", deploy.Failf("branch %q not found on remote", req.Branch).WithCode(deploy.BranchMissing)
			}
			return "", fmt.Errorf("resolve HEAD of branch %s: %w", req.Branch, err)
		}
		commitSHA = strings.TrimSpace(string(head))
	}
	// 단일 브랜치 clone에는 지금 그 브랜치에서 닿는 커밋만 온다. 대기하는 동안 브랜치가 강제 푸시되면 배포할 커밋이
	// 빠지므로 그 커밋을 SHA로 더 받는다. 원격이 주지 않으면 git의 오류와 함께 빌드 단계 실패가 된다.
	if _, err := b.query(ctx, "git", "-C", src, "cat-file", "-e", commitSHA+"^{commit}"); err != nil {
		// 제한 시간을 넘겼거나 중단됐으면 커밋이 없다는 뜻이 아니다.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return "", fmt.Errorf("check commit %s: %w", commitSHA, err)
		}
		if err := b.runGit(ctx, req, access, "fetch commit "+commitSHA, src,
			slices.Concat(gitProtocols, access.args, []string{
				"fetch", "--quiet", "--no-tags", "--", "origin", commitSHA})...); err != nil {
			return "", err
		}
	}
	if err := b.runTo(ctx, req.Log, b.cloneTimeout(), "check out commit "+commitSHA, src,
		"git", "checkout", "--quiet", "--detach", commitSHA, "--"); err != nil {
		return "", err
	}
	return commitSHA, nil
}

// sourceAccess는 저장소를 받는 git에만 주는 자격 증명이다. 값은 그 프로세스의 환경에만 있어 주소, 명령 인자, .git/config에
// 남지 않고 docker build에도 넘어가지 않는다.
type sourceAccess struct {
	credential string
	args       []string // credential helper 설정
}

const credentialEnv = "LIFTOFF_SOURCE_CREDENTIAL"

// newSourceAccess는 자격 증명을 새로 받는다. 받을 필요가 없거나 서버가 주지 않으면 인증 없이 받는다.
func newSourceAccess(ctx context.Context, req deploy.BuildRequest) (sourceAccess, error) {
	if req.SourceCredential == nil {
		return sourceAccess{}, nil
	}
	u, err := url.Parse(req.RepoURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return sourceAccess{}, nil // 자격 증명을 쓰지 않는 주소다.
	}
	credential, err := req.SourceCredential(ctx)
	if err != nil || credential == "" {
		return sourceAccess{}, err
	}
	return sourceAccess{credential: credential, args: []string{
		// 호스트에 설정한 helper를 비운다. 두면 받은 값을 저장할 수 있다. 다른 호스트로 넘어가면(리다이렉트) 주지 않는다.
		"-c", "credential.helper=",
		"-c", "credential." + u.Scheme + "://" + u.Host + `.helper=!f() { [ "$1" != get ] || printf 'username=` + deploy.SourceUser + `\npassword=%s\n' "$` + credentialEnv + `"; }; f`,
	}}, nil
}

// runGit은 원격에 접속하는 git을 자격 증명과 함께 실행한다. 받은 뒤에 접근이 끊겨 실패했을 수 있으므로, 실패하면 자격 증명을 한 번
// 더 요청해 접근이 끊긴 것이면 그 사유로 바꾼다. 브랜치 없음과 시간 초과는 그대로 둔다.
func (b *Builder) runGit(ctx context.Context, req deploy.BuildRequest, access sourceAccess, what, dir string, args ...string) error {
	err := b.runCommand(ctx, command{log: req.Log, credential: access.credential}, b.cloneTimeout(), what, dir, "git", args...)
	var failure, lost *deploy.Failure
	if access.credential == "" || !errors.As(err, &failure) || failure.Code != "" || strings.HasPrefix(failure.Reason, what+" timed out after ") {
		return err
	}
	check, cancel := context.WithTimeout(ctx, accessCheckTimeout)
	defer cancel()
	if _, checkErr := req.SourceCredential(check); errors.As(checkErr, &lost) && lost.Code == deploy.AccessLost {
		return lost
	}
	return err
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

func (b *Builder) queryTimeout() time.Duration {
	if b.QueryTimeout > 0 {
		return b.QueryTimeout
	}
	return defaultQueryTimeout
}

func (b *Builder) Secrets() deploy.Secrets {
	var secrets deploy.Secrets
	for _, value := range b.SecretEnv {
		secrets.Add(value)
	}
	return secrets
}

func (b *Builder) childEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		_, secret := b.SecretEnv[key]
		return secret
	})
}

func setStage(log deploy.BuildLog, stage deploy.LogStage) {
	if log != nil {
		log.Stage(stage)
	}
}

// run은 명령을 제한 시간 안에서 실행한다. 명령이 실패하거나 시간을 넘기면 확실한 실패(deploy.Failure)로,
// 호출한 쪽이 중단했으면 일반 오류로 돌려준다.
func (b *Builder) run(ctx context.Context, timeout time.Duration, what, dir, name string, args ...string) error {
	return b.runTo(ctx, nil, timeout, what, dir, name, args...)
}

// logHeader는 빌드 로그에서 명령 하나의 시작을 알리는 머리 줄의 앞부분이다. 두 빌더가 같은 모양을 쓴다(build.sh의 run).
const logHeader = "==> "

// runTo는 run과 같고, 명령의 출력 원문을 log에도 쓴다(nil이면 쓰지 않는다). 실패 이유에는 분류용 원문 끝부분 대신
// 줄 단위로 가린 끝부분을 남겨, 끝부분의 경계에 걸친 비밀값이 조각으로 남지 않게 한다.
func (b *Builder) runTo(ctx context.Context, log deploy.BuildLog, timeout time.Duration, what, dir, name string, args ...string) error {
	return b.runCommand(ctx, command{log: log}, timeout, what, dir, name, args...)
}

// command는 명령 하나의 출력을 쓸 곳과, 그 명령에만 환경 변수로 주고 출력에서 가릴 저장소 자격 증명이다.
type command struct {
	log        deploy.BuildLog
	credential string
}

func (b *Builder) runCommand(ctx context.Context, c command, timeout time.Duration, what, dir, name string, args ...string) error {
	log := c.log
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, name, args...) // #nosec G702 -- 실행 파일과 옵션은 코드에서 정하고, 값은 셸 없이 별도 인자로 넘긴다.
	cmd.Dir = dir
	cmd.Env = append(b.childEnv(), "GIT_TERMINAL_PROMPT=0")
	secrets := b.Secrets()
	if c.credential != "" {
		cmd.Env = append(cmd.Env, credentialEnv+"="+c.credential)
		secrets.AddBasic(deploy.SourceUser, c.credential)
	}
	output := &commandOutput{summary: deploy.NewLogStream(secrets, nil), log: log}
	if log != nil {
		// 조용한 명령(git --quiet 등)도 단계 로그에서 무엇을 했는지 보이게 명령마다 머리 줄을 쓴다.
		_, _ = log.Write([]byte(logHeader + what + "\n"))
	}
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.WaitDelay = 5 * time.Second

	err := cmd.Run()
	output.finish()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("%s interrupted: %w", what, ctx.Err())
	case runCtx.Err() != nil:
		f := deploy.Failf("%s timed out after %s", what, timeout)
		if what == "docker build" {
			f.Code, f.Detail = deploy.BuildTimeout, &deploy.ReasonDetail{TimeoutSeconds: int(timeout.Seconds())}
		}
		return f
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		tail, summary := output.tail.String(), output.summary.Summary()
		if what == "docker build" {
			return deploy.BuildFailure(tail, summary)
		}
		missing := what == "fetch repository" && strings.Contains(tail, "Remote branch ") && strings.Contains(tail, " not found")
		f := deploy.Failf("%s failed: %s", what, summary)
		if missing {
			f.Code = deploy.BranchMissing
		}
		return f
	}
	return fmt.Errorf("%s: %w", what, err) // 명령을 시작하지 못했다(git이나 docker가 없음)
}

// commandOutput은 명령 하나의 출력을 분류용 원문 끝부분, 가린 실패 요약, 빌드 로그에 함께 쓴다.
// 표준 출력과 오류에 같은 값을 넣으므로 exec가 Write를 한 번에 하나씩 부른다.
type commandOutput struct {
	tail    outputTail
	summary *deploy.LogStream
	log     deploy.BuildLog
	last    byte
}

func (o *commandOutput) Write(p []byte) (int, error) {
	_, _ = o.tail.Write(p)
	_, _ = o.summary.Write(p)
	if o.log != nil && len(p) > 0 {
		_, _ = o.log.Write(p)
		o.last = p[len(p)-1]
	}
	return len(p), nil
}

// finish는 줄바꿈 없이 끝난 출력을 로그에서 끝낸다. 다음 명령의 출력이 같은 줄에 붙지 않는다.
func (o *commandOutput) finish() {
	if o.log != nil && o.last != 0 && o.last != '\n' {
		_, _ = o.log.Write([]byte{'\n'})
	}
}

// query는 아무것도 바꾸지 않는 조회 명령을 QueryTimeout 안에서 실행하고 표준 출력을 돌려준다.
// 시간을 넘기거나 호출한 쪽이 중단했으면 그 context 오류를 돌려준다.
func (b *Builder) query(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, b.queryTimeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = b.childEnv()
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}
