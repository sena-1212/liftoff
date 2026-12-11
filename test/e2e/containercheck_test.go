//go:build e2e

package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// appContainer는 앱 조회 API의 container(주기 점검이 마지막으로 본 서비스 중인 컨테이너)다. 없으면 nil이다.
func (s *system) appContainer(app string) map[string]any {
	s.t.Helper()
	status, body := s.api(http.MethodGet, "/apps/"+app, nil)
	if status != http.StatusOK {
		s.t.Fatalf("get app: %d %v", status, body)
	}
	container, _ := body["container"].(map[string]any)
	return container
}

func dockerState(t *testing.T, container string) string {
	t.Helper()
	return strings.TrimSpace(docker(t, "inspect", "--format", "{{.State.Status}}", container))
}

// 서비스 중인 앱 컨테이너를 docker stop으로 멈추면(재시작 정책이 다시 띄우지 않는다) 점검 주기 안에 Liftoff가
// 같은 컨테이너를 다시 시작해 앱이 다시 응답하고, 앱 조회 API에 상태와 재시작 시각이 남는다. 새 배포 기록은 없다.
// 컨테이너를 지우면 새로 만들지 않고 없다고만 남긴다.
func TestStoppedServingContainerIsRestarted(t *testing.T) {
	s := newSystem(t, systemOptions{checkInterval: "2s"})
	repo := newRepo(t)
	v1 := repo.commitApp(sampleConfig{})
	app := s.registerApp(repo, appPort, appHealthPath)
	a := s.deployed(app, repo, v1)
	name := deploy.ContainerName(app, a)
	eventually(t, 20*time.Second, "the running container to be shown", func() bool {
		c := s.appContainer(app)
		return c["name"] == name && c["state"] == "running"
	})
	if c := s.appContainer(app); c["restart_attempted_at"] != nil {
		t.Fatalf("container = %v, want no restart before it stopped", c)
	}
	records := s.state(app)

	// stop 뒤 곧바로 점검이 복구할 수 있으므로 멈춘 상태는 단언하지 않는다. 아래의 재시작 기록과 명령 수로 본다.
	docker(t, "stop", name)
	s.eventuallyAnswers(app, v1, a)
	eventually(t, 20*time.Second, "the restart to be shown", func() bool {
		c := s.appContainer(app)
		return c["name"] == name && c["state"] == "running" && c["restart_attempted_at"] != nil
	})
	if got := dockerState(t, name); got != "running" {
		t.Fatalf("container is %s after the restart, want running", got)
	}
	if n := s.appCommands(app, "restart"); n != 1 {
		t.Fatalf("%d restart commands, want 1", n)
	}
	if after := s.state(app); after != records {
		t.Fatalf("the restart changed the app's records:\n before %s\n after  %s", records, after)
	}
	wantContainers(t, app, a)

	// 컨테이너가 없으면 다시 만들지 않는다.
	starts := s.appCommands(app, "start")
	docker(t, "rm", "-f", name)
	eventually(t, 20*time.Second, "the missing container to be shown", func() bool {
		return s.appContainer(app)["state"] == "missing"
	})
	time.Sleep(5 * time.Second) // 점검이 여러 번 돈다
	if got := containers(t, app); len(got) != 0 {
		t.Fatalf("containers %v were created for the missing one", got)
	}
	if n, m := s.appCommands(app, "start"), s.appCommands(app, "restart"); n != starts || m != 1 {
		t.Fatalf("%d start and %d restart commands after the container was removed, want %d and 1", n, m, starts)
	}
	if c := s.appContainer(app); c["state"] != "missing" || c["name"] != name {
		t.Fatalf("container = %v, want %s missing", c, name)
	}
}
