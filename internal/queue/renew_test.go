package queue_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/queue"
)

// 갱신이 앱 행 잠금을 기다리는 동안 임대가 만료되면 갱신하지 않는다. 만료는 잠금을 얻은 뒤의 시각으로 본다.
func TestRenewDoesNotExtendLeaseThatExpiredWhileWaiting(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.push(blog)
	job := f.claim()

	// 다른 트랜잭션이 앱 행을 잠근 채로 둔다. 이때 임대는 아직 만료되지 않았다.
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM apps WHERE id = $1 FOR NO KEY UPDATE`, blog.ID); err != nil {
		t.Fatal(err)
	}
	var lockerPID int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&lockerPID); err != nil {
		t.Fatal(err)
	}
	renewed := make(chan error, 1)
	go func() { renewed <- f.q.Renew(ctx, *job) }()

	// 갱신이 이 잠금에 막힌 것을 관측한다. 같은 DB를 다른 패키지의 시험도 쓰므로 잠금을 쥔 연결의 pid로 거른다.
	// 갱신이 만료 전에 대기를 시작했어야, 트랜잭션 시작 시각(now())으로 만료를 보는 구현과 구분된다.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var blocked int
		if err := f.st.Pool().QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, lockerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("renew was not observed waiting for the app row lock")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 갱신의 트랜잭션은 이미 시작됐다. 만료 시각을 그 뒤로 잡고 지날 때까지 기다린 뒤 잠금을 푼다.
	// 시작 시각으로 보면 아직 유효하고, 잠금을 얻은 뒤의 시각으로 보면 만료다.
	if _, err := tx.Exec(ctx, `UPDATE apps SET turn_expires_at = clock_timestamp() + interval '200 milliseconds' WHERE id = $1`, blog.ID); err != nil {
		t.Fatal(err)
	}
	for {
		var passed bool
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp() > turn_expires_at FROM apps WHERE id = $1`, blog.ID).Scan(&passed); err != nil {
			t.Fatal(err)
		}
		if passed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-renewed:
		if !errors.Is(err, queue.ErrLost) {
			t.Fatalf("renew = %v, want ErrLost for a lease that expired while waiting for the lock", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("renew did not return")
	}
}

// 만료된 작업 차례를 여러 서버가 동시에 넘겨받으려 해도 한 서버만 넘겨받고, 세대는 한 번만 오른다.
func TestConcurrentTakeoverHasOneWinner(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	blog := f.app("blog")
	f.push(blog)
	job := f.claim()
	if _, err := f.st.Pool().Exec(ctx, `UPDATE apps SET turn_expires_at = now() - interval '1 second' WHERE id = $1`, blog.ID); err != nil {
		t.Fatal(err)
	}

	const servers = 8
	start := make(chan struct{})
	took := make(chan bool, servers)
	for i := 0; i < servers; i++ {
		q := queue.New(f.st.Pool(), fmt.Sprintf("server-%d", i+2))
		go func() {
			<-start
			ok, err := q.TakeOverExpired(ctx)
			if err != nil {
				t.Errorf("takeover: %v", err)
			}
			took <- ok
		}()
	}
	close(start)
	winners := 0
	for i := 0; i < servers; i++ {
		if <-took {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d servers took over the same expired turn, want 1", winners)
	}
	var generation int64
	if err := f.st.Pool().QueryRow(ctx, `SELECT generation FROM apps WHERE id = $1`, blog.ID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation != job.Generation+1 {
		t.Fatalf("generation = %d after the takeover, want %d (one step)", generation, job.Generation+1)
	}
}
