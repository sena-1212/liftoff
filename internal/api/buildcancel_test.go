package api_test

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

type heldBuild struct{ started, stopped chan struct{} }

func (b heldBuild) Build(ctx context.Context, _ deploy.BuildRequest) (deploy.BuildResult, error) {
	close(b.started)
	<-ctx.Done()
	close(b.stopped)
	return deploy.BuildResult{}, ctx.Err()
}

func TestRemovalStopsAgentBuild(t *testing.T) {
	st, _ := storetest.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	u, err := st.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "site", Branch: "main", Port: 80}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "first", 3)
	if err != nil {
		t.Fatal(err)
	}
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "server-1")
	if _, err = q.Poll(ctx, machine, "agent", nil, nil); err != nil {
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
	id, err := q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{AppID: a.ID, AppName: a.Name, DeploymentID: job.DeploymentID})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(api.New(st, q, []byte("hook"), "operator", log).Handler())
	defer srv.Close()
	b := heldBuild{make(chan struct{}), make(chan struct{})}
	worker := agent.Agent{Server: agent.NewHTTPServer(srv.URL, token), InstanceID: "agent", Log: log, Builder: b, MaxCommands: 1}
	done := make(chan struct{})
	go func() { defer close(done); worker.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-b.started:
	case <-ctx.Done():
		t.Fatal("build did not start")
	}
	if err := queue.New(st, "server-2").Delete(ctx, a.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.stopped:
	case <-ctx.Done():
		t.Fatal("build not canceled")
	}
	if cmd, err := q.WaitCommand(ctx, id); err != nil || cmd.Status != queue.CommandFinished {
		t.Fatal(cmd.Status, err)
	}
}
