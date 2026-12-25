package remote

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// interruptedQueue에는 멈춰야 할 외부 빌드가 늘 남아 있다.
type interruptedQueue struct {
	RunnerQueue
	builds map[int64]string
}

func (q interruptedQueue) InterruptedBuilds(context.Context) (map[int64]string, error) {
	return q.builds, nil
}

func (q interruptedQueue) Subscribe(store.Signal) (<-chan struct{}, func()) { return nil, func() {} }

// endlessBuilder의 빌드는 끝나지 않고, 중지 요청에는 빌드마다 정한 오류로 답한다.
type endlessBuilder struct {
	deploy.ExternalBuilder
	stop map[string]error
}

func (b endlessBuilder) BuildFinished(context.Context, string) (bool, *deploy.BuildTiming, error) {
	return false, nil, nil
}

func (b endlessBuilder) StopBuild(_ context.Context, id string) error { return b.stop[id] }

// logBuffer는 도는 중에도 읽을 수 있는 로그다.
type logBuffer struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.String()
}

type refusal struct{ error }

func (refusal) ErrorCode() string { return "AccessDeniedException" }

// 끝나기를 기다리는 빌드는 운영 로그(info)에 남지 않고, 중지가 거절된 빌드는 배포마다 바로, 그 뒤로는 10분마다 한 번 경고한다.
// 클라우드 오류의 원문은 남기지 않는다.
func TestRefusedBuildCleanupIsWarnedSparingly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out logBuffer
		refused := refusal{errors.New("token=secret-value")}
		r := &Runner{
			Queue:             interruptedQueue{builds: map[int64]string{7: "waiting", 8: "refused", 9: "also refused"}},
			Builder:           endlessBuilder{stop: map[string]error{"refused": refused, "also refused": refused}},
			Log:               slog.New(slog.NewTextHandler(&out, nil)),
			pruneImagesWithin: imagesPruneWithin,
			buildsInterval:    interruptedBuildsInterval,
		}
		ctx, stop := context.WithCancel(t.Context())
		go r.cleanInterrupted(ctx)
		time.Sleep(time.Second)
		synctest.Wait()
		if n := strings.Count(out.String(), "level=WARN"); n != 2 {
			t.Fatalf("%d warnings after one second, want one for each refused build:\n%s", n, &out)
		}
		time.Sleep(25 * time.Minute)
		stop()
		synctest.Wait()
		for deployment, want := range map[string]int{"deployment=7": 0, "deployment=8": 3, "deployment=9": 3} {
			if n := strings.Count(out.String(), deployment); n != want {
				t.Errorf("%s is logged %d times in 25 minutes, want %d:\n%s", deployment, n, want, &out)
			}
		}
		if !strings.Contains(out.String(), "AccessDeniedException") || strings.Contains(out.String(), "secret-value") {
			t.Errorf("want the error code without the original message:\n%s", &out)
		}
	})
}
