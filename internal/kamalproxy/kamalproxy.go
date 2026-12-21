// Package kamalproxy는 kamal-proxy 컨테이너 안의 CLI를 Docker exec로 불러 트래픽을 전환한다.
//
// 전환 호출은 준비(exec 생성) → 시작(분리 실행) → 조회의 세 단계로 나뉜다. 호출한 쪽이 재시작해도
// 결과를 알 수 있도록, 호출의 종료 코드와 출력은 프록시 컨테이너 안의 파일로 남긴다.
package kamalproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const (
	resultDir = "/tmp/liftoff"

	// proxyRunFunc는 프록시 컨테이너의 이번 실행을 구별하는 값(호스트의 부팅 ID와 PID 1의 시작 시각)을 쓰는 셸 함수다.
	// 컨테이너가 재시작하거나 새로 만들어지면 PID 1이 새로 떠서 값이 바뀐다.
	proxyRunFunc = `proxy_run() {
	s=$(cat /proc/1/stat) || return 1
	s=${s##*) }
	set -- $s
	[ -n "${20}" ] || return 1
	echo "$(cat /proc/sys/kernel/random/boot_id 2>/dev/null)/${20}"
}
`
	instanceScript = proxyRunFunc + `proxy_run`

	// deployScript는 전환 명령이 도는 프록시, 종료 코드, 출력을 파일로 남긴다. 프록시는 CLI를 부르기 전에 남긴다.
	// 컨테이너가 재시작하면 이 스크립트도 끝나므로, 남긴 값은 CLI가 요청을 보낸 프록시를 가리킨다.
	// 하루가 지난 다른 호출의 파일은 여기서 지운다(판정에는 길어야 몇 분 동안만 필요하다).
	// 인자: $1 = 호출 ID, 나머지 = kamal-proxy deploy의 인자. 값은 인자로만 넘기고 스크립트에 끼워 넣지 않는다.
	deployScript = `mkdir -p ` + resultDir + `
find ` + resultDir + ` -type f -mmin +1440 -delete 2>/dev/null
` + proxyRunFunc + `id="$1"; shift
proxy_run >"` + resultDir + `/$id.proxy.tmp" && mv "` + resultDir + `/$id.proxy.tmp" "` + resultDir + `/$id.proxy" || exit 125
kamal-proxy deploy "$@" >"` + resultDir + `/$id.out" 2>&1
echo $? >"` + resultDir + `/$id.rc.tmp" && mv "` + resultDir + `/$id.rc.tmp" "` + resultDir + `/$id.rc"`

	readResultScript = `cat "` + resultDir + `/$1.rc" 2>/dev/null || exit 3
echo ---
cat "` + resultDir + `/$1.out" 2>/dev/null`

	readCallProxyScript = `cat "` + resultDir + `/$1.proxy" 2>/dev/null`

	forgetScript = `rm -f "` + resultDir + `/$1.rc" "` + resultDir + `/$1.out" "` + resultDir + `/$1.rc.tmp" "` + resultDir + `/$1.proxy" "` + resultDir + `/$1.proxy.tmp"`
)

var callIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// Driver는 한 머신의 kamal-proxy를 다룬다.
type Driver struct {
	cli       *client.Client
	container string
	// DeployTimeout은 새 대상의 헬스체크를 기다리는 시간, DrainTimeout은 이전 대상의 요청이 끝나기를 기다리는 시간이다.
	// 요청(deploy.SwitchRequest)이 헬스체크 대기를 정하면 그 호출에는 DeployTimeout 대신 그 값을 쓴다.
	DeployTimeout time.Duration
	DrainTimeout  time.Duration
}

// New는 container라는 이름의 kamal-proxy 컨테이너를 다루는 Driver를 만든다.
func New(cli *client.Client, container string) *Driver {
	return &Driver{cli: cli, container: container, DeployTimeout: deploy.DefaultDeployTimeout, DrainTimeout: 30 * time.Second}
}

// Timeouts는 헬스체크 대기 시간과 드레인 시간이다.
func (d *Driver) Timeouts() (deployTimeout, drainTimeout time.Duration) {
	return d.DeployTimeout, d.DrainTimeout
}

// Service는 list --json이 돌려주는 서비스 한 건이다.
type Service struct {
	Hosts   []string `json:"hosts"`
	Targets []string `json:"targets"`
	State   string   `json:"state"`
}

// List는 프록시에 등록된 서비스를 돌려준다.
func (d *Driver) List(ctx context.Context) (map[string]Service, error) {
	out, code, err := d.run(ctx, "kamal-proxy", "list", "--json")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("kamal-proxy list exited with %d: %s", code, out)
	}
	services := map[string]Service{}
	if err := json.Unmarshal([]byte(out), &services); err != nil {
		return nil, fmt.Errorf("kamal-proxy list output is not the expected JSON: %w", err)
	}
	return services, nil
}

// Targets는 앱의 현재 대상 컨테이너 이름을 돌려준다. 프록시에 그 앱이 없으면 비어 있다.
func (d *Driver) Targets(ctx context.Context, appName string) ([]string, error) {
	services, err := d.List(ctx)
	if err != nil {
		return nil, err
	}
	var containers []string
	for _, target := range services[appName].Targets {
		container, _, _ := strings.Cut(target, ":")
		containers = append(containers, container)
	}
	return containers, nil
}

// Remove는 앱의 서비스를 프록시에서 지운다. 그 뒤로 프록시는 그 앱의 주소를 어느 컨테이너로도 보내지 않는다.
// 서비스가 이미 없으면 성공이다. kamal-proxy는 없는 서비스를 지우라고 하면 오류로 끝나므로("Error: service not found"),
// 오류 문구 대신 그 뒤에 읽은 목록으로 판단한다.
func (d *Driver) Remove(ctx context.Context, appName string) error {
	_, run, err := d.PrepareRemove(ctx, appName)
	if err != nil {
		return err
	}
	return run(ctx)
}

// PrepareRemove는 에이전트가 재시작해도 서버가 Observe로 실행 종료를 확인할 수 있게 exec ID를 먼저 돌려준다.
func (d *Driver) PrepareRemove(ctx context.Context, appName string) (string, func(context.Context) error, error) {
	id, err := d.prepare(ctx, []string{"kamal-proxy", "remove", appName})
	if err != nil {
		return "", nil, err
	}
	return id, func(ctx context.Context) error { return d.remove(ctx, id, appName) }, nil
}

func (d *Driver) remove(ctx context.Context, id, appName string) error {
	out, code, err := d.runPrepared(ctx, id)
	if err != nil {
		return err
	}
	if code == 0 {
		return nil
	}
	services, listErr := d.List(ctx)
	if listErr != nil {
		return fmt.Errorf("kamal-proxy remove exited with %d: %s (and the services could not be listed: %v)", code, strings.TrimSpace(out), listErr)
	}
	if _, registered := services[appName]; registered {
		return fmt.Errorf("kamal-proxy remove exited with %d: %s", code, strings.TrimSpace(out))
	}
	return nil
}

// Instance는 프록시 프로세스를 구별하는 값을 돌려준다. 프록시 컨테이너가 재시작하거나 새로 만들어지면 바뀐다.
// 전환 호출이 남기는 값과 같은 방법으로 컨테이너 안에서 읽는다.
func (d *Driver) Instance(ctx context.Context) (string, error) {
	out, code, err := d.run(ctx, "sh", "-c", instanceScript)
	if err != nil {
		return "", err
	}
	if out = strings.TrimSpace(out); code != 0 || out == "" {
		return "", fmt.Errorf("proxy container %s: cannot read its instance (exit %d): %s", d.container, code, out)
	}
	return out, nil
}

// PrepareSwitch는 전환 호출을 만들기만 하고 시작하지 않는다. 돌려준 핸들로 StartSwitch를 부른다.
func (d *Driver) PrepareSwitch(ctx context.Context, callID string, req deploy.SwitchRequest) (handle string, err error) {
	if !callIDPattern.MatchString(callID) {
		return "", fmt.Errorf("invalid call id %q", callID)
	}
	deployTimeout := d.DeployTimeout
	if req.DeployTimeout > 0 {
		deployTimeout = req.DeployTimeout
	}
	cmd := []string{"sh", "-c", deployScript, "sh", callID, req.AppName}
	for _, container := range req.Containers {
		cmd = append(cmd, "--target", container+":"+strconv.Itoa(req.Port))
	}
	cmd = append(cmd,
		"--host", req.Host,
		"--health-check-path", req.HealthPath,
		"--deploy-timeout", deployTimeout.String(),
		"--drain-timeout", d.DrainTimeout.String(),
	)
	created, err := d.cli.ExecCreate(ctx, d.container, client.ExecCreateOptions{Cmd: cmd})
	if err != nil {
		return "", fmt.Errorf("prepare switch: %w", err)
	}
	return created.ID, nil
}

// StartSwitch는 준비한 전환 호출을 분리해 시작한다. 붙어 있는 연결이 없으므로 호출한 쪽이 끊겨도 호출은 계속된다.
func (d *Driver) StartSwitch(ctx context.Context, handle string) error {
	if _, err := d.cli.ExecStart(ctx, handle, client.ExecStartOptions{Detach: true}); err != nil {
		return fmt.Errorf("start switch: %w", err)
	}
	return nil
}

// Observe는 전환 호출의 상태와 앱의 현재 대상을 조회한다.
// 조회 자체가 실패하면 오류를 돌려주고, 대상만 읽지 못했으면 TargetKnown이 false다.
func (d *Driver) Observe(ctx context.Context, callID, handle, appName string) (deploy.SwitchObservation, error) {
	var obs deploy.SwitchObservation
	var err error
	obs.Call, obs.Reason, err = d.call(ctx, callID, handle)
	if obs.Call == deploy.CallRejected && strings.HasPrefix("Error: "+obs.Reason, errUnhealthy) {
		obs.Code = deploy.HealthFailed
	}
	if err != nil {
		return obs, err
	}
	callProxy, _, err := d.run(ctx, "sh", "-c", readCallProxyScript, "sh", callID)
	if err != nil {
		return obs, err
	}
	obs.CallProxy = strings.TrimSpace(callProxy)
	// 지금의 프록시는 호출이 남긴 값을 읽은 뒤에 읽는다. 먼저 읽으면, 그 사이에 프록시가 재시작하고 새 프록시에서
	// 호출이 시작됐을 때 호출이 돈 프록시가 이미 사라진 것으로 잘못 본다.
	if obs.ProxyInstance, err = d.Instance(ctx); err != nil {
		return obs, err
	}
	// 호출 상태를 본 뒤에 대상을 읽는다. 호출이 끝났다고 본 시점보다 대상 조회가 나중이어야 한다.
	if targets, err := d.Targets(ctx, appName); err == nil {
		obs.Targets, obs.TargetKnown = targets, true
	}
	return obs, nil
}

// call은 결과 파일과 exec 조회로 호출이 어디까지 갔는지 본다.
func (d *Driver) call(ctx context.Context, callID, handle string) (deploy.CallState, string, error) {
	if state, reason, ok, err := d.readResult(ctx, callID); err != nil || ok {
		return state, reason, err
	}
	res, err := d.cli.ExecInspect(ctx, handle, client.ExecInspectOptions{})
	switch {
	case errdefs.IsNotFound(err):
		return deploy.CallMissing, "", nil
	case err != nil:
		return "", "", fmt.Errorf("inspect switch call: %w", err)
	case res.Running:
		return deploy.CallRunning, "", nil
	case res.PID == 0:
		return deploy.CallNotStarted, "", nil
	}
	// exec가 끝났다. 조회하는 사이에 결과 파일이 쓰였을 수 있으므로 한 번 더 읽는다.
	if state, reason, ok, err := d.readResult(ctx, callID); err != nil || ok {
		return state, reason, err
	}
	return deploy.CallLost, "", nil
}

// readResult는 결과 파일을 읽는다. 파일이 아직 없으면 ok가 false다.
// 파일이 있어도 확정 근거가 아니면 CallLost를 돌려준다(classifyResult).
func (d *Driver) readResult(ctx context.Context, callID string) (state deploy.CallState, reason string, ok bool, err error) {
	if !callIDPattern.MatchString(callID) {
		return "", "", false, fmt.Errorf("invalid call id %q", callID)
	}
	out, code, err := d.run(ctx, "sh", "-c", readResultScript, "sh", callID)
	if err != nil {
		return "", "", false, err
	}
	if code != 0 {
		return "", "", false, nil
	}
	rc, output, _ := strings.Cut(out, "---")
	state, reason = classifyResult(strings.TrimSpace(rc), strings.TrimSpace(output))
	return state, reason, true, nil
}

// 결과 파일에서 "이 호출은 대상을 바꾸지 않는다"고 확정할 수 있는 오류 문구다.
const (
	errUnhealthy   = "Error: target failed to become healthy" // 프록시가 헬스체크를 기다리다 전환을 버렸다
	errUnreachable = "Error: dial unix"                       // 요청을 보내기 전에 소켓 연결이 실패했다
)

// classifyResult는 결과 파일의 종료 코드와 출력으로 호출의 상태를 정한다.
// 확정 근거는 성공(0), 프록시의 헬스체크 실패 응답(1), 요청 전 소켓 연결 실패(1)뿐이다.
// 그 밖의 결과(CLI가 신호로 죽은 137 등)는 CallLost다: CLI만 죽으면 프록시 안의 전환은 계속된다.
func classifyResult(rc, output string) (deploy.CallState, string) {
	switch {
	case rc == "0":
		return deploy.CallSucceeded, ""
	case rc == "1" && (strings.HasPrefix(output, errUnhealthy) || strings.HasPrefix(output, errUnreachable)):
		return deploy.CallRejected, strings.TrimSpace(strings.TrimPrefix(output, "Error:"))
	default:
		return deploy.CallLost, ""
	}
}

// Forget은 호출의 결과 파일을 지운다.
func (d *Driver) Forget(ctx context.Context, callID string) error {
	if !callIDPattern.MatchString(callID) {
		return fmt.Errorf("invalid call id %q", callID)
	}
	_, _, err := d.run(ctx, "sh", "-c", forgetScript, "sh", callID)
	return err
}

// run은 프록시 컨테이너 안에서 명령을 끝까지 실행하고 출력과 종료 코드를 돌려준다.
func (d *Driver) run(ctx context.Context, cmd ...string) (output string, exitCode int, err error) {
	id, err := d.prepare(ctx, cmd)
	if err != nil {
		return "", 0, err
	}
	return d.runPrepared(ctx, id)
}

func (d *Driver) prepare(ctx context.Context, cmd []string) (string, error) {
	created, err := d.cli.ExecCreate(ctx, d.container, client.ExecCreateOptions{
		Cmd: cmd, AttachStdout: true, AttachStderr: true, TTY: true,
	})
	if err != nil {
		return "", fmt.Errorf("exec in proxy container: %w", err)
	}
	return created.ID, nil
}

func (d *Driver) runPrepared(ctx context.Context, id string) (string, int, error) {
	attached, err := d.cli.ExecAttach(ctx, id, client.ExecAttachOptions{TTY: true})
	if err != nil {
		return "", 0, fmt.Errorf("exec in proxy container: %w", err)
	}
	defer attached.Close()
	stop := context.AfterFunc(ctx, func() { attached.Close() })
	defer stop()
	data, err := io.ReadAll(attached.Reader)
	if err != nil {
		return "", 0, fmt.Errorf("read exec output: %w", err)
	}
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	res, err := d.cli.ExecInspect(ctx, id, client.ExecInspectOptions{})
	if err != nil {
		return "", 0, fmt.Errorf("inspect exec: %w", err)
	}
	if res.Running {
		return "", 0, fmt.Errorf("exec output ended while the command is still running")
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n"), res.ExitCode, nil
}
