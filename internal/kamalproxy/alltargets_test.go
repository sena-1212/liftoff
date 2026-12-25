package kamalproxy_test

import (
	"reflect"
	"testing"
)

// 상태 보고가 읽는 목록은 앱마다의 대상과 프록시 인스턴스가 따로 조회한 것과 같다.
func TestAllTargets(t *testing.T) {
	proxy := newShellProxy(t)
	d := proxy.driver(t)
	instance, targets, err := d.AllTargets(t.Context())
	if err != nil || instance == "" || targets == nil || len(targets) != 0 {
		t.Fatalf("an empty proxy: %q, %v, %v", instance, targets, err)
	}
	proxy.write(t, "services", `{"blog":{"targets":["liftoff-blog-1:80"]},"shop":{"targets":["liftoff-shop-2:80","liftoff-shop-2-2:80"]}}`)
	again, targets, err := d.AllTargets(t.Context())
	want := map[string][]string{"blog": {"liftoff-blog-1"}, "shop": {"liftoff-shop-2", "liftoff-shop-2-2"}}
	if err != nil || again != instance || !reflect.DeepEqual(targets, want) {
		t.Fatalf("AllTargets = %q, %v, %v; want %q, %v", again, targets, err, instance, want)
	}
	if alone, err := d.Instance(t.Context()); err != nil || alone != instance {
		t.Fatalf("Instance = %q, %v; want the same proxy instance %q", alone, err, instance)
	}
}

// 기준 6: 목록을 읽지 못하면 대상이 없는 것이 아니라 오류다.
func TestAllTargetsFailsWhenUnreadable(t *testing.T) {
	for name, cli := range map[string]string{
		"command failed":       "#!/bin/sh\necho 'Error: dial unix: connection refused'\nexit 1\n",
		"failed after a list":  "#!/bin/sh\necho '{}'\nexit 1\n",
		"no output":            "#!/bin/sh\n",
		"output is not a list": "#!/bin/sh\necho 'panic: oops'\n",
	} {
		t.Run(name, func(t *testing.T) {
			proxy := newShellProxy(t)
			proxy.write(t, "bin/kamal-proxy", cli)
			if instance, targets, err := proxy.driver(t).AllTargets(t.Context()); err == nil {
				t.Fatalf("AllTargets = %q, %v, want an error", instance, targets)
			}
		})
	}
}
