package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// reduce-db-polling-1-notify 기준 1·14와 reduce-db-polling-2-long-poll 기준 1: 요청이 몰려도 서버의 DB 연결은 6개를 넘지 않고, 앱과 에이전트가 없으면 1분에 트랜잭션을 40번
// 넘게 하지 않는다. 쉬는 에이전트 한 대는 1분에 30번까지만 더한다. DB의 통계에는 PostgreSQL이 스스로 하는 정리도 들어 있어, 서버의 연결만 지나는 프록시에서 센다.
func TestIdleServerRarelyUsesDatabase(t *testing.T) {
	st, dsn := storetest.New(t)
	dsn, db := storetest.NewProxy(t, dsn)
	addr, stop, exited := runServer(t, map[string]string{"LIFTOFF_DATABASE_URL": dsn})

	var requests sync.WaitGroup
	for range 40 {
		requests.Go(func() {
			for range 20 {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/apps/blog", nil)
				if err != nil {
					t.Error(err)
					return
				}
				req.Header.Set("Authorization", "Bearer "+secretToken)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusNotFound {
					t.Errorf("an unknown app answered %d, want 404", resp.StatusCode)
				}
			}
		})
	}
	finished := make(chan struct{})
	go func() { requests.Wait(); close(finished) }()
	most := 0
	for busy := true; busy; {
		select {
		case <-finished:
			busy = false
		case <-time.After(time.Millisecond):
		}
		most = max(most, db.Connections())
	}
	if most != 6 {
		t.Errorf("the busy server used %d connections, want 5 for requests and 1 for notifications", most)
	}

	settle(t, db) // 요청과 시작할 때 한 일이 끝난다
	perMinute := func() int64 {
		before := db.Transactions()
		time.Sleep(time.Minute)
		return db.Transactions() - before
	}
	idle := perMinute()
	t.Logf("%d transactions in a minute", idle)
	if idle == 0 || idle > 40 {
		t.Errorf("%d transactions in a minute, want between 1 and 40", idle)
	}

	token, err := st.IssueMachineToken(t.Context(), "default")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	polling := make(chan struct{})
	go func() {
		defer close(polling)
		(&agent.Agent{Server: agent.NewHTTPServer("http://"+addr, token), InstanceID: "agent-1", Log: discardLogger()}).Run(ctx)
	}()
	defer func() { cancel(); <-polling }()
	for seen, end := false, time.Now().Add(10*time.Second); !seen; time.Sleep(20 * time.Millisecond) {
		if err := st.Pool().QueryRow(t.Context(), `SELECT agent_seen_at IS NOT NULL FROM machines WHERE name = 'default'`).Scan(&seen); err != nil {
			t.Fatal(err)
		}
		if !seen && time.Now().After(end) {
			t.Fatal("the agent did not reach the server")
		}
	}
	settle(t, db) // 처음 온 에이전트 때문에 한 일이 끝난다
	with := perMinute()
	t.Logf("%d transactions in a minute with an idle agent", with)
	if with <= idle || with-idle > 30 {
		t.Errorf("an idle agent added %d transactions in a minute, want between 1 and 30", with-idle)
	}
	stop()
	waitExited(t, exited, 10*time.Second)
}

// settle은 몰아서 하던 일이 끝나 0.5초 동안 새 트랜잭션이 없을 때까지 기다린다.
func settle(t *testing.T, db *storetest.Proxy) {
	t.Helper()
	last, since := db.Transactions(), time.Now()
	for end := time.Now().Add(20 * time.Second); time.Since(since) < 500*time.Millisecond; time.Sleep(10 * time.Millisecond) {
		if n := db.Transactions(); n != last {
			last, since = n, time.Now()
		}
		if time.Now().After(end) {
			t.Fatal("the server is still busy after 20s")
		}
	}
}

// answering은 받은 명령에 성공으로 답하는 에이전트다. 요청은 시험하는 서버가 아니라 다른 서버가 받는다.
type answering struct {
	t       *testing.T
	q       *queue.Queue
	machine int64
	target  string
	seen    map[string]bool
}

// next는 kind 명령을 허락받을 때까지 그 앞의 명령에 답한다.
func (a *answering) next(kind queue.CommandKind) queue.Command {
	a.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		cmds, err := a.q.Poll(a.t.Context(), a.machine, "agent-1", nil, &queue.Capacity{Commands: 4, Builds: 1})
		if err != nil {
			a.t.Fatal(err)
		}
		for _, cmd := range cmds {
			if a.seen[cmd.ID] {
				continue
			}
			a.seen[cmd.ID] = true
			if cmd.Kind.NeedsGrant() {
				info, _ := json.Marshal(protocol.SwitchGrantInfo{ProxyInstance: "proxy-1"})
				if ok, err := a.q.Grant(a.t.Context(), a.machine, cmd.ID, "agent-1", "", info); err != nil || !ok {
					a.t.Fatal(ok, err)
				}
			}
			if cmd.Kind == kind {
				return cmd
			}
			a.finish(cmd)
		}
	}
	a.t.Fatalf("no %s command; saw %v", kind, a.seen)
	return queue.Command{}
}

func (a *answering) finish(cmd queue.Command) {
	a.t.Helper()
	proxy := protocol.SwitchResult{ProxyInstance: "proxy-1", CallProxy: "proxy-1", TargetKnown: true, Target: a.target}
	var result any = struct{}{}
	switch cmd.Kind {
	case queue.CommandBuild:
		result = protocol.BuildResult{Image: "sha256:built"}
	case queue.CommandObserve:
		result = protocol.ObserveResult{SwitchResult: proxy}
	case queue.CommandSwitch:
		var p protocol.SwitchPayload
		if err := json.Unmarshal(cmd.Payload, &p); err != nil {
			a.t.Fatal(err)
		}
		a.target = p.Container
		proxy.Call, proxy.Target = deploy.CallSucceeded, p.Container
		result = proxy
	}
	raw, err := json.Marshal(result)
	if err != nil {
		a.t.Fatal(err)
	}
	if ok, err := a.q.FinishCommand(a.t.Context(), a.machine, cmd.ID, "agent-1", queue.OutcomeOK, "", raw); err != nil || !ok {
		a.t.Fatal(ok, err)
	}
}

// 기준 16: 종료 신호 뒤에도 알림을 계속 받아, 진행 중인 배포가 다른 서버가 받은 결과를 0.5초 안에 읽고 끝난다.
func TestStoppingServerStillHearsResults(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := t.Context()
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	fake := &answering{t: t, q: queue.New(st, "server-2"), machine: machine, seen: map[string]bool{}}
	if _, err := fake.q.Poll(ctx, machine, "agent-1", nil, &queue.Capacity{Commands: 4, Builds: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateApp(ctx, store.NewApp{Name: "blog", RepoURL: "/r", RepoKey: "/r", Branch: "main", HealthPath: "/up", Port: 80}); err != nil {
		t.Fatal(err)
	}
	created, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: "1", RepoKey: "/r", Branch: "main", CommitSHA: "a"})
	if err != nil || len(created) != 1 {
		t.Fatal(created, err)
	}
	id := created[0].ID
	_, stop, exited := runServer(t, map[string]string{"LIFTOFF_DATABASE_URL": dsn})

	// answer는 서버가 아직 알림을 받는지 보고, 결과를 적은 뒤 서버가 읽어 done이 되기를 기다린다.
	// 서버의 예비 조회(1초)로도 읽으므로 알림으로 읽는 것은 큐의 시험이 본다.
	answer := func(cmd queue.Command, what, done string) {
		t.Helper()
		var listening int
		if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND application_name = 'liftoff-listen'`).Scan(&listening); err != nil || listening != 1 {
			t.Fatalf("%s: %d listening connections, %v, want 1", what, listening, err)
		}
		fake.finish(cmd)
		answered := time.Now()
		for ok := false; !ok; time.Sleep(5 * time.Millisecond) {
			if err := st.Pool().QueryRow(ctx, done, id).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if !ok && time.Since(answered) > 5*time.Second {
				t.Fatalf("%s: the result was not used within 5s", what)
			}
		}
	}
	start := fake.next(queue.CommandStart)
	stop()
	time.Sleep(300 * time.Millisecond)
	answer(start, "start", `SELECT EXISTS (SELECT FROM commands WHERE deployment_id = $1 AND kind = 'switch')`)
	answer(fake.next(queue.CommandSwitch), "switch", `SELECT status = 'succeeded' FROM deployments WHERE id = $1`)
	waitExited(t, exited, 15*time.Second)
}
