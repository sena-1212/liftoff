package deploy_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// flowLog는 흐름이 시킨 일과 기록을 순서대로 적는다. failAt과 같은 일에는 err를 돌려준다.
type flowLog struct {
	steps  []string
	failAt string
	err    error
}

func (l *flowLog) step(format string, args ...any) error {
	s := fmt.Sprintf(format, args...)
	l.steps = append(l.steps, s)
	if s == l.failAt {
		return l.err
	}
	return nil
}

func (l *flowLog) Build(ctx context.Context, req deploy.BuildRequest) (deploy.BuildResult, error) {
	return deploy.BuildResult{Image: "img", CommitSHA: req.CommitSHA}, l.step("build")
}

func (l *flowLog) Start(ctx context.Context, spec deploy.ContainerSpec) error {
	return l.step("start %s", spec.Name)
}

func (l *flowLog) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	return l.step("remove %s", name)
}

// Switch의 대상은 라우팅하는 집합이라 순서를 보지 않는다.
func (l *flowLog) Switch(ctx context.Context, req deploy.SwitchRequest) error {
	return l.step("switch to %v adding %v", slices.Sorted(slices.Values(req.Containers)), req.Added)
}

func (l *flowLog) StageCompleted(ctx context.Context, stage deploy.Stage, result deploy.Result) error {
	return l.step("completed %s %v", stage, result.Containers)
}

func (l *flowLog) Finished(ctx context.Context, result deploy.Result) error {
	return l.step("finished %s %v", result.Outcome, result.Containers)
}

func (l *flowLog) run(containers, previous []string) deploy.Result {
	job := testJob()
	job.Containers, job.PreviousContainers = containers, previous
	return deploy.Flow{Builder: l, Runtime: l, Proxy: l}.Run(context.Background(), job, l)
}

// wantSteps는 일의 순서를 비교한다. 잇따라 지우는 컨테이너끼리는 서로 상관없으므로 순서를 보지 않는다.
func wantSteps(t *testing.T, l *flowLog, want []string) {
	t.Helper()
	got := slices.Clone(l.steps)
	for start, end := 0, 0; start < len(got); start = end + 1 {
		for end = start; end < len(got) && strings.HasPrefix(got[end], "remove "); end++ {
		}
		slices.Sort(got[start:end])
	}
	if !slices.Equal(got, want) {
		t.Fatalf("steps:\n%q\nwant:\n%q", got, want)
	}
}

// 컨테이너를 하나씩 교체한다. 하나면 한 번에 바꾸고, 이전 컨테이너는 결과를 기록한 뒤에 지운다.
func TestFlowReplacesContainersOneByOne(t *testing.T) {
	tests := []struct {
		name          string
		new, previous []string
		want          []string
	}{
		{"one", []string{"n1"}, []string{"p1"}, []string{
			"build", "completed build []",
			"start n1", "completed start [n1]", "switch to [n1] adding [n1]",
			"finished succeeded [n1]", "remove p1",
		}},
		{"one, first deployment", []string{"n1"}, nil, []string{
			"build", "completed build []",
			"start n1", "completed start [n1]", "switch to [n1] adding [n1]",
			"finished succeeded [n1]",
		}},
		{"two", []string{"n1", "n2"}, []string{"p1", "p2"}, []string{
			"build", "completed build []",
			"start n1", "completed start [n1]", "switch to [n1 p2] adding [n1]", "remove p1",
			"start n2", "completed start [n1 n2]", "switch to [n1 n2] adding [n2]",
			"finished succeeded [n1 n2]", "remove p2",
		}},
		{"two, first deployment", []string{"n1", "n2"}, nil, []string{
			"build", "completed build []",
			"start n1", "completed start [n1]", "switch to [n1] adding [n1]",
			"start n2", "completed start [n1 n2]", "switch to [n1 n2] adding [n2]",
			"finished succeeded [n1 n2]",
		}},
		{"from one to three", []string{"n1", "n2", "n3"}, []string{"p1"}, []string{
			"build", "completed build []",
			"start n1", "completed start [n1]", "switch to [n1] adding [n1]", "remove p1",
			"start n2", "completed start [n1 n2]", "switch to [n1 n2] adding [n2]",
			"start n3", "completed start [n1 n2 n3]", "switch to [n1 n2 n3] adding [n3]",
			"finished succeeded [n1 n2 n3]",
		}},
		{"from three to two", []string{"n1", "n2"}, []string{"p1", "p2", "p3"}, []string{
			"build", "completed build []",
			"start n1", "completed start [n1]", "switch to [n1 p2 p3] adding [n1]", "remove p1",
			"start n2", "completed start [n1 n2]", "switch to [n1 n2] adding [n2]",
			"finished succeeded [n1 n2]", "remove p2", "remove p3",
		}},
		{"from three to one", []string{"n1"}, []string{"p1", "p2", "p3"}, []string{
			"build", "completed build []",
			"start n1", "completed start [n1]", "switch to [n1] adding [n1]",
			"finished succeeded [n1]", "remove p1", "remove p2", "remove p3",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &flowLog{}
			if res := l.run(tt.new, tt.previous); res.Outcome != deploy.Succeeded || !slices.Equal(res.Containers, tt.new) {
				t.Fatalf("result = %+v", res)
			}
			wantSteps(t, l, tt.want)
		})
	}
}

// 첫 전환이 끝나기 전에 멈추면 컨테이너가 하나일 때와 같다: 실패와 취소는 기록한 뒤 새 컨테이너를 지우고,
// 결과를 모르면 기록하지도 지우지도 않는다. 이전 컨테이너는 모두 그대로다.
func TestFlowStopsInTheFirstReplacement(t *testing.T) {
	unknown := errors.New("connection lost")
	started := []string{"build", "completed build []", "start n1"}
	staged := append(slices.Clone(started), "completed start [n1]")
	switched := append(slices.Clone(staged), "switch to [n1 p2] adding [n1]")
	tests := []struct {
		name   string
		failAt string
		err    error
		want   deploy.Outcome
		steps  []string
	}{
		{"start fails", "start n1", deploy.Failf("image not found"), deploy.Failed, append(slices.Clone(started), "finished failed [n1]", "remove n1")},
		{"start unknown", "start n1", unknown, deploy.Unknown, started},
		{"canceled", "completed start [n1]", deploy.ErrCanceled, deploy.Canceled, append(slices.Clone(staged), "finished canceled [n1]", "remove n1")},
		{"switch fails", switched[4], deploy.Failf("unhealthy"), deploy.Failed, append(slices.Clone(switched), "finished failed [n1]", "remove n1")},
		{"switch fails but the container stays", switched[4], &deploy.Failure{Reason: "too late", KeepContainer: true}, deploy.Failed,
			append(slices.Clone(switched), "finished failed [n1]")},
		{"switch unknown", switched[4], unknown, deploy.Unknown, switched},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &flowLog{failAt: tt.failAt, err: tt.err}
			if res := l.run([]string{"n1", "n2"}, []string{"p1", "p2"}); res.Outcome != tt.want {
				t.Fatalf("result = %+v, want %s", res, tt.want)
			}
			wantSteps(t, l, tt.steps)
		})
	}
}

// 첫 전환이 끝난 뒤에 멈추면 새것과 이전 것이 함께 서비스 중이다. 실패든 취소든 기록 오류든 결과를 모르는 것으로 끝내고,
// 결과를 기록하지도 컨테이너를 지우지도 않는다.
func TestFlowStopsInALaterReplacement(t *testing.T) {
	first := []string{
		"build", "completed build []",
		"start n1", "completed start [n1]", "switch to [n1 p2] adding [n1]", "remove p1",
	}
	second := append(slices.Clone(first), "start n2", "completed start [n1 n2]", "switch to [n1 n2] adding [n2]", "finished succeeded [n1 n2]")
	tests := []struct {
		name  string
		err   error
		stage deploy.Stage
		steps []string // 마지막 일에서 err가 난다
	}{
		{"start fails", deploy.Failf("image not found"), deploy.StageStart, second[:7]},
		{"start unknown", errors.New("connection lost"), deploy.StageStart, second[:7]},
		{"canceled", deploy.ErrCanceled, deploy.StageStart, second[:8]},
		{"stage not recorded", errors.New("database unavailable"), deploy.StageStart, second[:8]},
		{"switch fails", deploy.Failf("unhealthy"), deploy.StageSwitch, second[:9]},
		{"switch unknown", errors.New("connection lost"), deploy.StageSwitch, second[:9]},
		{"result not recorded", errors.New("database unavailable"), deploy.StageSwitch, second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &flowLog{failAt: tt.steps[len(tt.steps)-1], err: tt.err}
			res := l.run([]string{"n1", "n2"}, []string{"p1", "p2"})
			if res.Outcome != deploy.Unknown || res.Stage != tt.stage || !errors.Is(res.Err, tt.err) || !slices.Equal(res.Containers, []string{"n1", "n2"}) {
				t.Fatalf("result = %+v, want unknown at %s with %v", res, tt.stage, tt.err)
			}
			wantSteps(t, l, tt.steps)
		})
	}
}

// 띄울 컨테이너가 없는 작업은 아무것도 띄우지 않고 성공으로 기록되면 안 된다.
func TestFlowFailsWithoutContainers(t *testing.T) {
	l := &flowLog{}
	if res := l.run(nil, []string{"p1"}); res.Outcome != deploy.Failed || res.Stage != deploy.StageStart {
		t.Fatalf("result = %+v", res)
	}
	wantSteps(t, l, []string{"build", "completed build []", "finished failed []"})
}
