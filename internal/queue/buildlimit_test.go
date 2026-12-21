package queue_test

import (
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
		if err := f.q.RecordBuild(ctx, job.DeploymentID, "active"); err != nil {
			t.Fatal(err)
		}
		other := f.userApp("two", owner)
		if takeover {
			f.clock.Advance(queue.DefaultLease + time.Second)
			f.connectAgent()
			if ok, err := queue.New(f.st, "second").TakeOverExpired(ctx); !ok || err != nil {
				t.Fatal(ok, err)
			}
		} else {
			f.takeDown(app, admin)
		}
		if next := f.claim(); next != nil {
			t.Fatalf("external build still active: %+v", next)
		}
		if err := f.q.RecordBuild(ctx, job.DeploymentID, ""); err != nil {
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
