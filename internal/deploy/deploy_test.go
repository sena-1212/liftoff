package deploy

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testJob() Job {
	return Job{
		DeploymentID: 7, AppID: 1, AppName: "blog", Host: "blog.localhost",
		RepoURL: "/tmp/repo", Branch: "main", CommitSHA: "abc", Port: 80, HealthPath: "/up",
		Containers: []string{"liftoff-blog-7"},
	}
}

func TestFlowDeploysAndRemovesPrevious(t *testing.T) {
	builder, runtime, proxy, rec := &FakeBuilder{}, &FakeRuntime{}, &FakeProxy{}, &MemoryRecorder{}
	runtime.Start(context.Background(), ContainerSpec{Name: "liftoff-blog-6"})
	job := testJob()
	job.PreviousContainers = []string{"liftoff-blog-6"}

	res := Flow{builder, runtime, proxy}.Run(context.Background(), job, rec)

	if res.Outcome != Succeeded || !reflect.DeepEqual(res.Containers, []string{"liftoff-blog-7"}) || res.Image != "fake-image:abc-7" {
		t.Fatalf("result = %+v", res)
	}
	if got := proxy.Targets("blog"); !reflect.DeepEqual(got, []string{"liftoff-blog-7"}) {
		t.Fatalf("proxy targets = %q", got)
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

func TestFlowValidatesResolvedCommitSHA(t *testing.T) {
	for _, tc := range []struct {
		name, requested, resolved string
		buildErr                  error
		want                      Outcome
		wantSHA                   string
	}{
		{"SHA-1", "", strings.Repeat("a", 40), nil, Succeeded, strings.Repeat("a", 40)},
		{"SHA-256", "", strings.Repeat("a", 64), nil, Succeeded, strings.Repeat("a", 64)},
		{"missing", "", "", nil, Failed, ""},
		{"short", "", strings.Repeat("a", 39), nil, Failed, ""},
		{"uppercase", "", strings.Repeat("A", 40), nil, Failed, ""},
		{"non-hex", "", strings.Repeat("g", 40), nil, Failed, ""},
		{"zero", "", strings.Repeat("0", 40), nil, Failed, ""},
		{"valid SHA on failure", "", strings.Repeat("b", 40), Failf("build failed"), Failed, strings.Repeat("b", 40)},
		{"invalid SHA on failure", "", "invalid", Failf("build failed"), Failed, ""},
		{"pinned request ignores returned SHA", strings.Repeat("c", 40), "invalid", nil, Succeeded, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := testJob()
			job.CommitSHA = tc.requested
			builder := &FakeBuilder{ResolvedCommitSHA: tc.resolved, Err: tc.buildErr}
			runtime := &FakeRuntime{}
			rec := &MemoryRecorder{}
			res := (Flow{builder, runtime, &FakeProxy{}}).Run(t.Context(), job, rec)
			if res.Outcome != tc.want || res.CommitSHA != tc.wantSHA {
				t.Fatalf("result = %+v, want %s with SHA %q", res, tc.want, tc.wantSHA)
			}
			if tc.want == Failed && (res.Stage != StageBuild || len(rec.Stages()) != 0 || len(runtime.Containers()) != 0) {
				t.Fatalf("invalid build proceeded beyond build: %+v", res)
			}
		})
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
			proxy.Switch(context.Background(), SwitchRequest{AppName: "other", Containers: []string{"x"}})
			job := testJob()
			job.PreviousContainers = []string{"liftoff-blog-6"}

			res := Flow{builder, runtime, proxy}.Run(context.Background(), job, rec)

			if res.Outcome != Failed || res.Stage != tt.wantStage || res.Reason == "" {
				t.Fatalf("result = %+v", res)
			}
			if (len(res.Containers) != 0) != tt.wantContainer {
				t.Fatalf("result containers = %q", res.Containers)
			}
			// 실패한 새 컨테이너는 남지 않고, 기존 컨테이너와 프록시 대상은 그대로다.
			containers := runtime.Containers()
			if _, ok := containers["liftoff-blog-6"]; !ok || len(containers) != 1 {
				t.Fatalf("containers = %v, want only the previous one", containers)
			}
			if got := proxy.Targets("blog"); len(got) != 0 {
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
			job.PreviousContainers = []string{"liftoff-blog-6"}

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
	job.PreviousContainers = []string{"liftoff-blog-6"}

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
			if got := proxy.Targets("blog"); len(got) != 0 {
				t.Fatalf("canceled deployment was switched to %q", got)
			}
		})
	}
}

// 기준 25: 구현을 하나씩 바꿔도 같은 흐름이 돈다(이 파일의 흐름 코드는 그대로다).
type upperBuilder struct{ FakeBuilder }

func (b *upperBuilder) Build(ctx context.Context, req BuildRequest) (BuildResult, error) {
	return BuildResult{Image: "OTHER-BUILDER:" + req.CommitSHA, CommitSHA: req.CommitSHA}, nil
}

type countingRuntime struct {
	FakeRuntime
	starts int
}

func (r *countingRuntime) Start(ctx context.Context, spec ContainerSpec) error {
	r.starts++
	return r.FakeRuntime.Start(ctx, spec)
}

type hostProxy struct{ hosts map[string][]string }

func (p *hostProxy) Switch(ctx context.Context, req SwitchRequest) error {
	p.hosts[req.Host] = req.Containers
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
		proxy := &hostProxy{hosts: map[string][]string{}}
		res := Flow{&FakeBuilder{}, &FakeRuntime{}, proxy}.Run(ctx, testJob(), &MemoryRecorder{})
		if res.Outcome != Succeeded || !reflect.DeepEqual(proxy.hosts["blog.localhost"], []string{"liftoff-blog-7"}) {
			t.Fatalf("result = %+v, hosts = %v", res, proxy.hosts)
		}
	})
}

// 헬스체크 대기는 전환 요청에 실린다. 컨테이너는 그것을 만든 배포가 정한 종료 대기로 멈춘다: 이전 컨테이너는 이전 배포의 값으로,
// 실패한 새 컨테이너는 새 배포의 값으로 지운다.
func TestFlowStopsEachContainerWithItsOwnTimeout(t *testing.T) {
	for _, tt := range []struct {
		name     string
		proxyErr error
		wantGone string // 지워지는 컨테이너
		wantStop time.Duration
	}{
		{"success removes the previous container with the previous deployment's value", nil, "liftoff-blog-6", 25 * time.Second},
		{"failure removes the new container with the new deployment's value", Failf("target failed to become healthy"), "liftoff-blog-7", 4 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runtime, proxy := &FakeRuntime{}, &FakeProxy{Err: tt.proxyErr}
			runtime.Start(context.Background(), ContainerSpec{Name: "liftoff-blog-6"})
			job := testJob()
			job.PreviousContainers = []string{"liftoff-blog-6"}
			job.DeployTimeout, job.StopTimeout, job.PreviousStopTimeout = 90*time.Second, 4*time.Second, 25*time.Second

			Flow{&FakeBuilder{}, runtime, proxy}.Run(context.Background(), job, &MemoryRecorder{})

			if reqs := proxy.Requests(); len(reqs) != 1 || reqs[0].DeployTimeout != 90*time.Second {
				t.Fatalf("switch requests = %+v, want DeployTimeout 90s", reqs)
			}
			if got := runtime.StopTimeouts(); !reflect.DeepEqual(got, []time.Duration{tt.wantStop}) {
				t.Fatalf("stop timeouts = %v, want one removal of %s with %s", got, tt.wantGone, tt.wantStop)
			}
			if _, still := runtime.Containers()[tt.wantGone]; still {
				t.Fatalf("%s was not removed", tt.wantGone)
			}
		})
	}
}
