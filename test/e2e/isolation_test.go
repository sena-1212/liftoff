//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 이 파일은 앱 격리·자원 한도·서버 상한·이미지 정리(spec/app-isolation-limits.md)를 실제 Docker와 kamal-proxy로 시험한다.
// 이름이 모두 TestIsolation으로 시작하므로 make e2e RUN='Isolation'으로 고른다.

// inspected는 docker inspect 결과에서 시험이 보는 값이다.
type inspected struct {
	ID         string
	HostConfig struct {
		Memory     int64
		MemorySwap int64
		NanoCpus   int64
		PidsLimit  *int64
	}
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string
		}
	}
	State struct {
		OOMKilled bool
	}
	RestartCount int
}

func inspectContainer(t *testing.T, name string) inspected {
	t.Helper()
	var all []inspected
	if err := json.Unmarshal([]byte(docker(t, "inspect", name)), &all); err != nil || len(all) != 1 {
		t.Fatalf("inspect %s: %v (%d results)", name, err, len(all))
	}
	return all[0]
}

// networkNames는 컨테이너가 붙은 네트워크 이름들이다.
func (i inspected) networkNames() []string {
	var names []string
	for name := range i.NetworkSettings.Networks {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// onlyNetwork는 컨테이너가 붙은 네트워크가 하나뿐임을 확인하고 그 이름을 돌려준다.
func onlyNetwork(t *testing.T, container string) string {
	t.Helper()
	names := inspectContainer(t, container).networkNames()
	if len(names) != 1 {
		t.Fatalf("%s is attached to networks %v, want exactly one", container, names)
	}
	return names[0]
}

// wantAppNetwork는 네트워크가 그 앱의 라벨을 달고 있는지 본다. 에이전트는 앱 ID와 앱 이름 라벨로 네트워크를 찾는다.
func wantAppNetwork(t *testing.T, network, app string) {
	t.Helper()
	if got := docker(t, "network", "inspect", "--format", `{{index .Labels "dev.liftoff.app"}}`, network); got != app {
		t.Fatalf("network %s has app label %q, want %q", network, got, app)
	}
	if got := docker(t, "network", "inspect", "--format", `{{index .Labels "dev.liftoff.app-id"}}`, network); got == "" {
		t.Fatalf("network %s has no app-id label", network)
	}
}

// probeFrom은 임시 컨테이너를 dockerArgs의 네트워크로 띄워 target에 연결해 보고, 연결되는지 돌려준다.
// 연결하지 못해 끝난 것(종료 코드 1)과 docker 자체의 실패를 구분한다.
func probeFrom(t *testing.T, image string, dockerArgs []string, mode, target string) bool {
	t.Helper()
	args := append([]string{"run", "--rm"}, dockerArgs...)
	args = append(args, "--entrypoint", "/sampleapp", image, "probe", mode, target)
	out, err := tryDocker(args...)
	if err == nil {
		return true
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && strings.Contains(out, "probe failed") {
		return false
	}
	t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	return false
}

// 완료 기준 1, 2: 두 앱의 컨테이너는 각자의 앱 네트워크에만 붙고 프록시는 둘 다에 붙는다. 한 앱의 네트워크 안에서
// 다른 앱 컨테이너의 이름과 IP:실제 포트로는 연결되지 않고 프록시를 거친 요청은 성공한다. 앱 네트워크 안에서도
// 네트워크 밖(호스트의 시험 서버)으로는 연결된다.
func TestIsolationAppNetworks(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "60s"})
	repoA, repoB := newRepo(t), newRepo(t)
	vA, vB := repoA.commitApp(sampleConfig{}), repoB.commitApp(sampleConfig{})
	appA := s.registerApp(repoA, appPort, appHealthPath)
	appB := s.registerApp(repoB, appPort, appHealthPath)
	a := s.deployed(appA, repoA, vA)
	b := s.deployed(appB, repoB, vB)
	ctrA, ctrB := deploy.ContainerName(appA, a), deploy.ContainerName(appB, b)

	netA, netB := onlyNetwork(t, ctrA), onlyNetwork(t, ctrB)
	if netA == netB || netA == proxyNetwork || netB == proxyNetwork {
		t.Fatalf("app networks are %s and %s (common network %s), want one separate network per app", netA, netB, proxyNetwork)
	}
	wantAppNetwork(t, netA, appA)
	wantAppNetwork(t, netB, appB)
	proxyNets := inspectContainer(t, proxyContainer).networkNames()
	if !slices.Contains(proxyNets, netA) || !slices.Contains(proxyNets, netB) {
		t.Fatalf("proxy is attached to %v, want both %s and %s", proxyNets, netA, netB)
	}
	wantAnswer(t, appA, vA, a)
	wantAnswer(t, appB, vB, b)

	// 시험 도구는 sampleapp 이미지의 probe다. 컨테이너를 만들지 않고 A의 네트워크 네임스페이스를 빌려 연결한다.
	img := sampleImage(t, "probe", sampleConfig{})
	addr := func(host string) string { return net.JoinHostPort(host, strconv.Itoa(appPort)) }
	ipA := inspectContainer(t, ctrA).NetworkSettings.Networks[netA].IPAddress
	ipB := inspectContainer(t, ctrB).NetworkSettings.Networks[netB].IPAddress
	if ipA == "" || ipB == "" {
		t.Fatalf("container IPs are %q and %q", ipA, ipB)
	}
	inA, inB := []string{"--network", "container:" + ctrA}, []string{"--network", "container:" + ctrB}
	// 대조: 같은 방법으로 자기 자신의 IP:포트에는 연결된다. 도구와 포트가 맞다는 뜻이다.
	if !probeFrom(t, img, inA, "tcp", addr(ipA)) || !probeFrom(t, img, inB, "tcp", addr(ipB)) {
		t.Fatal("probe could not reach the container's own address")
	}
	for _, c := range []struct {
		from   []string
		target string
		what   string
	}{
		{inA, addr(ctrB), "A to B by name"},
		{inA, addr(ipB), "A to B by IP"},
		{inB, addr(ctrA), "B to A by name"},
		{inB, addr(ipA), "B to A by IP"},
	} {
		if probeFrom(t, img, c.from, "tcp", c.target) {
			t.Fatalf("%s connected to %s, want it to fail", c.what, c.target)
		}
	}
	wantAnswer(t, appB, vB, b)

	// 완료 기준 2: 앱 네트워크에 붙인 임시 컨테이너에서 네트워크 밖으로 나간다. 시험 서버는 호스트에서 연다.
	// "tcp"면 Go가 IPv6 겸용 소켓을 열고, WSL2는 그 포트를 Windows의 ::1로만 중계해 컨테이너가 닿지 못한다.
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	outside := fmt.Sprintf("http://host.docker.internal:%d/", l.Addr().(*net.TCPAddr).Port)
	hostArgs := []string{"--add-host", "host.docker.internal:host-gateway"}
	// 대조: 기본 네트워크에서도 닿지 않으면 이 환경에서는 호스트로 나가는 시험을 할 수 없다.
	// WSL2의 Docker Desktop은 새로 연 포트를 1~2초 뒤에야 중계하므로 닿을 때까지 기다린다.
	eventually(t, 30*time.Second, "the test server on the host to be reachable from the default network ("+outside+")", func() bool {
		return probeFrom(t, img, append([]string{"--network", "bridge"}, hostArgs...), "http", outside)
	})
	if !probeFrom(t, img, append([]string{"--network", netA}, hostArgs...), "http", outside) {
		t.Fatalf("a container on app network %s cannot reach %s", netA, outside)
	}
}

// 완료 기준 3: 프록시를 앱 네트워크에서 떼어 낸 경우와, 프록시를 다시 만들어 연결과 대상 등록이 모두 사라진 경우
// 모두 새 배포 없이 정기 점검 뒤 앱이 프록시로 응답한다. 공용 프록시를 지우지 않도록 이 시험만 쓰는 프록시를 쓴다.
func TestIsolationProxyReattach(t *testing.T) {
	p := newOwnProxy(t)
	s := newSystem(t, systemOptions{checkInterval: "2s", proxy: p})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	host := app + ".localhost"
	network := onlyNetwork(t, deploy.ContainerName(app, a))
	answers := func() bool {
		got, err := fetchApp(p.url, host, "/")
		return err == nil && got.Status == http.StatusOK && got.SHA == v1 && got.Deployment == strconv.FormatInt(a, 10)
	}
	attached := func() bool { return slices.Contains(inspectContainer(t, p.name).networkNames(), network) }
	if !attached() || !answers() {
		t.Fatalf("the app does not answer through its own proxy after the deployment (attached %t)", attached())
	}
	records := len(s.history(app))

	// 프록시만 떼어 낸다. 대상 등록은 그대로이므로 다시 등록하지 않고 연결만 되살린다.
	// 점검(2초)이 단정보다 먼저 고칠 수 있으므로 고장 난 상태는 단정하지 않고, docker 명령의 성공으로 장애를 만들었음을 본다.
	docker(t, "network", "disconnect", network, p.name)
	eventually(t, 40*time.Second, "the proxy to be attached to the app network again", attached)
	eventually(t, 40*time.Second, "the app to answer after the proxy was reattached", answers)
	if n := s.appCommands(app, "register"); n != 0 {
		t.Fatalf("%d register commands after a detach that left the registration, want 0", n)
	}

	// 프록시를 새로 만든다. 새 프록시는 앱 네트워크에 붙어 있지도 않고 대상도 모른다.
	p.recreate()
	eventually(t, 60*time.Second, "the app to answer after the proxy was recreated", answers)
	if !attached() {
		t.Fatal("the app answers but the proxy is not attached to its network")
	}
	if n := s.appCommands(app, "register"); n != 1 {
		t.Fatalf("%d register commands after the proxy was recreated, want 1", n)
	}
	if got := len(s.history(app)); got != records {
		t.Fatalf("history has %d records, want the %d from before the repairs", got, records)
	}
	wantContainers(t, app, a)
}

// 완료 기준 5: 새 컨테이너의 메모리·스왑 포함 한도, CPU, 프로세스 수 한도가 설정값과 같고, 에이전트 환경 변수를 바꾸면 그 값이 쓰인다.
func TestIsolationResourceLimits(t *testing.T) {
	for _, c := range []struct {
		name     string
		opts     systemOptions
		memory   int64
		nanoCPUs int64
		pids     int64
	}{
		{"defaults", systemOptions{}, 512 << 20, 1_000_000_000, 512},
		{"from env", systemOptions{appMemory: "256m", appCPUs: "0.5", appPIDs: "128"}, 256 << 20, 500_000_000, 128},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.opts.checkInterval = "60s"
			s := newSystem(t, c.opts)
			repo := newRepo(t)
			v1 := repo.commitApp(sampleConfig{})
			app := s.registerApp(repo, appPort, appHealthPath)
			a := s.deployed(app, repo, v1)

			got := inspectContainer(t, deploy.ContainerName(app, a)).HostConfig
			if got.Memory != c.memory || got.MemorySwap != c.memory || got.NanoCpus != c.nanoCPUs || got.PidsLimit == nil || *got.PidsLimit != c.pids {
				pids := int64(-1)
				if got.PidsLimit != nil {
					pids = *got.PidsLimit
				}
				t.Fatalf("limits are memory %d swap-inclusive %d cpus %d pids %d, want memory and swap-inclusive %d cpus %d pids %d",
					got.Memory, got.MemorySwap, got.NanoCpus, pids, c.memory, c.nanoCPUs, c.pids)
			}
		})
	}
}

// loop는 stop이 켜질 때까지 interval마다 fn을 부르는 goroutine이다. 시험 함수(t)는 goroutine에서 쓰지 않는다.
func loop(wg *sync.WaitGroup, stop *atomic.Bool, interval time.Duration, fn func()) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			fn()
			time.Sleep(interval)
		}
	}()
}

// seenDeployments는 반복 요청에서 새 버전이 응답했을 때의 배포 ID를 모은다. 새 배포의 ID는 push 응답을 받은 뒤에야 알 수 있으므로
// 요청 중에는 모으기만 하고 판정은 ID를 안 뒤에 한다.
type seenDeployments struct {
	mu  sync.Mutex
	ids []string
}

func (s *seenDeployments) add(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = append(s.ids, id)
}

// others는 want가 아닌 배포 ID다.
func (s *seenDeployments) others(want int64) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, id := range s.ids {
		if id != strconv.FormatInt(want, 10) {
			out = append(out, id)
		}
	}
	return out
}

// requestStats는 프록시를 거친 반복 요청의 결과를 센다.
type requestStats struct {
	total, failed atomic.Int64
	first         atomic.Value // 처음 실패한 요청의 모습
}

// request는 요청 하나를 보내 200이고 allow가 허용하는 응답(앱과 배포가 맞음)인지 센다.
func (r *requestStats) request(base, host string, allow func(appResponse) bool) {
	got, err := fetchApp(base, host, "/")
	r.total.Add(1)
	if err != nil || got.Status != http.StatusOK || !allow(got) {
		if r.failed.Add(1) == 1 {
			r.first.Store(fmt.Sprintf("%+v, error %v", got, err))
		}
	}
}

func (r *requestStats) firstFailure() string {
	s, _ := r.first.Load().(string)
	return s
}

// 완료 기준 6: 한 앱이 메모리 한도를 넘겨 죽고 다시 뜨기를 반복하는 동안 다른 앱은 프록시로 계속 응답하고, 에이전트는 다른
// 앱의 배포를 끝낸다. 죽은 앱은 요청을 멈추면 같은 컨테이너가 같은 버전으로 다시 응답한다.
func TestIsolationMemoryExhaustion(t *testing.T) {
	s := newSystem(t, systemOptions{appMemory: "64m", checkInterval: "60s"})
	repoA, repoB := newRepo(t), newRepo(t)
	vA, vB := repoA.commitApp(sampleConfig{}), repoB.commitApp(sampleConfig{})
	appA := s.registerApp(repoA, appPort, appHealthPath)
	appB := s.registerApp(repoB, appPort, appHealthPath)
	a := s.deployed(appA, repoA, vA)
	b := s.deployed(appB, repoB, vB)
	ctrA := deploy.ContainerName(appA, a)
	idA := inspectContainer(t, ctrA).ID
	vB2 := repoB.commit("second")

	var stop atomic.Bool
	var wg sync.WaitGroup
	t.Cleanup(func() { stop.Store(true); wg.Wait() })
	var bStats requestStats
	var b2 seenDeployments // B의 새 버전이 응답한 배포 ID. 새 배포의 ID를 안 뒤에 대조한다.
	allowB := func(got appResponse) bool {
		if got.SHA == vB2 {
			b2.add(got.Deployment)
			return true
		}
		return got.SHA == vB && got.Deployment == strconv.FormatInt(b, 10)
	}
	// A는 요청마다 메모리를 계속 할당해 한도에서 죽는다. Docker가 다시 띄우면 다음 요청이 또 죽인다.
	loop(&wg, &stop, 300*time.Millisecond, func() { fetchApp(proxyURL, appA+".localhost", "/leak") })
	loop(&wg, &stop, 50*time.Millisecond, func() { bStats.request(proxyURL, appB+".localhost", allowB) })

	eventually(t, 60*time.Second, "the app's container to be restarted after being killed", func() bool {
		return inspectContainer(t, ctrA).RestartCount >= 1
	})

	// A에 부하가 계속되는 동안 B의 배포가 끝나고 새 버전이 응답한다.
	pushAt := time.Now()
	restartsAtPush := inspectContainer(t, ctrA).RestartCount
	id := s.push(repoB, vB2)
	s.waitStatus(appB, id, "succeeded", deployWait)
	doneAt := time.Now()
	wantAnswer(t, appB, vB2, id)

	// 부하는 아직 계속되고 있다. B의 배포가 진행되는 동안 A가 메모리 한도를 넘겼는지 지난 이벤트로 본다(폴링처럼 놓치지 않는다).
	if stop.Load() {
		t.Fatal("the load stopped before app B's deployment finished")
	}
	events := docker(t, "events", "--since", strconv.FormatInt(pushAt.Unix(), 10), "--until", strconv.FormatInt(doneAt.Unix()+1, 10),
		"--filter", "container="+idA, "--filter", "event=oom")
	restarts := inspectContainer(t, ctrA).RestartCount
	if !strings.Contains(events, "oom") || restarts <= restartsAtPush {
		t.Fatalf("while app B deployed (%s to %s) app A had OOM events %q and went from %d to %d restarts, want an OOM and a restart",
			pushAt.Format(time.StampMilli), doneAt.Format(time.StampMilli), events, restartsAtPush, restarts)
	}

	stop.Store(true)
	wg.Wait()
	if bStats.total.Load() == 0 || bStats.failed.Load() != 0 {
		t.Fatalf("app B answered %d of %d requests correctly while app A ran out of memory (first failure %s)",
			bStats.total.Load()-bStats.failed.Load(), bStats.total.Load(), bStats.firstFailure())
	}
	if others := b2.others(id); len(others) != 0 {
		t.Fatalf("app B's new version answered with deployments %v, want only %d", others, id)
	}
	t.Logf("app A restarted %d times; app B answered %d requests", restarts, bStats.total.Load())

	// 요청을 멈추면 같은 컨테이너가 같은 버전으로 돌아온다(Docker의 재시작 간격이 길어질 수 있어 넉넉히 기다린다).
	eventuallyAnswers(t, appA, vA, a)
	wantContainers(t, appA, a)
	wantAnswer(t, appB, vB2, id)
}

// 완료 기준 10: 서버의 배포 자리가 하나이고 다른 앱의 배포가 그 자리를 쓰는 동안 또 다른 앱의 배포는 시작하지 않고 대기로
// 남으며, 그동안 세 번째 앱의 점검(프록시 등록 복구)은 계속된다. 자리가 나면 대기 배포가 시작된다.
func TestIsolationDeploymentCap(t *testing.T) {
	s := newSystem(t, systemOptions{maxDeployments: "1", checkInterval: "2s"})
	repos := []*gitRepo{newRepo(t), newRepo(t), newRepo(t)}
	apps := make([]string, len(repos))
	shas := make([]string, len(repos))
	ids := make([]int64, len(repos))
	for i, repo := range repos {
		shas[i] = repo.commitApp(sampleConfig{})
		apps[i] = s.registerApp(repo, appPort, appHealthPath)
		ids[i] = s.deployed(apps[i], repo, shas[i])
	}
	holder, waiter, checked := 0, 1, 2

	// 첫 앱의 빌드를 붙잡아 배포 자리를 차지하게 하고, 두 번째 앱의 배포를 넣는다.
	s.hold("build")
	holding := s.push(repos[holder], repos[holder].commit("second"))
	eventually(t, deployWait, "the first app's build to be held", func() bool { return s.buildHeld(holding) })
	waiterSHA := repos[waiter].commit("second")
	waiting := s.push(repos[waiter], waiterSHA)

	// 대기 배포를 접수한 뒤에 시작한 그 앱의 점검 차례가 끝까지 갔다. 앱의 차례는 한 번에 하나이므로, 지금부터 세 번째 조회가
	// 에이전트에 갔으면 두 번째 조회의 차례는 접수 뒤에 시작해 이미 놓였다(첫 조회는 접수 전에 만든 것일 수 있다).
	// 그 차례가 배포를 시작하지 않았다.
	s.waitChecks(apps[waiter], 3)

	// 세 번째 앱은 프록시가 등록을 잃게 한다. 점검이 사람 손 없이 되살린다(고장 난 순간은 점검이 먼저 고칠 수 있어 단정하지 않는다).
	docker(t, "exec", proxyContainer, "kamal-proxy", "remove", apps[checked])
	eventuallyAnswers(t, apps[checked], shas[checked], ids[checked])
	if n := s.appCommands(apps[checked], "register"); n != 1 {
		t.Fatalf("%d register commands for the checked app, want 1", n)
	}

	// 그 점검 차례들이 지난 뒤에도 대기 배포는 시작하지 않았다.
	if got := s.record(apps[waiter], waiting).Status; got != "queued" {
		t.Fatalf("the second app's deployment is %s while the only deployment slot is in use, want queued", got)
	}
	if n := s.commandTotal(waiting); n != 0 {
		t.Fatalf("%d commands were created for the queued deployment", n)
	}
	if got := s.record(apps[holder], holding).Status; got != "running" {
		t.Fatalf("the first app's deployment is %s, want running", got)
	}
	wantAnswer(t, apps[waiter], shas[waiter], ids[waiter])

	// 자리가 나면 대기 배포가 시작된다.
	s.release("build")
	s.waitStatus(apps[holder], holding, "succeeded", deployWait)
	s.waitStatus(apps[waiter], waiting, "succeeded", deployWait)
	if got := s.record(apps[waiter], waiting).CommitSHA; got != waiterSHA {
		t.Fatalf("the queued deployment recorded commit %s, want the pushed %s", got, waiterSHA)
	}
	wantAnswer(t, apps[waiter], waiterSHA, waiting)
	wantAnswer(t, apps[checked], shas[checked], ids[checked])
}

// labeledImages는 앱의 라벨이 붙은 이미지의 ID(중복 없이)다.
func labeledImages(t *testing.T, app string) []string {
	t.Helper()
	out := docker(t, "images", "-aq", "--no-trunc", "--filter", "label=dev.liftoff.app="+app)
	ids := strings.Fields(out)
	slices.Sort(ids)
	return slices.Compact(ids)
}

// wantImages는 앱의 라벨이 붙은 이미지가 그 기록들의 서로 다른 이미지만 남을 때까지 기다린다. 정리는 주기를 짧게 해도 한참 뒤에 일어난다.
func (s *system) wantImages(app string, deploymentIDs ...int64) {
	s.t.Helper()
	var want []string
	for _, id := range deploymentIDs {
		image := s.image(id)
		if image == "" {
			s.t.Fatalf("deployment %d has no image recorded", id)
		}
		want = append(want, image)
	}
	slices.Sort(want)
	if len(slices.Compact(slices.Clone(want))) != len(want) {
		s.t.Fatalf("images of deployments %v are not all different: %v", deploymentIDs, want)
	}
	var got []string
	deadline := time.Now().Add(90 * time.Second)
	for {
		got = labeledImages(s.t, app)
		if slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("images of %s = %v, want %v", app, got, want)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// imageID는 이름이나 ID가 가리키는 이미지의 ID다. Docker가 그런 이미지가 없다고 답했을 때만 빈 문자열이고,
// 조회 자체가 실패하면 오류다.
func imageID(ref string) (string, error) {
	out, err := tryDocker("image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		if strings.Contains(out, "No such image") {
			return "", nil
		}
		return "", fmt.Errorf("docker image inspect %s: %v: %s", ref, err, out)
	}
	return out, nil
}

// mustImageID는 imageID와 같되 조회가 실패하면 시험을 멈춘다.
func mustImageID(t *testing.T, ref string) string {
	t.Helper()
	id, err := imageID(ref)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// deploymentImages는 그 배포가 빌드한 이미지(앱과 배포 ID 라벨이 붙은 것)의 ID다. 태그는 빌드마다 달라 라벨로 찾는다.
func deploymentImages(app string, deployment int64) ([]string, error) {
	out, err := tryDocker("images", "-aq", "--no-trunc",
		"--filter", "label=dev.liftoff.app="+app, "--filter", fmt.Sprintf("label=dev.liftoff.deployment-id=%d", deployment))
	if err != nil {
		return nil, fmt.Errorf("docker images: %v: %s", err, out)
	}
	ids := strings.Fields(out)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// wantImageGone은 그 배포가 빌드한 이미지와 그 ID의 이미지 자체가 모두 없어질 때까지 기다린다.
// 조회가 성공해 빈 목록을 받았고 Docker가 그 ID의 이미지가 없다고 답했을 때만 지워진 것으로 본다.
func wantImageGone(t *testing.T, app string, deployment int64, id string) {
	t.Helper()
	var lastErr error
	eventually(t, 90*time.Second, fmt.Sprintf("image of deployment %d (%s) to be removed", deployment, id), func() bool {
		labeled, err := deploymentImages(app, deployment)
		if err != nil {
			lastErr = err
			return false
		}
		got, err := imageID(id)
		if err != nil {
			lastErr = err
			return false
		}
		return len(labeled) == 0 && got == ""
	})
	if lastErr != nil {
		t.Logf("docker lookups failed while waiting: %v", lastErr)
	}
}

// 완료 기준 13: 7번 배포한 뒤 정리가 끝나면 서비스 중인 이미지와 그 전 5개만 남는다. 빌드 뒤 실패한 배포의 이미지와 취소 뒤
// 늦게 끝난 빌드의 이미지도 남지 않는다. 같은 이미지로 되돌린 이력은 한 번만 센다. 정리된 이미지의 기록으로 롤백하면
// 완료 기준 15처럼 409 image_not_retained이고 아무것도 바뀌지 않는다.
func TestIsolationImageRetention(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "2s", imagePruneInterval: "3s", deployTimeout: "6s"})
	repo := newRepo(t)
	app := s.registerApp(repo, appPort, appHealthPath)
	var shas []string
	var ids []int64
	for i := 1; i <= 7; i++ {
		var sha string
		if i == 1 {
			sha = repo.commitApp(sampleConfig{})
		} else {
			sha = repo.commit(fmt.Sprintf("v%d", i))
		}
		shas = append(shas, sha)
		ids = append(ids, s.deployed(app, repo, sha))
	}
	seen := map[string]int64{}
	for _, id := range ids {
		image := s.image(id)
		if other, dup := seen[image]; image == "" || dup {
			t.Fatalf("image of deployment %d is %q (deployment %d has the same), want 7 different images", id, image, other)
		}
		seen[image] = id
	}
	// 서비스 중인 7번째와 그 전 5개(6~2번째), 정확히 6개만 남고 첫 이미지는 지워진다.
	s.wantImages(app, ids[1:]...)
	if got := labeledImages(t, app); len(got) != 6 {
		t.Fatalf("%d images are kept, want 6", len(got))
	}

	// 빌드는 됐지만 헬스체크에 실패해 전환하지 못한 배포의 이미지는 서비스한 적이 없어 남지 않는다.
	failing := s.push(repo, repo.commitApp(sampleConfig{HealthFail: true}))
	if rec := s.waitStatus(app, failing, "failed", deployWait); rec.Failure == nil || rec.Failure.Stage == "build" {
		t.Fatalf("failure of the unhealthy deployment = %+v, want a failure after the build", rec.Failure)
	}
	failingImage := s.image(failing)
	if failingImage == "" {
		t.Fatal("the unhealthy deployment has no image recorded")
	}
	if _, kept := seen[failingImage]; kept {
		t.Fatalf("the unhealthy deployment's image %s is the same as a served one", failingImage)
	}
	wantImageGone(t, app, failing, failingImage)
	s.wantImages(app, ids[1:]...)

	// 정리된 첫 이미지의 기록으로는 롤백할 수 없고, 거절은 자동 배포 상태와 다른 기록의 상태를 바꾸지 않는다.
	// 자동 배포가 켜져 있는 지금 확인한다(성공한 롤백은 자동 배포를 멈춘다).
	if s.paused(app) {
		t.Fatal("auto deploy is paused before any rollback")
	}
	before := s.state(app)
	status, body := s.rollback(app, ids[0])
	if status != http.StatusConflict || errorCode(body) != "image_not_retained" {
		t.Fatalf("rollback to a pruned image: %d %v, want 409 image_not_retained", status, body)
	}
	if after := s.state(app); after != before || s.paused(app) {
		t.Fatalf("the rejected rollback changed the app:\n before %s\n after  %s", before, after)
	}

	// 빌드를 붙잡은 배포를 롤백으로 취소한 뒤 빌드를 풀어도, 취소된 배포의 이미지는 남지 않는다.
	// 에이전트는 취소된 빌드를 시작하지 않으므로 여기서는 늦게 성공한 빌드의 이미지가 생기지 않는다. 그 경우는 단위 시험이 본다:
	// 취소된 작업의 늦은 빌드 결과는 기록되지 않고(queue의 TestRollbackCancelsWorkBeforeSwitch), 기록에 없는 앱 이미지는
	// 정리된다(dockerrt의 TestPruneImages).
	// 6번째로 롤백한 뒤 7번째로 다시 롤백하면 이력에 같은 이미지가 둘씩 생긴다(6번째 이미지 둘, 7번째 이미지 둘). 같은 이미지를
	// 한 번만 세면 현재(7번째)를 뺀 6, 5, 4, 3, 2번째가 5개이므로 2번째 이미지가 남고, 기록 수로 세면 2번째는 정리된다.
	healthy := repo.commitApp(sampleConfig{})
	s.hold("build")
	canceled := s.push(repo, healthy)
	eventually(t, deployWait, "the agent to hold the build", func() bool { return s.buildHeld(canceled) })
	s.waitStatus(app, s.mustRollback(app, ids[5]), "succeeded", deployWait)
	if got := s.record(app, canceled).Status; got != "canceled" {
		t.Fatalf("running deployment is %s after the rollback was accepted, want canceled", got)
	}
	wantAnswer(t, app, shas[5], ids[5])
	rb := s.mustRollback(app, ids[6])
	s.waitStatus(app, rb, "succeeded", deployWait)
	wantAnswer(t, app, shas[6], ids[6])
	s.releaseCanceledBuild(canceled)
	// 남은 이미지가 이 기록들의 이미지와 정확히 같아질 때까지 기다리므로, 취소된 배포의 이미지가 남지 않는 것도 함께 확인한다.
	s.wantImages(app, ids[1:]...)
	if got := labeledImages(t, app); len(got) != 6 {
		t.Fatalf("%d images are kept after the rollbacks, want 6 including the oldest", len(got))
	}
	wantAnswer(t, app, shas[6], ids[6])
	wantContainers(t, app, rb)
}

// 완료 기준 17: 이 변경 전처럼 공용 네트워크에서 서비스 중인 컨테이너를 새 코드로 다시 배포하면, 전환 동안 반복 요청이
// 하나도 실패하지 않고 새 컨테이너는 앱 네트워크에서 서비스한다.
//
// 변경 전의 컨테이너는 만들 수 없으므로, 새 코드로 배포한 컨테이너를 공용 네트워크로 옮기고 앱 네트워크를 지워 같은 상태로 만든다.
func TestIsolationLegacyContainerRedeploy(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "60s", drainTimeout: "5s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	host := app + ".localhost"
	legacy := deploy.ContainerName(app, a)
	v2 := repo.commit("second") // 지금 커밋해 두고 푸시는 반복 요청을 켠 뒤에 한다

	// 이름은 그대로 두고 공용 네트워크에 붙인 뒤 앱 네트워크에서 뗀다. 프록시도 앱 네트워크에서 떼고 그 네트워크를 지운다.
	appNet := onlyNetwork(t, legacy)
	docker(t, "network", "connect", proxyNetwork, legacy)
	docker(t, "network", "disconnect", appNet, legacy)
	docker(t, "network", "disconnect", "-f", appNet, proxyContainer)
	docker(t, "network", "rm", appNet)
	if got := inspectContainer(t, legacy).networkNames(); !slices.Equal(got, []string{proxyNetwork}) {
		t.Fatalf("legacy container is attached to %v, want only %s", got, proxyNetwork)
	}
	// 프록시가 새 주소로 연결을 다시 맺을 때까지 기다리고, 한동안 계속 응답하는지 본다.
	healthy := func() bool {
		got, err := fetchApp(proxyURL, host, "/")
		return err == nil && got.Status == http.StatusOK && got.SHA == v1
	}
	eventually(t, 30*time.Second, "the legacy container to answer through the proxy", healthy)
	for i := 0; i < 10; i++ {
		if !healthy() {
			t.Fatal("the legacy container stopped answering before the redeployment")
		}
		time.Sleep(50 * time.Millisecond)
	}

	var stop atomic.Bool
	var wg sync.WaitGroup
	t.Cleanup(func() { stop.Store(true); wg.Wait() })
	var stats requestStats
	var next seenDeployments // 새 버전이 응답한 배포 ID. 새 배포의 ID를 안 뒤에 대조한다.
	allow := func(got appResponse) bool {
		if got.SHA == v2 {
			next.add(got.Deployment)
			return true
		}
		return got.SHA == v1 && got.Deployment == strconv.FormatInt(a, 10)
	}
	loop(&wg, &stop, 25*time.Millisecond, func() { stats.request(proxyURL, host, allow) })

	b := s.push(repo, v2)
	s.waitStatus(app, b, "succeeded", deployWait)
	// 이전 컨테이너가 드레인 뒤 지워질 때까지 요청을 이어 간다.
	wantContainers(t, app, b)
	wantAnswer(t, app, v2, b)
	time.Sleep(time.Second)
	stop.Store(true)
	wg.Wait()
	if stats.total.Load() < 20 || stats.failed.Load() != 0 {
		t.Fatalf("%d of %d requests failed during the redeployment (first failure %s), want 0 of at least 20",
			stats.failed.Load(), stats.total.Load(), stats.firstFailure())
	}
	if others := next.others(b); len(others) != 0 {
		t.Fatalf("the new version answered with deployments %v, want only %d", others, b)
	}

	fresh := deploy.ContainerName(app, b)
	newNet := onlyNetwork(t, fresh)
	if newNet == proxyNetwork {
		t.Fatalf("the new container is on the common network %s", proxyNetwork)
	}
	wantAppNetwork(t, newNet, app)
	if !slices.Contains(inspectContainer(t, proxyContainer).networkNames(), newNet) {
		t.Fatalf("proxy is not attached to the new app network %s", newNet)
	}
}
