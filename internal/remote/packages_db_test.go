package remote

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// 기준 14: 두 빌더 모두 자동 빌드가 쓴 언어 버전을 기록하고 다음 빌드에 준다. 기준 17: 이 값을 모르는 이전 에이전트의 결과는
// 기록하지 않고 앞의 버전을 계속 쓴다.
func TestRunnerCarriesPackages(t *testing.T) {
	node := map[string]string{"node": "22.1.0"}
	check := func(t *testing.T, f *runnerFixture, app store.App, report func(map[string]string), requested func() deploy.BuildRequest) {
		for i, step := range []struct{ previous, used, recorded map[string]string }{
			{nil, node, node},
			{node, nil, nil},
			{node, node, node},
		} {
			report(step.used)
			id := f.push(app)
			f.eventually("the deployment to succeed", func() bool { return f.status(id) == "succeeded" })
			if got := requested(); got.DeploymentID != id || !maps.Equal(got.Packages, step.previous) {
				t.Fatalf("build %d was asked for %v, want %v", i, got.Packages, step.previous)
			}
			var recorded map[string]string
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT build_packages FROM deployments WHERE id = $1`, id).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(recorded, step.recorded) || (recorded == nil) != (step.recorded == nil) {
				t.Fatalf("build %d recorded %v, want %v", i, recorded, step.recorded)
			}
		}
	}
	t.Run("agent", func(t *testing.T) {
		f := startRunner(t, func(*Runner) {})
		app := f.app("blog")
		check(t, f, app, func(used map[string]string) {
			f.agent.set(func(a *fakeAgent) { a.buildPackages = used })
		}, func() (req deploy.BuildRequest) {
			builds := f.agent.commandsOf(queue.CommandBuild, app.Name)
			if err := json.Unmarshal(builds[len(builds)-1].Payload, &req); err != nil {
				t.Fatal(err)
			}
			return req
		})
	})
	t.Run("external builder", func(t *testing.T) {
		b := &fakeBuilder{}
		f := startRunner(t, func(r *Runner) { r.Builder = b })
		check(t, f, f.app("blog"), func(used map[string]string) {
			b.set(func() { b.packages = used })
		}, func() deploy.BuildRequest {
			calls := b.requests()
			return calls[len(calls)-1]
		})
	})
}
