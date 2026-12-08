package deploy

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func testJob() Job {
	return Job{
		DeploymentID: 7, AppID: 1, AppName: "blog", Host: "blog.localhost",
		RepoURL: "/tmp/repo", Branch: "main", CommitSHA: "abc", Port: 80, HealthPath: "/up",
	}
}

func TestFlowDeploysAndRemovesPrevious(t *testing.T) {
	builder, runtime, proxy, rec := &FakeBuilder{}, &FakeRuntime{}, &FakeProxy{}, &MemoryRecorder{}
	runtime.Start(context.Background(), ContainerSpec{Name: "liftoff-blog-6"})
	job := testJob()
	job.PreviousContainer = "liftoff-blog-6"

	res := Flow{builder, runtime, proxy}.Run(context.Background(), job, rec)

	if res.Outcome != Succeeded || res.Container != "liftoff-blog-7" || res.Image != "fake-image:abc-7" {
		t.Fatalf("result = %+v", res)
	}
	if got := proxy.Target("blog"); got != "liftoff-blog-7" {
		t.Fatalf("proxy target = %q", got)
	}
	containers := runtime.Containers()
	if _, ok := containers["liftoff-blog-7"]; !ok || len(containers) != 1 {
		t.Fatalf("containers = %v, want only the new one", containers)
	}
	if got := rec.Stages(); !reflect.DeepEqual(got, []Stage{StageBuild, StageStart}) {
		t.Fatalf("stages = %v", got)
	}
	if last, ok := rec.Last(); !ok || last.Outcome != Succeeded || rec.FinishedCount() != 1 {
		t.Fatalf("recorded = %+v, %v", last, ok)
	}
}

func TestFlowRollbackSkipsBuild(t *testing.T) {
	builder, runtime, proxy, rec := &FakeBuilder{}, &FakeRuntime{}, &FakeProxy{}, &MemoryRecorder{}
	job := testJob()
	job.Image = "sha256:old"

	res := Flow{builder, runtime, proxy}.Run(context.Background(), job, rec)

	if res.Outcome != Succeeded || res.Image != "sha256:old" {
		t.Fatalf("result = %+v", res)
	}
	if n := len(builder.Builds()); n != 0 {
		t.Fatalf("builder was called %d times for a rollback", n)
	}
	if got := runtime.Containers()["liftoff-blog-7"].Image; got != "sha256:old" {
		t.Fatalf("container image = %q", got)
	}
}

func TestFlowFailures(t *testing.T) {
	tests := []struct {
		name          string
		builderErr    error
		startErr      error
		proxyErr      error
		wantStage     Stage
		wantContainer bool // 실패 결과에 새 컨테이너 이름이 남는지
	}{
		{"build fails", Failf("Dockerfile not found"), nil, nil, StageBuild, false},
		{"start fails", nil, Failf("image not found"), nil, StageStart, true},
		{"health check fails", nil, nil, Failf("target failed to become healthy"), StageSwitch, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := &FakeBuilder{Err: tt.builderErr}
			runtime := &FakeRuntime{StartErr: tt.startErr}
			proxy := &FakeProxy{Err: tt.proxyErr}
			rec := &MemoryRecorder{}
			runtime.Start(context.Background(), ContainerSpec{Name: "liftoff-blog-6"})
			runtime.StartErr = tt.startErr
			proxy.Switch(context.Background(), SwitchRequest{AppName: "other", Container: "x"})
			job := testJob()
			job.PreviousContainer = "liftoff-blog-6"

			res := Flow{builder, runtime, proxy}.Run(context.Background(), job, rec)

			if res.Outcome != Failed || res.Stage != tt.wantStage || res.Reason == "" {
				t.Fatalf("result = %+v", res)
			}
			if (res.Container != "") != tt.wantContainer {
				t.Fatalf("result container = %q", res.Container)
			}
			// 실패한 새 컨테이너는 남지 않고, 기존 컨테이너와 프록시 대상은 그대로다.
			containers := runtime.Containers()
			if _, ok := containers["liftoff-blog-6"]; !ok || len(containers) != 1 {
				t.Fatalf("containers = %v, want only the previous one", containers)
			}
			if got := proxy.Target("blog"); got != "" {
				t.Fatalf("proxy target changed to %q", got)
			}
			if last, ok := rec.Last(); !ok || last.Outcome != Failed || last.Stage != tt.wantStage {
				t.Fatalf("recorded = %+v, %v", last, ok)
			}
		})
	}
}

// 결과를 알 수 없으면 흐름은 아무것도 지우지 않고 결과도 기록하지 않는다.
func TestFlowUnknownLeavesEverything(t *testing.T) {
	tests := map[string]func(*FakeRuntime, *FakeProxy){
		"start result unknown":  func(r *FakeRuntime, p *FakeProxy) { r.StartErr = errors.New("connection lost") },
		"switch result unknown": func(r *FakeRuntime, p *FakeProxy) { p.Err = errors.New("connection lost") },
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			builder, runtime, proxy, rec := &FakeBuilder{}, &FakeRuntime{}, &FakeProxy{}, &MemoryRecorder{}
			runtime.Start(context.Background(), ContainerSpec{Name: "liftoff-blog-6"})
			setup(runtime, proxy)
			job := testJob()
			job.PreviousContainer = "liftoff-blog-6"

			res := Flow{builder, runtime, proxy}.Run(context.Background(), job, rec)

			if res.Outcome != Unknown || res.Err == nil {
				t.Fatalf("result = %+v", res)
			}
			if n := len(runtime.Containers()); n != 2 {
				t.Fatalf("%d containers left, want both kept", n)
			}
			if rec.FinishedCount() != 0 {
				t.Fatalf("a result was recorded for an unknown outcome")
			}
		})
	}
}

// 전환은 됐는데 결과를 기록하지 못하면 이전 컨테이너를 지우지 않는다.
func TestFlowKeepsPreviousWhenSuccessIsNotRecorded(t *testing.T) {
	builder, runtime, proxy := &FakeBuilder{}, &FakeRuntime{}, &FakeProxy{}
	rec := &MemoryRecorder{FinishErr: errors.New("database unavailable")}
	runtime.Start(context.Background(), ContainerSpec{Name: "liftoff-blog-6"})
	job := testJob()
	job.PreviousContainer = "liftoff-blog-6"

	res := Flow{builder, runtime, proxy}.Run(context.Background(), job, rec)

	if res.Outcome != Unknown {
		t.Fatalf("result = %+v", res)
	}
	if n := len(runtime.Containers()); n != 2 {
		t.Fatalf("%d containers left, want both kept", n)
	}
}

func TestFlowCanceledBeforeSwitch(t *testing.T) {
	for _, stage := range []Stage{StageBuild, StageStart} {
		t.Run(string(stage), func(t *testing.T) {
			builder, runtime, proxy := &FakeBuilder{}, &FakeRuntime{}, &FakeProxy{}
			rec := &MemoryRecorder{CancelAfter: stage}

			res := Flow{builder, runtime, proxy}.Run(context.Background(), testJob(), rec)

			if res.Outcome != Canceled {
				t.Fatalf("result = %+v", res)
			}
			if n := len(runtime.Containers()); n != 0 {
				t.Fatalf("%d containers left after cancel", n)
			}
			if got := proxy.Target("blog"); got != "" {
				t.Fatalf("canceled deployment was switched to %q", got)
			}
		})
	}
}

// 기준 25: 구현을 하나씩 바꿔도 같은 흐름이 돈다(이 파일의 흐름 코드는 그대로다).
type upperBuilder struct{ FakeBuilder }

func (b *upperBuilder) Build(ctx context.Context, req BuildRequest) (string, error) {
	return "OTHER-BUILDER:" + req.CommitSHA, nil
}

type countingRuntime struct {
	FakeRuntime
	starts int
}

func (r *countingRuntime) Start(ctx context.Context, spec ContainerSpec) error {
	r.starts++
	return r.FakeRuntime.Start(ctx, spec)
}

type hostProxy struct{ hosts map[string]string }

func (p *hostProxy) Switch(ctx context.Context, req SwitchRequest) error {
	p.hosts[req.Host] = req.Container
	return nil
}

func TestFlowAcceptsOtherImplementations(t *testing.T) {
	ctx := context.Background()

	t.Run("builder", func(t *testing.T) {
		runtime, proxy := &FakeRuntime{}, &FakeProxy{}
		res := Flow{&upperBuilder{}, runtime, proxy}.Run(ctx, testJob(), &MemoryRecorder{})
		if res.Outcome != Succeeded || res.Image != "OTHER-BUILDER:abc" {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("runtime", func(t *testing.T) {
		runtime := &countingRuntime{}
		res := Flow{&FakeBuilder{}, runtime, &FakeProxy{}}.Run(ctx, testJob(), &MemoryRecorder{})
		if res.Outcome != Succeeded || runtime.starts != 1 {
			t.Fatalf("result = %+v, starts = %d", res, runtime.starts)
		}
	})
	t.Run("proxy", func(t *testing.T) {
		proxy := &hostProxy{hosts: map[string]string{}}
		res := Flow{&FakeBuilder{}, &FakeRuntime{}, proxy}.Run(ctx, testJob(), &MemoryRecorder{})
		if res.Outcome != Succeeded || proxy.hosts["blog.localhost"] != "liftoff-blog-7" {
			t.Fatalf("result = %+v, hosts = %v", res, proxy.hosts)
		}
	})
}
