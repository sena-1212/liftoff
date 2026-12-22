//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// 이 파일은 plan의 "결정·메모"가 전제하는 kamal-proxy와 Docker의 동작을 확인한다.
// TestProxyFacts로 시작하는 시험은 Liftoff가 아니라 외부 구성 요소의 동작을 보므로 기본 실행에서 건너뛰고,
// LIFTOFF_E2E_PROXY_FACTS=1(make e2e-proxyfacts)일 때만 돈다. 다음 경우에 돌린다:
// kamal-proxy 이미지나 Docker Engine·SDK를 바꿀 때, 전환 셸·결과 파싱이나 internal/kamalproxy의 대상 처리를 바꿀 때,
// 컨테이너 여러 개 배포를 켜기 전.
// TestProxyFactsCallRecordsTheProxyItRanIn(proxyinstance_test.go)은 Liftoff 드라이버의 동작이라 늘 돈다.

// skipUnlessProxyFacts는 외부 구성 요소의 동작을 보는 시험을 LIFTOFF_E2E_PROXY_FACTS=1일 때만 돌린다.
func skipUnlessProxyFacts(t *testing.T) {
	t.Helper()
	if os.Getenv("LIFTOFF_E2E_PROXY_FACTS") != "1" {
		t.Skip("kamal-proxy/Docker behavior check; run with LIFTOFF_E2E_PROXY_FACTS=1 (make e2e-proxyfacts) " +
			"after changing the kamal-proxy image, Docker Engine/SDK, the switch shell or result parsing, " +
			"internal/kamalproxy target handling, or before enabling multi-container deploys")
	}
}

// deployScript는 전환 명령의 종료 코드와 출력을 프록시 컨테이너 안의 파일로 남긴다.
// 인자: $1 = 명령 ID, 나머지 = kamal-proxy deploy의 인자.
const deployScript = `mkdir -p /tmp/liftoff
id="$1"; shift
kamal-proxy deploy "$@" >"/tmp/liftoff/$id.out" 2>&1
echo $? >"/tmp/liftoff/$id.rc.tmp" && mv "/tmp/liftoff/$id.rc.tmp" "/tmp/liftoff/$id.rc"`

// findProcs는 명령줄이 패턴($1)에 맞는 프로세스의 PID를 찾는 셸 함수다.
// 패턴은 명령줄의 처음부터 맞춰야 한다. 이 스크립트를 실행하는 셸과 그 하위 셸의 명령줄에도 같은 글자가 들어 있기 때문이다.
const findProcs = `self=$$
find_procs() {
	for p in /proc/[0-9]*; do
		pid="${p#/proc/}"
		[ "$pid" = "$self" ] && continue
		cmd="$(tr '\0' ' ' <"$p/cmdline" 2>/dev/null)"
		case "$cmd" in $1) echo "$pid" ;; esac
	done
}
kill_all() {
	pids="$(find_procs "$1")"
	[ -n "$pids" ] || { echo "no process matches: $1" >&2; exit 1; }
	kill -9 $pids || exit 1
}
`

// killDeployScript는 전환 명령을 실행 중인 셸($1 = 명령 ID)과 CLI($2 = 서비스 이름)를 죽인다.
// 결과 파일을 쓰지 못하게 셸을 먼저 죽인다. 둘 중 하나라도 찾지 못했거나 죽인 뒤에 남아 있으면 실패한다.
const killDeployScript = findProcs + `kill_all "sh -c mkdir -p /tmp/liftoff* sh $1 *"
kill_all "kamal-proxy deploy $2 *"
sleep 1
[ -z "$(find_procs "kamal-proxy deploy $2 *")" ] || { echo "kamal-proxy deploy for $2 is still running" >&2; exit 1; }`

// killCLIScript는 전환 명령의 CLI($1 = 서비스 이름)만 죽인다. 결과 파일을 쓰는 셸은 남긴다.
const killCLIScript = findProcs + `kill_all "kamal-proxy deploy $1 *"
sleep 1
[ -z "$(find_procs "kamal-proxy deploy $1 *")" ] || { echo "kamal-proxy deploy for $1 is still running" >&2; exit 1; }`

type proxyFacts struct {
	t       *testing.T
	cli     *client.Client
	proxy   string // 프록시 컨테이너 이름
	url     string // 프록시의 HTTP 주소
	service string
	host    string
	started time.Time
}

// newProxyFacts는 이번 실행의 공용 프록시를 쓴다.
func newProxyFacts(t *testing.T) *proxyFacts {
	t.Helper()
	return newProxyFactsOn(t, proxyContainer, proxyURL)
}

// newProxyFactsOwnProxy는 이 시험만 쓰는 프록시를 공용 프록시와 같은 이미지·네트워크로 띄우고, 상태 볼륨은 새로 만든다.
// 프록시를 재시작하는 시험이 다른 시험의 요청과 exec를 끊지 않게 한다.
func newProxyFactsOwnProxy(t *testing.T) *proxyFacts {
	t.Helper()
	name := uniqueName("liftoff-e2e-proxy")
	docker(t, "volume", "create", name)
	t.Cleanup(func() { tryDocker("volume", "rm", "-f", name) })
	t.Cleanup(func() { tryDocker("rm", "-f", name) })
	addr := startOwnProxy(t, name, name)
	return newProxyFactsOn(t, name, "http://"+addr)
}

// startOwnProxy는 name 프록시를 공용 프록시와 같은 이미지·네트워크로 띄우고 호스트에 열린 주소를 돌려준다. 상태 볼륨은 volume이다.
// 호스트 포트는 Docker가 빈 포트로 고른다. 재시작하면 바뀌므로 쓰는 쪽은 재시작 뒤 주소를 다시 받는다(restartProxyContainer).
func startOwnProxy(t *testing.T, name, volume string) string {
	t.Helper()
	docker(t, "run", "-d", "--name", name, "--network", proxyNetwork, "--restart", "unless-stopped",
		"-p", "127.0.0.1::80", "-v", volume+":/home/kamal-proxy/.config/kamal-proxy", proxyImage)
	waitProxyAnswers(t, name, "proxy to answer after start")
	return proxyAddr(t, name)
}

// proxyAddr는 프록시의 80 포트가 호스트에 열린 주소다.
func proxyAddr(t *testing.T, proxy string) string {
	t.Helper()
	addr, _, _ := strings.Cut(docker(t, "port", proxy, "80/tcp"), "\n")
	return addr
}

func newProxyFactsOn(t *testing.T, proxy, url string) *proxyFacts {
	t.Helper()
	service := uniqueName("facts")
	f := &proxyFacts{t: t, cli: dockerClient(t), proxy: proxy, url: url, service: service, host: service + ".localhost", started: time.Now()}
	t.Cleanup(func() {
		tryDocker("exec", proxy, "kamal-proxy", "remove", service)
		tryDocker("exec", proxy, "sh", "-c", "rm -f /tmp/liftoff/"+service+"-*")
	})
	return f
}

// container는 sampleapp 컨테이너를 띄우고 이름을 돌려준다.
func (f *proxyFacts) container(sha string, cfg sampleConfig) string {
	f.t.Helper()
	name := uniqueName(f.service + "-" + sha)
	runContainer(f.t, name, sampleImage(f.t, sha, cfg))
	return name
}

func (f *proxyFacts) deployArgs(target, deployTimeout, drainTimeout string) []string {
	return []string{f.service,
		"--target", fmt.Sprintf("%s:%d", target, appPort),
		"--host", f.host,
		"--health-check-path", appHealthPath,
		"--deploy-timeout", deployTimeout,
		"--drain-timeout", drainTimeout,
	}
}

// deployNow는 전환 명령을 끝까지 기다려 실행한다.
func (f *proxyFacts) deployNow(target string) string {
	f.t.Helper()
	args := append([]string{"exec", f.proxy, "kamal-proxy", "deploy"}, f.deployArgs(target, "20s", "2s")...)
	return docker(f.t, args...)
}

// startDeploy는 결과 파일을 남기는 전환 명령을 분리(detach)해 시작하고 exec ID와 명령 ID를 돌려준다.
func (f *proxyFacts) startDeploy(target, deployTimeout, drainTimeout string, env ...string) (execID, cmdID string) {
	f.t.Helper()
	ctx := testContext(f.t)
	cmdID = uniqueName(f.service)
	cmd := append([]string{"sh", "-c", deployScript, "sh", cmdID}, f.deployArgs(target, deployTimeout, drainTimeout)...)
	created, err := f.cli.ExecCreate(ctx, f.proxy, client.ExecCreateOptions{Cmd: cmd, Env: env})
	if err != nil {
		f.t.Fatalf("exec create: %v", err)
	}
	if _, err := f.cli.ExecStart(ctx, created.ID, client.ExecStartOptions{Detach: true}); err != nil {
		f.t.Fatalf("exec start: %v", err)
	}
	return created.ID, cmdID
}

func (f *proxyFacts) inspectExec(execID string) client.ExecInspectResult {
	f.t.Helper()
	res, err := f.cli.ExecInspect(testContext(f.t), execID, client.ExecInspectOptions{})
	if err != nil {
		f.t.Fatalf("exec inspect: %v", err)
	}
	return res
}

func (f *proxyFacts) waitExecDone(execID string) client.ExecInspectResult {
	f.t.Helper()
	var res client.ExecInspectResult
	eventually(f.t, 40*time.Second, "exec to finish", func() bool {
		res = f.inspectExec(execID)
		return !res.Running && res.PID != 0
	})
	return res
}

// result는 결과 파일의 종료 코드와 출력을 읽는다. 종료 코드 파일이 없으면 rc는 ""다.
func (f *proxyFacts) result(cmdID string) (rc, out string) {
	f.t.Helper()
	rc, _ = tryDocker("exec", f.proxy, "sh", "-c", `cat "/tmp/liftoff/$1.rc" 2>/dev/null`, "sh", cmdID)
	out, _ = tryDocker("exec", f.proxy, "sh", "-c", `cat "/tmp/liftoff/$1.out" 2>/dev/null`, "sh", cmdID)
	return rc, out
}

// hasResultFiles는 종료 코드 파일과 출력 파일이 둘 다 있는지 본다. result는 없는 파일과 빈 파일을 구별하지 못한다.
func (f *proxyFacts) hasResultFiles(cmdID string) bool {
	f.t.Helper()
	_, err := tryDocker("exec", f.proxy, "sh", "-c", `test -f "/tmp/liftoff/$1.rc" && test -f "/tmp/liftoff/$1.out"`, "sh", cmdID)
	return err == nil
}

// targets는 list --json에서 이 서비스의 대상을 읽는다. 서비스가 없으면 nil이다.
func (f *proxyFacts) targets() []string {
	f.t.Helper()
	var listed map[string]struct {
		Hosts   []string `json:"hosts"`
		Targets []string `json:"targets"`
		State   string   `json:"state"`
	}
	out := docker(f.t, "exec", f.proxy, "kamal-proxy", "list", "--json")
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		f.t.Fatalf("list --json is not the expected JSON: %v\n%s", err, out)
	}
	svc, ok := listed[f.service]
	if !ok {
		return nil
	}
	if len(svc.Hosts) != 1 || svc.Hosts[0] != f.host || svc.State != "running" {
		f.t.Fatalf("unexpected service description: %+v", svc)
	}
	return svc.Targets
}

func (f *proxyFacts) wantTarget(container string) {
	f.t.Helper()
	want := fmt.Sprintf("%s:%d", container, appPort)
	if got := f.targets(); len(got) != 1 || got[0] != want {
		f.t.Fatalf("proxy targets = %v, want [%s]", got, want)
	}
}

func (f *proxyFacts) waitTarget(container string, timeout time.Duration) {
	f.t.Helper()
	want := fmt.Sprintf("%s:%d", container, appPort)
	eventually(f.t, timeout, "proxy target "+want, func() bool {
		got := f.targets()
		return len(got) == 1 && got[0] == want
	})
}

// waitDeploying은 프록시가 이 대상의 전환 요청을 받았다고 로그에 남길 때까지 기다린다.
// exec가 실행 중이라는 것만으로는 요청이 프록시에 닿았는지 알 수 없다.
func (f *proxyFacts) waitDeploying(target string) {
	f.t.Helper()
	want := fmt.Sprintf("%s:%d", target, appPort)
	eventually(f.t, 10*time.Second, "proxy to log the deploy of "+want, func() bool {
		logs, err := tryDocker("logs", "--since", f.started.Format(time.RFC3339Nano), f.proxy)
		if err != nil {
			return false
		}
		for _, line := range strings.Split(logs, "\n") {
			var entry struct {
				Msg     string   `json:"msg"`
				Service string   `json:"service"`
				Targets []string `json:"targets"`
			}
			if json.Unmarshal([]byte(line), &entry) != nil {
				continue
			}
			if entry.Msg == "Deploying" && entry.Service == f.service && len(entry.Targets) == 1 && entry.Targets[0] == want {
				return true
			}
		}
		return false
	})
}

// requestApp은 이 시험의 프록시를 거쳐 앱에 요청한다. 패키지의 requestApp은 공용 프록시로만 보낸다.
func (f *proxyFacts) requestApp(path string) appResponse {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.url+path, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Host = f.host
	resp, err := appClient.Do(req)
	if err != nil {
		f.t.Fatalf("request %s%s: %v", f.host, path, err)
	}
	defer resp.Body.Close()
	var parsed struct {
		SHA string `json:"sha"`
	}
	json.NewDecoder(resp.Body).Decode(&parsed)
	return appResponse{Status: resp.StatusCode, SHA: parsed.SHA}
}

func (f *proxyFacts) proxyStartedAt() string {
	f.t.Helper()
	return docker(f.t, "inspect", f.proxy, "--format", "{{.State.StartedAt}}")
}

// restartProxyContainer는 프록시 컨테이너를 재시작하고 새로 열린 호스트 주소를 돌려준다.
func restartProxyContainer(t *testing.T, proxy string) string {
	t.Helper()
	return proxyLifecycle(t, proxy, "restart")
}

// proxyLifecycle은 프록시 컨테이너를 action(restart, start)으로 다시 띄우고, 응답하면 새로 열린 호스트 주소를 돌려준다.
// Docker가 호스트 포트를 새로 고르므로 이전 주소는 쓰지 않는다.
func proxyLifecycle(t *testing.T, proxy, action string) string {
	t.Helper()
	docker(t, action, proxy)
	waitProxyAnswers(t, proxy, "proxy to answer after "+action)
	return proxyAddr(t, proxy)
}

// restartProxy는 이 시험 전용 프록시를 재시작하고 요청을 새 주소로 보낸다.
func (f *proxyFacts) restartProxy() {
	f.t.Helper()
	f.url = "http://" + restartProxyContainer(f.t, f.proxy)
}

func waitProxyAnswers(t *testing.T, proxy, what string) {
	t.Helper()
	eventually(t, 20*time.Second, what, func() bool {
		_, err := tryDocker("exec", proxy, "kamal-proxy", "list", "--json")
		return err == nil
	})
}

func TestProxyFactsExecInspect(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFacts(t)
	ctx := testContext(t)
	slow := f.container("slow", sampleConfig{HealthHeld: true})

	// 시작하지 않은 exec: 실행 중이 아니고 PID가 0이다.
	created, err := f.cli.ExecCreate(ctx, proxyContainer, client.ExecCreateOptions{Cmd: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	if res := f.inspectExec(created.ID); res.Running || res.PID != 0 || res.ExitCode != 0 {
		t.Fatalf("exec before start = %+v, want not running with PID 0", res)
	}

	// 실행 중: Running이고 PID가 있다. 분리해 시작했으므로 붙어 있는 연결이 없다.
	execID, cmdID := f.startDeploy(slow, heldLimit.String(), "2s")
	eventually(t, 5*time.Second, "exec to be running", func() bool {
		res := f.inspectExec(execID)
		return res.Running && res.PID != 0
	})

	sampleControl(t, slow, appPort, "ready-now")
	// 정상 종료: 종료 코드 0이고 PID가 남아 있어 시작 전과 구별된다.
	if res := f.waitExecDone(execID); res.ExitCode != 0 {
		t.Fatalf("exec after success = %+v, want exit code 0", res)
	}
	if rc, out := f.result(cmdID); rc != "0" || out != "" {
		t.Fatalf("result file = rc %q, out %q, want rc 0 and no output", rc, out)
	}
	f.wantTarget(slow)

	// 없는 exec는 "없음" 오류라서 연결 오류와 구별된다.
	_, err = f.cli.ExecInspect(ctx, strings.Repeat("0", 64), client.ExecInspectOptions{})
	if !errdefs.IsNotFound(err) {
		t.Fatalf("inspect of unknown exec: %v, want a not-found error", err)
	}
}

func TestProxyFactsFailureOutputs(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFacts(t)
	good := f.container("good", sampleConfig{})
	bad := f.container("bad", sampleConfig{HealthFail: true})
	f.deployNow(good)

	tests := []struct {
		name    string
		target  string
		env     []string
		wantOut string
	}{
		{"health check fails", bad, nil, "target failed to become healthy"},
		{"container does not exist", f.service + "-missing", nil, "target failed to become healthy"},
		{"proxy socket unreachable", good, []string{"KAMAL_PROXY_SOCKET=/nonexistent.sock"}, "dial unix"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			execID, cmdID := f.startDeploy(tt.target, "3s", "2s", tt.env...)
			f.waitExecDone(execID)
			rc, out := f.result(cmdID)
			if rc != "1" || !strings.Contains(out, tt.wantOut) {
				t.Fatalf("result file = rc %q, out %q, want rc 1 and output containing %q", rc, out, tt.wantOut)
			}
			f.wantTarget(good) // 실패한 전환은 대상을 바꾸지 않는다
		})
	}
}

// 같은 서비스의 전환이 겹치면 나중에 설치된 쪽이 남는다. 순서는 Liftoff가 보장해야 한다.
func TestProxyFactsOverlappingDeploysLastInstallWins(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	fast := f.container("fast", sampleConfig{})
	f.deployNow(a)

	slowExec, slowCmd := f.startDeploy(slow, heldLimit.String(), "1s")
	sampleControl(t, slow, appPort, "checked")
	fastExec, fastCmd := f.startDeploy(fast, "30s", "1s")

	f.waitExecDone(fastExec)
	f.wantTarget(fast)
	sampleControl(t, slow, appPort, "ready-now")
	f.waitExecDone(slowExec)
	f.wantTarget(slow) // 먼저 시작했지만 나중에 설치됐다
	for _, id := range []string{slowCmd, fastCmd} {
		if rc, out := f.result(id); rc != "0" {
			t.Fatalf("result of %s = rc %q, out %q, want rc 0", id, rc, out)
		}
	}
}

// 헬스체크 대기 중에 프록시를 재시작하면 그 전환은 사라지고 이전 대상이 복원된다.
func TestProxyFactsRestartDuringHealthWait(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFactsOwnProxy(t)
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(a)
	startedBefore := f.proxyStartedAt()

	// 재시작 전에 끝난 전환의 결과 파일은 재시작 뒤에도 읽힌다.
	doneExec, doneCmd := f.startDeploy(a, "20s", "2s")
	f.waitExecDone(doneExec)
	if rc, _ := f.result(doneCmd); rc != "0" {
		t.Fatalf("result file of the finished deploy = rc %q, want 0", rc)
	}

	execID, cmdID := f.startDeploy(slow, heldLimit.String(), "2s")
	sampleControl(t, slow, appPort, "checked")
	f.restartProxy()

	if res := f.waitExecDone(execID); res.ExitCode != 137 {
		t.Fatalf("exec after proxy restart = %+v, want exit code 137", res)
	}
	if rc, _ := f.result(cmdID); rc != "" {
		t.Fatalf("result file has rc %q although the proxy was restarted", rc)
	}
	if !f.hasResultFiles(doneCmd) {
		t.Fatal("result files of the finished deploy are gone after the proxy restart")
	}
	if rc, out := f.result(doneCmd); rc != "0" || out != "" {
		t.Fatalf("result file of the finished deploy after restart = rc %q, out %q, want rc 0 and no output", rc, out)
	}
	if after := f.proxyStartedAt(); after == startedBefore {
		t.Fatalf("proxy StartedAt did not change: %s", after)
	}
	f.wantTarget(a)
	sampleControl(t, slow, appPort, "ready-now")
	time.Sleep(10 * time.Second) // 새 대상의 헬스체크가 통과할 시간이 지나도 전환되지 않는다
	f.wantTarget(a)
	if got := f.requestApp("/"); got.SHA != "aaa" {
		t.Fatalf("app answered %+v, want sha aaa", got)
	}
}

// 드레인 중에 프록시를 재시작하면 이미 설치된 새 대상이 복원된다.
func TestProxyFactsRestartDuringDrain(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFactsOwnProxy(t)
	a := f.container("aaa", sampleConfig{})
	b := f.container("bbb", sampleConfig{})
	f.deployNow(a)
	startedBefore := f.proxyStartedAt()

	// 이전 대상에 긴 요청을 걸어 드레인이 바로 끝나지 않게 한다.
	holdSlowRequest(t, f.url, f.host)

	execID, cmdID := f.startDeploy(b, "20s", heldLimit.String())
	f.waitTarget(b, 10*time.Second)
	if res := f.inspectExec(execID); !res.Running {
		t.Fatalf("exec = %+v, want still running while the old target drains", res)
	}
	f.restartProxy()

	if res := f.waitExecDone(execID); res.ExitCode != 137 {
		t.Fatalf("exec after proxy restart = %+v, want exit code 137", res)
	}
	if rc, _ := f.result(cmdID); rc != "" {
		t.Fatalf("result file has rc %q although the proxy was restarted", rc)
	}
	if after := f.proxyStartedAt(); after == startedBefore {
		t.Fatalf("proxy StartedAt did not change: %s", after)
	}
	f.wantTarget(b)
	if got := f.requestApp("/"); got.SHA != "bbb" {
		t.Fatalf("app answered %+v, want sha bbb", got)
	}
}
