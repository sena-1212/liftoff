package api_test

import (
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 앱 조회는 주기 점검이 마지막으로 본 서비스 중인 컨테이너의 상태와 시각, 마지막 재시작 시도 시각을 보인다.
// 아직 본 적이 없으면(옛 에이전트 포함) container가 없다.
func TestGetAppShowsContainerState(t *testing.T) {
	st, _ := storetest.New(t)
	clock := storetest.Freeze(st)
	srv := newEnabledDeployLatestServer(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer srv.Close()
	registerBlog(t, srv)
	status, body := get(t, srv.URL+"/apps/blog")
	if _, ok := body["container"]; status != http.StatusOK || ok {
		t.Fatalf("before any check: %d %v, want no container", status, body)
	}

	ctx := t.Context()
	q, turn, name := deployBlog(t, st)
	checked := *clock.Now()
	if err := q.RecordContainerState(ctx, *turn, name, "stopped"); err != nil {
		t.Fatal(err)
	}
	status, body = get(t, srv.URL+"/apps/blog")
	container, _ := body["container"].(map[string]any)
	if status != http.StatusOK || container["name"] != name || container["state"] != "stopped" ||
		!sameTime(container["checked_at"], checked) {
		t.Fatalf("after a check: %d %v", status, body)
	}
	if _, ok := container["restart_attempted_at"]; ok {
		t.Fatalf("restart_attempted_at is shown before any restart: %v", container)
	}

	clock.Advance(time.Second)
	restarted := *clock.Now()
	cmd, err := q.CreateCommand(ctx, turn.Job(), queue.CommandRestart, map[string]string{"container": name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Poll(ctx, turn.MachineID, "agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := q.Grant(ctx, turn.MachineID, cmd, "agent", "", nil); err != nil || !ok {
		t.Fatalf("restart: %v, %v", ok, err)
	}
	if err := q.RecordContainerState(ctx, *turn, name, "running"); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, srv.URL+"/apps/blog")
	container, _ = body["container"].(map[string]any)
	if container["state"] != "running" || !sameTime(container["restart_attempted_at"], restarted) {
		t.Fatalf("after a restart: %v", body)
	}
}

// sameTime은 JSON의 시각 문자열이 want와 같은 순간인지 본다. 시간대 표기는 따지지 않는다.
func sameTime(got any, want time.Time) bool {
	s, _ := got.(string)
	parsed, err := time.Parse(time.RFC3339Nano, s)
	return err == nil && parsed.Equal(want)
}

// deployBlog은 배포를 성공으로 기록하고 아직 놓지 않은 차례를 돌려준다.
func deployBlog(t *testing.T, st *store.Store) (*queue.Queue, *queue.Turn, string) {
	t.Helper()
	ctx := t.Context()
	token, err := st.IssueMachineToken(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.MachineByToken(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "server")
	if _, err := q.Poll(ctx, machine, "agent", nil, nil); err != nil {
		t.Fatal(err)
	}
	app, err := st.AppByName(ctx, "blog")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := q.RequestDeployLatest(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		t.Fatalf("claim: %v, %v", turn, err)
	}
	job, err := q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		t.Fatalf("start: %v, %v", job, err)
	}
	name := deploy.ContainerName(app.Name, id)
	if err := q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded, Image: "image", CommitSHA: sha1, Containers: []string{name}}); err != nil {
		t.Fatal(err)
	}
	return q, turn, name
}
