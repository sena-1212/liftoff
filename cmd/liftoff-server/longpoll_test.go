package main

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// longPoll은 시험 한도(5초)보다 오래 붙잡히는 폴링이다. LIFTOFF_COMMAND_SILENCE가 longSilence인 서버에 보낸다.
const (
	longPoll    = time.Minute
	longSilence = "4m"
)

type polled struct {
	resp protocol.PollResponse
	at   time.Time
	err  error
}

// poll은 줄 것이 없으면 longPoll 동안 붙잡아도 되는 폴링을 보낸다.
func poll(ctx context.Context, addr, token string) <-chan polled {
	answered := make(chan polled, 1)
	client := agent.NewHTTPServer("http://"+addr, token)
	client.Client, client.PollTimeout = &http.Client{}, 2*longPoll
	go func() {
		resp, err := client.Poll(ctx, protocol.PollRequest{InstanceID: "agent-1", Running: []string{}, Capacity: &protocol.Capacity{Commands: 8, Builds: 2}, Wait: longPoll})
		answered <- polled{resp, time.Now(), err}
	}()
	return answered
}

// waitHolding은 서버가 폴링을 붙잡을 때까지 기다린다. 서버는 요청을 받기 시작한 뒤에 알림을 받기 시작하고, 그 전에는 붙잡지 않는다.
func waitHolding(t *testing.T, addr, token string) {
	t.Helper()
	const wait = 300 * time.Millisecond
	client := agent.NewHTTPServer("http://"+addr, token)
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
		sent := time.Now()
		if _, err := client.Poll(t.Context(), protocol.PollRequest{InstanceID: "agent-1", Capacity: &protocol.Capacity{Commands: 8, Builds: 2}, Wait: wait}); err != nil {
			t.Fatal(err)
		}
		if time.Since(sent) >= wait {
			return
		}
	}
	t.Fatal("the server does not hold polls")
}

// waitSeen은 since 뒤에 보낸 머신 n대의 폴링이 서버에 적힐 때까지 기다린다.
func waitSeen(t *testing.T, st *store.Store, since time.Time, n int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var seen int
		if err := st.Pool().QueryRow(t.Context(), `SELECT count(*) FROM machines WHERE agent_seen_at > $1`, since).Scan(&seen); err != nil {
			t.Fatal(err)
		}
		if seen == n {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d of %d polls arrived", seen, n)
		}
	}
}

// 기준 9: 종료 신호를 받으면 붙잡던 폴링에 바로 답하고, 그 뒤에 온 폴링은 붙잡지 않으며, 종료가 늦어지지 않는다.
func TestStoppingServerAnswersHeldPolls(t *testing.T) {
	st, dsn := storetest.New(t)
	token, err := st.IssueMachineToken(t.Context(), "default")
	if err != nil {
		t.Fatal(err)
	}
	const drain = 6 * time.Second
	addr, stop, exited := runServer(t, map[string]string{"LIFTOFF_DATABASE_URL": dsn, "LIFTOFF_COMMAND_SILENCE": longSilence, "LIFTOFF_SHUTDOWN_DRAIN": drain.String()})
	waitHolding(t, addr, token)
	sent := time.Now()
	held := poll(t.Context(), addr, token)
	waitSeen(t, st, sent, 1)
	select {
	case got := <-held:
		t.Fatalf("answered %+v before the signal, want the poll to be held", got)
	case <-time.After(time.Second):
	}
	signaled := time.Now()
	stop()
	for what, answered := range map[string]func() <-chan polled{
		"held": func() <-chan polled { return held },
		"next": func() <-chan polled { <-time.After(500 * time.Millisecond); return poll(t.Context(), addr, token) },
	} {
		asked := time.Now()
		select {
		case got := <-answered():
			if got.err != nil || len(got.resp.Commands)+len(got.resp.Cancel) != 0 {
				t.Errorf("%s poll: answered %+v, want an empty answer", what, got)
			}
			t.Logf("%s poll: answered %s after the signal, asked %s after it", what, got.at.Sub(signaled), asked.Sub(signaled))
		case <-time.After(5 * time.Second):
			t.Fatalf("%s poll: no answer within 5s", what)
		}
	}
	waitExited(t, exited, 15*time.Second)
	if took := time.Since(signaled); took > drain+5*time.Second {
		t.Errorf("the server stopped %s after the signal, want about %s", took, drain)
	}
}

// 기준 11: 머신 100대의 폴링을 붙잡은 서버는 100대의 명령이 한꺼번에 생겨도 모두 5초 안에 넘기고, 그동안 다른 요청에도
// 5초 안에 답하며, DB 연결은 6개를 넘지 않는다.
func TestServerDeliversToHundredHeldPolls(t *testing.T) {
	const machines, limit = 100, 5 * time.Second
	st, dsn := storetest.New(t)
	proxied, db := storetest.NewProxy(t, dsn)
	other := queue.New(st, "server-2")
	jobs := make([]queue.Job, machines)
	tokens := make([]string, machines)
	for i := range machines {
		name := fmt.Sprintf("m%d", i)
		var err error
		if tokens[i], err = st.IssueMachineToken(t.Context(), name); err != nil {
			t.Fatal(err)
		}
		machine, err := st.MachineByToken(t.Context(), tokens[i])
		if err != nil {
			t.Fatal(err)
		}
		app, err := st.CreateApp(t.Context(), store.NewApp{Name: name, RepoURL: "/" + name, RepoKey: "/" + name, Branch: "main", HealthPath: "/up", Port: 80})
		if err != nil {
			t.Fatal(err)
		}
		jobs[i] = queue.Job{AppID: app.ID, MachineID: machine}
		if err := st.Pool().QueryRow(t.Context(), `UPDATE apps SET machine_id = $2 WHERE id = $1 RETURNING generation`, app.ID, machine).Scan(&jobs[i].Generation); err != nil {
			t.Fatal(err)
		}
	}
	addr, stop, exited := runServer(t, map[string]string{"LIFTOFF_DATABASE_URL": proxied, "LIFTOFF_COMMAND_SILENCE": longSilence})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waitHolding(t, addr, tokens[0])
	sent := time.Now()
	held := make([]<-chan polled, machines)
	for i, token := range tokens {
		held[i] = poll(ctx, addr, token)
	}
	waitSeen(t, st, sent, machines)
	time.Sleep(time.Second)
	for i := range held {
		if len(held[i]) > 0 {
			t.Fatalf("machine %d: answered %+v, want the poll to be held", i, <-held[i])
		}
	}

	var background sync.WaitGroup
	delivered := make(chan struct{})
	var most int
	background.Go(func() {
		for {
			most = max(most, db.Connections())
			select {
			case <-delivered:
				return
			case <-time.After(time.Millisecond):
			}
		}
	})
	var slowest time.Duration
	var asked int
	background.Go(func() {
		for {
			asking := time.Now()
			if status := statusWithToken(addr, "/apps/m0"); status != http.StatusOK {
				t.Errorf("another request was answered with %d, want 200", status)
				return
			}
			slowest, asked = max(slowest, time.Since(asking)), asked+1
			select {
			case <-delivered:
				return
			default:
			}
		}
	})
	created := time.Now()
	ids := make([]string, machines)
	var creating sync.WaitGroup
	for i := range jobs {
		creating.Go(func() {
			var err error
			if ids[i], err = other.CreateCommand(t.Context(), jobs[i], queue.CommandObserve, struct{}{}); err != nil {
				t.Error(err)
			}
		})
	}
	creating.Wait()
	t.Logf("commands created in %s", time.Since(created))
	var last time.Duration
	for i := range held {
		select {
		case got := <-held[i]:
			if got.err != nil || len(got.resp.Commands) != 1 || got.resp.Commands[0].ID != ids[i] {
				t.Errorf("machine %d: answered %+v, want %s", i, got, ids[i])
			}
			last = max(last, got.at.Sub(created))
		case <-time.After(time.Until(created.Add(limit))):
			t.Errorf("machine %d: no command within %s", i, limit)
		}
	}
	close(delivered)
	background.Wait()
	t.Logf("last command after %s; %d other requests, slowest %s; %d connections", last, asked, slowest, most)
	if slowest > limit {
		t.Errorf("another request took %s, want at most %s", slowest, limit)
	}
	if most > 6 {
		t.Errorf("%d DB connections, want at most 6", most)
	}
	stop()
	waitExited(t, exited, 15*time.Second)
}

// statusWithToken은 운영자 토큰으로 path를 부른 상태 코드다. 답이 없으면 0이다.
func statusWithToken(addr, path string) int {
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+secretToken)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}
