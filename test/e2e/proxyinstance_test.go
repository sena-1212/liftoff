//go:build e2e

package e2e

import (
	"slices"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/kamalproxy"
)

// 전환 호출은 요청을 보내기 전에 자기가 도는 프록시를 남기고, 그 값은 그때의 프록시와 같다.
// 프록시가 재시작하면 프록시의 값이 바뀌어, 재시작 전에 돈 호출을 가려낼 수 있다.
func TestProxyCallRecordsTheProxyItRanIn(t *testing.T) {
	f := newProxyFactsOwnProxy(t)
	ctx := testContext(t)
	driver := kamalproxy.New(f.cli, f.proxy)
	a := f.container("aaa", sampleConfig{})

	before, err := driver.Instance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	callID := uniqueName(f.service) // 결과 파일은 newProxyFactsOn의 정리가 이름으로 지운다
	handle, err := driver.PrepareSwitch(ctx, callID, deploy.SwitchRequest{
		AppName: f.service, Host: f.host, Containers: []string{a}, Port: appPort, HealthPath: appHealthPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 시작하기 전에는 남긴 값이 없다.
	if obs, err := driver.Observe(ctx, callID, handle, f.service); err != nil || obs.Call != deploy.CallNotStarted || obs.CallProxy != "" {
		t.Fatalf("observation before start = %+v, %v; want not started and no proxy recorded", obs, err)
	}
	if err := driver.StartSwitch(ctx, handle); err != nil {
		t.Fatal(err)
	}
	obs := waitCallDone(t, ctx, driver, callID, handle, f.service)
	if obs.Call != deploy.CallSucceeded || !slices.Equal(obs.Targets, []string{a}) || obs.CallProxy != before || obs.ProxyInstance != before {
		t.Fatalf("observation = %+v, want a succeeded call that ran in proxy %s", obs, before)
	}

	f.restartProxy()
	after, err := driver.Instance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatalf("proxy instance did not change over a restart: %s", after)
	}
	obs, err = driver.Observe(ctx, callID, handle, f.service)
	if err != nil {
		t.Fatal(err)
	}
	if obs.CallProxy != before || obs.ProxyInstance != after {
		t.Fatalf("observation after restart = %+v, want call proxy %s and current proxy %s", obs, before, after)
	}
}
