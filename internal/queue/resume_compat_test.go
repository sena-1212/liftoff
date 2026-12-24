package queue_test

import (
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// previousServer는 이어받기가 없던 서버(커밋 0a4520e)의 조회문이다. 그 서버로 되돌려도 새 서버가 남긴 배포를 정리할 수 있어야 한다.
type previousServer struct{ f *fixture }

func (p previousServer) exec(sql string, args ...any) int64 {
	p.f.t.Helper()
	tag, err := p.f.st.Pool().Exec(p.f.t.Context(), sql, args...)
	if err != nil {
		p.f.t.Fatal(err)
	}
	return tag.RowsAffected()
}

// takeOver는 TakeOverExpired와 그 안의 bumpGeneration, releaseInterrupted다.
func (p previousServer) takeOver(app int64) {
	p.f.t.Helper()
	now := p.f.st.Now()
	if !p.f.query(`SELECT turn_holder IS NOT NULL AND turn_expires_at < coalesce($2::timestamptz, now()) FROM apps WHERE id = $1`, app, now) {
		p.f.t.Fatal("the previous server cannot take over the turn")
	}
	p.exec(`UPDATE deployments
		SET status = 'verifying', build_charge=CASE WHEN build_started_at IS NOT NULL THEN coalesce(build_charge,'waived') END, reason_code = 'wait_liftoff', waiting_reason = 'the server that ran this deployment stopped responding'
		WHERE app_id = $1 AND status = 'running'`, app)
	p.exec(`UPDATE apps SET generation = generation + 1, turn_holder = NULL, turn_expires_at = NULL WHERE id = $1`, app)
	p.exec(`UPDATE commands SET status = 'void', finished_at = coalesce($2::timestamptz, now())
		WHERE app_id = $1 AND status IN ('pending', 'delivered')
		  AND generation < (SELECT generation FROM apps WHERE id = $1)`, app, now)
	p.exec(`UPDATE deployments d SET build_charge=coalesce(build_charge,'waived'),build_finished_at=coalesce($2::timestamptz,now())
 WHERE ($1::bigint=0 OR d.app_id=$1) AND d.build_started_at IS NOT NULL AND d.build_finished_at IS NULL AND d.status<>'running'
 AND (d.external_build_until<=coalesce($2::timestamptz,now()) OR (d.external_build_until IS NULL AND d.external_build_id IS NULL))
 AND NOT EXISTS (SELECT FROM commands c JOIN machines m ON m.id=c.machine_id WHERE c.deployment_id=d.id AND c.kind='build'
   AND c.status='started' AND c.agent_instance_id=m.agent_instance_id AND c.reported_at>=coalesce($2::timestamptz,now())-make_interval(secs=>$3))`,
		app, now, p.f.q.CommandSilence.Seconds())
}

// stopBuilds는 InterruptedBuilds가 고른 빌드를 멈췄다고 적고 그 수를 돌려준다.
func (p previousServer) stopBuilds() int64 {
	return p.exec(`UPDATE deployments SET build_finished_at = coalesce($1::timestamptz, now())
 WHERE status<>'running' AND build_started_at IS NOT NULL AND build_finished_at IS NULL AND external_build_id IS NOT NULL`, p.f.st.Now())
}

// settle은 ClaimTurn의 확정 후보 조건과 FinishVerifying이다.
func (p previousServer) settle(app, id int64) {
	p.f.t.Helper()
	if !p.f.query(`SELECT a.turn_holder IS NULL AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'running')
		  AND EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'verifying') FROM apps a WHERE a.id = $1`, app) {
		p.f.t.Fatal("the previous server cannot claim the app to settle it")
	}
	if n := p.exec(`UPDATE deployments SET status = 'failed', finished_at = coalesce($3::timestamptz, now()), failure_stage = 'build', failure_reason = 'interrupted', waiting_reason = NULL
		WHERE id = $1 AND app_id = $2 AND status = 'verifying'`, id, app, p.f.st.Now()); n != 1 {
		p.f.t.Fatal("the previous server cannot settle the deployment")
	}
}

// 기준 14: 새 서버가 넘기거나 멈추며 남긴 배포를 이전 서버가 실패로 정리하고, 그 앱의 다음 배포가 진행된다.
func TestPreviousServerSettlesInterruptedBuilds(t *testing.T) {
	handOff := func(f *fixture, job queue.Job) {
		if err := f.q.HandOffBuild(f.t.Context(), job); err != nil {
			f.t.Fatal(err)
		}
	}
	retry := func(f *fixture, job queue.Job) {
		f.expire()
		r := f.resume(f.server("server-2"))
		f.lose(f.server("server-2"), *r)
	}
	for _, tc := range []struct {
		name  string
		build string // 외부 빌드의 ID
		leave func(*fixture, queue.Job)
		stops int64
	}{
		{name: "handed off", build: "build-1", leave: handOff, stops: 1},
		{name: "killed", build: "build-1", leave: func(f *fixture, _ queue.Job) { f.expire() }, stops: 1},
		{name: "waiting for the next attempt", build: "build-1", leave: retry},
		{name: "waiting for a build slot", leave: func(f *fixture, job queue.Job) {
			retry(f, job)
			f.clock.Advance(time.Hour) // 다음 시도의 때가 지났지만 자리가 없어 기다렸다
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			_, owner := f.people()
			app := f.userApp("blog", owner)
			job := f.externalJob(tc.build)
			next := f.pushUser(app)[0]
			tc.leave(f, job)
			previous := previousServer{f}
			previous.takeOver(app.ID)
			if n := previous.stopBuilds(); n != tc.stops {
				t.Fatalf("the previous server stops %d builds, want %d", n, tc.stops)
			}
			previous.settle(app.ID, job.DeploymentID)
			f.connectAgent()
			if started := f.claim(); started == nil || started.DeploymentID != next.ID {
				t.Fatalf("started %+v, want deployment %d", started, next.ID)
			}
			if got := f.usedMinutes(owner); got != 0 {
				t.Errorf("used %d minutes for the interrupted build, want 0", got)
			}
		})
	}
}

// 기준 15: 이전 서버가 시작한 빌드(build_generation이 없다)를 이어받는다. 유예를 넘겨 확인 중으로 두고 세지 않기로 적은 빌드의
// 시간은 그대로 세지 않는다.
func TestResumeBuildOfPreviousServer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		leave   func(*fixture, queue.Job)
		minutes int
	}{
		{name: "killed", leave: func(f *fixture, _ queue.Job) { f.expire() }, minutes: 2},
		{name: "stopped at the end of the grace", leave: func(f *fixture, job queue.Job) {
			if err := f.q.MarkVerifying(f.t.Context(), job, "the server stopped"); err != nil {
				f.t.Fatal(err)
			}
			previousServer{f}.exec(`UPDATE deployments SET build_charge = 'waived' WHERE id = $1`, job.DeploymentID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			ctx := t.Context()
			_, owner := f.people()
			f.userApp("blog", owner)
			job := f.externalJob("build-1")
			previousServer{f}.exec(`UPDATE deployments SET build_generation = NULL WHERE id = $1`, job.DeploymentID)
			tc.leave(f, job)
			second := f.server("server-2")
			resumed := f.resume(second)
			if resumed.BuildID != "build-1" || resumed.Job.BuildGeneration != job.Generation || f.status(job.DeploymentID) != store.StatusRunning {
				t.Fatalf("resumed %+v, want build-1 started in generation %d", resumed, job.Generation)
			}
			timing := &deploy.BuildTiming{StartedAt: *f.st.Now(), FinishedAt: f.st.Now().Add(61 * time.Second)}
			if err := second.CompleteBuild(ctx, job.DeploymentID, resumed.Job.BuildGeneration, timing); err != nil {
				t.Fatal(err)
			}
			f.clock.Advance(2 * time.Minute)
			if got := f.usedMinutes(owner); got != tc.minutes {
				t.Fatalf("used %d minutes, want %d", got, tc.minutes)
			}
		})
	}
}
