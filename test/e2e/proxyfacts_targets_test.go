//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/kamalproxy"
)

// 이 파일은 프록시의 대상이 둘일 때 kamal-proxy가 하는 일을 확인한다. 전환은 에이전트가 쓰는 드라이버로 한다.

// startSwitch는 컨테이너 목록으로 전환을 시작하고, 호출이 끝나면 결과를 돌려주는 함수를 돌려준다.
func (f *proxyFacts) startSwitch(deployTimeout time.Duration, containers ...string) (finish func() deploy.SwitchObservation) {
	f.t.Helper()
	ctx := testContext(f.t)
	driver := kamalproxy.New(f.cli, f.proxy)
	driver.DrainTimeout = heldLimit // 긴 요청은 시험이 finish-slow로 끝낸다
	callID := uniqueName(f.service)
	// DB를 거치지 않은 호출이라 결과 파일을 직접 지운다. 시험 ctx는 끝났을 수 있어 새로 만든다.
	f.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := driver.Forget(ctx, callID); err != nil {
			f.t.Logf("forget call %s: %v", callID, err)
		}
	})
	handle, err := driver.PrepareSwitch(ctx, callID, deploy.SwitchRequest{
		AppName: f.service, Host: f.host, Containers: containers, Port: appPort, HealthPath: appHealthPath, DeployTimeout: deployTimeout,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := driver.StartSwitch(ctx, handle); err != nil {
		f.t.Fatal(err)
	}
	return func() deploy.SwitchObservation {
		f.t.Helper()
		return waitCallDone(f.t, ctx, driver, callID, handle, f.service)
	}
}

// waitCallDone은 드라이버의 Observe로 전환 호출이 끝날 때까지 기다리고 끝난 뒤의 관찰을 돌려준다.
func waitCallDone(t *testing.T, ctx context.Context, driver *kamalproxy.Driver, callID, handle, app string) deploy.SwitchObservation {
	t.Helper()
	var obs deploy.SwitchObservation
	eventually(t, heldLimit, "switch call "+callID+" to finish", func() bool {
		var err error
		if obs, err = driver.Observe(ctx, callID, handle, app); err != nil {
			t.Fatal(err)
		}
		return obs.Call != deploy.CallRunning && obs.Call != deploy.CallNotStarted
	})
	return obs
}

// wantTargets는 list --json에 나오는 대상이 containers와 같은지 순서와 상관없이 본다.
func (f *proxyFacts) wantTargets(containers ...string) {
	f.t.Helper()
	var want []string
	for _, name := range containers {
		want = append(want, fmt.Sprintf("%s:%d", name, appPort))
	}
	if got := f.targets(); !deploy.SameContainers(want, got) {
		f.t.Fatalf("proxy targets = %v, want %v", got, want)
	}
}

// answers는 요청을 n번 보내 응답한 버전을 모은다.
func (f *proxyFacts) answers(n int) map[string]int {
	f.t.Helper()
	got := map[string]int{}
	for range n {
		res := f.requestApp("/")
		if res.Status != http.StatusOK {
			f.t.Fatalf("app answered %+v, want 200", res)
		}
		got[res.SHA]++
	}
	return got
}

// 대상 두 개는 둘 다 건강해진 뒤에 한 번에 설치되고, list --json에 둘 다 나오고, 요청은 둘에 나뉜다.
func TestProxyFactsTwoTargetsInstallWhenBothAreHealthy(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFacts(t)
	old := f.container("old", sampleConfig{})
	a := f.container("aaa", sampleConfig{})
	slow := f.container("slow", sampleConfig{HealthHeld: true})
	f.deployNow(old)

	finish := f.startSwitch(heldLimit, a, slow)
	sampleControl(t, a, appPort, "checked")
	sampleControl(t, slow, appPort, "checked")
	f.wantTargets(old)
	sampleControl(t, slow, appPort, "ready-now")

	if obs := finish(); obs.Call != deploy.CallSucceeded || !obs.TargetKnown || !deploy.SameContainers([]string{a, slow}, obs.Targets) {
		t.Fatalf("observation = %+v, want a succeeded call with targets %s and %s", obs, a, slow)
	}
	f.wantTargets(a, slow)
	if got := f.answers(20); got["aaa"] == 0 || got["slow"] == 0 || len(got) != 2 {
		t.Fatalf("answers = %v, want both aaa and slow", got)
	}
}

// 대상 두 개 가운데 하나가 멈춰 있거나 일시 정지돼 있으면 전환은 실패하고 이전 대상이 남는다.
func TestProxyFactsTwoTargetsWithOneDownKeepThePrevious(t *testing.T) {
	skipUnlessProxyFacts(t)
	for _, how := range []string{"stop", "pause"} {
		t.Run(how, func(t *testing.T) {
			f := newProxyFacts(t)
			old := f.container("old", sampleConfig{})
			a := f.container("aaa", sampleConfig{})
			down := f.container("down", sampleConfig{})
			f.deployNow(old)
			docker(t, how, down)

			obs := f.startSwitch(5*time.Second, a, down)()
			if obs.Call != deploy.CallRejected || !slices.Equal(obs.Targets, []string{old}) {
				t.Fatalf("observation = %+v, want a rejected call and target %s", obs, old)
			}
			f.wantTargets(old)
			if got := f.answers(5); got["old"] != 5 {
				t.Fatalf("answers = %v, want only old", got)
			}
		})
	}
}

// 대상 두 개 가운데 하나만 새것으로 바꾼 목록으로 전환해도 요청이 끊기지 않는다. 빠진 대상을 지운 뒤에도 같다.
// 전환하는 동안 짧은 요청을 계속 보내고, 전환 전에 시작해 전환 뒤에 끝나는 긴 요청도 걸어 둔다.
func TestProxyFactsReplaceOneOfTwoTargetsWithoutDroppingRequests(t *testing.T) {
	skipUnlessProxyFacts(t)
	f := newProxyFacts(t)
	a := f.container("aaa", sampleConfig{})
	b := f.container("bbb", sampleConfig{})
	c := f.container("ccc", sampleConfig{HealthDelayMS: 2000})
	if obs := f.startSwitch(20*time.Second, a, b)(); obs.Call != deploy.CallSucceeded {
		t.Fatalf("observation = %+v, want the first two targets installed", obs)
	}

	var (
		mu       sync.Mutex
		answered = map[string]int{}
		failed   []string
		wg       sync.WaitGroup
	)
	send := func() {
		const path = "/"
		res, err := fetchApp(f.url, f.host, path)
		mu.Lock()
		defer mu.Unlock()
		if err != nil || res.Status != http.StatusOK {
			failed = append(failed, fmt.Sprintf("%s: %+v, %v", path, res, err))
			return
		}
		answered[path+" "+res.SHA]++
	}
	var slow []*http.Response
	reached := map[string]bool{}
	for len(slow) < 10 || !reached["aaa"] || !reached["bbb"] {
		if len(slow) >= 30 {
			t.Fatalf("long requests reached only %v", reached)
		}
		resp := holdSlowRequest(t, f.url, f.host)
		reached[resp.Header.Get("X-Sample-SHA")] = true
		slow = append(slow, resp)
	}
	// 짧은 요청은 긴 요청이 두 대상에 모두 걸린 뒤에 시작한다. 그 전에 섞이면 긴 요청이 한 대상에만 갈 수 있다.
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					send()
					time.Sleep(5 * time.Millisecond)
				}
			}
		})
	}
	stopRequests := sync.OnceFunc(func() { close(stop); wg.Wait() })
	t.Cleanup(stopRequests)

	finish := f.startSwitch(20*time.Second, c, b)
	eventually(t, 20*time.Second, "the new target to answer", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return answered["/ ccc"] > 0
	})
	sampleControl(t, a, appPort, "finish-slow")
	sampleControl(t, b, appPort, "finish-slow")
	obs := finish()
	if obs.Call != deploy.CallSucceeded || !deploy.SameContainers([]string{b, c}, obs.Targets) {
		t.Errorf("observation = %+v, want a succeeded call with targets %s and %s", obs, b, c)
	}
	docker(t, "rm", "-f", a) // 호출이 돌아왔으므로 a의 드레인은 끝났다
	time.Sleep(time.Second)
	stopRequests()
	for _, resp := range slow {
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body["end"] != "done" {
			t.Fatalf("long request: %v, %v", body, err)
		}
		answered["/slow "+body["sha"]]++
	}

	if len(failed) != 0 {
		t.Fatalf("%d requests failed during the replacement, first: %s", len(failed), failed[0])
	}
	t.Logf("answers during the replacement: %v", answered)
	// 긴 요청이 빠지는 대상과 남는 대상 모두에 걸려 있었어야 드레인을 본 것이다.
	if answered["/slow aaa"] == 0 || answered["/slow bbb"] == 0 {
		t.Fatalf("answers = %v, want long requests served by both aaa and bbb", answered)
	}
	if got := f.answers(20); got["bbb"] == 0 || got["ccc"] == 0 || len(got) != 2 {
		t.Fatalf("answers after the replacement = %v, want both bbb and ccc", got)
	}
}
