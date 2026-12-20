package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/api"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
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
	cases := map[string]func(context.Context, *queue.Queue, queue.Job) error{
		"running": nil,
		// 서버가 에이전트 무응답으로 배포를 실패로 끝냈지만 에이전트는 빌드를 계속하는 경우다.
		"recorded as failed": func(ctx context.Context, q *queue.Queue, job queue.Job) error {
			return q.Finish(ctx, job, deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageBuild, Reason: "agent silent"})
		},
	}
	for name, before := range cases {
		t.Run(name, func(t *testing.T) { removalStopsAgentBuild(t, before) })
	}
}

func removalStopsAgentBuild(t *testing.T, before func(context.Context, *queue.Queue, queue.Job) error) {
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
	if before != nil {
		if err := before(ctx, q, *job); err != nil {
			t.Fatal(err)
		}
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

type cancelLookupFails struct{ *queue.Queue }

func (cancelLookupFails) CanceledBuilds(context.Context, int64, string, []string) ([]string, error) {
	return nil, errors.New("db down")
}

// 취소 목록 조회가 실패해도 Poll이 넘긴 명령은 에이전트에 돌려준다(이미 delivered로 바뀌었다).
func TestPollKeepsCommandsWhenCancelLookupFails(t *testing.T) {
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
	srv := httptest.NewServer(api.New(st, cancelLookupFails{q}, []byte("hook"), "operator", log).Handler())
	defer srv.Close()
	body, _ := json.Marshal(protocol.PollRequest{InstanceID: "agent", Running: []string{"00000000-0000-0000-0000-000000000001"}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/agent/v1/poll", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var got protocol.PollResponse
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
		t.Fatal(res.Status, err)
	}
	if res.StatusCode != http.StatusOK || len(got.Commands) != 1 || got.Commands[0].ID != id {
		t.Fatalf("status %s, commands %+v, want %s", res.Status, got.Commands, id)
	}
}
