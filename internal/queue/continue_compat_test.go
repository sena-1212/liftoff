package queue_test

import (
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// buildResumingServer는 빌드만 이어받던 서버(커밋 6019c6b)의 조회문이다. 그 서버로 되돌려도 새 서버가 남긴 배포를 확정할 수 있어야 한다.
type buildResumingServer struct{ previousServer }

// 그 서버가 확정하지 않고 빌드를 이어받는 배포의 조건(store.SQLResumable)이다.
const resumableBefore = `(d.status IN ('running', 'verifying') AND d.completed_stage IS NULL
	AND NOT (d.kind IN ('rollback', 'restore') AND COALESCE(d.image, '') <> '') AND (a.taken_down_at IS NULL AND a.deleted_at IS NULL))`

// takeOver는 TakeOverExpired다. 넘겨받을 수 있는지의 조건만 앞 서버보다 좁다.
func (p buildResumingServer) takeOver(app int64) {
	p.f.t.Helper()
	if !p.f.query(`SELECT NOT EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'running' AND `+resumableBefore+`) FROM apps a WHERE a.id = $1`, app) {
		p.f.t.Fatal("the previous server leaves the deployment for resuming its build")
	}
	p.previousServer.takeOver(app)
}

// settle은 ClaimTurn의 확정 후보 조건, Unsettled의 전환 명령, FinishVerifying이다. 확정에 쓴 전환 명령의 ID를 돌려준다. 없으면 빈 값이다.
func (p buildResumingServer) settle(app, id int64, status store.Status) string {
	p.f.t.Helper()
	now := p.f.st.Now()
	if !p.f.query(`SELECT a.turn_holder IS NULL AND (a.retry_after IS NULL OR a.retry_after <= coalesce($2::timestamptz, now()))
		  AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'running')
		  AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND `+resumableBefore+`)
		  AND EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'verifying') FROM apps a WHERE a.id = $1`, app, now) {
		p.f.t.Fatal("the previous server cannot claim the app to settle it")
	}
	var sent string
	if err := p.f.st.Pool().QueryRow(p.f.t.Context(), `SELECT coalesce((SELECT id::text FROM commands
		WHERE deployment_id = $1 AND kind = 'switch' ORDER BY created_at DESC, id DESC LIMIT 1), '')`, id).Scan(&sent); err != nil {
		p.f.t.Fatal(err)
	}
	if n := p.exec(`UPDATE deployments
		SET status = $3, finished_at = coalesce($4::timestamptz, now()), failure_stage = CASE WHEN $3 = 'failed' THEN 'switch' END, waiting_reason = NULL,
		    completed_stage = CASE WHEN $3 = 'succeeded' THEN 'switch' ELSE completed_stage END, keep_container = false
		WHERE id = $1 AND app_id = $2 AND status = 'verifying'`, id, app, string(status), now); n != 1 {
		p.f.t.Fatal("the previous server cannot settle the deployment")
	}
	return sent
}

// 기준 17: 새 서버가 남길 수 있는 모든 상태의 배포를 이전 서버가 마지막 전환 명령으로 확정하고, 그 앱의 다음 배포가 진행된다.
func TestPreviousServerSettlesContinuedDeployments(t *testing.T) {
	for _, tc := range []struct {
		name string
		// leave는 q가 되돌린 배포를 어떤 상태로 남긴다. 다시 전환 명령을 보냈으면 그 ID를 돌려준다.
		leave func(f *fixture, q *queue.Queue, app store.App, turn queue.Turn, id int64) string
	}{
		{"verifying", func(f *fixture, q *queue.Queue, app store.App, turn queue.Turn, _ int64) string {
			f.expire()
			return ""
		}},
		{"continuing", func(f *fixture, q *queue.Queue, app store.App, turn queue.Turn, id int64) string {
			f.continueFrom(q, turn, id, deploy.StageStart, true)
			f.resume(q)
			f.expire()
			return ""
		}},
		{"continuing with another switch sent", func(f *fixture, q *queue.Queue, app store.App, turn queue.Turn, id int64) string {
			f.continueFrom(q, turn, id, deploy.StageStart, true)
			job := f.resume(q).Job
			sent := f.switchSentBy(q, job)
			f.expire()
			return sent
		}},
		{"waiting for the next attempt", func(f *fixture, q *queue.Queue, app store.App, turn queue.Turn, id int64) string {
			f.continueFrom(q, turn, id, deploy.StageStart, true)
			f.resume(q)
			f.continueFrom(q, f.settleTurnOf(q, app), id, deploy.StageStart, true)
			return ""
		}},
		{"waiting for a deployment slot", func(f *fixture, q *queue.Queue, app store.App, turn queue.Turn, id int64) string {
			f.continueFrom(q, turn, id, deploy.StageStart, true)
			f.clock.Advance(time.Hour) // 때가 지났지만 자리가 없어 기다렸다
			return ""
		}},
		{"waiting to switch only", func(f *fixture, q *queue.Queue, app store.App, turn queue.Turn, id int64) string {
			f.continueFrom(q, turn, id, deploy.StageSwitch, false)
			return ""
		}},
	} {
		for _, outcome := range []store.Status{store.StatusSucceeded, store.StatusFailed} {
			t.Run(tc.name+"/"+string(outcome), func(t *testing.T) {
				f := newTimedFixture(t)
				app := f.app("blog")
				first := f.push(app)
				job := *f.claim()
				f.built(job)
				sent := f.switchSent(job)
				next := f.push(app)
				second := f.server("server-2")
				if again := tc.leave(f, second, app, f.settleTurnOf(second, app), first.ID); again != "" {
					sent = again
				}
				previous := buildResumingServer{previousServer{f}}
				previous.takeOver(app.ID)
				if got := previous.settle(app.ID, first.ID, outcome); got != sent {
					t.Fatalf("settled by the switch command %q, want the last one %q", got, sent)
				}
				previous.exec(`UPDATE commands SET status = 'finished', outcome = 'unknown', finished_at = $2 WHERE app_id = $1 AND status = 'started'`, app.ID, f.st.Now())
				f.connectAgent()
				if started := f.claim(); started == nil || started.DeploymentID != next.ID {
					t.Fatalf("started %+v, want deployment %d", started, next.ID)
				}
			})
		}
	}
}

// switchSentBy는 q가 이어받은 job의 전환 명령을 보내 허락받은 것으로 만든다.
func (f *fixture) switchSentBy(q *queue.Queue, job queue.Job) string {
	f.t.Helper()
	first := f.q
	f.q = q
	defer func() { f.q = first }()
	return f.switchSent(job)
}
