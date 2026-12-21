package deploy_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
)

func testJob() deploy.Job {
	return deploy.Job{
		DeploymentID: 7, AppID: 1, AppName: "blog", Host: "blog.localhost",
		RepoURL: "/tmp/repo", Branch: "main", CommitSHA: "abc", Port: 80, HealthPath: "/up",
		Containers: []string{"liftoff-blog-7"},
	}
}

// 기준 25: Flow는 Builder·Runtime·Proxy 인터페이스만 받으므로 구현을 하나씩 바꿔도 흐름 코드는 그대로다.
// 다른 구현으로 같은 흐름이 도는 것은 remote 시험(에이전트에 명령을 보내는 Executor, 외부 빌더)이 확인한다.
func TestFlowDeploysAndRemovesPrevious(t *testing.T) {
	builder, runtime, proxy, rec := &deploytest.FakeBuilder{}, &deploytest.FakeRuntime{}, &deploytest.FakeProxy{}, &deploytest.MemoryRecorder{}
	runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-6"})
	job := testJob()
	job.PreviousContainers = []string{"liftoff-blog-6"}

	res := deploy.Flow{Builder: builder, Runtime: runtime, Proxy: proxy}.Run(context.Background(), job, rec)

	if res.Outcome != deploy.Succeeded || !reflect.DeepEqual(res.Containers, []string{"liftoff-blog-7"}) || res.Image != "fake-image:abc-7" {
		t.Fatalf("result = %+v", res)
	}
	if got := proxy.Targets("blog"); !reflect.DeepEqual(got, []string{"liftoff-blog-7"}) {
		t.Fatalf("proxy targets = %q", got)
	}
	containers := runtime.Containers()
	if _, ok := containers["liftoff-blog-7"]; !ok || len(containers) != 1 {
		t.Fatalf("containers = %v, want only the new one", containers)
	}
	if got := rec.Stages(); !reflect.DeepEqual(got, []deploy.Stage{deploy.StageBuild, deploy.StageStart}) {
		t.Fatalf("stages = %v", got)
	}
	if last, ok := rec.Last(); !ok || last.Outcome != deploy.Succeeded || rec.FinishedCount() != 1 {
		t.Fatalf("recorded = %+v, %v", last, ok)
	}
}

func TestFlowValidatesResolvedCommitSHA(t *testing.T) {
	for _, tc := range []struct {
		name, requested, resolved string
		buildErr                  error
		want                      deploy.Outcome
		wantSHA                   string
	}{
		{"SHA-1", "", strings.Repeat("a", 40), nil, deploy.Succeeded, strings.Repeat("a", 40)},
		{"SHA-256", "", strings.Repeat("a", 64), nil, deploy.Succeeded, strings.Repeat("a", 64)},
		{"missing", "", "", nil, deploy.Failed, ""},
		{"short", "", strings.Repeat("a", 39), nil, deploy.Failed, ""},
		{"uppercase", "", strings.Repeat("A", 40), nil, deploy.Failed, ""},
		{"non-hex", "", strings.Repeat("g", 40), nil, deploy.Failed, ""},
		{"zero", "", strings.Repeat("0", 40), nil, deploy.Failed, ""},
		{"valid SHA on failure", "", strings.Repeat("b", 40), deploy.Failf("build failed"), deploy.Failed, strings.Repeat("b", 40)},
		{"invalid SHA on failure", "", "invalid", deploy.Failf("build failed"), deploy.Failed, ""},
		{"pinned request ignores returned SHA", strings.Repeat("c", 40), "invalid", nil, deploy.Succeeded, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := testJob()
			job.CommitSHA = tc.requested
			builder := &deploytest.FakeBuilder{ResolvedCommitSHA: tc.resolved, Err: tc.buildErr}
			runtime := &deploytest.FakeRuntime{}
			rec := &deploytest.MemoryRecorder{}
			res := (deploy.Flow{Builder: builder, Runtime: runtime, Proxy: &deploytest.FakeProxy{}}).Run(t.Context(), job, rec)
			if res.Outcome != tc.want || res.CommitSHA != tc.wantSHA {
				t.Fatalf("result = %+v, want %s with SHA %q", res, tc.want, tc.wantSHA)
			}
			if tc.want == deploy.Failed && (res.Stage != deploy.StageBuild || len(rec.Stages()) != 0 || len(runtime.Containers()) != 0) {
				t.Fatalf("invalid build proceeded beyond build: %+v", res)
			}
		})
	}
}

func TestFlowRollbackSkipsBuild(t *testing.T) {
	builder, runtime, proxy, rec := &deploytest.FakeBuilder{}, &deploytest.FakeRuntime{}, &deploytest.FakeProxy{}, &deploytest.MemoryRecorder{}
	job := testJob()
	job.Image = "sha256:old"

	res := deploy.Flow{Builder: builder, Runtime: runtime, Proxy: proxy}.Run(context.Background(), job, rec)

	if res.Outcome != deploy.Succeeded || res.Image != "sha256:old" {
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
		wantStage     deploy.Stage
		wantContainer bool // 실패 결과에 새 컨테이너 이름이 남는지
	}{
		{"build fails", deploy.Failf("Dockerfile not found"), nil, nil, deploy.StageBuild, false},
		{"start fails", nil, deploy.Failf("image not found"), nil, deploy.StageStart, true},
		{"health check fails", nil, nil, deploy.Failf("target failed to become healthy"), deploy.StageSwitch, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := &deploytest.FakeBuilder{Err: tt.builderErr}
			runtime := &deploytest.FakeRuntime{}
			proxy := &deploytest.FakeProxy{}
			rec := &deploytest.MemoryRecorder{}
			// 직전 배포가 서비스 중인 상태를 만든 뒤에 오류를 넣는다.
			runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-6"})
			proxy.Switch(context.Background(), deploy.SwitchRequest{AppName: "blog", Containers: []string{"liftoff-blog-6"}})
			proxy.Switch(context.Background(), deploy.SwitchRequest{AppName: "other", Containers: []string{"x"}})
			runtime.StartErr, proxy.Err = tt.startErr, tt.proxyErr
			job := testJob()
			job.PreviousContainers = []string{"liftoff-blog-6"}

			res := deploy.Flow{Builder: builder, Runtime: runtime, Proxy: proxy}.Run(context.Background(), job, rec)

			if res.Outcome != deploy.Failed || res.Stage != tt.wantStage || res.Reason == "" {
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
			if got := proxy.Targets("blog"); !reflect.DeepEqual(got, []string{"liftoff-blog-6"}) {
				t.Fatalf("proxy targets of blog = %q, want the previous container", got)
			}
			if got := proxy.Targets("other"); !reflect.DeepEqual(got, []string{"x"}) {
				t.Fatalf("proxy targets of the other app = %q", got)
			}
			if last, ok := rec.Last(); !ok || last.Outcome != deploy.Failed || last.Stage != tt.wantStage {
				t.Fatalf("recorded = %+v, %v", last, ok)
			}
		})
	}
}

// 결과를 알 수 없으면 흐름은 아무것도 지우지 않고 결과도 기록하지 않는다.
func TestFlowUnknownLeavesEverything(t *testing.T) {
	tests := map[string]func(*deploytest.FakeRuntime, *deploytest.FakeProxy){
		"start result unknown":  func(r *deploytest.FakeRuntime, p *deploytest.FakeProxy) { r.StartErr = errors.New("connection lost") },
		"switch result unknown": func(r *deploytest.FakeRuntime, p *deploytest.FakeProxy) { p.Err = errors.New("connection lost") },
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			builder, runtime, proxy, rec := &deploytest.FakeBuilder{}, &deploytest.FakeRuntime{}, &deploytest.FakeProxy{}, &deploytest.MemoryRecorder{}
			runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-6"})
			setup(runtime, proxy)
			job := testJob()
			job.PreviousContainers = []string{"liftoff-blog-6"}

			res := deploy.Flow{Builder: builder, Runtime: runtime, Proxy: proxy}.Run(context.Background(), job, rec)

			if res.Outcome != deploy.Unknown || res.Err == nil {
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
	builder, runtime, proxy := &deploytest.FakeBuilder{}, &deploytest.FakeRuntime{}, &deploytest.FakeProxy{}
	rec := &deploytest.MemoryRecorder{FinishErr: errors.New("database unavailable")}
	runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-6"})
	job := testJob()
	job.PreviousContainers = []string{"liftoff-blog-6"}

	res := deploy.Flow{Builder: builder, Runtime: runtime, Proxy: proxy}.Run(context.Background(), job, rec)

	if res.Outcome != deploy.Unknown {
		t.Fatalf("result = %+v", res)
	}
	if n := len(runtime.Containers()); n != 2 {
		t.Fatalf("%d containers left, want both kept", n)
	}
}

func TestFlowCanceledBeforeSwitch(t *testing.T) {
	for _, stage := range []deploy.Stage{deploy.StageBuild, deploy.StageStart} {
		t.Run(string(stage), func(t *testing.T) {
			builder, runtime, proxy := &deploytest.FakeBuilder{}, &deploytest.FakeRuntime{}, &deploytest.FakeProxy{}
			rec := &deploytest.MemoryRecorder{CancelAfter: stage}

			res := deploy.Flow{Builder: builder, Runtime: runtime, Proxy: proxy}.Run(context.Background(), testJob(), rec)

			if res.Outcome != deploy.Canceled {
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
		{"failure removes the new container with the new deployment's value", deploy.Failf("target failed to become healthy"), "liftoff-blog-7", 4 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runtime, proxy := &deploytest.FakeRuntime{}, &deploytest.FakeProxy{Err: tt.proxyErr}
			runtime.Start(context.Background(), deploy.ContainerSpec{Name: "liftoff-blog-6"})
			job := testJob()
			job.PreviousContainers = []string{"liftoff-blog-6"}
			job.DeployTimeout, job.StopTimeout, job.PreviousStopTimeout = 90*time.Second, 4*time.Second, 25*time.Second

			deploy.Flow{Builder: &deploytest.FakeBuilder{}, Runtime: runtime, Proxy: proxy}.Run(context.Background(), job, &deploytest.MemoryRecorder{})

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
