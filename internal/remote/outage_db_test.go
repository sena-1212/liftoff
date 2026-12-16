package remote

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 에이전트가 빌드하는 동안 서버의 DB 연결만 끊겼다 돌아오면 배포는 이어져 성공한다.
func TestRunnerDeploymentSurvivesDBOutage(t *testing.T) {
	f := startRunner(t, func(*Runner) {})
	// 에이전트의 연결은 그대로 두려고, 프록시를 거쳐 연결한 서버로 바꿔 띄운다.
	f.stop()
	<-f.done
	st, proxy := storetest.OpenProxied(t, f.dsn)
	stop, done := f.startServer(&Runner{Queue: queue.New(st.Pool(), "server-2"), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval: 50 * time.Millisecond, CheckInterval: 300 * time.Millisecond, Grace: 2 * time.Second})
	t.Cleanup(func() { stop(); <-done })

	blog := f.app("blog")
	gate := make(chan struct{})
	f.agent.mu.Lock()
	f.agent.hold[blog.Name] = gate
	f.agent.mu.Unlock()
	id := f.push(blog)
	f.eventually("the agent is building", func() bool {
		return f.query(`SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind = 'build' AND status = 'started')`, id)
	})

	proxy.Cut()
	time.Sleep(time.Second)
	proxy.Restore()
	// 빌드는 연결이 돌아온 뒤에 끝난다.
	f.agent.mu.Lock()
	delete(f.agent.hold, blog.Name)
	f.agent.mu.Unlock()
	close(gate)
	f.eventually("the deployment is over", func() bool {
		s := f.status(id)
		return s == "succeeded" || s == "failed"
	})
	if got := f.status(id); got != "succeeded" {
		t.Fatalf("deployment = %s, want succeeded", got)
	}
}
