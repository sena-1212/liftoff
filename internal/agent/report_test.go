package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/protocol"
)

// reportServer는 폴링에 붙잡았다가 빈 답을 주고, 받은 보고를 적는 서버다.
type reportServer struct {
	*pollServer
	respond func(ctx context.Context, n int) error // n번째 보고의 답
	mu      sync.Mutex
	at      []time.Time
	reports []protocol.StateReport
}

func newReportServer() *reportServer {
	return &reportServer{pollServer: &pollServer{fakeServer: newFakeServer(true), answer: func(ctx context.Context, _ int) (protocol.PollResponse, error) {
		resp, err := held(ctx)
		resp.DBTime = time.Now()
		return resp, err
	}}}
}

func (s *reportServer) Report(ctx context.Context, report protocol.StateReport) error {
	s.mu.Lock()
	n := len(s.reports)
	s.at, s.reports = append(s.at, time.Now()), append(s.reports, report)
	s.mu.Unlock()
	if s.respond != nil {
		return s.respond(ctx, n)
	}
	return nil
}

func (s *reportServer) received() ([]time.Time, []protocol.StateReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.at...), append([]protocol.StateReport(nil), s.reports...)
}

// machine은 앱의 컨테이너와 프록시의 대상을 읽어 주는 머신이다.
type machine struct {
	mu                 sync.Mutex
	apps               []protocol.AppState
	targets            map[string][]string
	appsErr, targetErr error
	reads              int
}

func (m *machine) ListApps(context.Context) ([]protocol.AppState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	return append([]protocol.AppState{}, m.apps...), m.appsErr
}

func (m *machine) AllTargets(context.Context) (string, map[string][]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return "proxy-1", m.targets, m.targetErr
}

func (m *machine) set(change func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change()
}

func reporting(server Server, m *machine) *Agent {
	return &Agent{Server: server, InstanceID: "agent-1", Apps: m, ProxyTargets: m}
}

// 요구 1: 첫 폴링이 성공한 뒤 보고를 시작해 10초(±10%)마다 하나씩, 앱 전체의 상태를 보낸다.
// 요구 5: 번호는 늘기만 하고, 읽기 전에 마지막으로 받은 DB 시각을 싣는다.
func TestReportsWholeMachineEveryInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &machine{
			apps: []protocol.AppState{
				{ID: 1, Name: "blog", Containers: []protocol.ContainerState{{Name: "liftoff-blog-1", State: protocol.ContainerRunning}}},
				{ID: 2, Name: "shop", Containers: []protocol.ContainerState{{Name: "liftoff-shop-2", State: protocol.ContainerStopped}}, ProxyDetached: true},
			},
			targets: map[string][]string{"blog": {"liftoff-blog-1"}, "ghost": {"liftoff-ghost-3"}},
		}
		server := newReportServer()
		started := time.Now()
		dbTime := func(poll int) time.Time { return started.Add(time.Duration(poll) * time.Hour) } // 에이전트의 시계와 다르다
		server.answer = func(ctx context.Context, n int) (protocol.PollResponse, error) {
			if n < 3 {
				return protocol.PollResponse{}, io.ErrUnexpectedEOF
			}
			resp, err := held(ctx)
			resp.DBTime = dbTime(n)
			return resp, err
		}
		startAgent(t, reporting(server, m))
		time.Sleep(7 * time.Second)
		if at, _ := server.received(); len(at) != 0 {
			t.Fatalf("reported at %v before a poll succeeded", at)
		}
		time.Sleep(10 * time.Minute)
		at, reports := server.received()
		if len(at) < 55 || len(at) > 67 {
			t.Fatalf("%d reports in 10 minutes, want one every 10s", len(at))
		}
		want := []protocol.AppState{m.apps[0], m.apps[1], {Name: "ghost", Targets: []string{"liftoff-ghost-3"}}}
		want[0].Targets = []string{"liftoff-blog-1"}
		varied := false
		for i, r := range reports {
			if r.InstanceID != "agent-1" || r.Interval != 10*time.Second || r.ProxyInstance != "proxy-1" || !reflect.DeepEqual(r.Apps, want) {
				t.Fatalf("report %d = %+v, want the whole machine", i, r)
			}
			polls, _ := server.polls()
			answered := 2 // 보고를 읽을 때까지 답을 받은 마지막 폴링. 폴링은 5초씩 붙잡힌다.
			for _, sent := range polls[3:] {
				if !sent.Add(5 * time.Second).After(at[i]) {
					answered++
				}
			}
			if !r.Since.Equal(dbTime(answered)) {
				t.Fatalf("report %d carries %s, want the time in the last answer before reading (%s)", i, r.Since, dbTime(answered))
			}
			if i == 0 {
				continue
			}
			if r.Seq <= reports[i-1].Seq {
				t.Fatalf("report %d has number %d after %d", i, r.Seq, reports[i-1].Seq)
			}
			d := at[i].Sub(at[i-1])
			if d < 9*time.Second || d > 11*time.Second {
				t.Errorf("reported %s after the previous one, want 9~11s", d)
			}
			varied = varied || d != at[1].Sub(at[0])
		}
		if !varied {
			t.Error("the interval never changed, want it spread")
		}
	})
}

// 기준 6: 하나라도 읽지 못하면 보고하지 않고, 1~3초마다 새로 읽어 읽히면 바로 보고한다.
func TestUnreadableMachineIsNotReported(t *testing.T) {
	for name, fail := range map[string]func(*machine, error){
		"docker": func(m *machine, err error) { m.appsErr = err },
		"proxy":  func(m *machine, err error) { m.targetErr = err },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := &machine{apps: []protocol.AppState{{ID: 1, Name: "blog"}}}
				fail(m, errors.New("unavailable"))
				server := newReportServer()
				startAgent(t, reporting(server, m))
				time.Sleep(time.Minute)
				if _, reports := server.received(); len(reports) != 0 {
					t.Fatalf("reported %+v while the machine was unreadable", reports)
				}
				var reads int
				m.set(func() { reads = m.reads; fail(m, nil) })
				if reads < 15 || reads > 60 {
					t.Errorf("read %d times in a minute, want one every 1~3s", reads)
				}
				time.Sleep(3 * time.Second)
				if _, reports := server.received(); len(reports) != 1 {
					t.Fatalf("%d reports within 3s after the machine was readable, want 1", len(reports))
				}
			})
		})
	}
}

// 요구 1: 서버가 답하지 않으면 5초에 끊고 1~3초 뒤 새로 읽어 다시 보낸다. 한 번에 하나만 보내고 폴링은 계속한다.
func TestFailedReportIsSentAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		respond func(ctx context.Context) error
		took    time.Duration
	}{
		"refused":   {func(context.Context) error { return errors.New("503") }, 0},
		"no answer": {func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := &machine{apps: []protocol.AppState{{ID: 1, Name: "blog"}}}
				server := newReportServer()
				server.respond = func(ctx context.Context, n int) error {
					if n > 0 {
						return nil
					}
					m.set(func() { m.apps = []protocol.AppState{{ID: 2, Name: "shop"}} })
					return tc.respond(ctx)
				}
				startAgent(t, reporting(server, m))
				time.Sleep(14 * time.Second)
				at, reports := server.received()
				if len(at) != 2 {
					t.Fatalf("reported at %v, want a second report", at)
				}
				if d := at[1].Sub(at[0]) - tc.took; d < time.Second || d > 3*time.Second {
					t.Errorf("sent again %s after the failure, want 1~3s", d)
				}
				if reports[1].Seq <= reports[0].Seq || len(reports[1].Apps) != 1 || reports[1].Apps[0].Name != "shop" {
					t.Errorf("sent %+v again, want the machine read anew", reports[1])
				}
				if polls, _ := server.polls(); len(polls) != 3 {
					t.Errorf("polled %d times in 14s, want the reports not to delay polls", len(polls))
				}
			})
		})
	}
}

// 요구 1: 크기 상한을 넘은 보고는 자르거나 바로 다시 보내지 않고 다음 간격에 다시 본다.
func TestTooLargeReportWaitsForNextInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &machine{}
		server := newReportServer()
		server.respond = func(context.Context, int) error { return ErrReportTooLarge }
		startAgent(t, reporting(server, m))
		time.Sleep(time.Minute)
		at, _ := server.received()
		if len(at) < 4 {
			t.Fatalf("tried %d times in a minute, want it to keep trying", len(at))
		}
		for i := range at[1:] {
			if d := at[i+1].Sub(at[i]); d < 9*time.Second || d > 11*time.Second {
				t.Errorf("tried again after %s, want 9~11s", d)
			}
		}
	})
}

// 요구 1: 끊겼다가 연결이 돌아오면 간격을 기다리지 않고 바로 보고한다.
func TestReportsAsSoonAsConnectionReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newReportServer()
		var mu sync.Mutex
		down, wasDown := false, false
		answer := server.answer
		var returned time.Time
		server.answer = func(ctx context.Context, n int) (protocol.PollResponse, error) {
			mu.Lock()
			fails, back := down, wasDown && returned.IsZero()
			wasDown = wasDown || down
			if back && !fails {
				returned = time.Now()
			}
			at := returned
			mu.Unlock()
			switch {
			case fails:
				return protocol.PollResponse{}, io.ErrUnexpectedEOF
			case back:
				return protocol.PollResponse{DBTime: at}, nil
			}
			return answer(ctx, n)
		}
		a := reporting(server, &machine{})
		a.ReportInterval = time.Hour
		startAgent(t, a)
		time.Sleep(10 * time.Minute)
		if at, _ := server.received(); len(at) != 1 {
			t.Fatalf("reported at %v, want only the first report", at)
		}
		mu.Lock()
		down = true
		mu.Unlock()
		time.Sleep(15 * time.Minute)
		mu.Lock()
		down = false
		mu.Unlock()
		time.Sleep(time.Minute)
		at, reports := server.received()
		mu.Lock()
		defer mu.Unlock()
		if len(at) != 2 || returned.IsZero() || !at[1].Equal(returned) || !reports[1].Since.Equal(returned) {
			t.Fatalf("reported at %v, want a second report when the connection returned at %s", at, returned)
		}
	})
}

// 요구 5, 기준 12: 이전 서버로 되돌아가 DB 시각이 오지 않으면 보고에도 새 시각이 실리지 않는다.
func TestReportWithoutDBTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newReportServer()
		server.answer = func(ctx context.Context, _ int) (protocol.PollResponse, error) { return held(ctx) }
		startAgent(t, reporting(server, &machine{}))
		time.Sleep(30 * time.Second)
		_, reports := server.received()
		if len(reports) == 0 {
			t.Fatal("no report")
		}
		for _, r := range reports {
			if raw, err := json.Marshal(r); err != nil || !r.Since.IsZero() || strings.Contains(string(raw), "since") {
				t.Fatalf("report %s, %v, want no read time", raw, err)
			}
		}
	})
}

// 기준 6·12: 상한(1MiB)을 넘은 보고는 보내지 않고, 이 API가 없는 서버의 404는 실패가 아니다.
func TestHTTPServerReport(t *testing.T) {
	var sizes []int
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/agent/v1/state" || r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("%s %s, %v", r.Method, r.URL.Path, err)
		}
		sizes = append(sizes, len(body))
		w.WriteHeader(status)
		fmt.Fprint(w, "{}")
	}))
	defer srv.Close()
	client := NewHTTPServer(srv.URL, "token")
	report := func(name int) error {
		return client.Report(t.Context(), protocol.StateReport{InstanceID: "agent-1", Apps: []protocol.AppState{{Name: strings.Repeat("a", name)}}})
	}
	const limit = 1 << 20
	if err := report(1); err != nil || len(sizes) != 1 {
		t.Fatal(err, sizes)
	}
	rest := sizes[0] - 1 // 이름을 뺀 크기
	if err := report(limit - rest); err != nil || len(sizes) != 2 || sizes[1] != limit {
		t.Fatalf("a report of exactly 1MiB: %v, sizes %v", err, sizes)
	}
	if err := report(limit - rest + 1); !errors.Is(err, ErrReportTooLarge) || len(sizes) != 2 {
		t.Fatalf("a report over 1MiB: %v, sizes %v, want it not sent", err, sizes)
	}
	for code, ok := range map[int]bool{http.StatusNotFound: true, http.StatusInternalServerError: false, http.StatusUnauthorized: false, http.StatusConflict: false, http.StatusServiceUnavailable: false} {
		status = code
		if err := report(1); (err == nil) != ok {
			t.Errorf("status %d: %v, want success %t", code, err, ok)
		}
	}
}
