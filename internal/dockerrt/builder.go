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

	"github.com/sena-1212/liftoff/internal/autobuild"
	"github.com/sena-1212/liftoff/internal/deploy"
)

// Builder는 git으로 저장소를 받아 docker build로 이미지를 만든다. deploy.Builder를 구현한다.
type Builder struct {
	// 자식 프로세스의 환경에서 빼고 출력에서도 가릴 설정.
	SecretEnv map[string]string
	// 넘기면 그 작업을 중단하고 빌드 단계 실패로 돌려준다.
	CloneTimeout time.Duration
	BuildTimeout time.Duration
	// 커밋 확인 같은 짧은 조회 한 번의 제한 시간.
	QueryTimeout time.Duration
	// 저장소를 받을 임시 폴더를 만드는 곳. 비어 있으면 시스템 임시 폴더다.
	WorkDir string
	// 같은 Docker를 쓰는 다른 에이전트와 자동 빌드의 중간 이미지를 구별하는 이름. 에이전트가 재시작해도 같아야 한다.
	Scope string
}

var _ deploy.Builder = (*Builder)(nil)

const (
	defaultCloneTimeout = 5 * time.Minute
	defaultBuildTimeout = 20 * time.Minute
	// kubelet runtimeRequestTimeout의 기본값과 같다.
	defaultQueryTimeout = 2 * time.Minute
	// 소스를 받지 못했을 때 접근이 끊긴 것인지 확인하는 시간.
	accessCheckTimeout = 30 * time.Second
)

// Build는 커밋을 받아 그 안의 Dockerfile로(없으면 자동 빌드로) 이미지를 만들고 이미지 ID와 커밋 SHA를 돌려준다.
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
	// 링크가 깨졌어도 Dockerfile이 있는 저장소다. docker build가 읽지 못해 사용자 코드의 실패로 끝난다.
	automatic := false
	if _, err := os.Lstat(filepath.Join(src, "Dockerfile")); errors.Is(err, os.ErrNotExist) {
		automatic = true
	} else if err != nil {
		return result, fmt.Errorf("stat Dockerfile: %w", err)
	}

	vars, secrets, err := buildVars(ctx, req, dir)
	if err != nil {
		return result, err
	}

	// 같은 배포의 빌드가 둘 돌 수 있어 태그를 빌드마다 새로 만들고, 이미지 ID는 --iidfile에서 읽는다.
	// Docker는 ID로 지울 때도 태그를 이름으로 지우므로, 겹치면 다른 빌드의 태그를 뗄 수 있다.
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return result, fmt.Errorf("generate image tag: %w", err)
	}
	tag := fmt.Sprintf("liftoff-%s:%d-%s", req.AppName, req.DeploymentID, hex.EncodeToString(suffix))
	iidFile := filepath.Join(dir, "image-id")
	imageArgs := []string{"--tag", tag,
		"--iidfile", iidFile,
		"--label", LabelApp + "=" + req.AppName,
		"--label", LabelDeploymentID + "=" + strconv.FormatInt(req.DeploymentID, 10),
	}
	// 옛 서버는 앱 ID를 보내지 않는다.
	if req.AppID != 0 {
		imageArgs = append(imageArgs, "--label", LabelAppID+"="+strconv.FormatInt(req.AppID, 10))
	}
	for k, v := range resourceLabels(nil) {
		imageArgs = append(imageArgs, "--label", k+"="+v)
	}
	if automatic {
		result.Packages, err = autobuild.Build(ctx, &autoRunner{b: b, log: req.Log, secrets: secrets}, autobuild.Options{
			Source: src, Dir: filepath.Join(dir, "auto"), Timeout: b.buildTimeout(), Vars: vars, ImageArgs: imageArgs,
			Intermediate: b.intermediateImage(req.DeploymentID, hex.EncodeToString(suffix)), CacheKey: b.cacheKey(req.AppID), Previous: req.Packages})
	} else {
		args := slices.Concat([]string{"build", "--progress=plain",
			"--build-arg", "LIFTOFF_COMMIT_SHA=" + commitSHA,
			"--build-arg", "LIFTOFF_DEPLOYMENT_ID=" + strconv.FormatInt(req.DeploymentID, 10)}, imageArgs, dockerfileArgs(vars), []string{src})
		err = b.runCommand(ctx, command{log: req.Log, secrets: secrets}, b.buildTimeout(), "docker build", "", "docker", args...)
	}
	if err != nil {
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

// buildVars는 배포의 환경 변수를 받는다. 비밀값은 dir의 파일에 쓰고, 출력에서 가릴 값도 함께 돌려준다.
func buildVars(ctx context.Context, req deploy.BuildRequest, dir string) (vars []autobuild.Var, secrets []string, err error) {
	if req.Env == nil {
		if req.HasEnv {
			return nil, nil, deploy.Failf("this builder cannot receive the environment variables").WithCode(deploy.Liftoff)
		}
		return nil, nil, nil
	}
	env, err := req.Env(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i, v := range env {
		if !v.Secret {
			vars = append(vars, autobuild.Var{Name: v.Name, Value: v.Value})
			continue
		}
		file := filepath.Join(dir, "secret-"+strconv.Itoa(i))
		if err := os.WriteFile(file, []byte(v.Value), 0o600); err != nil {
			return nil, nil, fmt.Errorf("write a build secret: %w", err)
		}
		vars, secrets = append(vars, autobuild.Var{Name: v.Name, File: file, Secret: true}), append(secrets, v.Value)
	}
	return vars, secrets, nil
}

// dockerfileArgs는 Dockerfile 빌드에 변수를 주는 인자다. 일반 변수는 빌드 인자로, 비밀값은 빌드 비밀값으로 준다.
func dockerfileArgs(vars []autobuild.Var) []string {
	var args []string
	secret := false
	for _, v := range vars {
		if v.Secret {
			args, secret = append(args, "--secret", "id="+v.Name+",src="+v.File), true
		} else {
			args = append(args, "--build-arg", v.Name+"="+v.Value)
		}
	}
	if secret {
		// Docker는 비밀값이 바뀌어도 캐시를 다시 쓴다.
		args = append(args, "--no-cache")
	}
	return args
}

// gitProtocols는 등록 때 허용한 전송 방식만 쓰게 하는 git 설정이다.
var gitProtocols = []string{
	"-c", "protocol.allow=never",
	"-c", "protocol.file.allow=always",
	"-c", "protocol.http.allow=always",
	"-c", "protocol.https.allow=always",
}

// fetchSource는 브랜치를 src에 받고, 지정한 커밋이나 브랜치의 HEAD로 checkout한다.
func (b *Builder) fetchSource(ctx context.Context, req deploy.BuildRequest, src string) (string, error) {
	access, err := newSourceAccess(ctx, req)
	if err != nil {
		return "", err
	}
	// 저장소 주소와 브랜치가 옵션으로 읽히지 않게 "--" 뒤에 넘긴다.
	if err := b.runGit(ctx, req, access, "fetch repository", "",
		slices.Concat(gitProtocols, access.args, []string{
			"clone", "--quiet", "--no-checkout", "--single-branch", "--origin", "origin", "--branch", req.Branch,
			"--", req.RepoURL, src})...); err != nil {
		return "", err
	}
	commitSHA := req.CommitSHA
	if commitSHA == "" {
		// --branch는 같은 이름의 태그도 받으므로 원격 추적 ref로 확인한다.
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
	// 브랜치가 강제 푸시되면 배포할 커밋이 clone에 없으므로 SHA로 더 받는다.
	if _, err := b.query(ctx, "git", "-C", src, "cat-file", "-e", commitSHA+"^{commit}"); err != nil {
		// 시간 초과나 중단은 커밋이 없다는 뜻이 아니다.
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

// sourceAccess는 저장소를 받는 git에만 주는 자격 증명이다.
// 그 프로세스의 환경에만 둬 주소, 명령 인자, .git/config에 남지 않고 docker build에도 넘어가지 않는다.
type sourceAccess struct {
	credential string
	args       []string // credential helper 설정
}

const credentialEnv = "LIFTOFF_SOURCE_CREDENTIAL"

// newSourceAccess는 자격 증명을 새로 받는다. 필요 없거나 서버가 주지 않으면 인증 없이 받는다.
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
		// 호스트의 helper가 받은 값을 저장하지 않게 비운다. 다른 호스트로 리다이렉트되면 주지 않는다.
		"-c", "credential.helper=",
		"-c", "credential." + u.Scheme + "://" + u.Host + `.helper=!f() { [ "$1" != get ] || printf 'username=` + deploy.SourceUser + `\npassword=%s\n' "$` + credentialEnv + `"; }; f`,
	}}, nil
}

// runGit은 원격에 접속하는 git을 자격 증명과 함께 실행한다.
// 실패하면 자격 증명을 한 번 더 요청해, 접근이 끊긴 것이면 그 사유로 바꾼다.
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

// logHeader는 빌드 로그에서 명령의 시작을 알리는 표시다. build.sh의 run과 같아야 한다.
const logHeader = "==> "

// runTo는 명령을 제한 시간 안에서 실행하고 출력을 log에도 쓴다(nil이면 쓰지 않는다). 실패나 시간 초과는 deploy.Failure,
// 호출한 쪽의 중단은 일반 오류다. 실패 이유에는 가린 끝부분만 남긴다.
func (b *Builder) runTo(ctx context.Context, log deploy.BuildLog, timeout time.Duration, what, dir, name string, args ...string) error {
	return b.runCommand(ctx, command{log: log}, timeout, what, dir, name, args...)
}

// command는 명령 하나의 출력을 쓸 곳, 그 명령에만 환경 변수로 줄 자격 증명, 출력에서 더 가릴 값이다.
type command struct {
	log        deploy.BuildLog
	credential string
	secrets    []string
}

func (b *Builder) runCommand(ctx context.Context, c command, timeout time.Duration, what, dir, name string, args ...string) error {
	if c.log != nil {
		// 조용한 명령(git --quiet 등)도 로그에 보이게 머리 줄을 쓴다.
		_, _ = c.log.Write([]byte(logHeader + what + "\n"))
	}
	r, err := b.exec(ctx, c, timeout, dir, name, args...)
	switch {
	case ctx.Err() != nil && (err != nil || r.Failed || r.TimedOut):
		return fmt.Errorf("%s interrupted: %w", what, ctx.Err())
	case err != nil:
		return fmt.Errorf("%s: %w", what, err) // 명령을 시작하지 못했다(git이나 docker가 없음)
	case r.TimedOut:
		f := deploy.Failf("%s timed out after %s", what, timeout)
		if what == "docker build" {
			f.Code, f.Detail = deploy.BuildTimeout, &deploy.ReasonDetail{TimeoutSeconds: int(timeout.Seconds())}
		}
		return f
	case !r.Failed:
		return nil
	case what == "docker build":
		return deploy.BuildFailure(r.Raw, r.Summary)
	}
	f := deploy.Failf("%s failed: %s", what, r.Summary)
	if what == "fetch repository" && strings.Contains(r.Raw, "Remote branch ") && strings.Contains(r.Raw, " not found") {
		f.Code = deploy.BranchMissing
	}
	return f
}

// exec는 명령을 제한 시간 안에서 실행한다. 0이 아닌 종료 코드와 시간 초과는 결과로, 시작하지 못한 것은 오류로 돌려준다.
func (b *Builder) exec(ctx context.Context, c command, timeout time.Duration, dir, name string, args ...string) (autobuild.Result, error) {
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
	for _, value := range c.secrets {
		secrets.Add(value)
	}
	output := &commandOutput{summary: deploy.NewLogStream(secrets, nil), log: c.log}
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.WaitDelay = 5 * time.Second

	err := cmd.Run()
	output.finish()
	r := autobuild.Result{Raw: output.tail.String(), Summary: output.summary.Summary()}
	if err == nil {
		return r, nil
	}
	if runCtx.Err() != nil {
		r.TimedOut = true
		return r, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		r.Failed = true
		return r, nil
	}
	return r, err
}

// commandOutput은 명령의 출력을 분류용 원문 끝부분, 가린 실패 요약, 빌드 로그에 함께 쓴다.
// 잠금이 없으므로 Stdout과 Stderr에 같은 값을 넣는다. 그래야 exec가 Write를 한 번에 하나씩 부른다.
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

// finish는 줄바꿈 없이 끝난 출력을 끝낸다. 다음 명령의 출력이 같은 줄에 붙지 않게 한다.
func (o *commandOutput) finish() {
	if o.log != nil && o.last != 0 && o.last != '\n' {
		_, _ = o.log.Write([]byte{'\n'})
	}
}

// query는 조회 명령을 QueryTimeout 안에서 실행하고 표준 출력을 돌려준다. 시간 초과와 중단은 context 오류다.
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
