package remote

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// proxiedServer는 이 서버의 DB 연결만 끊을 수 있는 서버를 띄운다.
func (f *runnerFixture) proxiedServer(name string) (db *storetest.Proxy, stop func()) {
	f.t.Helper()
	st, db := storetest.OpenProxied(f.t, f.dsn)
	st.Clock = f.clock
	cancel, done := f.startServer(&Runner{Queue: killedQueue{queue.New(st, name)}, Log: slog.New(slog.DiscardHandler),
		Interval: 20 * time.Millisecond, CheckInterval: time.Hour, Grace: time.Millisecond, ImageRetain: 5})
	stop = func() { cancel(); <-done }
	f.t.Cleanup(stop)
	return db, stop
}

// cutDB는 서버의 연결을 끊고, 서버가 다시 연결하려다 거절당할 때까지 기다린다.
func cutDB(t *testing.T, db *storetest.Proxy) {
	t.Helper()
	db.Cut()
	select {
	case <-db.Rejected():
	case <-time.After(10 * time.Second):
		t.Fatal("no DB reconnect attempt")
	}
}

// 기준 15: 컨테이너 실행이나 전환 중에, 또는 죽은 서버의 배포를 이어받는 중에 서버의 DB 연결이 끊겨도 같은 배포가 성공한다.
// 연결이 바로 돌아오면 그 서버가, 임대가 끝나도록 돌아오지 않으면 다른 서버가 끝낸다. 늦게 돌아온 서버는 아무것도 바꾸지 않는다.
func TestTwoServersContinueThroughDBOutage(t *testing.T) {
	points := map[string]struct {
		kind    queue.CommandKind
		granted bool
		taken   bool // 앞 서버가 전환 전에 죽어 이 서버가 이어받았는지
	}{
		"start":     {kind: queue.CommandStart, granted: true},
		"switch":    {kind: queue.CommandSwitch, granted: true},
		"take over": {kind: queue.CommandObserve, taken: true},
	}
	for kind, prepare := range map[string]func(*runnerFixture) (store.App, func() int64){"push": deployKinds["push"], "rollback": deployKinds["rollback"]} {
		for point, at := range points {
			for _, long := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/lease lost=%t", kind, point, long), func(t *testing.T) {
					t.Parallel()
					f := startTimedRunner(t, killableNow)
					f.realHost()
					app, request := prepare(f)
					previous := f.target(app)
					var before store.Deployment
					if at.taken {
						reached, release := f.hold(queue.CommandSwitch, false)
						id := request()
						f.reach("the switch", reached)
						before = f.deployment(id)
						f.kill()
						release()
					} else {
						f.kill()
						f.expireLease()
					}
					db, _ := f.proxiedServer("server-2")
					reached, release := f.hold(at.kind, at.granted)
					if at.taken {
						f.expireLease()
					} else {
						before = store.Deployment{ID: request()}
					}
					f.reach(point, reached)
					if !at.taken {
						before = f.deployment(before.ID)
					}

					cutDB(t, db)
					if long {
						f.secondServer(nil)
						f.expireLease()
						release()
						f.pass("another server finishes it", app, func() bool { return f.status(before.ID) == "succeeded" })
						db.Restore()
					} else {
						db.Restore()
						release()
					}
					f.succeeds(app, before, previous)
					if starts, switches := f.granted(before.ID, queue.CommandStart), f.granted(before.ID, queue.CommandSwitch); starts != 1 || switches != 1 {
						t.Errorf("started %d times and switched %d times, want each once", starts, switches)
					}
				})
			}
		}
	}
}

// 기준 15: 배포하는 동안 어느 커밋이 저장되고 응답만 잃어도 같은 배포가 성공한다.
func TestTwoServersContinueAfterLostCommitReply(t *testing.T) {
	// 배포 하나가 하는 커밋보다 많다. 마지막 것까지 잃을 일이 없었는지는 아래에서 본다.
	const most = 12
	reached := make([]bool, most+1)
	t.Run("commit", func(t *testing.T) {
		for n := 1; n <= most; n++ {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				t.Parallel()
				f := startTimedRunner(t, killableNow)
				f.realHost()
				app := f.app("blog")
				previous := deploy.ContainerName(app.Name, f.served(app))
				f.kill()
				db, _ := f.proxiedServer("server-2")
				f.eventually("the other server is idle", func() bool { return f.idle(app) })
				lost := db.LoseCommit(n)
				id := f.push(app)
				// 접수를 가져간 커밋의 응답을 잃으면 임대가 끝난 뒤 다시 가져간다.
				f.pass("the deployment starts", app, func() bool { return f.status(id) != "queued" })
				f.succeeds(app, f.deployment(id), previous)
				select {
				case <-lost:
					reached[n] = true
				default:
				}
			})
		}
	})
	if last := slices.Index(reached[1:], false); last < 0 {
		t.Errorf("a deployment makes at least %d commits; raise the number of cases", most)
	} else {
		t.Logf("lost the reply to each of the %d commits of a deployment", last)
	}
}

// 기준 9: 풀 상한이 기본값인 서버 두 대가 배포 16개를 돌리다 한 대가 죽으면 남은 서버가 모두 이어받아 끝낸다.
// 남은 서버는 API와 에이전트의 요청까지 같은 풀로 처리하면서도 자기 작업 차례를 잃지 않는다.
func TestTwoServersFinishAllDeploymentsWithSmallPool(t *testing.T) {
	const each, lease = 8, 3 * time.Second
	var surviving *Runner
	f := startRunner(t, func(r *Runner) { surviving = r; fixtureQueue(r).Lease = lease })
	f.realHost()
	if got := f.st.Pool().Config().MaxConns; got != 5 {
		t.Fatalf("pool size = %d, want the default of 5", got)
	}
	gate := make(chan struct{})
	f.agent.set(func(a *fakeAgent) {
		a.afterGrant = func(cmd queue.Command) {
			if cmd.Kind == queue.CommandStart {
				<-gate
			}
		}
	})
	ids := map[int64]store.App{}
	push := func(from int) {
		for i := range each {
			app := f.app(fmt.Sprintf("app-%d", from+i))
			ids[f.push(app)] = app
		}
	}
	allStarting := func() bool {
		for id := range ids {
			if f.granted(id, queue.CommandStart) != 1 {
				return false
			}
		}
		return true
	}
	push(0)
	f.eventually("the first server starts its containers", allStarting)

	st, err := store.Open(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	dying := queue.New(st, "server-2")
	dying.Lease = lease
	stop, done := f.startServer(&Runner{Queue: killedQueue{dying}, Log: slog.New(slog.DiscardHandler),
		Interval: 5 * time.Millisecond, CheckInterval: time.Hour, Grace: time.Millisecond})
	// 남을 서버가 새 차례를 잡지 못하게 해, 뒤의 배포는 모두 죽을 서버가 잡게 한다.
	surviving.claimMu.Lock()
	claimAgain := sync.OnceFunc(surviving.claimMu.Unlock)
	defer claimAgain()
	push(each)
	f.eventually("all 16 deployments run together", allStarting)
	claimAgain()

	type turn struct {
		owner      string
		generation int64
	}
	turns := func() map[int64]turn {
		got := map[int64]turn{}
		for id, app := range ids {
			var now turn
			if err := f.st.Pool().QueryRow(t.Context(), `SELECT coalesce(a.turn_holder, ''), d.generation FROM apps a JOIN deployments d ON d.app_id = a.id
 WHERE a.id = $1 AND d.id = $2`, app.ID, id).Scan(&now.owner, &now.generation); err != nil {
				t.Fatal(err)
			}
			got[id] = now
		}
		return got
	}
	before := turns()
	stop()
	<-done
	var orphans []int64
	for id, now := range before {
		if now.owner == "server-2" {
			orphans = append(orphans, id)
		}
	}
	if len(orphans) != each {
		t.Fatalf("the server that dies runs %d of %d deployments, want %d", len(orphans), len(ids), each)
	}
	time.Sleep(2 * lease) // 죽은 서버의 임대가 끝나고, 남은 서버는 여러 번 갱신한다
	for id, now := range turns() {
		if !slices.Contains(orphans, id) && now != before[id] {
			t.Errorf("deployment %d was at %+v and is now at %+v; the surviving server lost its turn", id, before[id], now)
		}
	}
	close(gate)
	f.eventually("every deployment succeeds", func() bool {
		for id := range ids {
			if f.status(id) != "succeeded" {
				return false
			}
		}
		return true
	})
	for id, app := range ids {
		f.wantServing(app, id)
		if starts := f.granted(id, queue.CommandStart); starts != 1 || f.retries(id) != 0 {
			t.Errorf("deployment %d started %d times with %d retries, want once", id, starts, f.retries(id))
		}
	}
}
