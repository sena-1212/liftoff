package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// everything은 배포 자리와 유지보수 자리가 모두 있는 서버의 필터다.
var everything = queue.ClaimFilter{Work: true, Maintenance: true}

var (
	workOnly        = queue.ClaimFilter{Work: true}
	maintenanceOnly = queue.ClaimFilter{Maintenance: true}
)

func (f *fixture) claimWith(filter queue.ClaimFilter) *queue.Turn {
	f.t.Helper()
	turn, err := f.q.ClaimTurn(context.Background(), filter)
	if err != nil {
		f.t.Fatal(err)
	}
	return turn
}

// kinds는 명령의 종류를 차례대로 늘어놓는다.
func kinds(cmds []queue.Command) []queue.CommandKind {
	out := make([]queue.CommandKind, len(cmds))
	for i, c := range cmds {
		out[i] = c.Kind
	}
	return out
}

// 요구 6: 빌드 자리가 없으면 오래된 빌드가 쌓여 있어도 그 뒤의 다른 명령을 넘기고, 빌드 자리만큼만 빌드를 넘긴다.
// 자리가 0이어도 실행 중 보고는 기록하고, 남은 자리를 알리지 않으면 지금처럼 16개까지 넘긴다.
func TestPollRespectsCapacity(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.push(blog)
	job := f.claim()
	machine := f.machine()
	var builds []string
	for i := 0; i < 17; i++ {
		id, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, map[string]int{"n": i})
		if err != nil {
			t.Fatal(err)
		}
		builds = append(builds, id)
	}
	observe, err := f.q.CreateCommand(ctx, *job, queue.CommandObserve, agent.ObservePayload{AppName: "blog"})
	if err != nil {
		t.Fatal(err)
	}

	got, err := f.q.Poll(ctx, machine, "agent-1", nil, &queue.Capacity{Commands: 4, Builds: 0})
	if err != nil || len(got) != 1 || got[0].ID != observe {
		t.Fatalf("poll without a build slot = %v (%v), want only the observe command", kinds(got), err)
	}
	got, err = f.q.Poll(ctx, machine, "agent-1", []string{observe}, &queue.Capacity{Commands: 4, Builds: 1})
	if err != nil || len(got) != 1 || got[0].ID != builds[0] {
		t.Fatalf("poll with one build slot = %v (%v), want the oldest build only", kinds(got), err)
	}
	if !f.query(`SELECT COALESCE(free_builds = 0 AND free_commands = 3, false) FROM machines WHERE id = $1`, machine) {
		t.Fatal("the delivered build did not use one build slot and one command slot")
	}

	// 자리가 없어도 보고는 기록하고 아무것도 넘기지 않는다.
	if _, err := f.st.Pool().Exec(ctx, `UPDATE commands SET reported_at = now() - interval '1 hour' WHERE id = ANY($1::uuid[])`,
		[]string{observe, builds[0]}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Pool().Exec(ctx, `UPDATE machines SET agent_seen_at = now() - interval '1 hour' WHERE id = $1`, machine); err != nil {
		t.Fatal(err)
	}
	got, err = f.q.Poll(ctx, machine, "agent-1", []string{observe, builds[0]}, &queue.Capacity{})
	if err != nil || len(got) != 0 {
		t.Fatalf("poll without any slot = %v (%v), want nothing", kinds(got), err)
	}
	var stale int
	if err := f.st.Pool().QueryRow(ctx, `
		SELECT count(*) FROM commands WHERE id = ANY($1::uuid[]) AND reported_at < now() - interval '1 minute'`,
		[]string{observe, builds[0]}).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	var seen bool
	if err := f.st.Pool().QueryRow(ctx, `SELECT agent_seen_at > now() - interval '1 minute' FROM machines WHERE id = $1`,
		machine).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if stale != 0 || !seen {
		t.Fatalf("after a poll without slots: %d commands not reported, agent seen = %t", stale, seen)
	}

	// 남은 자리를 알리지 않는 옛 에이전트에는 오래된 순으로 16개를 넘긴다.
	if _, err := f.q.CreateCommand(ctx, *job, queue.CommandObserve, agent.ObservePayload{AppName: "blog"}); err != nil {
		t.Fatal(err)
	}
	got, err = f.q.Poll(ctx, machine, "agent-1", nil, nil)
	if err != nil || len(got) != queue.MaxPollCommands {
		t.Fatalf("poll without capacity delivered %d (%v), want %d", len(got), err, queue.MaxPollCommands)
	}
	for i, c := range got {
		if c.ID != builds[i+1] {
			t.Fatalf("poll without capacity delivered %v, want the 16 remaining builds in order", kinds(got))
		}
	}
}

// 요구 7: 배포 자리가 없으면 대기 중인 기록을 까닭으로 차례를 잡지 않고, 점검 기한도 된 앱은 점검으로 잡는다.
// 유지보수 자리가 없으면 확정할 것이 남은 앱은 대기 중인 기록이 있어도 잡지 않는다.
func TestClaimTurnFilter(t *testing.T) {
	ctx := context.Background()

	t.Run("queued only", func(t *testing.T) {
		f := newFixture(t)
		f.push(f.app("blog"))
		if turn := f.claimWith(queue.ClaimFilter{}); turn != nil {
			t.Fatalf("claimed %+v without any slot", turn)
		}
		if turn := f.claimWith(maintenanceOnly); turn != nil {
			t.Fatalf("claimed %+v for a queued deployment without a deployment slot", turn)
		}
		turn := f.claimWith(workOnly)
		if turn == nil || turn.Purpose != queue.PurposeWork {
			t.Fatalf("turn = %+v, want work", turn)
		}
	})

	t.Run("queued and check due", func(t *testing.T) {
		f := newFixture(t)
		blog := f.app("blog")
		f.serve(blog)
		f.push(blog)
		turn := f.claimWith(maintenanceOnly)
		if turn == nil || turn.Purpose != queue.PurposeCheck {
			t.Fatalf("turn = %+v, want check", turn)
		}
		// 배포 자리가 없어 시작하지 않고 점검 기한만 미뤄 놓으면 곧바로 다시 잡지 않는다(정리할 때가 됐어도).
		if !turn.PruneDue {
			t.Fatalf("turn = %+v, want the prune due as well", turn)
		}
		f.releaseTurn(*turn, time.Hour)
		if again := f.claimWith(maintenanceOnly); again != nil {
			t.Fatalf("claimed %+v again right after the check was put off", again)
		}
		// 배포 자리가 있는 서버는 work로 잡는다.
		if turn := f.claimWith(everything); turn == nil || turn.Purpose != queue.PurposeWork {
			t.Fatalf("turn = %+v, want work", turn)
		}
	})

	t.Run("unsettled", func(t *testing.T) {
		f := newFixture(t)
		blog := f.app("blog")
		f.push(blog)
		job := f.claim()
		if err := f.q.MarkVerifying(ctx, *job, "unknown"); err != nil {
			t.Fatal(err)
		}
		f.enqueue(blog)
		if turn := f.claimWith(workOnly); turn != nil {
			t.Fatalf("claimed %+v for an unsettled app without a maintenance slot", turn)
		}
		if turn := f.claimWith(maintenanceOnly); turn == nil || turn.Purpose != queue.PurposeSettle {
			t.Fatalf("turn = %+v, want settle", turn)
		}
	})
}

// 요구 11: 끝난 기록이 있는 앱은 컨테이너를 만들기 전에 첫 배포가 실패했어도 정리 차례를 얻는다.
// 끝난 기록이 없는 앱은 고르지 않고, 정리한 뒤로 끝난 기록이 없으면 정리 주기 전에는 다시 고르지 않는다.
func TestPruneDue(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.app("empty")
	f.push(f.app("waiting")) // 대기 중인 기록만 있다
	blog := f.app("blog")
	f.push(blog)
	turn := f.claimWith(workOnly)
	if turn == nil || turn.AppName != "blog" && turn.AppName != "waiting" {
		t.Fatalf("turn = %+v", turn)
	}
	for turn.AppName != "blog" {
		f.releaseTurn(*turn, -1)
		if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET retry_after = now() + interval '1 hour' WHERE name = 'waiting'`); err != nil {
			t.Fatal(err)
		}
		turn = f.claimWith(workOnly)
	}
	job, err := f.q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("StartNext = %+v, %v", job, err)
	}
	if err := f.q.StageCompleted(ctx, *job, deploy.StageBuild, deploy.Result{Image: "sha256:built"}); err != nil {
		t.Fatal(err)
	}
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageStart, Reason: "no", Image: "sha256:built"}); err != nil {
		t.Fatal(err)
	}
	f.releaseTurn(*turn, 0)
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET retry_after = NULL WHERE name = 'waiting'`); err != nil {
		t.Fatal(err)
	}

	check := f.claimWith(maintenanceOnly)
	if check == nil || check.AppName != "blog" || check.Purpose != queue.PurposeCheck || !check.PruneDue {
		t.Fatalf("turn = %+v, want a prune of blog", check)
	}
	keep, _, err := f.q.PrunePlan(ctx, *check, 5)
	if err != nil || len(keep) != 0 {
		t.Fatalf("PrunePlan = %v, %v; want nothing kept", keep, err)
	}
	if err := f.q.MarkPruned(ctx, *check); err != nil {
		t.Fatal(err)
	}
	f.releaseTurn(*check, 0)
	if again := f.claimWith(maintenanceOnly); again != nil {
		t.Fatalf("claimed %+v though nothing has finished since the last prune", again)
	}
	// 정리 주기가 지나면 다시 정리한다.
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET pruned_at = now() - interval '2 hours' WHERE id = $1`, blog.ID); err != nil {
		t.Fatal(err)
	}
	if again := f.claimWith(maintenanceOnly); again == nil || again.AppName != "blog" || !again.PruneDue {
		t.Fatalf("turn = %+v, want a prune of blog after the interval", again)
	}
}

// retired는 앱의 롤백할 수 없는 이미지다.
func (f *fixture) retired(app store.App) []string {
	f.t.Helper()
	var images []string
	if err := f.st.Pool().QueryRow(context.Background(), `
		SELECT COALESCE(array_agg(image ORDER BY image), '{}') FROM retired_images WHERE app_id = $1`, app.ID).Scan(&images); err != nil {
		f.t.Fatal(err)
	}
	return images
}

func sorted(images ...string) []string {
	slices.Sort(images)
	return images
}

// pruneTurn은 앱의 점검 차례를 잡는다.
func (f *fixture) pruneTurn(app store.App) queue.Turn {
	f.t.Helper()
	turn := f.claimWith(maintenanceOnly)
	if turn == nil || turn.AppID != app.ID {
		f.t.Fatalf("turn = %+v, want a check of %s", turn, app.Name)
	}
	return *turn
}

// 요구 10·11: 서비스 중인 이미지, 그 전의 서로 다른 이미지 최근 5개(같은 이미지로 되돌린 이력은 한 번), 대기 중인 롤백의 이미지를
// 남기고, 서비스한 적이 있는 나머지는 롤백할 수 없게 적는다. 보관 개수를 늘려도 적은 이미지는 되돌아오지 않는다.
func TestPrunePlanKeepsServingRecentAndPending(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	var served []store.Deployment
	for i := 0; i < 8; i++ {
		served = append(served, f.serve(blog))
	}
	// 3번째 이미지로 되돌렸다가 새 배포를 했다. 3번째 이미지는 가장 최근에 서비스한 이전 이미지다.
	if _, err := f.q.RequestRollback(ctx, blog.ID, served[2].ID); err != nil {
		t.Fatal(err)
	}
	rollback := f.claim()
	f.finish(*rollback, deploy.Succeeded)
	if _, err := f.q.ResumeAutoDeploy(ctx, blog.ID, false); err != nil {
		t.Fatal(err)
	}
	latest := f.serve(blog)
	// 2번째 이미지로 되돌리는 롤백이 대기 중이다.
	if _, err := f.q.RequestRollback(ctx, blog.ID, served[1].ID); err != nil {
		t.Fatal(err)
	}

	turn := f.pruneTurn(blog)
	keep, retired, err := f.q.PrunePlan(ctx, turn, 5)
	if err != nil {
		t.Fatal(err)
	}
	want := sorted(image(latest.ID), image(served[2].ID), image(served[7].ID), image(served[6].ID), image(served[5].ID),
		image(served[4].ID), image(served[1].ID))
	if !slices.Equal(keep, want) {
		t.Fatalf("keep = %v, want %v", keep, want)
	}
	wantRetired := sorted(image(served[0].ID), image(served[3].ID))
	if got := f.retired(blog); !slices.Equal(got, wantRetired) || !slices.Equal(retired, wantRetired) {
		t.Fatalf("retired = %v, returned %v, want %v", got, retired, wantRetired)
	}

	// 보관 개수를 늘려도 이미 적은 이미지는 남길 것이 되지 않는다.
	keep, retired, err = f.q.PrunePlan(ctx, turn, 10)
	if err != nil || !slices.Equal(keep, want) {
		t.Fatalf("keep with a larger retain = %v, %v; want %v", keep, err, want)
	}
	if got := f.retired(blog); !slices.Equal(got, wantRetired) || !slices.Equal(retired, wantRetired) {
		t.Fatalf("retired with a larger retain = %v, returned %v, want %v", got, retired, wantRetired)
	}

	// 적혀 있어도 서비스 중이거나 대기 중인 기록의 이미지는 정리 대상으로 돌려주지 않는다.
	if _, err := f.st.Pool().Exec(ctx, `INSERT INTO retired_images (app_id, image) VALUES ($1, $2), ($1, $3)`,
		blog.ID, image(latest.ID), image(served[1].ID)); err != nil {
		t.Fatal(err)
	}
	keep, retired, err = f.q.PrunePlan(ctx, turn, 5)
	if err != nil || !slices.Equal(keep, want) || !slices.Equal(retired, wantRetired) {
		t.Fatalf("plan with kept images marked retired = %v, %v, %v; want %v, %v", keep, retired, err, want, wantRetired)
	}
}

// 요구 13: 롤백할 수 없는 이미지로의 롤백은 image_not_retained로 거절하고 아무것도 바꾸지 않는다.
func TestRollbackToRetiredImageRejected(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	first := f.serve(blog)
	second := f.serve(blog)
	f.serve(blog)
	turn := f.pruneTurn(blog)
	if _, _, err := f.q.PrunePlan(ctx, turn, 1); err != nil {
		t.Fatal(err)
	}
	f.releaseTurn(turn, time.Hour)
	f.push(blog)
	before := f.snapshot(blog)
	if _, err := f.q.RequestRollback(ctx, blog.ID, first.ID); !errors.Is(err, queue.ErrImageNotRetained) {
		t.Fatalf("rollback to a retired image: %v, want ErrImageNotRetained", err)
	}
	if after := f.snapshot(blog); after != before {
		t.Fatalf("a rejected rollback changed the app:\nbefore %s\nafter  %s", before, after)
	}
	if _, err := f.q.RequestRollback(ctx, blog.ID, second.ID); err != nil {
		t.Fatalf("rollback to a kept image: %v", err)
	}
}

func TestServingImageAgainAllowsRollback(t *testing.T) {
	for _, mode := range []string{"finish", "verify"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			blog := f.app("blog")
			first := f.serve(blog)
			f.serve(blog)
			turn := f.pruneTurn(blog)
			if _, _, err := f.q.PrunePlan(ctx, turn, 0); err != nil {
				t.Fatal(err)
			}
			f.releaseTurn(turn, time.Hour)
			if _, err := f.q.RequestRollback(ctx, blog.ID, first.ID); !errors.Is(err, queue.ErrImageNotRetained) {
				t.Fatalf("initial rollback error = %v, want ErrImageNotRetained", err)
			}

			f.push(blog)
			job := f.claim()
			if job == nil {
				t.Fatal("no redeployment claimed")
			}
			res := deploy.Result{Outcome: deploy.Succeeded, Image: image(first.ID), Containers: job.Containers}
			if mode == "finish" {
				if err := f.q.Finish(ctx, *job, res); err != nil {
					t.Fatal(err)
				}
				if err := f.q.Release(ctx, *job); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := f.q.StageCompleted(ctx, *job, deploy.StageStart, res); err != nil {
					t.Fatal(err)
				}
				if err := f.q.MarkVerifying(ctx, *job, "switch answer lost"); err != nil {
					t.Fatal(err)
				}
				settle := f.claimWith(maintenanceOnly)
				if settle == nil || settle.Purpose != queue.PurposeSettle {
					t.Fatalf("turn = %+v, want settle", settle)
				}
				if err := f.q.FinishVerifying(ctx, *settle, job.DeploymentID, res, 0); err != nil {
					t.Fatal(err)
				}
				f.releaseTurn(*settle, time.Hour)
			}
			f.serve(blog)
			if _, err := f.q.RequestRollback(ctx, blog.ID, first.ID); err != nil {
				t.Fatalf("rollback after serving the image again: %v", err)
			}
		})
	}
}

// lockApp은 다른 연결에서 앱 행을 잠근 트랜잭션을 열고 그 연결의 pid를 돌려준다. release를 부르면 잠금을 푼다.
func (f *fixture) lockApp(app store.App) (pid int, release func()) {
	f.t.Helper()
	ctx := context.Background()
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM apps WHERE id = $1 FOR NO KEY UPDATE`, app.ID); err != nil {
		f.t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { tx.Rollback(ctx) })
	return pid, func() {
		if err := tx.Commit(ctx); err != nil {
			f.t.Fatal(err)
		}
	}
}

// waitBlocked는 holder가 쥔 잠금 뒤에 n개의 연결이 줄 서 기다릴 때까지 기다린다. 앞서 기다리는 연결 뒤에 선 연결도 센다.
// 같은 DB를 다른 패키지의 시험도 쓰므로 잠금을 쥔 연결의 pid로 거른다.
func (f *fixture) waitBlocked(holder, n int) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var blocked int
		if err := f.st.Pool().QueryRow(context.Background(), `
			WITH first AS (
				SELECT pid FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid)))
			SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND pg_blocking_pids(pid) && (ARRAY(SELECT pid FROM first) || $1::int)`,
			holder).Scan(&blocked); err != nil {
			f.t.Fatal(err)
		}
		if blocked >= n {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%d connections wait behind the lock, want %d", blocked, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 요구 11·13: 롤백 접수와 정리할 이미지 지정은 앱 행 잠금으로 직렬화된다. 잠금을 쥔 연결 뒤에 두 요청을 차례로
// 줄 세워 순서를 고정한다. 롤백이 먼저면 그 이미지는 남기고, 지정이 먼저면 그 이미지로의 롤백은 거절되고 아무것도 바뀌지 않는다.
func TestRollbackAndPrunePlanAreSerialized(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*fixture, store.App, store.Deployment, queue.Turn) {
		f := newFixture(t)
		blog := f.app("blog")
		var served []store.Deployment
		for i := 0; i < 7; i++ {
			served = append(served, f.serve(blog))
		}
		// 보관 5개면 첫 이미지는 정리 대상이다.
		return f, blog, served[0], f.pruneTurn(blog)
	}
	type rollbackResult struct {
		id  int64
		err error
	}
	type planResult struct {
		keep []string
		err  error
	}

	t.Run("rollback first", func(t *testing.T) {
		f, blog, oldest, turn := setup(t)
		holder, release := f.lockApp(blog)
		rolled := make(chan rollbackResult, 1)
		go func() {
			id, err := f.q.RequestRollback(ctx, blog.ID, oldest.ID)
			rolled <- rollbackResult{id, err}
		}()
		f.waitBlocked(holder, 1)
		planned := make(chan planResult, 1)
		go func() {
			keep, _, err := f.q.PrunePlan(ctx, turn, 5)
			planned <- planResult{keep, err}
		}()
		f.waitBlocked(holder, 2)
		release()
		r, p := <-rolled, <-planned
		if r.err != nil {
			t.Fatalf("rollback: %v", r.err)
		}
		if p.err != nil || !slices.Contains(p.keep, image(oldest.ID)) {
			t.Fatalf("keep = %v, %v; want the image of the accepted rollback kept", p.keep, p.err)
		}
		if got := f.retired(blog); len(got) != 0 {
			t.Fatalf("retired = %v, want none", got)
		}
	})

	t.Run("prune plan first", func(t *testing.T) {
		f, blog, oldest, turn := setup(t)
		before := f.snapshot(blog)
		holder, release := f.lockApp(blog)
		planned := make(chan planResult, 1)
		go func() {
			keep, _, err := f.q.PrunePlan(ctx, turn, 5)
			planned <- planResult{keep, err}
		}()
		f.waitBlocked(holder, 1)
		rolled := make(chan rollbackResult, 1)
		go func() {
			id, err := f.q.RequestRollback(ctx, blog.ID, oldest.ID)
			rolled <- rollbackResult{id, err}
		}()
		f.waitBlocked(holder, 2)
		release()
		p, r := <-planned, <-rolled
		if p.err != nil || slices.Contains(p.keep, image(oldest.ID)) {
			t.Fatalf("keep = %v, %v; want the oldest image left out", p.keep, p.err)
		}
		if !errors.Is(r.err, queue.ErrImageNotRetained) {
			t.Fatalf("rollback: %v, want ErrImageNotRetained", r.err)
		}
		if after := f.snapshot(blog); after != before {
			t.Fatalf("a rejected rollback changed the app:\nbefore %s\nafter  %s", before, after)
		}
	})
}

// 요구 12·16: 작업 차례를 잃은 서버의 이미지 정리 명령은 허락받지 못하고, 그 서버는 정리를 정하거나 적을 수 없다.
func TestPruneCommandOfLostTurnIsRefused(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	turn := f.pruneTurn(blog)
	id, err := f.q.CreateCommand(ctx, turn.Job(), queue.CommandPrune, agent.PrunePayload{AppID: blog.ID, AppName: blog.Name, Keep: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatalf("poll = %v, %v", kinds(got), err)
	}
	// 임대가 만료돼 다른 서버가 넘겨받았다.
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET turn_expires_at = now() - interval '1 second' WHERE id = $1`, blog.ID); err != nil {
		t.Fatal(err)
	}
	if took, err := queue.New(f.st.Pool(), "server-2").TakeOverExpired(ctx); err != nil || !took {
		t.Fatalf("TakeOverExpired = %v, %v", took, err)
	}
	if granted, err := f.q.Grant(ctx, f.machine(), id, "agent-1", "", nil); err != nil || granted {
		t.Fatalf("grant of the prune command after the turn was lost = %v, %v; want refused", granted, err)
	}
	if _, _, err := f.q.PrunePlan(ctx, turn, 5); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("PrunePlan after the turn was lost: %v, want ErrLost", err)
	}
	if err := f.q.MarkPruned(ctx, turn); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("MarkPruned after the turn was lost: %v, want ErrLost", err)
	}
}

// failedAfterBuild는 첫 배포가 빌드한 뒤 컨테이너를 만들기 전에 실패한 앱을 만든다. 점검할 것은 없고 정리할 이미지만 있다.
func (f *fixture) failedAfterBuild(app store.App) {
	f.t.Helper()
	ctx := context.Background()
	f.push(app)
	job := f.claim()
	if job == nil || job.AppID != app.ID {
		f.t.Fatalf("claim = %+v, want a deployment of %s", job, app.Name)
	}
	if err := f.q.StageCompleted(ctx, *job, deploy.StageBuild, deploy.Result{Image: "sha256:built-" + app.Name}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageStart, Reason: "no", Image: "sha256:built-" + app.Name}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.q.Release(ctx, *job); err != nil {
		f.t.Fatal(err)
	}
}

// 요구 11: 점검과 정리는 같은 유지보수 후보로 보고 기한이 오래 지난 앱부터 고른다. 점검 기한이 지난 앱이 계속 있어도
// 오래 밀린 정리 앱이 결국 차례를 얻는다.
func TestMaintenanceTakesTheMostOverdueFirst(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	pruneOnly := f.app("prune-only")
	f.failedAfterBuild(pruneOnly)
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET next_check_at = now() - interval '10 minutes' WHERE id = $1`, pruneOnly.ID); err != nil {
		t.Fatal(err)
	}
	f.serve(f.app("shop"))
	f.serve(f.app("news"))
	// 점검한 앱은 바로 다시 점검 기한이 되게 놓아, 점검할 앱이 늘 있게 한다.
	var order []string
	for i := 0; i < 5; i++ {
		turn := f.claimWith(maintenanceOnly)
		if turn == nil {
			t.Fatalf("nothing claimed after %v", order)
		}
		order = append(order, turn.AppName)
		if turn.AppID == pruneOnly.ID {
			if !turn.PruneDue {
				t.Fatalf("turn = %+v, want the prune due", turn)
			}
			return
		}
		f.releaseTurn(*turn, 0)
	}
	t.Fatalf("turns were claimed as %v; the app that only needs a prune was never chosen", order)
}

// 요구 12·16: 작업 차례를 놓은 뒤나 임대가 만료되고 아직 아무도 넘겨받지 않은 동안에는, 세대가 같아도
// 그 차례가 보낸 명령을 허락하지 않는다.
func TestGrantNeedsTheTurnHeld(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		lose func(f *fixture, turn queue.Turn)
	}{
		{"released", func(f *fixture, turn queue.Turn) { f.releaseTurn(turn, time.Hour) }},
		{"lease expired", func(f *fixture, turn queue.Turn) {
			if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET turn_expires_at = now() - interval '1 second' WHERE id = $1`, turn.AppID); err != nil {
				f.t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			blog := f.app("blog")
			f.serve(blog)
			turn := f.pruneTurn(blog)
			id, err := f.q.CreateCommand(ctx, turn.Job(), queue.CommandSweep, agent.SweepPayload{AppID: blog.ID, AppName: blog.Name})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil || len(got) != 1 {
				t.Fatalf("poll = %v, %v", kinds(got), err)
			}
			c.lose(f, turn)
			var generation int64
			if err := f.st.Pool().QueryRow(ctx, `SELECT generation FROM apps WHERE id = $1`, blog.ID).Scan(&generation); err != nil || generation != turn.Generation {
				t.Fatalf("generation = %d, %v; want it unchanged (%d)", generation, err, turn.Generation)
			}
			if granted, err := f.q.Grant(ctx, f.machine(), id, "agent-1", "", nil); err != nil || granted {
				t.Fatalf("grant = %v, %v; want refused", granted, err)
			}
			if cmd, err := f.q.WaitCommand(ctx, id); err != nil || cmd.Status != queue.CommandVoid {
				t.Fatalf("command = %+v, %v; want void", cmd, err)
			}
		})
	}
}

// 확정·점검·정리의 명령을 에이전트가 기한 안에 가져가지 않으면 무효로 하고 ErrNotDelivered를 돌려준다.
// 이미 가져간 명령에는 이 기한을 쓰지 않는다.
func TestWaitCommandWithinVoidsUndelivered(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	turn := f.pruneTurn(blog)
	pending, err := f.q.CreateCommand(ctx, turn.Job(), queue.CommandObserve, agent.ObservePayload{AppName: blog.Name})
	if err != nil {
		t.Fatal(err)
	}
	// 에이전트는 연결돼 있지만 자리가 없어 가져가지 않는다.
	if got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{}); err != nil || len(got) != 0 {
		t.Fatalf("poll without slots = %v, %v", kinds(got), err)
	}
	start := time.Now()
	cmd, err := f.q.WaitCommandWithin(ctx, pending, 300*time.Millisecond)
	if !errors.Is(err, queue.ErrNotDelivered) || cmd.Status != queue.CommandVoid {
		t.Fatalf("WaitCommandWithin = %+v, %v; want a void command and ErrNotDelivered", cmd, err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("took %v to give up", elapsed)
	}
	if got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil || len(got) != 0 {
		t.Fatalf("the voided command was delivered: %v, %v", kinds(got), err)
	}

	delivered, err := f.q.CreateCommand(ctx, turn.Job(), queue.CommandObserve, agent.ObservePayload{AppName: blog.Name})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil || len(got) != 1 {
		t.Fatalf("poll = %v, %v", kinds(got), err)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := f.q.WaitCommandWithin(short, delivered, 300*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitCommandWithin for a delivered command = %v, want it to keep waiting", err)
	}
}

// 요구 12·16: 다른 연결이 앱 행을 바꾸지 않고 잠근 동안 Grant가 기다렸고 그 사이 임대가 만료됐으면, 잠금이 풀린 뒤의
// 시각으로 보아 허락하지 않는다.
func TestGrantSeesLeaseExpiredWhileWaitingForTheLock(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.serve(blog)
	turn := f.pruneTurn(blog)
	id, err := f.q.CreateCommand(ctx, turn.Job(), queue.CommandSweep, agent.SweepPayload{AppID: blog.ID, AppName: blog.Name})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil || len(got) != 1 {
		t.Fatalf("poll = %v, %v", kinds(got), err)
	}
	// 잠그기 전에 임대가 곧 끝나게 해 두고, 잠근 쪽은 행을 바꾸지 않는다.
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET turn_expires_at = clock_timestamp() + interval '300 milliseconds' WHERE id = $1`, blog.ID); err != nil {
		t.Fatal(err)
	}
	holder, release := f.lockApp(blog)
	granted := make(chan error, 1)
	var ok bool
	go func() {
		var err error
		ok, err = f.q.Grant(ctx, f.machine(), id, "agent-1", "", nil)
		granted <- err
	}()
	f.waitBlocked(holder, 1)
	for !f.query(`SELECT clock_timestamp() > turn_expires_at FROM apps WHERE id = $1`, blog.ID) {
		time.Sleep(10 * time.Millisecond)
	}
	release()
	if err := <-granted; err != nil || ok {
		t.Fatalf("grant = %v, %v; want refused for a lease that expired while waiting for the lock", ok, err)
	}
}

func (f *fixture) query(sql string, args ...any) bool {
	f.t.Helper()
	var v bool
	if err := f.st.Pool().QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

// 에이전트가 마지막 폴링에서 남은 자리가 없다고 알린 머신의 앱은 점검·배포 후보가 아니고, 다른 머신의 앱은 후보다.
// 그 머신에 자리가 생기면 다시 후보가 된다. 넘긴 명령 수만큼 남은 자리를 줄여 적는다.
func TestClaimTurnSkipsMachinesWithoutFreeSlots(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.st.IssueMachineToken(ctx, "edge"); err != nil {
		t.Fatal(err)
	}
	var edge int64
	if err := f.st.Pool().QueryRow(ctx, `SELECT id FROM machines WHERE name = 'edge'`).Scan(&edge); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, edge, "edge-agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	blog := f.app("blog")
	f.serve(blog)
	shop := f.app("shop")
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET machine_id = $2 WHERE id = $1`, shop.ID, edge); err != nil {
		t.Fatal(err)
	}
	f.serve(shop)
	f.push(blog) // blog는 점검 기한도 됐고 대기 중인 배포도 있다

	free := func() *int {
		var n *int
		if err := f.st.Pool().QueryRow(ctx, `SELECT free_commands FROM machines WHERE id = $1`, f.machine()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{}); err != nil {
		t.Fatal(err)
	}
	if n := free(); n == nil || *n != 0 {
		t.Fatalf("free_commands = %v, want 0", n)
	}
	turn := f.claimWith(everything)
	if turn == nil || turn.AppID != shop.ID {
		t.Fatalf("turn = %+v, want shop on the machine with free slots", turn)
	}
	f.releaseTurn(*turn, time.Hour)
	if turn := f.claimWith(everything); turn != nil {
		t.Fatalf("claimed %+v on a machine without free slots", turn)
	}

	// 자리가 생기면 다시 후보다. 대기 중인 명령 하나를 넘기면 그만큼 줄여 적는다.
	var generation int64
	if err := f.st.Pool().QueryRow(ctx, `SELECT generation FROM apps WHERE id = $1`, blog.ID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.CreateCommand(ctx, queue.Job{AppID: blog.ID, MachineID: f.machine(), Generation: generation, AppName: "blog"},
		queue.CommandObserve, agent.ObservePayload{AppName: "blog"}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: 3, Builds: 1}); err != nil || len(got) != 1 {
		t.Fatalf("poll = %v, %v", kinds(got), err)
	}
	if n := free(); n == nil || *n != 2 {
		t.Fatalf("free_commands = %v, want 2", n)
	}
	turn = f.claimWith(everything)
	if turn == nil || turn.AppID != blog.ID || turn.Purpose != queue.PurposeWork {
		t.Fatalf("turn = %+v, want work for blog once its machine has free slots", turn)
	}
	// 한 번에 넘기는 수(MaxPollCommands)보다 많이 알리면 넘긴 뒤 실제 남은 자리를 적는다.
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: 2 * queue.MaxPollCommands}); err != nil {
		t.Fatal(err)
	}
	if n := free(); n == nil || *n != 2*queue.MaxPollCommands {
		t.Fatalf("free_commands = %v, want %d", n, 2*queue.MaxPollCommands)
	}
	// integer 열의 범위를 넘는 값을 알려도 Poll은 실패하지 않는다.
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: math.MaxInt32 + 10, Builds: math.MaxInt32 + 10}); err != nil {
		t.Fatal(err)
	}
	if n := free(); n == nil || *n != math.MaxInt32 {
		t.Fatalf("free_commands = %v, want %d", n, math.MaxInt32)
	}
	if !f.query(`SELECT COALESCE(free_builds = $2, false) FROM machines WHERE id = $1`, f.machine(), math.MaxInt32) {
		t.Fatal("free_builds was not clamped to MaxInt32")
	}
	// 남은 자리를 알리지 않는 옛 에이전트면 모른다(NULL).
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := free(); n != nil {
		t.Fatalf("free_commands = %v after a poll without capacity, want NULL", *n)
	}
	if !f.query(`SELECT free_builds IS NULL FROM machines WHERE id = $1`, f.machine()) {
		t.Fatal("free_builds must be NULL after a poll without capacity")
	}
}

func TestClaimTurnSkipsBuildWorkOnBusyMachine(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.st.IssueMachineToken(ctx, "edge"); err != nil {
		t.Fatal(err)
	}
	var edge int64
	if err := f.st.Pool().QueryRow(ctx, `SELECT id FROM machines WHERE name = 'edge'`).Scan(&edge); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, edge, "edge-agent", nil, &queue.Capacity{Commands: 4, Builds: 1}); err != nil {
		t.Fatal(err)
	}
	blog, shop := f.app("blog"), f.app("shop")
	first := f.serve(blog)
	f.serve(blog)
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET machine_id = $2 WHERE id = $1`, shop.ID, edge); err != nil {
		t.Fatal(err)
	}
	f.push(blog)
	f.push(shop)
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: 4}); err != nil {
		t.Fatal(err)
	}
	turn := f.claimWith(everything)
	if turn == nil || turn.AppID != shop.ID || turn.Purpose != queue.PurposeWork {
		t.Fatalf("turn = %+v, want work for shop on the machine with a free build slot", turn)
	}
	check := f.claimWith(everything)
	if check == nil || check.AppID != blog.ID || check.Purpose != queue.PurposeCheck {
		t.Fatalf("turn = %+v, want maintenance for blog", check)
	}
	if job, err := f.q.StartNext(ctx, *check); err != nil || job != nil {
		t.Fatalf("StartNext without a build slot = %+v, %v; want nil", job, err)
	}
	f.releaseTurn(*check, time.Hour)
	if turn := f.claimWith(workOnly); turn != nil {
		t.Fatalf("claimed %+v without a free build slot", turn)
	}

	rollbackID, err := f.q.RequestRollback(ctx, blog.ID, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	rollback := f.claimWith(workOnly)
	if rollback == nil || rollback.AppID != blog.ID {
		t.Fatalf("turn = %+v, want rollback on the machine without a build slot", rollback)
	}
	job, err := f.q.StartNext(ctx, *rollback)
	if err != nil || job == nil || job.DeploymentID != rollbackID || job.Image != image(first.ID) {
		t.Fatalf("StartNext rollback = %+v, %v; want rollback using the old image", job, err)
	}
	f.finish(*job, deploy.Succeeded)
	if _, err := f.q.ResumeAutoDeploy(ctx, blog.ID, false); err != nil {
		t.Fatal(err)
	}
	f.push(blog)
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: 4, Builds: 1}); err != nil {
		t.Fatal(err)
	}
	if turn := f.claimWith(workOnly); turn == nil || turn.AppID != blog.ID {
		t.Fatalf("turn = %+v, want work for blog once a build slot opens", turn)
	}
}

// StartNext는 시작할 때마다 빌드 자리 하나를 예약하고, 예약하지 못하면 시작하지 않는다. 준비 확인은 통과했는데 그 사이
// 다른 서버가 마지막 자리를 가져간 경우는 예약 UPDATE의 `free_builds > 0` 조건이 막는다. 그 순서를 운에 맡기지 않으려고
// 다른 트랜잭션이 자리를 가져가고 커밋하지 않은 채 두어, StartNext가 그 행 잠금을 기다리는 것을 본 뒤에 커밋한다.
func TestStartNextDoesNotStartWhenTheLastBuildSlotIsTakenFirst(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	oneSlot := func() {
		t.Helper()
		if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Commands: 8, Builds: 1}); err != nil {
			t.Fatal(err)
		}
	}
	oneSlot()
	var turns []queue.Turn
	for _, name := range []string{"blog", "shop"} {
		f.push(f.app(name))
		turn := f.claimWith(workOnly)
		if turn == nil {
			t.Fatalf("no work turn for %s", name)
		}
		turns = append(turns, *turn)
	}

	// 다른 서버가 마지막 자리를 예약했고 아직 커밋하지 않았다.
	other, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background())
	var otherPID int
	if err := other.QueryRow(ctx, `
		WITH taken AS (UPDATE machines SET free_builds = free_builds - 1 WHERE id = $1 RETURNING 1)
		SELECT pg_backend_pid() FROM taken`, f.machine()).Scan(&otherPID); err != nil {
		t.Fatal(err)
	}
	type started struct {
		job *queue.Job
		err error
	}
	result := make(chan started, 1)
	go func() {
		job, err := f.q.StartNext(ctx, turns[0])
		result <- started{job, err}
	}()
	// 커밋 전의 값(자리 1)으로 준비 확인을 통과한 StartNext가 예약 UPDATE에서 그 행을 기다린다.
	deadline := time.Now().Add(10 * time.Second)
	for !f.query(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY (pg_blocking_pids(pid)))`, otherPID) {
		select {
		case got := <-result:
			t.Fatalf("StartNext = %+v, %v before the other server committed; want it to wait for the machine row", got.job, got.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("StartNext did not wait for the machine row")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-result; got.err != nil || got.job != nil {
		t.Fatalf("StartNext after the last build slot was taken = %+v, %v; want nil", got.job, got.err)
	}
	if !f.query(`SELECT count(*) = 2 FROM deployments WHERE status = 'queued'`) {
		t.Fatal("the deployment without a build slot must stay queued")
	}
	if !f.query(`SELECT free_builds = 0 FROM machines WHERE id = $1`, f.machine()) {
		t.Fatal("free_builds is not 0 after the other server took the slot")
	}

	// 자리가 다시 나면 같은 차례로 시작하고, 그 시작이 자리를 예약해 다음 앱은 시작하지 못한다.
	oneSlot()
	if job, err := f.q.StartNext(ctx, turns[0]); err != nil || job == nil {
		t.Fatalf("StartNext with a free build slot = %+v, %v; want a job", job, err)
	}
	if !f.query(`SELECT free_builds = 0 FROM machines WHERE id = $1`, f.machine()) {
		t.Fatal("free_builds is not 0 after the reservation")
	}
	if job, err := f.q.StartNext(ctx, turns[1]); err != nil || job != nil {
		t.Fatalf("StartNext after the slot was reserved = %+v, %v; want nil", job, err)
	}
}

// 빌드 명령을 넘기기 전의 폴링이 StartNext의 예약을 지우지 않는다. 에이전트가 빌드 자리 하나를 그대로 알려도
// 시작했지만 빌드 명령을 아직 넘기지 않은 배포를 빼므로, 같은 머신의 다른 앱은 빌드를 시작하지 못한다.
// 빌드 명령이 넘어가면 그 빌드는 에이전트가 알린 값에 들어가므로 다시 빼지 않는다.
func TestPollKeepsBuildSlotReservedUntilTheBuildIsDelivered(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	reported := &queue.Capacity{Commands: 4, Builds: 1}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, reported); err != nil {
		t.Fatal(err)
	}
	var turns []queue.Turn
	for _, name := range []string{"blog", "shop"} {
		f.push(f.app(name))
		turn := f.claimWith(workOnly)
		if turn == nil {
			t.Fatalf("no work turn for %s", name)
		}
		turns = append(turns, *turn)
	}
	job, err := f.q.StartNext(ctx, turns[0])
	if err != nil || job == nil {
		t.Fatalf("StartNext = %+v, %v; want a job", job, err)
	}
	freeBuilds := func(want int) {
		t.Helper()
		if !f.query(`SELECT COALESCE(free_builds = $2, false) FROM machines WHERE id = $1`, f.machine(), want) {
			t.Fatalf("free_builds is not %d", want)
		}
	}

	// 빌드 명령을 만들기 전의 폴링.
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, reported); err != nil {
		t.Fatal(err)
	}
	freeBuilds(0)
	if other, err := f.q.StartNext(ctx, turns[1]); err != nil || other != nil {
		t.Fatalf("StartNext after a poll before the build command = %+v, %v; want nil", other, err)
	}

	// 만들었지만 아직 넘기지 않은 빌드 명령도 같다.
	id, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{DeploymentID: job.DeploymentID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Builds: 1}); err != nil {
		t.Fatal(err)
	}
	freeBuilds(0)

	// 넘긴 빌드는 넘긴 수로 한 번만 뺀다.
	got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, reported)
	if err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatalf("poll = %v, %v; want the build", kinds(got), err)
	}
	freeBuilds(0)
	if ok, err := f.q.FinishCommand(ctx, f.machine(), id, "agent-1", queue.OutcomeOK, "", json.RawMessage(`{"image":"img"}`)); err != nil || !ok {
		t.Fatalf("FinishCommand = %v, %v", ok, err)
	}
	// 빌드가 끝나 에이전트가 다시 빌드 자리 하나를 알리면 그대로 적는다.
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, reported); err != nil {
		t.Fatal(err)
	}
	freeBuilds(1)
	if other, err := f.q.StartNext(ctx, turns[1]); err != nil || other == nil {
		t.Fatalf("StartNext after the build finished = %+v, %v; want a job", other, err)
	}
}

// 시작한 빌드 배포는 한 번만 뺀다. 빌드 명령을 넘기기 전에는 가정으로, 넘긴 폴링에서는 넘긴 수로만 뺀다.
func TestPollSubtractsEachStartedBuildOnce(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	reported := &queue.Capacity{Commands: 4, Builds: 2}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, reported); err != nil {
		t.Fatal(err)
	}
	f.push(f.app("blog"))
	turn := f.claimWith(workOnly)
	if turn == nil {
		t.Fatal("no work turn for blog")
	}
	job, err := f.q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("StartNext = %+v, %v; want a job", job, err)
	}
	freeBuilds := func(want int) {
		t.Helper()
		if !f.query(`SELECT COALESCE(free_builds = $2, false) FROM machines WHERE id = $1`, f.machine(), want) {
			t.Fatalf("free_builds is not %d", want)
		}
	}
	freeBuilds(1) // 다음 폴링이 잔여량을 다시 계산하기 전에 예약량을 확인한다.
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, reported); err != nil {
		t.Fatal(err)
	}
	freeBuilds(1)

	// 만들었지만 넘기지 않은 빌드 명령.
	id, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{DeploymentID: job.DeploymentID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, &queue.Capacity{Builds: 2}); err != nil {
		t.Fatal(err)
	}
	freeBuilds(1)

	// 같은 폴링에서 넘긴 빌드는 넘긴 수로만 뺀다.
	got, err := f.q.Poll(ctx, f.machine(), "agent-1", nil, reported)
	if err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatalf("poll = %v, %v; want the build", kinds(got), err)
	}
	freeBuilds(1)
}
