package queue_test

import (
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// chooseEnv는 주인이 배포 방법을 골라(nil이면 "지금 배포") 요청한 것으로 만들고 배포 ID를 돌려준다.
func (f *fixture) chooseEnv(app store.App, owner store.User, rebuild *bool) int64 {
	f.t.Helper()
	id, _, err := f.q.RequestEnvDeploy(f.t.Context(), app.ID, rebuild, ownedBy(app, owner))
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) needsBuild(app store.App) bool {
	f.t.Helper()
	a, err := f.st.UserAppByName(f.t.Context(), f.ownerOf(app), app.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	return a.EnvNeedsBuild
}

func (f *fixture) ownerOf(app store.App) (id int64) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT owner_id FROM apps WHERE id = $1`, app.ID).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// 기준 11·12: "지금 배포"는 일반 변수가 하나라도 바뀌었을 때만 새로 빌드하고, 메뉴에서 고르면 고른 대로 한다. 어느 쪽이든 같은 커밋을
// 새 값으로 띄운다. 누르기 전에 보이는 것도 같다.
func TestEnvDeployMethod(t *testing.T) {
	yes, no := true, false
	changes := map[string]struct {
		change []appenv.Change
		build  bool
		env    string
	}{
		"secret":  {[]appenv.Change{secret("KEY", "one")}, false, "KEY=one :80"},
		"plain":   {[]appenv.Change{plain("MODE", "dark")}, true, "MODE=dark :80"},
		"both":    {[]appenv.Change{plain("MODE", "dark"), secret("KEY", "one")}, true, "KEY=one MODE=dark :80"},
		"nothing": {nil, false, ":80"},
	}
	for name, tc := range changes {
		for method, rebuild := range map[string]*bool{"not chosen": nil, "rebuild": &yes, "without a build": &no} {
			t.Run(name+"/"+method, func(t *testing.T) {
				f := newTimedFixture(t)
				_, owner := f.people()
				app, first := f.servingUserApp("blog", owner)
				f.saveEnv(app, owner, tc.change...)
				if got := f.needsBuild(app); got != tc.build {
					t.Errorf("the app says a build is needed: %v, want %v", got, tc.build)
				}
				build := tc.build
				if rebuild != nil {
					build = *rebuild
				}
				want := image(first)
				if build {
					want = ""
				}
				job := f.started(f.chooseEnv(app, owner, rebuild), "first", want)
				f.wantEnv(app, job, tc.env)
				if f.query(`SELECT build_started_at IS NOT NULL FROM deployments WHERE id = $1`, job.DeploymentID) != build {
					t.Errorf("the deployment counts a build: %v, want %v", !build, build)
				}
				f.finish(job, deploy.Succeeded)
			})
		}
	}
}

// 기준 12: 대기 중에 다시 누르면 마지막에 누른 것을 따른다. "지금 배포"로 되돌리면 시작할 때의 값으로 정한다.
// 다른 서버가 시작해도 같다.
func TestLastEnvDeployMethodWins(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		presses []*bool
		build   bool
	}{
		"rebuild then not":          {[]*bool{&yes, &no}, false},
		"not then rebuild":          {[]*bool{&no, &yes}, true},
		"rebuild then not chosen":   {[]*bool{&yes, nil}, false},
		"not chosen then rebuild":   {[]*bool{nil, &yes}, true},
		"rebuild pressed only once": {[]*bool{&yes}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTimedFixture(t)
			_, owner := f.people()
			app, first := f.servingUserApp("blog", owner)
			f.saveEnv(app, owner, secret("KEY", "one"))
			var id int64
			for _, press := range tc.presses {
				if next := f.chooseEnv(app, owner, press); id != 0 && next != id {
					t.Fatalf("pressing again made deployment %d, want %d kept", next, id)
				} else {
					id = next
				}
			}
			f.q = f.server("server-2")
			want := image(first)
			if tc.build {
				want = ""
			}
			f.started(id, "first", want)
		})
	}
}

// 요구 5: 빌드 자리를 기다리던 배포를 빌드하지 않게 바꾸면 그 사유만 지운다.
func TestEnvDeployWithoutBuildStopsWaitingForSlot(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		rebuild      *bool
		reason, want string
	}{
		"without a build":            {&no, "wait_build_slot", ""},
		"not chosen, secret only":    {nil, "wait_build_slot", ""},
		"build again":                {&yes, "wait_build_slot", "wait_build_slot"},
		"waiting for something else": {&no, "wait_liftoff", "wait_liftoff"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTimedFixture(t)
			_, owner := f.people()
			app, _ := f.servingUserApp("blog", owner)
			f.saveEnv(app, owner, secret("KEY", "one"))
			id := f.chooseEnv(app, owner, &yes)
			f.exec(`UPDATE deployments SET reason_code = $2 WHERE id = $1`, id, tc.reason)
			f.chooseEnv(app, owner, tc.rebuild)
			if got := f.latest(app); got.ID != id || string(got.ReasonCode) != tc.want {
				t.Errorf("deployment %d waits for %q, want %d and %q", got.ID, got.ReasonCode, id, tc.want)
			}
		})
	}
}

// 기준 11: 대기 중에 일반 변수를 저장해도 "지금 배포"는 새 값으로 다시 빌드한다. 메뉴에서 빌드 없이를 골랐으면 그대로 빌드하지 않는다.
func TestPlainVariableSavedWhileWaiting(t *testing.T) {
	no := false
	for name, rebuild := range map[string]*bool{"not chosen": nil, "without a build": &no} {
		t.Run(name, func(t *testing.T) {
			f := newTimedFixture(t)
			_, owner := f.people()
			app, first := f.servingUserApp("blog", owner)
			f.saveEnv(app, owner, secret("KEY", "one"))
			id := f.chooseEnv(app, owner, rebuild)
			f.saveEnv(app, owner, plain("MODE", "dark"))
			want := ""
			if rebuild != nil {
				want = image(first)
			}
			f.wantEnv(app, f.started(id, "first", want), "KEY=one MODE=dark :80")
		})
	}
}

// 기준 12: 고른 방법은 중단된 배포를 다른 서버가 이어받아도 유지된다.
func TestResumeKeepsEnvDeployMethod(t *testing.T) {
	yes, no := true, false
	f := newTimedFixture(t)
	_, owner := f.people()
	app, _ := f.servingUserApp("blog", owner)
	f.q.SetExternalBuilds(true)
	f.saveEnv(app, owner, secret("KEY", "one"))
	id := f.chooseEnv(app, owner, &yes)
	f.externalJob("build-1")
	f.expire()
	second := f.server("server-2")
	resumed := f.resume(second)
	if resumed.Job.DeploymentID != id || resumed.BuildID != "build-1" || resumed.Job.Image != "" {
		t.Fatalf("resumed %+v, want the chosen build", resumed)
	}

	f = newTimedFixture(t)
	_, owner = f.people()
	app, first := f.servingUserApp("blog", owner)
	f.saveEnv(app, owner, plain("MODE", "dark"))
	id = f.chooseEnv(app, owner, &no)
	job := f.started(id, "first", image(first))
	if err := f.q.StageCompleted(t.Context(), job, deploy.StageBuild, deploy.Result{Image: job.Image}); err != nil {
		t.Fatal(err)
	}
	f.expire()
	second = f.server("server-2")
	f.continueFrom(second, f.settleTurnOf(second, app), id, deploy.StageStart, true)
	resumed = f.resume(second)
	if resumed.Job.DeploymentID != id || resumed.Job.Image != image(first) {
		t.Fatalf("resumed %+v, want the serving image without a build", resumed.Job)
	}
	f.wantEnv(app, resumed.Job, "MODE=dark :80")
}

// 기준 12: 다른 커밋의 배포가 대기 중이면 무엇을 골라도 그 커밋을 새 값으로 빌드한다. 다시 띄울 이미지가 없으면 빌드 없이를 골라도 빌드한다.
func TestEnvDeployMethodWithoutReusableImage(t *testing.T) {
	no := false
	f := newTimedFixture(t)
	_, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	f.saveEnv(app, owner, plain("MODE", "dark"))
	push := f.pushUser(app)[0]
	if id := f.chooseEnv(app, owner, &no); id != push.ID {
		t.Fatalf("deployment = %d, want the waiting push %d", id, push.ID)
	}
	job := f.started(push.ID, push.CommitSHA, "")
	f.wantEnv(app, job, "MODE=dark :80")
	f.finish(job, deploy.Failed)

	f.exec(`UPDATE deployments SET image = NULL WHERE id = $1`, first)
	f.started(f.chooseEnv(app, owner, &no), "first", "")
}

// 기준 13: 빌드 시간을 다 썼어도 빌드 없이 배포할 수 있다. 대기 중인 배포를 새로 빌드하도록 바꾸는 것은 거절하고 먼저 고른 것을 남긴다.
func TestEnvDeployWithoutBuildMinutes(t *testing.T) {
	yes, no := true, false
	f := newTimedFixture(t)
	_, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	f.exec(`UPDATE deployments SET build_charge = 'charged', build_minutes = 200, build_charged_at = $2 WHERE id = $1`, first, f.st.Now())
	f.saveEnv(app, owner, plain("MODE", "dark"))
	id := f.chooseEnv(app, owner, &no)
	for name, rebuild := range map[string]*bool{"rebuild": &yes, "not chosen": nil} {
		var exhausted *store.ErrBuildMinutesExhausted
		if _, _, err := f.q.RequestEnvDeploy(t.Context(), app.ID, rebuild, ownedBy(app, owner)); !errors.As(err, &exhausted) {
			t.Fatalf("%s = %v, want the build minutes to be used up", name, err)
		}
	}
	f.started(id, "first", image(first))
}

// 기준 14: 이미지까지 만든 자동 빌드의 언어 버전은 그 앱의 다음 빌드와 이어받은 빌드에 넘어간다. 실패한 빌드, Dockerfile 빌드,
// 다른 앱의 빌드는 바꾸지 않는다.
func TestBuildPackagesCarryOver(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	app, _ := f.servingUserApp("blog", owner)
	build := func(packages map[string]string, outcome deploy.Outcome) queue.Job {
		t.Helper()
		f.pushUser(app)
		job := *f.claim()
		started := job
		if packages != nil {
			job.Packages = packages
			f.built(job)
		}
		f.finish(job, outcome)
		return started
	}
	want := func(what string, job queue.Job, packages map[string]string) {
		t.Helper()
		if !maps.Equal(job.PreviousPackages, packages) || (packages == nil) != (job.PreviousPackages == nil) {
			t.Fatalf("%s starts with %v, want %v", what, job.PreviousPackages, packages)
		}
	}
	node := map[string]string{"node": "22.1.0"}
	want("the first automatic build", build(node, deploy.Succeeded), nil)
	want("the next build", build(map[string]string{"node": "24.0.0"}, deploy.Failed), node)
	want("the build after one that failed with an image", build(nil, deploy.Failed), node)
	want("the build after one that failed without an image", build(nil, deploy.Succeeded), node)
	want("the build after one with a Dockerfile", build(map[string]string{}, deploy.Succeeded), node)
	want("the build after one without languages", build(node, deploy.Succeeded), map[string]string{})

	other, _ := f.servingUserApp("other", owner)
	f.pushUser(other)
	job := *f.claim()
	want("another app", job, nil)
	f.finish(job, deploy.Succeeded)

	f.q.SetExternalBuilds(true)
	f.pushUser(app)
	f.externalJob("build-1")
	f.expire()
	want("the resumed build", f.resume(f.server("server-2")).Job, node)
}

// 기준 18: 방법을 고른 배포가 대기 중일 때 이전 서버(커밋 65bd0df)로 되돌려도, 그 서버는 고른 것을 모르고 이전 규칙대로 시작해 끝낸다.
func TestPreviousServerIgnoresEnvDeployMethod(t *testing.T) {
	// 이전 서버의 store.SQLNeedsBuild다.
	const base = `coalesce(a.serving_deployment_id, CASE WHEN a.restore_wanted THEN a.restore_deployment_id END)`
	const needsBuild = `(CASE WHEN d.kind = 'env_change' AND d.status = 'queued' THEN NOT EXISTS (SELECT 1 FROM deployments s LEFT JOIN app_env_versions e ON e.id = s.env_version_id
	     WHERE s.id = ` + base + ` AND coalesce(s.image, '') <> '' AND coalesce(e.build_fingerprint, '') = coalesce((SELECT e.build_fingerprint FROM app_env_versions e WHERE e.id = a.env_version_id), ''))
	     ELSE NOT (d.kind IN ('rollback', 'restore', 'env_change') AND COALESCE(d.image, '') <> '') END)`
	for _, rebuild := range []bool{true, false} {
		for _, change := range []appenv.Change{secret("KEY", "one"), plain("MODE", "dark")} {
			builds := !*change.Set[0].Secret
			t.Run(fmt.Sprintf("chosen %v, needs a build %v", rebuild, builds), func(t *testing.T) {
				f := newTimedFixture(t)
				_, owner := f.people()
				app, first := f.servingUserApp("blog", owner)
				f.saveEnv(app, owner, change)
				id := f.chooseEnv(app, owner, &rebuild)
				if f.query(`SELECT `+needsBuild+` FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.id = $1`, id) != builds {
					t.Fatalf("the previous server builds: %v, want its own rule %v", !builds, builds)
				}
				previous := previousServer{f}
				if n := previous.exec(`UPDATE deployments d SET status = 'running', started_at = coalesce($2::timestamptz, now()), generation = a.generation,
					build_generation = a.generation, commit_sha = 'first', image = CASE WHEN $3 THEN NULL ELSE $4 END, env_version_id = a.env_version_id
					FROM apps a WHERE d.id = $1 AND d.status = 'queued' AND a.id = d.app_id`, id, f.st.Now(), builds, image(first)); n != 1 {
					t.Fatal("the previous server cannot start the deployment")
				}
				previous.exec(`UPDATE deployments SET status = 'succeeded', finished_at = started_at, image = coalesce(image, 'rebuilt'), completed_stage = 'switch' WHERE id = $1`, id)
				next := f.pushUser(app)[0]
				f.connectAgent()
				f.started(next.ID, next.CommitSHA, "")
			})
		}
	}
}
