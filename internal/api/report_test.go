package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// sendReport는 s에 상태 보고를 보낸 응답의 상태 코드와 본문이다.
func (f *pollFixture) sendReport(s *pollServer, token string, body []byte) (int, map[string]any) {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), http.MethodPost, s.url+"/agent/v1/state", bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return do(f.t, req)
}

// machineReport는 머신에 적힌 마지막 상태 보고의 번호다. 없으면 0이다.
func (f *pollFixture) machineReport() (seq int64) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT coalesce(report_seq, 0) FROM machines WHERE id = $1`, f.machine).Scan(&seq); err != nil {
		f.t.Fatal(err)
	}
	return seq
}

func (f *pollFixture) checkWanted() (wanted bool) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT check_wanted FROM apps WHERE id = $1`, f.app.ID).Scan(&wanted); err != nil {
		f.t.Fatal(err)
	}
	return wanted
}

func encoded(t *testing.T, report protocol.StateReport) []byte {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// 보고는 그 머신의 에이전트 토큰으로만 받고, 잘못된 요청과 1MiB를 넘은 요청은 거절한다. 거절한 것은 아무것도 바꾸지 않는다.
func TestStateReportRequests(t *testing.T) {
	f := newPollFixture(t)
	answer, err := agent.NewHTTPServer(f.a.url, f.token).Poll(t.Context(), protocol.PollRequest{InstanceID: "agent-1"})
	if err != nil {
		t.Fatal(err)
	}
	valid := protocol.StateReport{InstanceID: "agent-1", Seq: 1, Since: answer.DBTime, Interval: 10 * time.Second}
	anonymous, large := valid, valid
	anonymous.InstanceID = ""
	large.Apps = []protocol.AppState{{Name: strings.Repeat("a", 1<<20)}}
	for name, tc := range map[string]struct {
		token  string
		body   []byte
		status int
	}{
		"no token":       {"", encoded(t, valid), http.StatusUnauthorized},
		"operator token": {"operator", encoded(t, valid), http.StatusUnauthorized},
		"no instance":    {f.token, encoded(t, anonymous), http.StatusBadRequest},
		"not JSON":       {f.token, []byte("{"), http.StatusBadRequest},
		"over 1MiB":      {f.token, encoded(t, large), http.StatusRequestEntityTooLarge},
	} {
		if status, body := f.sendReport(f.a, tc.token, tc.body); status != tc.status || f.machineReport() != 0 {
			t.Errorf("%s: %d %v, report %d; want %d without a change", name, status, body, f.machineReport(), tc.status)
		}
	}
	if status, body := f.sendReport(f.a, f.token, encoded(t, valid)); status != http.StatusOK || f.machineReport() != 1 {
		t.Fatalf("a valid report: %d %v, report %d", status, body, f.machineReport())
	}
}

// 기준 7: 폴링의 답에 담긴 DB 시각을 실은 보고는 어느 서버에 와도 쓰인다. 낡은 보고는 어느 서버에 와도 성공으로 답하지만 아무것도 바꾸지 않는다.
// 기준 10: 토큰 API의 확인 시각은 정상 앱이면 보고를 따라가고, 점검할 앱이나 잠겨서 건너뛴 앱이면 따라가지 않는다.
func TestStateReportReachesAnyServer(t *testing.T) {
	f := newPollFixture(t)
	poll := func(s *pollServer, instance string) time.Time {
		t.Helper()
		answer, err := agent.NewHTTPServer(s.url, f.token).Poll(t.Context(), protocol.PollRequest{InstanceID: instance})
		if err != nil {
			t.Fatal(err)
		}
		if seen := f.reported().seen; !answer.DBTime.Equal(seen) {
			t.Fatalf("the answer carries %s, want the DB time of the poll %s", answer.DBTime, seen)
		}
		return answer.DBTime
	}
	poll(f.a, "agent-1")
	turn, job := runNext(t, f.a.q, deploy.Result{Outcome: deploy.Succeeded, Image: "image"})
	if err := f.a.q.MarkPruned(t.Context(), *turn); err != nil {
		t.Fatal(err)
	}
	if err := f.a.q.ReleaseChecked(t.Context(), *turn, time.Hour, false); err != nil {
		t.Fatal(err)
	}
	name := deploy.ContainerName(job.AppName, job.DeploymentID)
	report := func(seq int64, instance string, since time.Time, targets ...string) protocol.StateReport {
		return protocol.StateReport{InstanceID: instance, Seq: seq, Since: since, Interval: 10 * time.Second, ProxyInstance: "proxy-1",
			Apps: []protocol.AppState{{ID: f.app.ID, Name: job.AppName, Containers: []protocol.ContainerState{{Name: name, State: protocol.ContainerRunning}}, Targets: targets}}}
	}
	checkedAt := func() time.Time {
		t.Helper()
		status, body := getAs(t, f.b.url+"/apps/"+job.AppName, "operator")
		container, _ := body["container"].(map[string]any)
		at, err := time.Parse(time.RFC3339Nano, asString(container["checked_at"]))
		if status != http.StatusOK || container["name"] != name || container["state"] != protocol.ContainerRunning || err != nil {
			t.Fatalf("app = %d %v, want its container running", status, body)
		}
		return at
	}
	send := func(what string, s *pollServer, r protocol.StateReport) {
		t.Helper()
		if status, body := f.sendReport(s, f.token, encoded(t, r)); status != http.StatusOK {
			t.Fatalf("%s: %d %v, want 200", what, status, body)
		}
	}

	since := poll(f.a, "agent-1")
	send("healthy", f.b, report(5, "agent-1", since, name))
	first := checkedAt()
	send("healthy again", f.a, report(6, "agent-1", poll(f.b, "agent-1"), name))
	second := checkedAt()
	if !second.After(first) || f.checkWanted() || f.machineReport() != 6 {
		t.Fatalf("checked at %s then %s, report %d; want each report to refresh it", first, second, f.machineReport())
	}

	since = poll(f.a, "agent-1")
	for what, stale := range map[string]protocol.StateReport{
		"older number":   report(4, "agent-1", since),
		"same number":    report(6, "agent-1", since),
		"other instance": report(7, "agent-0", since),
		"no DB time":     report(7, "agent-1", time.Time{}),
	} {
		for server, s := range map[string]*pollServer{"server-1": f.a, "server-2": f.b} {
			send(what, s, stale)
			if f.checkWanted() || f.machineReport() != 6 || !checkedAt().Equal(second) {
				t.Errorf("%s sent to %s changed something", what, server)
			}
		}
	}

	// 다른 일이 앱을 잠그고 있으면 곧 다시 보고하라고 답하고, 확인 시각은 점검할 앱처럼 그 상태를 적은 때다.
	tx, err := f.st.Pool().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM apps WHERE id = $1 FOR NO KEY UPDATE`, f.app.ID); err != nil {
		t.Fatal(err)
	}
	if status, body := f.sendReport(f.b, f.token, encoded(t, report(7, "agent-1", since))); status != http.StatusConflict {
		t.Fatalf("a report with a locked app: %d %v, want 409", status, body)
	}
	if f.checkWanted() || f.machineReport() != 7 || !checkedAt().Equal(first) {
		t.Errorf("report %d, checked at %s; want the skipped app to show when its state was recorded (%s)", f.machineReport(), checkedAt(), first)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	send("the route is gone", f.b, report(8, "agent-1", since))
	if !f.checkWanted() || f.machineReport() != 8 {
		t.Fatal("the app without a route is not marked")
	}
	marked := checkedAt()
	send("still gone", f.a, report(9, "agent-1", poll(f.a, "agent-1")))
	if f.machineReport() != 9 || !checkedAt().Equal(marked) || !marked.Equal(first) {
		t.Errorf("checked at %s then %s, want an app to check to keep the time its state was recorded (%s)", marked, checkedAt(), first)
	}
}

func getAs(t *testing.T, url, token string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return do(t, req)
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}
