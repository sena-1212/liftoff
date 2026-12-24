package queue_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// recorder는 DB에 커밋된 신호를 모두 받는 연결이다.
type recorder struct {
	t    *testing.T
	f    *fixture
	conn *pgx.Conn
	n    int
}

func (f *fixture) record() *recorder {
	f.t.Helper()
	conn, err := pgx.ConnectConfig(f.t.Context(), f.st.Pool().Config().ConnConfig.Copy())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(f.t.Context(), `LISTEN liftoff`); err != nil {
		f.t.Fatal(err)
	}
	return &recorder{t: f.t, f: f, conn: conn}
}

// take는 지금까지 커밋된 신호를 돌려준다. 신호는 커밋한 순서로 오므로 표시 하나를 보내 그 앞까지 읽는다.
func (r *recorder) take() []string {
	r.t.Helper()
	r.n++
	mark := fmt.Sprintf("mark-%d", r.n)
	if _, err := r.f.st.Pool().Exec(r.t.Context(), `SELECT pg_notify('liftoff', $1)`, mark); err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	got := []string{}
	for {
		n, err := r.conn.WaitForNotification(ctx)
		if err != nil {
			r.t.Fatal(err)
		}
		if n.Payload == mark {
			slices.Sort(got)
			return slices.Compact(got)
		}
		got = append(got, n.Payload)
	}
}

func (r *recorder) want(what string, signals ...store.Signal) {
	r.t.Helper()
	want := make([]string, 0, len(signals))
	for _, s := range signals {
		want = append(want, string(s))
	}
	slices.Sort(want)
	if got := r.take(); !slices.Equal(got, want) {
		r.t.Errorf("%s sent %q, want %q", what, got, want)
	}
}

// 기준 11과 요구 1: 폴링은 바뀐 것이 있을 때만 알리고, 임대 갱신은 알리지 않는다.
func TestPollSignalsOnlyChanges(t *testing.T) {
	f := newTimedFixture(t)
	r := f.record()
	poll := func(instance string, c *queue.Capacity) {
		t.Helper()
		if _, err := f.q.Poll(t.Context(), f.machine(), instance, nil, c); err != nil {
			t.Fatal(err)
		}
	}
	full, builds, free := &queue.Capacity{}, &queue.Capacity{Commands: 1}, &queue.Capacity{Commands: 2, Builds: 1}
	poll("agent-1", free)
	r.take()
	for _, step := range []struct {
		name     string
		instance string
		capacity *queue.Capacity
		after    time.Duration
		signals  []store.Signal
	}{
		{"an unchanged poll", "agent-1", free, time.Second, nil},
		{"a poll without slots", "agent-1", full, 0, nil},
		{"another poll without slots", "agent-1", full, 0, nil},
		{"a new command slot", "agent-1", builds, 0, []store.Signal{store.SignalWork}},
		{"a new build slot", "agent-1", free, 0, []store.Signal{store.SignalWork}},
		{"a poll just inside the silence limit", "agent-1", free, f.q.CommandSilence - time.Second, nil},
		{"a poll after a disconnect", "agent-1", free, f.q.CommandSilence, []store.Signal{store.SignalWork}},
		{"a new instance", "agent-2", free, 0, []store.Signal{store.SignalWork}},
	} {
		f.clock.Advance(step.after)
		poll(step.instance, step.capacity)
		r.want(step.name, step.signals...)
	}
	f.push(f.app("blog"))
	job := f.claim()
	r.take()
	if err := f.q.Renew(t.Context(), *job); err != nil {
		t.Fatal(err)
	}
	r.want("a lease renewal")
}

// 기준 4·10과 요구 1: 명령은 그 명령과 머신을 기다리는 쪽만 깨우고, 빌드의 결과만 자리가 비었다고 함께 알린다.
func TestCommandSignals(t *testing.T) {
	f := newFixture(t)
	r := f.record()
	ctx := t.Context()
	f.push(f.app("blog"))
	job := f.claim()
	r.take()
	machine := store.SignalMachine(job.MachineID)
	for _, tc := range []struct {
		kind    queue.CommandKind
		outcome string
		extra   []store.Signal
	}{
		{queue.CommandBuild, queue.OutcomeOK, []store.Signal{store.SignalWork}},
		{queue.CommandStart, queue.OutcomeOK, nil},
		{queue.CommandSwitch, queue.OutcomeUnknown, nil},
	} {
		id := f.create(*job, tc.kind)[0]
		r.want("creating "+string(tc.kind), machine)
		if _, err := f.q.Poll(ctx, job.MachineID, "agent-1", nil, nil); err != nil {
			t.Fatal(err)
		}
		if ok, err := f.q.Grant(ctx, job.MachineID, id, "agent-1", "", nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
		r.take()
		if ok, err := f.q.FinishCommand(ctx, job.MachineID, id, "agent-1", tc.outcome, "", nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
		r.want("finishing "+string(tc.kind), append(tc.extra, store.SignalCommand(id))...)
	}
}

// 기준 4: 진행 중인 배포를 취소하면 할 일과 그 머신을 알린다. 외부 빌드가 있으면 멈추라고도 알린다.
func TestCancelSignals(t *testing.T) {
	for name, external := range map[string]bool{"agent build": false, "external build": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.q.SetExternalBuilds(external)
			ctx := t.Context()
			u, err := f.st.SignInUser(ctx, 1, "owner", "")
			if err != nil {
				t.Fatal(err)
			}
			a, err := f.st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "site", Branch: "main", Port: 80}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "a", 3)
			if err != nil {
				t.Fatal(err)
			}
			job := f.claim()
			want := []store.Signal{store.SignalWork, store.SignalMachine(job.MachineID)}
			if external {
				if err := errors.Join(f.q.ReserveBuild(ctx, *job, time.Hour), f.q.RecordBuild(ctx, *job, "build-1")); err != nil {
					t.Fatal(err)
				}
				want = append(want, store.SignalBuilds)
			}
			r := f.record()
			if err := f.q.TakeDown(ctx, a.ID, "test", u.ID, 0); err != nil {
				t.Fatal(err)
			}
			r.want("the takedown", want...)
		})
	}
}

// 요구 4: 끝난 것을 확인하지 못한 외부 빌드를 남기고 배포가 끝나거나, 취소된 뒤에 ID가 적히면 멈추라고 알린다.
func TestAbandonedExternalBuildSignals(t *testing.T) {
	f := newFixture(t)
	f.q.SetExternalBuilds(true)
	ctx := t.Context()
	running := func(name string) (store.App, queue.Job) {
		app := f.app(name)
		f.push(app)
		job := f.claim()
		if err := f.q.ReserveBuild(ctx, *job, time.Hour); err != nil {
			t.Fatal(err)
		}
		return app, *job
	}
	_, failed := running("failed")
	if err := f.q.RecordBuild(ctx, failed, "build-1"); err != nil {
		t.Fatal(err)
	}
	r := f.record()
	if err := f.q.Finish(ctx, failed, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := r.take(); !slices.Contains(got, string(store.SignalBuilds)) {
		t.Errorf("finishing with an open build sent %q, want builds", got)
	}

	_, late := running("late")
	if _, err := f.st.Pool().Exec(ctx, `UPDATE deployments SET status = 'canceled', finished_at = now() WHERE id = $1`, late.DeploymentID); err != nil {
		t.Fatal(err)
	}
	r.take()
	if err := f.q.RecordBuild(ctx, late, "build-2"); err != nil {
		t.Fatal(err)
	}
	r.want("a build id that arrived after the cancel", store.SignalBuilds)
}

// 기준 4: 다른 서버가 받은 결과를 1초 조회를 기다리지 않고 읽는다. 결과 모름도 같다.
func TestResultFromAnotherServerIsReadPromptly(t *testing.T) {
	for name, outcome := range map[string]string{"ok": queue.OutcomeOK, "unknown": queue.OutcomeUnknown} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.q.CommandPoll, f.q.CommandSilence, f.q.Lease = time.Minute, time.Minute, time.Minute
			ctx := t.Context()
			connected, unsubscribe := f.st.Subscribe("test")
			defer unsubscribe()
			listening, stop := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { defer close(done); f.st.Listen(listening, slog.New(slog.DiscardHandler)) }()
			defer func() { stop(); <-done }()
			<-connected

			f.push(f.app("blog"))
			job := f.claim()
			id := f.create(*job, queue.CommandSwitch)[0]
			other := queue.New(f.st, "server-2")
			if _, err := other.Poll(ctx, job.MachineID, "agent-1", nil, nil); err != nil {
				t.Fatal(err)
			}
			if ok, err := other.Grant(ctx, job.MachineID, id, "agent-1", "", nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			type answer struct {
				cmd queue.Command
				err error
			}
			read := make(chan answer, 1)
			go func() { cmd, err := f.q.WaitCommand(ctx, id); read <- answer{cmd, err} }()
			select {
			case got := <-read:
				t.Fatalf("returned before the result: %+v", got)
			case <-time.After(300 * time.Millisecond):
			}
			if ok, err := other.FinishCommand(ctx, job.MachineID, id, "agent-1", outcome, "", nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			select {
			case got := <-read:
				if got.cmd.Outcome != outcome || (outcome == queue.OutcomeUnknown) != errors.Is(got.err, queue.ErrAgentLost) {
					t.Fatalf("read %+v", got)
				}
			case <-time.After(5 * time.Second): // 예비 조회(CommandPoll)보다 훨씬 짧다
				t.Fatal("the result was not read before the next periodic read")
			}
		})
	}
}

// 기준 15: 에이전트가 19초 동안 폴링하지 않아도 일을 시작하고, 20초가 지나면 시작하지 않고 대기 사유를 적는다.
func TestAgentSilenceLimit(t *testing.T) {
	f := newTimedFixture(t)
	first, second := f.app("first"), f.app("second")
	f.push(first)
	f.clock.Advance(19 * time.Second)
	job, err := startWork(t.Context(), f.q)
	if err != nil || job == nil || job.AppID != first.ID {
		t.Fatalf("after 19s of silence: %+v, %v, want the deployment", job, err)
	}
	waiting := f.push(second)
	f.clock.Advance(time.Second)
	if job, err := startWork(t.Context(), f.q); err != nil || job != nil {
		t.Fatalf("after 20s of silence: %+v, %v, want nothing", job, err)
	}
	if err := f.q.UpdateWaitingReasons(t.Context()); err != nil {
		t.Fatal(err)
	}
	if d := f.deployment(second, waiting.ID); d.WaitingReason == nil || d.ReasonCode != deploy.WaitLiftoff {
		t.Fatalf("waiting deployment = %+v, want a reason", d)
	}
}

// 요구 2: 다음 예정 시각은 찾기를 시작한 뒤의 가장 이른 값이고, 이미 지난 값은 세지 않는다.
func TestNextDue(t *testing.T) {
	const most, in = time.Hour, 5 * time.Second
	for name, tc := range map[string]struct {
		set    string
		filter queue.ClaimFilter
		want   time.Duration
	}{
		"nothing":                     {`SELECT $1::bigint, $2::interval`, everything, most},
		"turn":                        {`UPDATE apps SET turn_holder = 'x', turn_expires_at = now() + $2 WHERE id = $1`, everything, in},
		"app retry":                   {`UPDATE apps SET retry_after = now() + $2 WHERE id = $1`, everything, in},
		"check":                       {`UPDATE apps SET next_check_at = now() + $2 WHERE id = $1`, everything, in},
		"check without a slot":        {`UPDATE apps SET next_check_at = now() + $2 WHERE id = $1`, queue.ClaimFilter{Work: true}, most},
		"restore":                     {`INSERT INTO deployments (app_id, commit_sha, kind, status, restore_after) VALUES ($1, 'x', 'restore', 'queued', now() + $2)`, everything, in},
		"deployment retry":            {`INSERT INTO deployments (app_id, commit_sha, kind, status, retry_at) VALUES ($1, 'x', 'redeploy', 'running', now() + $2)`, everything, in},
		"external build":              {`INSERT INTO deployments (app_id, commit_sha, kind, status, build_started_at, external_build_until) VALUES ($1, 'x', 'redeploy', 'canceled', now(), now() + $2)`, everything, in},
		"finished external build":     {`INSERT INTO deployments (app_id, commit_sha, kind, status, build_started_at, build_finished_at, external_build_until) VALUES ($1, 'x', 'redeploy', 'canceled', now(), now(), now() + $2)`, everything, most},
		"agent":                       {`UPDATE machines SET agent_seen_at = now() - interval '20 seconds' + $2 WHERE $1::bigint > 0`, everything, in},
		"passed during the search":    {`UPDATE apps SET retry_after = now() - interval '1 second' WHERE id = $1 AND $2::interval IS NOT NULL`, everything, 0},
		"passed before the search":    {`UPDATE apps SET retry_after = now() - interval '3 seconds' WHERE id = $1 AND $2::interval IS NOT NULL`, everything, most},
		"claimable but locked before": {`INSERT INTO deployments (app_id, commit_sha, kind, status) SELECT $1, 'x', 'redeploy', 'queued' WHERE $2::interval IS NOT NULL`, everything, 500 * time.Millisecond},
		"claimable without a slot":    {`INSERT INTO deployments (app_id, commit_sha, kind, status) SELECT $1, 'x', 'redeploy', 'queued' WHERE $2::interval IS NOT NULL`, queue.ClaimFilter{}, most},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			app := f.app("blog")
			if _, err := f.st.Pool().Exec(t.Context(), `UPDATE apps SET next_check_at = '2000-01-01'; UPDATE machines SET agent_seen_at = now() + interval '1 year'`); err != nil {
				t.Fatal(err)
			}
			if _, err := f.st.Pool().Exec(t.Context(), tc.set, app.ID, in); err != nil {
				t.Fatal(err)
			}
			got, err := f.q.NextDue(t.Context(), time.Now().Add(-2*time.Second), tc.filter, most)
			if err != nil {
				t.Fatal(err)
			}
			// 예정 시각을 적은 뒤 지난 만큼은 줄어 있다.
			if got > tc.want || got < tc.want-time.Second {
				t.Fatalf("next search in %s, want %s", got, tc.want)
			}
		})
	}
}

// 요구 1: 차례를 놓는 동안 접수된 배포도 알린다. 접수의 알림 때는 차례가 아직 있어 다른 서버가 잡지 못했다.
func TestReleaseSignalsWorkAcceptedMeanwhile(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	app := f.app("blog")
	f.push(app)
	job := f.claim()
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded}); err != nil {
		t.Fatal(err)
	}
	accepting, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer accepting.Rollback(context.Background())
	if _, err := accepting.Exec(ctx, `SELECT 1 FROM apps WHERE id = $1 FOR NO KEY UPDATE`, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := accepting.Exec(ctx, `INSERT INTO deployments (app_id, commit_sha, kind, status) VALUES ($1, 'next', 'auto', 'queued')`, app.ID); err != nil {
		t.Fatal(err)
	}
	r := f.record()
	released := make(chan error, 1)
	go func() {
		released <- f.q.ReleaseTurn(ctx, queue.Turn{AppID: app.ID, Generation: job.Generation}, time.Hour, 0, "")
	}()
	for waiting, end := false, time.Now().Add(10*time.Second); !waiting; time.Sleep(5 * time.Millisecond) {
		if err := f.st.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(end) {
			t.Fatal("the release did not wait for the app")
		}
	}
	if err := errors.Join(accepting.Commit(ctx), <-released); err != nil {
		t.Fatal(err)
	}
	r.want("the release", store.SignalWork)
}

// 요구 1: 잃은 빌드를 버리면 그 머신에 멈추라고 알린다. 더 다시 하지 않아도 빈 빌드 자리를 기다리던 배포를 깨운다.
func TestDiscardedBuildSignals(t *testing.T) {
	for name, retries := range map[string]int{"retried": 0, "given up": queue.MaxRetries} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.push(f.app("blog"))
			job := f.claim()
			f.create(*job, queue.CommandBuild)
			if _, err := f.st.Pool().Exec(t.Context(), `UPDATE deployments SET retries = $2 WHERE id = $1`, job.DeploymentID, retries); err != nil {
				t.Fatal(err)
			}
			r := f.record()
			if again, err := f.q.RetryBuild(t.Context(), *job, ""); err != nil || again != (retries == 0) {
				t.Fatal(again, err)
			}
			r.want("the discarded build", store.SignalWork, store.SignalMachine(job.MachineID))
		})
	}
}
