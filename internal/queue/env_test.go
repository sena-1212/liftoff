package queue_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
)

func envBox(t *testing.T) *secretbox.Box {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{1}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

// plain과 secret은 변수 하나를 넣는 변경이고, unset은 지우는 변경이다.
func plain(name, value string) appenv.Change {
	secret := false
	return appenv.Change{Set: []appenv.Set{{Name: name, Value: &value, Secret: &secret}}}
}

func secret(name, value string) appenv.Change {
	secret := true
	return appenv.Change{Set: []appenv.Set{{Name: name, Value: &value, Secret: &secret}}}
}

func unset(names ...string) appenv.Change { return appenv.Change{Unset: names} }

// saveEnv는 주인이 변경을 차례로 저장한 것으로 만든다.
func (f *fixture) saveEnv(app store.App, owner store.User, changes ...appenv.Change) {
	f.t.Helper()
	for _, change := range changes {
		if _, err := f.st.SaveAppEnv(f.t.Context(), envBox(f.t), owner.ID, app.ID, app.Name, change); err != nil {
			f.t.Fatal(err)
		}
	}
}

// envOf는 배포 id가 고정한 값과 포트를 "이름=값 ... :포트"로 돌려준다.
func (f *fixture) envOf(app store.App, id int64) string {
	f.t.Helper()
	var vars []appenv.Var
	var port int
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT coalesce(e.vars, '[]'), coalesce(d.port, 0)
		FROM deployments d LEFT JOIN app_env_versions e ON e.id = d.env_version_id WHERE d.id = $1`, id).Scan(&vars, &port); err != nil {
		f.t.Fatal(err)
	}
	opened, err := appenv.Open(envBox(f.t), app.ID, vars)
	if err != nil {
		f.t.Fatal(err)
	}
	out := ""
	for _, v := range opened {
		out += v.Name + "=" + v.Value + " "
	}
	return fmt.Sprintf("%s:%d", out, port)
}

// wantEnv는 job이 고정한 값과 포트를 확인한다.
func (f *fixture) wantEnv(app store.App, job queue.Job, want string) {
	f.t.Helper()
	got := f.envOf(app, job.DeploymentID)
	if got != want || !strings.HasSuffix(want, fmt.Sprintf(":%d", job.Port)) || job.HasEnv == strings.HasPrefix(want, ":") {
		f.t.Fatalf("deployment %d uses %q (job port %d, has variables %v), want %q", job.DeploymentID, got, job.Port, job.HasEnv, want)
	}
}

// 기준 7, 12, 14: 배포는 시작할 때 저장돼 있던 값과 포트를 다른 서버가 이어받아도 끝까지 쓴다. 롤백과 재개는 되돌아가는 버전의 값을 쓰고
// 저장된 값은 바꾸지 않는다. 서비스 중인 버전의 포트는 저장만 한 PORT에 영향받지 않는다.
func TestDeploymentsKeepTheirEnv(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	admin, owner := f.people()
	app, before := f.servingUserApp("blog", owner)

	f.saveEnv(app, owner, plain("PORT", "3000"), secret("KEY", "one"))
	f.pushUser(app)
	job := *f.claim()
	f.wantEnv(app, job, "KEY=one PORT=3000 :3000")
	first := job.DeploymentID
	f.finish(job, deploy.Succeeded)

	f.saveEnv(app, owner, plain("PORT", "4000"), secret("KEY", "two"))
	f.pushUser(app)
	job = f.externalJob("build-1")
	f.saveEnv(app, owner, unset("PORT"), secret("KEY", "three"))
	f.expire()
	resumed := f.resume(f.server("server-2"))
	if resumed.Job.DeploymentID != job.DeploymentID {
		t.Fatalf("resumed %d, want %d", resumed.Job.DeploymentID, job.DeploymentID)
	}
	f.wantEnv(app, resumed.Job, "KEY=two PORT=4000 :4000")
	f.q = f.server("server-2")
	f.finish(resumed.Job, deploy.Succeeded)

	rollback := f.rollbackTo(app, first)
	job = *f.claim()
	if job.DeploymentID != rollback {
		t.Fatalf("claimed %d, want the rollback", job.DeploymentID)
	}
	f.wantEnv(app, job, "KEY=one PORT=3000 :3000")
	f.finish(job, deploy.Succeeded)

	f.clock.Advance(time.Hour)
	f.connectAgent()
	check, err := f.q.ClaimTurn(ctx, maintenanceOnly)
	if err != nil || check == nil || check.Port != 80 || check.ServingPort != 3000 {
		t.Fatalf("turn = %+v, %v; want the serving version on port 3000", check, err)
	}
	f.releaseTurn(*check, time.Hour)

	f.takeDown(app, admin)
	f.goOffline(app)
	f.restore(app)
	job = *f.claim()
	if job.Kind != store.KindRestore {
		t.Fatalf("claimed %s, want the restore", job.Kind)
	}
	f.wantEnv(app, job, "KEY=one PORT=3000 :3000")
	f.finish(job, deploy.Succeeded)

	f.rollbackTo(app, before)
	job = *f.claim()
	f.wantEnv(app, job, ":80")
	f.finish(job, deploy.Succeeded)

	id, _, err := f.q.RequestRedeploy(ctx, app.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	job = *f.claim()
	if job.DeploymentID != id {
		t.Fatalf("claimed %d, want the redeployment %d", job.DeploymentID, id)
	}
	f.wantEnv(app, job, "KEY=three :80")
}

func ownedBy(app store.App, owner store.User) queue.AppCondition {
	return queue.AppCondition{Name: app.Name, OwnerID: owner.ID}
}

// deployEnv는 주인이 "저장하고 배포"의 배포를 요청한 것으로 만들고 배포 ID를 돌려준다.
func (f *fixture) deployEnv(app store.App, owner store.User) int64 {
	f.t.Helper()
	id, _, err := f.q.RequestEnvDeploy(f.t.Context(), app.ID, nil, ownedBy(app, owner))
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// started는 배포 id가 커밋 sha로 시작되는지 보고 그 작업을 돌려준다. 이미지가 있으면 빌드하지 않는다.
func (f *fixture) started(id int64, sha, image string) queue.Job {
	f.t.Helper()
	job := f.claim()
	if job == nil || job.DeploymentID != id || job.CommitSHA != sha || job.Image != image {
		f.t.Fatalf("claim = %+v, want deployment %d of %q with the image %q", job, id, sha, image)
	}
	return *job
}

func (f *fixture) latest(app store.App) store.Deployment {
	f.t.Helper()
	list, err := f.st.ListDeployments(f.t.Context(), app.ID, 0, 1)
	if err != nil || len(list) != 1 {
		f.t.Fatalf("deployments = %+v, %v", list, err)
	}
	return list[0]
}

// 기준 3, 4: 서비스 중인 버전과 비밀값만 다르면 같은 커밋과 이미지를 빌드 없이 배포한다. 빌드 시간을 다 썼거나, 다른 앱이 빌드 중이거나,
// 머신에 빌드 자리가 없어도 기다리지 않는다. 일반 변수가 다르면 따로 저장해 뒀어도 다시 빌드한다.
func TestEnvChangeBuildsOnlyForPlainVariables(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	_, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET build_concurrency = 1 WHERE id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	other := f.userApp("other", owner)
	building := *f.claim()
	if building.AppID != other.ID {
		t.Fatalf("claimed %+v, want the build of the other app", building)
	}
	f.exec(`UPDATE deployments SET build_charge = 'charged', build_minutes = 200, build_charged_at = $2 WHERE id = $1`, first, f.st.Now())

	f.saveEnv(app, owner, secret("KEY", "one"))
	id := f.deployEnv(app, owner)
	f.exec(`UPDATE machines SET free_builds = 0`)
	job, err := startWork(ctx, f.q)
	if err != nil || job == nil || job.DeploymentID != id || job.CommitSHA != "first" || job.Image != image(first) {
		t.Fatalf("started %+v, %v; want the serving commit and image without a build", job, err)
	}
	f.exec(`UPDATE machines SET free_builds = NULL`)
	f.wantEnv(app, *job, "KEY=one :80")
	f.finish(*job, deploy.Succeeded)
	if d := f.latest(app); d.Kind != store.KindEnvChange || d.CommitMessage != "first title" || f.query(`SELECT build_started_at IS NOT NULL OR build_charge IS NOT NULL FROM deployments WHERE id = $1`, id) {
		t.Fatalf("deployment = %+v, want an environment change that counts no build", d)
	}

	// 일반 변수는 저장만 해 두고 비밀값을 바꿔 배포한다.
	f.saveEnv(app, owner, plain("MODE", "dark"))
	f.saveEnv(app, owner, secret("KEY", "two"))
	var exhausted *store.ErrBuildMinutesExhausted
	if _, _, err := f.q.RequestEnvDeploy(ctx, app.ID, nil, ownedBy(app, owner)); !errors.As(err, &exhausted) {
		t.Fatalf("request that needs a build = %v, want the build minutes to be used up", err)
	}
	f.exec(`UPDATE deployments SET build_charge = NULL WHERE id = $1`, first)
	id = f.deployEnv(app, owner)
	if job := f.claim(); job != nil {
		t.Fatalf("started %+v while another build uses the only slot", job)
	}
	if d := f.latest(app); d.ReasonCode != deploy.WaitBuildSlot {
		t.Fatalf("reason = %q, want it to wait for a build slot", d.ReasonCode)
	}
	f.finish(building, deploy.Succeeded)
	job = f.claim()
	if job == nil || job.DeploymentID != id || job.CommitSHA != "first" || job.Image != "" {
		t.Fatalf("started %+v, want a new build of the serving commit", job)
	}
	f.wantEnv(app, *job, "KEY=two MODE=dark :80")
}

// 기준 3: 빌드 자리를 기다리던 배포도 일반 변수를 되돌려 빌드가 필요 없어지면 바로 시작한다.
func TestEnvChangeStopsWaitingForBuildSlot(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	f.exec(`UPDATE users SET build_concurrency = 1 WHERE id = $1`, owner.ID)
	f.userApp("busy", owner)
	f.claim()
	f.saveEnv(app, owner, plain("MODE", "dark"))
	id := f.deployEnv(app, owner)
	f.userApp("next", owner)
	for range 2 {
		if job := f.claim(); job != nil {
			t.Fatalf("started %+v while another build uses the only slot", job)
		}
	}
	f.saveEnv(app, owner, unset("MODE"), secret("KEY", "one"))
	job := f.started(id, "first", image(first))
	f.finish(job, deploy.Succeeded)
}

// 기준 3: 먼저 접수된 환경 변수 변경은 빌드할 때만 뒤에서 기다리는 다른 앱의 빌드보다 먼저 자리를 쓴다.
func TestEnvChangeInBuildOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change appenv.Change
		waits  bool
	}{{"without a build", secret("KEY", "one"), false}, {"with a build", plain("MODE", "dark"), true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			_, owner := f.people()
			app, _ := f.servingUserApp("blog", owner)
			f.exec(`UPDATE users SET build_concurrency = 1 WHERE id = $1`, owner.ID)
			f.saveEnv(app, owner, tc.change)
			f.deployEnv(app, owner)
			f.userApp("next", owner)
			turn, err := f.q.ClaimTurn(t.Context(), workOnly)
			if err != nil || turn == nil || turn.AppID != app.ID {
				t.Fatalf("turn = %+v, %v; want the app with the environment change", turn, err)
			}
			if job := f.claim(); (job == nil) != tc.waits {
				t.Fatalf("the later build started = %v, want waiting %v", job != nil, tc.waits)
			}
		})
	}
}

// 기준 6: 새 커밋이 있어도 서비스 중인 커밋을 배포하고, 다른 커밋이 배포되는 중이면 끝난 뒤 그때 서비스 중인 커밋을 배포한다. 지금 값을 쓰는 배포가
// 대기 중이면 새로 만들지 않는다. 새 push는 대기 중인 환경 변수 변경을 대신한다.
func TestEnvChangeDeploysServingCommit(t *testing.T) {
	for _, outcome := range []deploy.Outcome{deploy.Succeeded, deploy.Failed} {
		f := newTimedFixture(t)
		_, owner := f.people()
		app, _ := f.servingUserApp("blog", owner)
		push := f.pushUser(app)[0]
		running := f.started(push.ID, push.CommitSHA, "")
		f.saveEnv(app, owner, secret("KEY", "one"))
		id := f.deployEnv(app, owner)
		if again := f.deployEnv(app, owner); again != id {
			t.Fatalf("second request = %d, want the waiting deployment %d", again, id)
		}
		f.finish(running, outcome)
		want, from := push.CommitSHA, push.ID
		if outcome == deploy.Failed {
			want, from = "first", push.ID-1
		}
		job := f.started(id, want, image(from))
		f.wantEnv(app, job, "KEY=one :80")
		f.finish(job, deploy.Succeeded)

		waiting := f.pushUser(app)[0]
		f.saveEnv(app, owner, secret("KEY", "two"))
		if got := f.deployEnv(app, owner); got != waiting.ID {
			t.Fatalf("request = %d, want the waiting push %d", got, waiting.ID)
		}
		f.wantEnv(app, f.started(waiting.ID, waiting.CommitSHA, ""), "KEY=two :80")

		f.saveEnv(app, owner, secret("KEY", "three"))
		replaced := f.deployEnv(app, owner)
		newer := f.pushUser(app)[0]
		if f.status(replaced) != store.StatusSkipped || f.status(newer.ID) != store.StatusQueued {
			t.Fatalf("after a push: %v, want only the push waiting", f.recordsOf(app))
		}
	}
}

// 기준 6: 다른 커밋이 배포되는 동안 서비스 중인 커밋으로 되돌린 push는 대기 중인 환경 변수 변경이 있어도 배포된다.
func TestRevertingPushReplacesEnvChange(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	app, _ := f.servingUserApp("blog", owner)
	push := f.pushUser(app)[0]
	running := f.started(push.ID, push.CommitSHA, "")
	f.saveEnv(app, owner, secret("KEY", "one"))
	f.deployEnv(app, owner)
	var repo int64
	if err := f.st.Pool().QueryRow(t.Context(), `SELECT github_repo_id FROM apps WHERE id = $1`, app.ID).Scan(&repo); err != nil {
		t.Fatal(err)
	}
	created, err := f.st.CreateAutoDeployments(t.Context(), store.Push{RepoID: repo, Branch: "main", DeliveryID: "revert", CommitSHA: "first"})
	if err != nil || len(created) != 1 {
		t.Fatalf("push = %+v, %v; want a deployment", created, err)
	}
	f.finish(running, deploy.Succeeded)
	f.wantEnv(app, f.started(created[0].ID, "first", ""), "KEY=one :80")
}

// 기준 2: 최신 커밋이 서비스 중이어도 적용되지 않은 변경이 있으면 건너뛰지 않는다. GitHub를 확인하는 동안 저장해도 같다.
func TestServingCommitIsDeployedForUnappliedEnv(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	_, owner := f.people()
	app, _ := f.servingUserApp("blog", owner)
	id, _, err := f.q.RequestDeployLatest(ctx, app.ID, ownedBy(app, owner))
	if err != nil {
		t.Fatal(err)
	}
	pending := func() (queue.Turn, queue.Pending) {
		t.Helper()
		turn := f.claimWith(workOnly)
		if turn == nil {
			t.Fatal("nothing to start")
		}
		p, err := f.q.Pending(ctx, *turn)
		if err != nil || p == nil || p.DeploymentID != id || !p.NeedsBranchHead() {
			t.Fatalf("pending = %+v, %v; want deployment %d of the branch head", p, err, id)
		}
		return *turn, *p
	}
	turn, p := pending()
	if p.EnvUnapplied {
		t.Fatal("nothing was saved, but the variables are reported as not applied")
	}
	f.saveEnv(app, owner, secret("KEY", "one"))
	skip := queue.Decision{SHA: "first", Skip: true}
	if err := f.q.DeferOrFinish(ctx, turn, id, skip); err != nil {
		t.Fatal(err)
	}
	if turn, p = pending(); !p.EnvUnapplied {
		t.Fatal("the saved change is not reported as unapplied")
	}
	job, err := f.q.StartChecked(ctx, turn, id, "first", "first title")
	if err != nil || job == nil {
		t.Fatalf("StartChecked = %+v, %v", job, err)
	}
	f.wantEnv(app, *job, "KEY=one :80")
	f.finish(*job, deploy.Succeeded)

	if id, _, err = f.q.RequestDeployLatest(ctx, app.ID, ownedBy(app, owner)); err != nil {
		t.Fatal(err)
	}
	if turn, p = pending(); p.EnvUnapplied {
		t.Fatal("the change is still reported after it was deployed")
	}
	if err := f.q.DeferOrFinish(ctx, turn, id, skip); err != nil {
		t.Fatal(err)
	}
	if got := f.status(id); got != store.StatusSkipped {
		t.Fatalf("deployment of the serving commit is %s, want skipped", got)
	}
}

// 기준 8, 10: 새 값으로 뜬 앱이 준비 확인에 실패하면 이전 버전이 계속 서비스되고 변경은 적용되지 않은 채로 남는다. 일반 변수를 되돌리면 사라진다.
func TestFailedEnvChangeKeepsServing(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	unapplied := func() bool {
		return f.query(`SELECT `+store.SQLEnvUnapplied+` FROM apps a WHERE a.id = $1`, app.ID)
	}
	f.saveEnv(app, owner, plain("MODE", "dark"))
	f.deployEnv(app, owner)
	f.finish(*f.claim(), deploy.Failed)
	if f.serving(app) != first || !unapplied() {
		t.Fatalf("serving %d, unapplied %v; want %d with the change still not applied", f.serving(app), unapplied(), first)
	}
	f.wantEnv(app, queue.Job{DeploymentID: first, Port: 80}, ":80")
	f.saveEnv(app, owner, unset("MODE"))
	if unapplied() {
		t.Error("the change is still reported after it was taken back")
	}
	f.saveEnv(app, owner, secret("KEY", "same"))
	f.finish(f.started(f.deployEnv(app, owner), "first", image(first)), deploy.Succeeded)
	if unapplied() {
		t.Error("the change is still reported after it was deployed")
	}
	f.saveEnv(app, owner, secret("KEY", "same"))
	if !unapplied() {
		t.Error("a secret that was entered again is not reported as a change")
	}
}

// 기준 9: 배포할 수 없는 동안에도 저장은 되고, 배포 요청은 까닭과 함께 거절된다.
func TestEnvChangeRejections(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	admin, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	f.pushUser(app)
	f.finish(*f.claim(), deploy.Succeeded)
	request := func(by store.User) error {
		_, _, err := f.q.RequestEnvDeploy(ctx, app.ID, nil, ownedBy(app, by))
		return err
	}
	rollback := f.rollbackTo(app, first)
	f.saveEnv(app, owner, secret("KEY", "one"))
	if err := request(owner); !errors.Is(err, queue.ErrRollbackUnfinished) {
		t.Errorf("request during a rollback = %v", err)
	}
	if err := request(admin); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("request by another user = %v, want ErrNotFound", err)
	}
	f.runRollback(rollback, deploy.Succeeded)
	f.takeDown(app, admin)
	f.saveEnv(app, owner, secret("KEY", "two"))
	if err := request(owner); !errors.Is(err, queue.ErrTakenDown) {
		t.Errorf("request for a paused app = %v", err)
	}
}

// failedRestore는 KEY=old로 서비스하다 멈춘 앱의 재개를 한 번 실패시켜 재시도를 기다리게 하고, 서비스하던 이미지를 돌려준다.
func (f *fixture) failedRestore(admin, owner store.User) (store.App, string) {
	f.t.Helper()
	app, first := f.servingUserApp("blog", owner)
	f.saveEnv(app, owner, secret("KEY", "old"))
	f.finish(f.started(f.deployEnv(app, owner), "first", image(first)), deploy.Succeeded)
	f.takeDown(app, admin)
	f.goOffline(app)
	f.finish(f.started(*f.restore(app), "first", image(first)), deploy.Failed)
	return app, image(first)
}

// 기준 14: 재개가 대기 중이면 재개가 끝난 뒤 새 값으로 배포한다.
func TestEnvChangeAfterRestore(t *testing.T) {
	f := newTimedFixture(t)
	admin, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	f.takeDown(app, admin)
	f.goOffline(app)
	f.saveEnv(app, owner, secret("KEY", "one"))
	restore := f.restore(app)
	id := f.deployEnv(app, owner)
	job := f.started(*restore, "first", image(first))
	f.wantEnv(app, job, ":80")
	f.finish(job, deploy.Succeeded)
	f.wantEnv(app, f.started(id, "first", image(first)), "KEY=one :80")
}

// 기준 14: 실패한 재개가 재시도를 기다리는 동안에는 재개하려던 커밋을 새 값으로 먼저 배포하고, 비밀값만 다르면 빌드하지 않는다.
// 성공하면 재시도하지 않고, 실패하면 재시도가 멈추기 전 버전과 값으로 이어진다.
func TestEnvChangeBeforeRestoreRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change appenv.Change
		builds bool
		want   string
	}{{"secret", secret("KEY", "new"), false, "KEY=new :80"}, {"plain", plain("MODE", "dark"), true, "KEY=old MODE=dark :80"}} {
		for _, outcome := range []deploy.Outcome{deploy.Succeeded, deploy.Failed} {
			t.Run(tc.name+" "+string(outcome), func(t *testing.T) {
				f := newTimedFixture(t)
				ctx := t.Context()
				admin, owner := f.people()
				app, served := f.failedRestore(admin, owner)
				f.saveEnv(app, owner, tc.change)
				id := f.deployEnv(app, owner)
				turn := f.claimWith(workOnly)
				if turn == nil {
					t.Fatalf("nothing to start among %v", f.recordsOf(app))
				}
				p, err := f.q.Pending(ctx, *turn)
				if err != nil || p == nil || p.DeploymentID != id || p.NeedsBranchHead() {
					t.Fatalf("pending = %+v, %v; want the environment change without the branch head", p, err)
				}
				job, err := f.q.StartChecked(ctx, *turn, id, "", "")
				if err != nil || job == nil || job.CommitSHA != "first" || (job.Image == "") != tc.builds || !tc.builds && job.Image != served {
					t.Fatalf("started %+v, %v; want the commit that was being restored, building %v", job, err, tc.builds)
				}
				f.wantEnv(app, *job, tc.want)
				f.finish(*job, outcome)
				f.clock.Advance(time.Hour)
				f.connectAgent()
				retry := f.claim()
				if outcome == deploy.Succeeded {
					if f.serving(app) != id || retry != nil {
						t.Fatalf("serving %d and claimed %+v, want %d and no more restores", f.serving(app), retry, id)
					}
					return
				}
				if retry == nil || retry.Kind != store.KindRestore || retry.CommitSHA != "first" || retry.Image != served {
					t.Fatalf("claimed %+v, want the restore again", retry)
				}
				f.wantEnv(app, *retry, "KEY=old :80")
				f.finish(*retry, deploy.Succeeded)
				if f.serving(app) != retry.DeploymentID {
					t.Fatalf("serving %d, want the restored version: %v", f.serving(app), f.recordsOf(app))
				}
			})
		}
	}
}

// 기준 14: 접수한 뒤 재시도가 먼저 돌아 성공하면 되살아난 버전의 커밋을, 이미지가 없어 재개를 그만두면 최신 커밋을 새 값으로 배포한다.
func TestEnvChangeWhenRestoreRetryRunsFirst(t *testing.T) {
	for _, gone := range []bool{false, true} {
		f := newTimedFixture(t)
		ctx := t.Context()
		admin, owner := f.people()
		app, served := f.failedRestore(admin, owner)
		f.saveEnv(app, owner, secret("KEY", "new"))
		id := f.deployEnv(app, owner)
		f.clock.Advance(time.Hour)
		f.connectAgent()
		retry := f.claim()
		if retry == nil || retry.Kind != store.KindRestore {
			t.Fatalf("claimed %+v, want the restore that is due", retry)
		}
		f.wantEnv(app, *retry, "KEY=old :80")
		if !gone {
			f.finish(*retry, deploy.Succeeded)
			f.wantEnv(app, f.started(id, "first", served), "KEY=new :80")
			continue
		}
		if err := f.q.Finish(ctx, *retry, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageStart, Reason: "no image", Permanent: true}); err != nil {
			t.Fatal(err)
		}
		if err := f.q.Release(ctx, *retry); err != nil {
			t.Fatal(err)
		}
		turn := f.claimWith(workOnly)
		if turn == nil {
			t.Fatalf("nothing to start among %v", f.recordsOf(app))
		}
		p, err := f.q.Pending(ctx, *turn)
		if err != nil || p == nil || p.DeploymentID != id || !p.NeedsBranchHead() {
			t.Fatalf("pending = %+v, %v; want the environment change of the branch head", p, err)
		}
		job, err := f.q.StartChecked(ctx, *turn, id, "head", "head title")
		if err != nil || job == nil || job.CommitSHA != "head" || job.Image != "" {
			t.Fatalf("started = %+v, %v; want a build of the branch head", job, err)
		}
		f.wantEnv(app, *job, "KEY=new :80")
	}
}

// 기준 14: 접수한 뒤 다시 멈췄다 재개하면 새 재개가 끝난 뒤 되살아난 버전의 커밋을 새 값으로 배포한다.
func TestEnvChangeAfterNewRestore(t *testing.T) {
	f := newTimedFixture(t)
	admin, owner := f.people()
	app, served := f.failedRestore(admin, owner)
	f.saveEnv(app, owner, secret("KEY", "new"))
	stopped := f.deployEnv(app, owner)
	f.takeDown(app, admin)
	restore := f.restore(app)
	if got := f.status(stopped); got != store.StatusSkipped {
		t.Fatalf("the environment change is %s after the app was paused, want skipped", got)
	}
	id := f.deployEnv(app, owner)
	job := f.started(*restore, "first", served)
	f.wantEnv(app, job, "KEY=old :80")
	f.finish(job, deploy.Succeeded)
	f.wantEnv(app, f.started(id, "first", served), "KEY=new :80")
}

// 기준 12: 환경 변수 변경도 중단되면 다른 서버가 같은 값, 커밋, 이미지로 이어 간다. 빌드하지 않는 배포는 이어받아도 빌드하지 않는다.
func TestResumeEnvChange(t *testing.T) {
	for _, builds := range []bool{false, true} {
		f := newTimedFixture(t)
		_, owner := f.people()
		app, first := f.servingUserApp("blog", owner)
		f.q.SetExternalBuilds(true)
		change, want := secret("KEY", "one"), "KEY=one :80"
		if builds {
			change, want = plain("MODE", "dark"), "MODE=dark :80"
		}
		f.saveEnv(app, owner, change)
		id := f.deployEnv(app, owner)
		second := f.server("server-2")
		var job queue.Job
		if builds {
			job = f.externalJob("build-1")
			f.saveEnv(app, owner, plain("MODE", "light"))
			f.expire()
			resumed := f.resume(second)
			if resumed.Job.DeploymentID != id || resumed.BuildID != "build-1" || resumed.Job.CommitSHA != "first" {
				t.Fatalf("resumed %+v, want build-1 of the serving commit", resumed)
			}
			f.wantEnv(app, resumed.Job, want)
			continue
		}
		job = f.started(id, "first", image(first))
		if err := f.q.StageCompleted(t.Context(), job, deploy.StageBuild, deploy.Result{Image: job.Image}); err != nil {
			t.Fatal(err)
		}
		f.saveEnv(app, owner, secret("KEY", "two"), plain("PORT", "9000"))
		f.expire()
		turn := f.settleTurnOf(second, app)
		f.continueFrom(second, turn, id, deploy.StageStart, true)
		resumed := f.resume(second)
		if resumed.Job.DeploymentID != id || resumed.Job.Image != image(first) || resumed.Job.CommitSHA != "first" {
			t.Fatalf("resumed %+v, want the serving image", resumed.Job)
		}
		f.wantEnv(app, resumed.Job, want)
	}
}

// 기준 28: 환경 변수 변경이 대기 중이거나, 빌드 중이거나, 이미지로 실행 중일 때 이 종류를 모르는 이전 서버(커밋 c28ad23)로 되돌려도 그 서버가
// 끝내고 다음 배포로 넘어간다. 대기 중인 것은 적힌 커밋의 빌드로 시작한다.
func TestPreviousServerFinishesEnvChange(t *testing.T) {
	// 이전 서버의 store.SQLNeedsBuild와 store.SQLResumable이다.
	const needsBuild = `NOT (d.kind IN ('rollback', 'restore') AND COALESCE(d.image, '') <> '')`
	const resumable = `(d.status IN ('running', 'verifying') AND d.completed_stage IS NULL AND ` + needsBuild + ` AND (a.taken_down_at IS NULL AND a.deleted_at IS NULL))`
	for _, state := range []string{"queued", "building", "running the image"} {
		t.Run(state, func(t *testing.T) {
			f := newTimedFixture(t)
			_, owner := f.people()
			app, first := f.servingUserApp("blog", owner)
			previous := previousServer{f}
			change := secret("KEY", "one")
			if state == "building" {
				change = plain("MODE", "dark")
			}
			f.saveEnv(app, owner, change)
			id := f.deployEnv(app, owner)
			switch state {
			case "queued":
				if !f.query(`SELECT `+needsBuild+` AND d.commit_sha = 'first' FROM deployments d WHERE d.id = $1`, id) {
					t.Fatal("the previous server does not build the recorded commit")
				}
				if n := previous.exec(`UPDATE deployments d SET status = 'running', started_at = coalesce($2::timestamptz, now()), generation = a.generation, build_generation = a.generation,
					build_started_at = coalesce($2::timestamptz, now()), commit_sha = 'first' FROM apps a WHERE d.id = $1 AND d.status = 'queued' AND a.id = d.app_id`, id, f.st.Now()); n != 1 {
					t.Fatal("the previous server cannot start the deployment")
				}
				previous.exec(`UPDATE deployments SET status = 'succeeded', finished_at = started_at, image = 'rebuilt', completed_stage = 'switch', build_finished_at = started_at WHERE id = $1`, id)
			case "building":
				f.externalJob("build-1")
				f.expire()
				if !f.query(`SELECT `+resumable+` AND d.external_build_id = 'build-1' FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.id = $1`, id) {
					t.Fatal("the previous server does not resume the build")
				}
				previous.takeOver(app.ID)
				previous.stopBuilds()
				previous.settle(app.ID, id)
			case "running the image":
				job := f.started(id, "first", image(first))
				f.built(job)
				f.expire()
				if f.query(`SELECT `+resumable+` FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.id = $1`, id) {
					t.Fatal("the previous server takes the running image for a build")
				}
				previous.takeOver(app.ID)
				previous.settle(app.ID, id)
			}
			next := f.pushUser(app)[0]
			f.connectAgent()
			f.started(next.ID, next.CommitSHA, "")
		})
	}
}

// keptEnv는 앱에 남아 있는 버전들의 값을 배포 ID별로 돌려준다. 어느 배포도 쓰지 않은 버전은 0이다.
func (f *fixture) keptEnv(app store.App) map[int64]bool {
	f.t.Helper()
	rows, _ := f.st.Pool().Query(f.t.Context(), `SELECT coalesce((SELECT max(d.id) FROM deployments d WHERE d.env_version_id = e.id), 0)
		FROM app_env_versions e WHERE e.app_id = $1 AND e.vars <> '[]'`, app.ID)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		f.t.Fatal(err)
	}
	kept := map[int64]bool{}
	for _, id := range ids {
		kept[id] = true
	}
	return kept
}

// prune은 보관 수 retain으로 앱을 정리한다.
func (f *fixture) prune(app store.App, retain int) (keep, retired []string) {
	f.t.Helper()
	turn := f.pruneTurn(app)
	keep, retired, err := f.q.PrunePlan(f.t.Context(), turn, retain)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.q.MarkPruned(f.t.Context(), turn); err != nil {
		f.t.Fatal(err)
	}
	f.releaseTurn(turn, 0)
	return keep, retired
}

// 기준 14, 25: 이미지가 같아도 값이 다르면 다른 버전으로 세어 보관 수만큼만 남기고, 실패한 배포의 값은 비운다. 값이 다르면 같은 이미지로도 롤백할 수
// 있고, 값을 비운 버전으로는 이미지가 정리된 버전처럼 롤백할 수 없다.
func TestEnvRetentionAndRollback(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	_, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	var served []int64
	for _, value := range []string{"one", "two", "three", "four"} {
		f.saveEnv(app, owner, secret("KEY", value))
		job := f.started(f.deployEnv(app, owner), "first", image(first))
		f.clock.Advance(time.Second)
		f.finish(job, deploy.Succeeded)
		served = append(served, job.DeploymentID)
	}
	f.saveEnv(app, owner, secret("KEY", "broken"))
	f.deployEnv(app, owner)
	failed := *f.claim()
	f.finish(failed, deploy.Failed)
	f.saveEnv(app, owner, secret("KEY", "saved"))

	keep, retired := f.prune(app, 2)
	if len(keep) != 1 || keep[0] != image(first) || len(retired) != 0 {
		t.Fatalf("keep = %v, retired = %v; want only the shared image kept", keep, retired)
	}
	kept := f.keptEnv(app)
	if want := map[int64]bool{served[1]: true, served[2]: true, served[3]: true, 0: true}; !maps.Equal(kept, want) {
		t.Fatalf("kept the variables of %v, want the serving, two previous and the saved ones %v", kept, want)
	}
	for id, want := range map[int64]error{served[0]: queue.ErrImageNotRetained, served[3]: queue.ErrAlreadyServing} {
		if _, err := f.q.RequestRollback(ctx, app.ID, id); !errors.Is(err, want) {
			t.Errorf("rollback to %d = %v, want %v", id, err, want)
		}
	}
	rollback := f.rollbackTo(app, served[1])
	f.pruneTurnKeeps(app, served[1])
	job := f.started(rollback, "first", image(first))
	f.wantEnv(app, job, "KEY=two :80")
	f.finish(job, deploy.Succeeded)
	if _, err := f.q.RequestRollback(ctx, app.ID, first); err != nil {
		t.Errorf("rollback to the version without variables: %v", err)
	}
}

// pruneTurnKeeps는 하나도 보관하지 않는 정리도 배포 id의 값을 비우지 않는지 본다.
func (f *fixture) pruneTurnKeeps(app store.App, id int64) {
	f.t.Helper()
	turn := f.claimWith(everything)
	if turn == nil || turn.AppID != app.ID {
		f.t.Fatalf("turn = %+v, want %s", turn, app.Name)
	}
	if _, _, err := f.q.PrunePlan(f.t.Context(), *turn, 0); err != nil {
		f.t.Fatal(err)
	}
	f.releaseTurn(*turn, 0)
	if !strings.Contains(f.envOf(app, id), "=") {
		f.t.Fatalf("the variables of deployment %d were cleared", id)
	}
}

// 기준 25: 일시 중지한 앱은 재개할 버전의 값을 남긴다. 취소된 배포의 값은 비우고, 삭제가 끝나면 이름도 값도 남지 않는다.
// 이전 서버가 끝낸 삭제에 남은 값은 매일 하는 정리가 비운다.
func TestEnvOfPausedAndDeletedApps(t *testing.T) {
	f := newTimedFixture(t)
	ctx := t.Context()
	admin, owner := f.people()
	app, first := f.servingUserApp("blog", owner)
	f.saveEnv(app, owner, secret("KEY", "one"))
	f.finish(f.started(f.deployEnv(app, owner), "first", image(first)), deploy.Succeeded)
	restored := f.serving(app)
	f.saveEnv(app, owner, secret("KEY", "two"))
	f.deployEnv(app, owner)
	canceled := *f.claim()
	f.saveEnv(app, owner, secret("KEY", "three"))
	f.takeDown(app, admin)
	f.expire()
	f.goOffline(app)
	f.restore(app)
	f.pruneTurnKeeps(app, restored)
	if kept := f.keptEnv(app); kept[canceled.DeploymentID] || !kept[restored] || !kept[0] {
		t.Fatalf("kept the variables of %v, want the version to resume and the saved one", kept)
	}

	f.finish(*f.claim(), deploy.Succeeded)
	if err := f.q.Delete(ctx, app.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	turn := f.offlineTurn(app)
	if _, err := f.q.BeginOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.MarkOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if err := f.q.FinishDelete(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if kept := f.keptEnv(app); len(kept) != 0 {
		t.Fatalf("variables left after the deletion: %v", kept)
	}
	f.exec(`UPDATE app_env_versions SET vars = '[{"name":"KEY"}]', cleared_at = NULL WHERE app_id = $1`, app.ID)
	other, _ := f.servingUserApp("other", owner)
	f.saveEnv(other, owner, secret("KEY", "kept"))
	if n, err := f.st.PruneDeletedEnv(ctx); err != nil || n == 0 {
		t.Fatalf("PruneDeletedEnv = %d, %v", n, err)
	}
	if left, kept := f.keptEnv(app), f.keptEnv(other); len(left) != 0 || len(kept) != 1 {
		t.Fatalf("after the daily prune the deleted app has %v and the other app %v", left, kept)
	}
}
