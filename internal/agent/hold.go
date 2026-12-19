//go:build liftoff_test

package agent

import "context"

type testHooks struct {
	// Hold는 시험 전용 중단 지점이다. 정해진 지점에서 불리고, 돌아올 때까지 그 명령의 실행이 멈춘다.
	Hold func(ctx context.Context, point string)
}

func (a *testHooks) hold(ctx context.Context, point string) {
	if a.Hold != nil {
		a.Hold(ctx, point)
	}
}
