package queue_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

func TestBuildLimitAcrossServers(t *testing.T) {
	for _, limit := range []int{1, 2} {
		f := newTimedFixture(t)
		_, owner := f.people()
		ctx := t.Context()
		if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET build_concurrency=$2 WHERE id=$1`, owner.ID, limit); err != nil {
			t.Fatal(err)
		}
		a, b, c := f.userApp("one", owner), f.userApp("two", owner), f.userApp("three", owner)
		second := queue.New(f.st, "server-2")
		type result struct {
			job *queue.Job
			err error
		}
		results := make(chan result, 2)
		for _, q := range []*queue.Queue{f.q, second} {
			go func() { job, err := startWork(ctx, q); results <- result{job, err} }()
		}
		running := map[int64]*queue.Job{}
		for range 2 {
			r := <-results
			if r.err != nil {
				t.Fatal(r.err)
			}
			if r.job != nil {
				running[r.job.AppID] = r.job
			}
		}
		if len(running) != limit || running[a.ID] == nil || (limit == 2 && running[b.ID] == nil) {
			t.Fatalf("limit %d, started %v", limit, running)
		}
		if job := f.claim(); job != nil {
			t.Fatalf("over limit: %+v", job)
		}
		if limit == 1 {
			f.pushUser(b) // 교체된 대기는 세 번째 앱 뒤로 간다.
			if job := f.claim(); job != nil {
				t.Fatalf("replacement started early: %+v", job)
			}
		}
		if err := second.StageCompleted(ctx, *running[a.ID], deploy.StageBuild, deploy.Result{Image: "img"}); err != nil {
			t.Fatal(err)
		}
		if job := f.claim(); job == nil || job.AppID != c.ID {
			t.Fatalf("after build completion = %+v, want third app", job)
		}
	}
}

func TestInterruptedBuildHoldsSlotUntilFinished(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		f := newTimedFixture(t)
		admin, owner := f.people()
		ctx := t.Context()
		f.q.SetExternalBuilds(true)
		app := f.userApp("one", owner)
		job := f.claim()
		if err := f.q.ReserveBuild(ctx, *job, time.Hour); err != nil {
			t.Fatal(err)
		}
		if err := f.q.RecordBuild(ctx, *job, "active"); err != nil {
			t.Fatal(err)
		}
		other := f.userApp("two", owner)
		if takeover {
			f.clock.Advance(queue.DefaultLease + time.Second)
			f.connectAgent()
			if resumed := f.resume(f.server("second")); resumed.BuildID != "active" {
				t.Fatalf("resumed %+v, want the active build", resumed)
			}
		} else {
			f.takeDown(app, admin)
		}
		if next := f.claim(); next != nil {
			t.Fatalf("external build still active: %+v", next)
		}
		if err := f.q.CompleteBuild(ctx, job.DeploymentID, 0, nil); err != nil {
			t.Fatal(err)
		}
		if err := f.q.UpdateWaitingReasons(ctx); err != nil {
			t.Fatal(err)
		}
		if next := f.claim(); next == nil || next.AppID != other.ID {
			t.Fatalf("after confirmed stop: %+v", next)
		}
	}
}

func TestBuildExhaustion(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	ctx := t.Context()
	app, id := f.servingUserApp("one", owner)
	if _, err := f.st.Pool().Exec(ctx, `UPDATE deployments SET build_charge='charged',build_minutes=200,build_charged_at=$2 WHERE id=$1`, id, f.st.Now()); err != nil {
		t.Fatal(err)
	}
	var exhausted *store.ErrBuildMinutesExhausted
	cond := queue.AppCondition{Name: app.Name, OwnerID: owner.ID}
	if _, _, err := f.q.RequestDeployLatest(ctx, app.ID, cond); !errors.As(err, &exhausted) {
		t.Fatalf("latest: %v", err)
	}
	if _, _, err := f.q.RequestRedeploy(ctx, app.ID, id, cond); !errors.As(err, &exhausted) {
		t.Fatalf("redeploy: %v", err)
	}
	if _, err := f.st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "two"}, OwnerID: owner.ID}, "first", 10); !errors.As(err, &exhausted) {
		t.Fatalf("create: %v", err)
	}
	f.pushUser(app)
	if job := f.claim(); job != nil {
		t.Fatalf("started %+v", job)
	}
	rows, err := f.st.ListDeployments(ctx, app.ID, 0, 10)
	if err != nil || len(rows) != 2 || rows[0].Status != store.StatusSkipped || rows[0].ReasonCode != deploy.BuildMinutesExhausted || rows[0].ReasonDetail == nil || rows[0].ReasonDetail.ResetAt == nil || !rows[0].ReasonDetail.ResetAt.Equal(exhausted.ResetAt) {
		t.Fatalf("exhausted: %+v %v", rows, err)
	}
	token, _, err := f.q.RequestDeployLatest(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if job := f.claim(); job == nil || job.DeploymentID != token {
		t.Fatalf("token request = %+v", job)
	}
}

func TestBuildExhaustionEndsAtReset(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	ctx := t.Context()
	if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET created_at = '2025-12-10 12:00+09' WHERE id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	app, id := f.servingUserApp("one", owner)
	if _, err := f.st.Pool().Exec(ctx, `UPDATE deployments SET build_charge='charged',build_minutes=200,build_charged_at=$2 WHERE id=$1`, id, f.st.Now()); err != nil {
		t.Fatal(err)
	}
	cond := queue.AppCondition{Name: app.Name, OwnerID: owner.ID}
	reset := time.Date(2026, 1, 9, 15, 0, 0, 0, time.UTC) // 한국 시간 1월 10일 0시
	f.clock.Set(reset.Add(-time.Second))
	var exhausted *store.ErrBuildMinutesExhausted
	if _, _, err := f.q.RequestDeployLatest(ctx, app.ID, cond); !errors.As(err, &exhausted) || !exhausted.ResetAt.Equal(reset) {
		t.Fatalf("a second before the reset: %v", err)
	}
	f.clock.Set(reset)
	f.connectAgent()
	latest, _, err := f.q.RequestDeployLatest(ctx, app.ID, cond)
	if err != nil {
		t.Fatalf("at the reset: %v", err)
	}
	if job := f.claim(); job == nil || job.DeploymentID != latest {
		t.Fatalf("started %+v, want deployment %d", job, latest)
	}
}

func TestDisconnectedAppDoesNotBlockBuild(t *testing.T) {
	f := newTimedFixture(t)
	_, owner := f.people()
	offline := f.userApp("offline", owner)
	if _, err := f.st.IssueMachineToken(t.Context(), "edge"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Pool().Exec(t.Context(), `UPDATE apps SET machine_id=(SELECT id FROM machines WHERE name='edge') WHERE id=$1`, offline.ID); err != nil {
		t.Fatal(err)
	}
	online := f.userApp("online", owner)
	if job := f.claim(); job == nil || job.AppID != online.ID {
		t.Fatalf("expected online app to start, got %+v", job)
	}
}

func TestBuildMinutesAtActualFinish(t *testing.T) {
	for _, tc := range []struct {
		name    string
		minutes int
	}{
		{"success", 2}, {"failure", 2}, {"canceled", 2}, {"liftoff", 0}, {"takeover", 2}, {"token", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			ctx := t.Context()
			admin, owner := f.people()
			if _, err := f.st.Pool().Exec(ctx, `UPDATE users SET created_at = '2025-12-10 12:00+09' WHERE id = $1`, owner.ID); err != nil {
				t.Fatal(err)
			}
			app := f.userApp("one", owner)
			if tc.name == "token" {
				if _, _, err := f.q.RequestDeployLatest(ctx, app.ID); err != nil {
					t.Fatal(err)
				}
			}
			job := f.claim()
			id, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{DeploymentID: job.DeploymentID})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := f.q.Poll(ctx, job.MachineID, "agent-1", nil, nil); err != nil || len(got) != 1 {
				t.Fatal(got, err)
			}
			if ok, err := f.q.Grant(ctx, job.MachineID, id, "agent-1", "", nil); !ok || err != nil {
				t.Fatal(ok, err)
			}
			second := queue.New(f.st, "server-2")
			end := time.Date(2026, 1, 9, 15, 0, 1, 0, time.UTC) // 한국 시간 10일, 둘째 주기의 첫 1초
			result := deploy.BuildResult{Timing: &deploy.BuildTiming{StartedAt: end.Add(-61 * time.Second), FinishedAt: end}}
			outcome := queue.OutcomeOK
			switch tc.name {
			case "failure":
				outcome = queue.OutcomeFailed
				result.Code = deploy.BuildFailed
			case "liftoff":
				outcome = queue.OutcomeFailed
			case "canceled":
				f.takeDown(app, admin)
				outcome = queue.OutcomeUnknown
			case "takeover":
				f.clock.Advance(queue.DefaultLease + time.Second)
				f.connectAgent()
				if resumed := f.resume(second); resumed.CommandID != id {
					t.Fatalf("resumed %+v, want build command %s", resumed, id)
				}
			}
			f.clock.Set(end.AddDate(0, 1, 0))
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			errs := make(chan error, 2)
			for _, q := range []*queue.Queue{f.q, second} {
				go func() { _, err := q.FinishCommand(ctx, job.MachineID, id, "agent-1", outcome, "", data); errs <- err }()
			}
			for range 2 {
				if err := <-errs; err != nil {
					t.Fatal(err)
				}
			}
			tx, err := f.st.Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			for at, want := range map[time.Time]int{end: tc.minutes, end.Add(-time.Minute): 0, *f.st.Now(): 0} {
				got, err := store.BuildUsage(ctx, tx, owner.ID, &at)
				if err != nil || got.UsedMinutes != want {
					t.Fatalf("usage at %s = %+v %v want %d", at, got, err, want)
				}
			}
		})
	}
}

// 배포가 빌드보다 먼저 끝나도 Liftoff 쪽 실패면 뒤늦게 끝난 빌드의 시간을 세지 않고, 사용자가 취소했으면 센다.
func TestBuildMinutesWhenBuildOutlivesDeployment(t *testing.T) {
	for _, tc := range []struct {
		name    string
		minutes int
	}{{"liftoff", 0}, {"canceled", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			admin, owner := f.people()
			app := f.userApp("one", owner)
			job := f.externalJob("build-1")
			if tc.name == "canceled" {
				f.takeDown(app, admin)
			} else if err := f.q.Finish(t.Context(), job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Code: deploy.Liftoff}); err != nil {
				t.Fatal(err)
			}
			if ids, err := f.q.InterruptedBuilds(t.Context()); err != nil || ids[job.DeploymentID] != "build-1" {
				t.Fatalf("builds to stop = %v, %v; want build-1", ids, err)
			}
			end := *f.st.Now()
			timing := &deploy.BuildTiming{StartedAt: end.Add(-61 * time.Second), FinishedAt: end}
			if err := f.q.CompleteBuild(t.Context(), job.DeploymentID, 0, timing); err != nil {
				t.Fatal(err)
			}
			if got := f.usedMinutes(owner); got != tc.minutes {
				t.Fatalf("used %d minutes, want %d", got, tc.minutes)
			}
		})
	}
}
