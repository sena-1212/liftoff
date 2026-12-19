package deploytest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 아래는 시험용 구현이다. 실제 Docker나 프록시 없이 흐름을 돌려 볼 때 쓴다.

// FakeBuilder는 빌드하지 않고 커밋으로 이미지 이름을 지어 돌려준다.
type FakeBuilder struct {
	// Err가 있으면 Build가 그 오류를 돌려준다.
	Err error
	// ResolvedCommitSHA가 있으면 요청의 SHA 대신 돌려준다. 실패할 때도 함께 돌려준다.
	ResolvedCommitSHA string

	mu     sync.Mutex
	builds []deploy.BuildRequest
}

func (b *FakeBuilder) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.builds = append(b.builds, req)
	if b.Err != nil {
		return deploy.BuildResult{CommitSHA: b.ResolvedCommitSHA}, b.Err
	}
	commitSHA := b.ResolvedCommitSHA
	if commitSHA == "" {
		commitSHA = req.CommitSHA
	}
	return deploy.BuildResult{Image: fmt.Sprintf("fake-image:%s-%d", commitSHA, req.DeploymentID), CommitSHA: commitSHA}, nil
}

// Builds는 지금까지 받은 빌드 요청이다.
func (b *FakeBuilder) Builds() []deploy.BuildRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]deploy.BuildRequest(nil), b.builds...)
}

// FakeRuntime은 띄운 컨테이너를 메모리에만 적는다.
type FakeRuntime struct {
	// StartErr가 있으면 Start가 컨테이너를 만든 뒤 그 오류를 돌려준다.
	StartErr error

	mu           sync.Mutex
	containers   map[string]deploy.ContainerSpec
	stopTimeouts []time.Duration
}

// StopTimeouts는 Remove가 받은 종료 대기 시간을 부른 순서대로 돌려준다. 정하지 않았으면 0이다.
func (r *FakeRuntime) StopTimeouts() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.stopTimeouts...)
}

func (r *FakeRuntime) Start(ctx context.Context, spec deploy.ContainerSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.containers == nil {
		r.containers = map[string]deploy.ContainerSpec{}
	}
	r.containers[spec.Name] = spec
	return r.StartErr
}

func (r *FakeRuntime) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.containers, name)
	r.stopTimeouts = append(r.stopTimeouts, deploy.ResolveRemoveOptions(opts).StopTimeout)
	return nil
}

// List는 그 앱의 컨테이너 이름을 돌려준다.
func (r *FakeRuntime) List(ctx context.Context, appID int64, appName string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for name, spec := range r.containers {
		if spec.AppID == appID && spec.AppName == appName {
			names = append(names, name)
		}
	}
	return names, nil
}

// Containers는 지금 남아 있는 컨테이너다.
func (r *FakeRuntime) Containers() map[string]deploy.ContainerSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]deploy.ContainerSpec, len(r.containers))
	for name, spec := range r.containers {
		out[name] = spec
	}
	return out
}

// FakeProxy는 앱마다 현재 대상을 메모리에만 적는다.
type FakeProxy struct {
	// Err가 있으면 Switch가 대상을 바꾸지 않고 그 오류를 돌려준다.
	Err error

	mu       sync.Mutex
	targets  map[string][]string
	requests []deploy.SwitchRequest
}

// Requests는 Switch가 받은 요청을 부른 순서대로 돌려준다.
func (p *FakeProxy) Requests() []deploy.SwitchRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]deploy.SwitchRequest(nil), p.requests...)
}

func (p *FakeProxy) Switch(ctx context.Context, req deploy.SwitchRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	if p.Err != nil {
		return p.Err
	}
	if p.targets == nil {
		p.targets = map[string][]string{}
	}
	p.targets[req.AppName] = slices.Clone(req.Containers)
	return nil
}

// Targets는 앱의 현재 대상 컨테이너다. 없으면 비어 있다.
func (p *FakeProxy) Targets(appName string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.targets[appName])
}

// MemoryRecorder는 진행과 결과를 메모리에 적는다.
type MemoryRecorder struct {
	// CancelAfter가 있으면 그 단계가 끝났을 때 취소를 돌려준다.
	CancelAfter deploy.Stage
	// FinishErr가 있으면 Finished가 그 오류를 돌려준다.
	FinishErr error

	mu       sync.Mutex
	stages   []deploy.Stage
	finished []deploy.Result
}

func (m *MemoryRecorder) StageCompleted(ctx context.Context, stage deploy.Stage, result deploy.Result) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stages = append(m.stages, stage)
	if m.CancelAfter == stage {
		return deploy.ErrCanceled
	}
	return nil
}

func (m *MemoryRecorder) Finished(ctx context.Context, result deploy.Result) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.FinishErr != nil {
		return m.FinishErr
	}
	m.finished = append(m.finished, result)
	return nil
}

// Stages는 끝났다고 기록된 단계다.
func (m *MemoryRecorder) Stages() []deploy.Stage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]deploy.Stage(nil), m.stages...)
}

// Finished 결과 가운데 마지막 것을 돌려준다. 없으면 ok가 false다.
func (m *MemoryRecorder) Last() (deploy.Result, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.finished) == 0 {
		return deploy.Result{}, false
	}
	return m.finished[len(m.finished)-1], true
}

// FinishedCount는 결과가 기록된 횟수다.
func (m *MemoryRecorder) FinishedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.finished)
}
