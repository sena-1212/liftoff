package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// 앱 조회는 주기 점검이 마지막으로 본 서비스 중인 컨테이너의 상태와 시각, 마지막 재시작 시도 시각을 보인다.
// 아직 본 적이 없으면(옛 에이전트 포함) container가 없다.
func TestGetAppShowsContainerState(t *testing.T) {
	srv, dsn := newServerWithDSN(t)
	registerBlog(t, srv)
	status, body := get(t, srv.URL+"/apps/blog")
	if _, ok := body["container"]; status != http.StatusOK || ok {
		t.Fatalf("before any check: %d %v, want no container", status, body)
	}

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	checked := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	if _, err := conn.Exec(ctx, `
		UPDATE apps SET container_name = 'liftoff-blog-3', container_state = 'stopped', container_checked_at = $1
		WHERE name = 'blog'`, checked); err != nil {
		t.Fatal(err)
	}
	status, body = get(t, srv.URL+"/apps/blog")
	container, _ := body["container"].(map[string]any)
	if status != http.StatusOK || container["name"] != "liftoff-blog-3" || container["state"] != "stopped" ||
		!sameTime(container["checked_at"], checked) {
		t.Fatalf("after a check: %d %v", status, body)
	}
	if _, ok := container["restart_attempted_at"]; ok {
		t.Fatalf("restart_attempted_at is shown before any restart: %v", container)
	}

	restarted := checked.Add(time.Second)
	if _, err := conn.Exec(ctx, `
		UPDATE apps SET container_state = 'running', container_restart_at = $1 WHERE name = 'blog'`, restarted); err != nil {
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
