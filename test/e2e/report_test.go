//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/kamalproxy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// takeDownDirectly는 토큰 API로 만든 앱을 사용자의 앱으로 바꿔 일시 중지하고, 컨테이너와 경로를 지울 때까지 기다린다.
func (s *system) takeDownDirectly(app store.App) {
	s.t.Helper()
	ctx := s.t.Context()
	owner, err := s.st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.st.Pool().Exec(ctx, `UPDATE apps SET owner_id = $2, github_repo_id = 5, github_installation_id = 7, repo_full_name = 'o/r' WHERE id = $1`, app.ID, owner.ID); err != nil {
		s.t.Fatal(err)
	}
	if err := queue.New(s.st, "test").TakeDown(ctx, app.ID, "test", owner.ID, 0); err != nil {
		s.t.Fatal(err)
	}
	eventually(s.t, deployWait, "the app to be paused", func() bool {
		got, err := s.st.AdminAppByID(ctx, app.ID)
		return err == nil && got.State == store.AppDown
	})
}

// 기준 3·4: 보고 10초, 점검 30초인 기본 설정에서 머신의 상태가 바뀌면 30초 안에 고치기 시작하고, 서비스 중인 컨테이너의 상태는 20초 안에
// 점검 없이 적는다. 프록시의 대상이 다르면 적기만 하고 바꾸지 않는다. 정상 앱은 점검하지 않는다.
func TestStoppedAppsAreFoundByReports(t *testing.T) {
	s := newSystem(t, systemOptions{proxy: newOwnProxy(t)})
	type served struct {
		store.App
		sha       string
		id        int64
		container string
	}
	apps := map[string]*served{}
	names := []string{"healthy", "stopped", "missing", "lost", "detached", "mismatched", "paused"}
	for _, name := range names {
		repo := newRepo(t)
		a := &served{sha: repo.commitApp(sampleConfig{})}
		app := s.registerApp(repo, appPort, appHealthPath)
		a.id = s.deployed(app, repo, a.sha)
		a.container = deploy.ContainerName(app, a.id)
		var err error
		if a.App, err = s.st.AppByName(t.Context(), app); err != nil {
			t.Fatal(err)
		}
		apps[name] = a
	}
	s.takeDownDirectly(apps["paused"].App)
	other := "liftoff-" + apps["mismatched"].Name + "-other"
	runContainer(t, other, s.image(apps["mismatched"].id))
	eventually(t, 90*time.Second, "the interval after the last checks", func() (passed bool) {
		if err := s.st.Pool().QueryRow(t.Context(), `SELECT NOT EXISTS (SELECT FROM apps WHERE check_wanted OR turn_holder IS NOT NULL OR next_check_at > now())`).Scan(&passed); err != nil {
			t.Fatal(err)
		}
		return passed
	})
	commands := func(name string) int {
		return s.appCommands(apps[name].Name, "observe") + s.appCommands(apps[name].Name, "retire")
	}
	before := map[string]int{}
	for _, name := range names {
		before[name] = commands(name)
	}
	state := func(name string) any {
		if c := s.appContainer(apps[name].Name); c["name"] == apps[name].container {
			return c["state"]
		}
		return nil
	}
	proxied := func(a *served) bool {
		got, err := fetchApp(s.proxyBase(), s.appHost(a.Name), "/")
		return err == nil && matchesAppAnswer(got, a.sha, a.id)
	}

	changed := map[string]time.Time{}
	network := onlyNetwork(t, apps["detached"].container)
	mismatched := apps["mismatched"]
	target := func(container string) {
		docker(t, "exec", s.proxyName(), "kamal-proxy", "deploy", mismatched.Name,
			"--target", container+":"+strconv.Itoa(appPort), "--host", s.appHost(mismatched.Name), "--health-check-path", appHealthPath)
	}
	for name, change := range map[string]func(){
		"stopped":    func() { docker(t, "stop", "-t", "1", apps["stopped"].container) },
		"missing":    func() { docker(t, "rm", "-f", apps["missing"].container) },
		"lost":       func() { docker(t, "exec", s.proxyName(), "kamal-proxy", "remove", apps["lost"].Name) },
		"detached":   func() { docker(t, "network", "disconnect", network, s.proxyName()) },
		"mismatched": func() { target(other) },
		"paused":     func() { runContainer(t, apps["paused"].container, s.image(apps["paused"].id)) },
	} {
		change()
		changed[name] = time.Now()
	}

	// 고치거나 기록하기 시작한 때와 다 된 때를 함께 잰다.
	type step struct {
		what, app string
		within    time.Duration
		done      func() bool
	}
	steps := []step{
		{"the missing container to be recorded", "missing", 20 * time.Second, func() bool { return state("missing") == "missing" }},
		{"the other target to be recorded", "mismatched", 30 * time.Second, func() bool { return s.proxyMismatch(mismatched.Name) }},
		{"the stopped container to run", "stopped", 40 * time.Second, func() bool { return proxied(apps["stopped"]) }},
		{"the lost app to answer", "lost", 40 * time.Second, func() bool { return proxied(apps["lost"]) }},
		{"the detached app to answer", "detached", 40 * time.Second, func() bool {
			return slices.Contains(inspectContainer(t, s.proxyName()).networkNames(), network) && proxied(apps["detached"])
		}},
		{"the paused app to be removed again", "paused", 40 * time.Second, func() bool { return len(containers(t, apps["paused"].Name)) == 0 }},
	}
	for _, name := range []string{"stopped", "lost", "detached", "mismatched", "paused"} {
		steps = append(steps, step{"the check of the " + name + " app", name, 30 * time.Second, func() bool { return commands(name) > before[name] }})
	}
	for len(steps) > 0 {
		steps = slices.DeleteFunc(steps, func(st step) bool {
			took := time.Since(changed[st.app])
			if st.done() {
				t.Logf("%s: %s after the change", st.what, took.Round(100*time.Millisecond))
				return true
			}
			if took > st.within {
				t.Errorf("%s: not within %s", st.what, st.within)
				return true
			}
			return false
		})
		time.Sleep(100 * time.Millisecond)
	}

	if c := s.appContainer(apps["stopped"].Name); c["restart_attempted_at"] == nil {
		t.Errorf("the restart is not shown: %v", c)
	}
	// 다음 보고 두 번을 지나도 정상 앱과, 할 수 있는 일이 없는 앱은 점검하지 않는다.
	time.Sleep(22 * time.Second)
	for _, name := range []string{"healthy", "missing"} {
		if n := commands(name) - before[name]; n != 0 {
			t.Errorf("the %s app was checked %d times", name, n)
		}
	}
	if got := requestAppAt(t, s.proxyBase(), s.appHost(mismatched.Name), "/"); got.Status != http.StatusOK || !s.proxyMismatch(mismatched.Name) {
		t.Errorf("the mismatched app answers %+v, want its other target to stay", got)
	}
	services := map[string]kamalproxy.Service{}
	if err := json.Unmarshal([]byte(docker(t, "exec", s.proxyName(), "kamal-proxy", "list", "--json")), &services); err != nil {
		t.Fatal(err)
	}
	if got := services[mismatched.Name].Targets; !slices.Equal(got, []string{other + ":" + strconv.Itoa(appPort)}) {
		t.Errorf("the targets of the mismatched app are %v, want them unchanged", got)
	}
	if got := containers(t, apps["missing"].Name); len(got) != 0 {
		t.Errorf("containers %v were created for the missing one", got)
	}
	checked, err := time.Parse(time.RFC3339Nano, s.appContainer(apps["healthy"].Name)["checked_at"].(string))
	if err != nil || time.Since(checked) > 30*time.Second {
		t.Errorf("the healthy app was last confirmed at %s (%v), want at most 30s ago", checked, err)
	}

	target(mismatched.container)
	back := time.Now()
	eventually(t, 30*time.Second, "the mismatch to disappear", func() bool { return !s.proxyMismatch(mismatched.Name) })
	t.Logf("the mismatch disappeared after %s", time.Since(back).Round(100*time.Millisecond))
}
