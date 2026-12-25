package main

import (
	"context"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// steadyMachine은 앱들이 정상으로 도는 머신이다.
type steadyMachine struct{ apps []protocol.AppState }

func (m steadyMachine) ListApps(context.Context) ([]protocol.AppState, error) {
	return append([]protocol.AppState{}, m.apps...), nil
}

func (m steadyMachine) AllTargets(context.Context) (string, map[string][]string, error) {
	targets := map[string][]string{}
	for _, app := range m.apps {
		targets[app.Name] = []string{app.Containers[0].Name}
	}
	return "proxy-1", targets, nil
}

// reduce-db-polling-3-state-report 기준 1: 배포가 없으면 서버 두 대가 앱 두 개와 에이전트 하나를 보는 데 1분에 트랜잭션을 100번 넘게 하지 않는다.
func TestTwoIdleServersWithReportingAgent(t *testing.T) {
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
	q := queue.New(st, "setup")
	if _, err := q.Poll(ctx, machine, "agent-0", nil, nil); err != nil {
		t.Fatal(err)
	}
	var steady steadyMachine
	for _, name := range []string{"blog", "shop"} {
		app, err := st.CreateApp(ctx, store.NewApp{Name: name, RepoURL: "/" + name, RepoKey: "/" + name, Branch: "main", HealthPath: "/up", Port: 80})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateAutoDeployments(ctx, store.Push{DeliveryID: name, RepoKey: "/" + name, Branch: "main", CommitSHA: "a"}); err != nil {
			t.Fatal(err)
		}
		turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
		if err != nil || turn == nil {
			t.Fatal(turn, err)
		}
		job, err := q.StartNext(ctx, *turn)
		if err != nil || job == nil {
			t.Fatal(job, err)
		}
		container := deploy.ContainerName(name, job.DeploymentID)
		if err := q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded, Image: "image", Containers: []string{container}}); err != nil {
			t.Fatal(err)
		}
		if err := q.MarkPruned(ctx, *turn); err != nil {
			t.Fatal(err)
		}
		// 에이전트가 처음 보고할 때까지는 점검하지 않게 한다. 이 에이전트는 명령을 실행하지 못한다.
		if err := q.ReleaseChecked(ctx, *turn, 10*time.Second, false); err != nil {
			t.Fatal(err)
		}
		steady.apps = append(steady.apps, protocol.AppState{ID: app.ID, Name: name, Containers: []protocol.ContainerState{{Name: container, State: protocol.ContainerRunning}}})
	}

	var databases []*storetest.Proxy
	var url string
	var stopServers func()
	var running []<-chan error
	for range 2 {
		proxied, db := storetest.NewProxy(t, dsn)
		addr, stop, exited := runServer(t, map[string]string{"LIFTOFF_DATABASE_URL": proxied, "LIFTOFF_CONTAINER_RESTART_ENABLED": "true"})
		databases, url = append(databases, db), "http://"+addr
		stopServers = stop // 종료 신호는 프로세스에 하나라 한 번 보내면 둘 다 받는다
		running = append(running, exited)
	}
	defer func() {
		stopServers()
		for _, exited := range running {
			waitExited(t, exited, 10*time.Second)
		}
	}()
	agentCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&agent.Agent{Server: agent.NewHTTPServer(url, token), InstanceID: "agent-1", Apps: steady, ProxyTargets: steady, Log: discardLogger()}).Run(agentCtx)
	}()
	defer func() { cancel(); <-done }()

	reported := func() (seq int64, wanted, commands int) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `SELECT coalesce((SELECT report_seq FROM machines WHERE id = $1), 0),
			(SELECT count(*) FROM apps WHERE check_wanted), (SELECT count(*) FROM commands)`, machine).Scan(&seq, &wanted, &commands); err != nil {
			t.Fatal(err)
		}
		return seq, wanted, commands
	}
	// 처음 온 에이전트 때문에 한 일이 끝나고 상태가 적힌 뒤의 보고까지 기다린다.
	settled := int64(0)
	for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		var open int
		if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM apps
			WHERE check_wanted OR turn_holder IS NOT NULL OR container_state IS DISTINCT FROM 'running'`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		seq, _, _ := reported()
		if open > 0 {
			settled = 0
		} else if settled == 0 {
			settled = seq
		} else if seq > settled {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d apps are still being checked after %d reports", open, seq)
		}
	}
	total := func() (n int64) {
		for _, db := range databases {
			n += db.Transactions()
		}
		return n
	}
	first, _, commands := reported()
	before := total()
	time.Sleep(time.Minute)
	used := total() - before
	last, wanted, after := reported()
	t.Logf("%d transactions in a minute with %d reports", used, last-first)
	if last-first < 5 {
		t.Errorf("%d reports in a minute, want one every 10s", last-first)
	}
	if used == 0 || used > 100 {
		t.Errorf("%d transactions in a minute, want between 1 and 100", used)
	}
	if wanted != 0 || after != commands {
		t.Errorf("%d apps to check and %d new commands, want none for healthy apps", wanted, after-commands)
	}
}
