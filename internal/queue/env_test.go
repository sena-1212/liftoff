package queue_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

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
