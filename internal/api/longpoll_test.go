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
	"slices"
	"sync/atomic"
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

const (
	// promptly는 기다리지 않고 답했다고 보는 한도다. 목표(0.5초, 1초)는 따로 재고, 느린 컴퓨터에서도 longHold와 구별되게 넉넉히 둔다.
	promptly = 5 * time.Second
	// longHold는 promptly보다 길어, 시간이 다 돼 다시 묻는 것으로는 시험을 통과할 수 없는 붙잡는 시간이다.
	longHold = time.Minute
)

// pollFixture는 서버 두 대와 앱 하나, 그 앱이 놓인 머신의 토큰이다.
type pollFixture struct {
	t       *testing.T
	st      *store.Store // 시험이 DB를 볼 때 쓴다. 서버의 연결을 멈추거나 끊어도 읽을 수 있다.
	a, b    *pollServer
	app     store.UserApp // 첫 배포가 대기 중이다
	owner   int64
	token   string
	machine int64
}

// pollServer는 알림을 받는 서버 하나다.
type pollServer struct {
	st            *store.Store
	q             *queue.Queue
	api           *api.Server
	db            *storetest.Proxy
	url           string
	stopListening func()
}

func newPollFixture(t *testing.T) *pollFixture {
	t.Helper()
	st, dsn := storetest.New(t)
	f := &pollFixture{t: t, st: st}
	var err error
	if f.token, err = st.IssueMachineToken(t.Context(), "default"); err != nil {
		t.Fatal(err)
	}
	if f.machine, err = st.MachineByToken(t.Context(), f.token); err != nil {
		t.Fatal(err)
	}
	u, err := st.SignInUser(t.Context(), 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	f.owner = u.ID
	if f.app, err = st.CreateUserApp(t.Context(), store.UserApp{NewApp: store.NewApp{Name: "site", Branch: "main", Port: 80}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "first", 3); err != nil {
		t.Fatal(err)
	}
	f.a, f.b = f.server(dsn, "server-1"), f.server(dsn, "server-2")
	return f
}

// server는 longHold까지 붙잡을 수 있는 서버를 띄우고, 알림을 받기 시작한 뒤에 돌아온다.
func (f *pollFixture) server(dsn, name string) *pollServer {
	f.t.Helper()
	st, db := storetest.OpenProxied(f.t, dsn)
	s := &pollServer{st: st, q: queue.New(st, name), db: db}
	s.q.CommandSilence = 4 * longHold
	log := slog.New(slog.DiscardHandler)
	s.api = api.New(st, s.q, []byte("hook"), "operator", log)
	srv := httptest.NewServer(s.api.Handler())
	f.t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	s.url = srv.URL

	connected, unsubscribe := st.Subscribe("test")
	defer unsubscribe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); st.Listen(ctx, log) }()
	s.stopListening = func() { cancel(); <-done }
	f.t.Cleanup(s.stopListening)
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		f.t.Fatal("the server does not listen")
	}
	return s
}

type pollAnswer struct {
	protocol.PollResponse
	at  time.Time
	err error
}

func (a pollAnswer) ids() []string {
	ids := make([]string, 0, len(a.Commands))
	for _, c := range a.Commands {
		ids = append(ids, c.ID)
	}
	return ids
}

// send는 s에 폴링을 보내고 답이 올 채널을 돌려준다.
func (f *pollFixture) send(ctx context.Context, s *pollServer, body protocol.PollRequest) <-chan pollAnswer {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	answered := make(chan pollAnswer, 1)
	go func() {
		var got pollAnswer
		got.err = func() error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+"/agent/v1/poll", bytes.NewReader(raw))
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+f.token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				return errors.New(resp.Status + ": " + string(body))
			}
			return json.NewDecoder(resp.Body).Decode(&got.PollResponse)
		}()
		got.at = time.Now()
		answered <- got
	}()
	return answered
}

// reported는 머신에 마지막으로 적힌 보고다.
type reported struct {
	instance     string
	seen         time.Time
	free, builds *int
}

func (f *pollFixture) reported() (r reported) {
	f.t.Helper()
	var instance *string
	var seen *time.Time
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT agent_instance_id, agent_seen_at, free_commands, free_builds FROM machines WHERE id = $1`,
		f.machine).Scan(&instance, &seen, &r.free, &r.builds); err != nil {
		f.t.Fatal(err)
	}
	if instance != nil {
		r.instance = *instance
	}
	if seen != nil {
		r.seen = *seen
	}
	return r
}

// hold는 폴링을 보내고 서버가 처음 읽기까지 마친 뒤에 돌아온다. 그 뒤에 생긴 것은 서버가 붙잡고 있어야만 답에 담긴다.
func (f *pollFixture) hold(s *pollServer, body protocol.PollRequest) <-chan pollAnswer {
	f.t.Helper()
	before := f.reported()
	answered := f.send(f.t.Context(), s, body)
	f.eventually("the poll arrives", func() bool { now := f.reported(); return now.instance != before.instance || now.seen != before.seen })
	return answered
}

func (f *pollFixture) eventually(what string, cond func() bool) {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			f.t.Fatalf("timed out: %s", what)
		}
	}
}

// answer는 since 뒤 promptly 안에 온 답이다.
func (f *pollFixture) answer(what string, since time.Time, answered <-chan pollAnswer) pollAnswer {
	f.t.Helper()
	select {
	case got := <-answered:
		if got.err != nil {
			f.t.Fatalf("%s: %v", what, got.err)
		}
		if got.at.Before(since) {
			f.t.Fatalf("%s: answered %s too early: %+v", what, since.Sub(got.at), got.PollResponse)
		}
		f.t.Logf("%s: answered after %s", what, got.at.Sub(since))
		return got
	case <-time.After(time.Until(since.Add(promptly))):
		f.t.Fatalf("%s: no answer within %s", what, promptly)
	}
	return pollAnswer{}
}

// create는 앱의 조회 명령 하나를 s가 만든 것이다. 배포 기록을 건드리지 않는다.
func (f *pollFixture) create(s *pollServer) string {
	f.t.Helper()
	id, err := s.q.CreateCommand(f.t.Context(), queue.Job{AppID: f.app.ID, MachineID: f.machine, Generation: f.generation()}, queue.CommandObserve, struct{}{})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *pollFixture) generation() (generation int64) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT generation FROM apps WHERE id = $1`, f.app.ID).Scan(&generation); err != nil {
		f.t.Fatal(err)
	}
	return generation
}

func (f *pollFixture) commandStatus(id string) (status string) {
	f.t.Helper()
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT status FROM commands WHERE id = $1`, id).Scan(&status); err != nil {
		f.t.Fatal(err)
	}
	return status
}

// deliveredOnce는 명령을 처음 넘긴 뒤 다시 넘기지 않았는지다. 다시 넘기면 수신 확인 기한만 늦춰진다.
func (f *pollFixture) deliveredOnce(id string) bool {
	f.t.Helper()
	var once bool
	if err := f.st.Pool().QueryRow(f.t.Context(), `SELECT status = 'delivered' AND ack_deadline - delivered_at < interval '3 seconds' FROM commands WHERE id = $1`, id).Scan(&once); err != nil {
		f.t.Fatal(err)
	}
	return once
}

func slots(commands, builds int) *protocol.Capacity {
	return &protocol.Capacity{Commands: commands, Builds: builds}
}

func idle(instance string) protocol.PollRequest {
	return protocol.PollRequest{InstanceID: instance, Running: []string{}, Capacity: slots(8, 2), Wait: longHold}
}

// 기준 2: 붙잡은 요청은 어느 서버가 명령을 만들어도 바로 그 명령으로 답한다. 남은 자리에서 넘긴 만큼만 준다.
func TestHeldPollReceivesNewCommand(t *testing.T) {
	f := newPollFixture(t)
	for name, creator := range map[string]*pollServer{"same server": f.a, "other server": f.b} {
		answered := f.hold(f.a, idle("agent-1"))
		seen := f.reported().seen
		created := time.Now()
		id := f.create(creator)
		if got := f.answer(name, created, answered); !slices.Equal(got.ids(), []string{id}) || !f.deliveredOnce(id) {
			t.Fatalf("%s: answered %+v, want %s once", name, got.PollResponse, id)
		}
		if r := f.reported(); !r.seen.Equal(seen) || r.free == nil || *r.free != 7 || r.builds == nil || *r.builds != 2 {
			t.Errorf("%s: after the delivery the report is %+v, want the same time and 7 of 8 command slots", name, r)
		}
		if ok, err := f.a.q.FinishCommand(t.Context(), f.machine, id, "agent-1", queue.OutcomeOK, "", nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
}

// 기준 2: 요청이 도착해 서버가 DB를 읽는 순간에 생긴 명령도 바로 받는다.
func TestCommandCreatedWhilePollArrives(t *testing.T) {
	for name, lock := range map[string]string{
		"before the first read": `SELECT 1 FROM machines FOR NO KEY UPDATE`,
		// 넘길 명령을 읽은 뒤 남은 자리를 적으려고 배포 기록을 읽는 데서 멈춘다.
		"after the first read": `LOCK TABLE deployments IN ACCESS EXCLUSIVE MODE`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPollFixture(t)
			tx, err := f.b.st.Pool().Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(t.Context(), lock); err != nil {
				t.Fatal(err)
			}
			answered := f.send(t.Context(), f.a, idle("agent-1"))
			f.eventually("the poll waits for the lock", func() (waiting bool) {
				if err := f.b.st.Pool().QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			// 읽은 답이 이 서버에 닿기 전에 다른 서버가 명령을 만든다.
			resume := make(chan struct{})
			f.a.db.PauseUntil(resume)
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			id := f.create(f.b)
			released := time.Now()
			close(resume)
			if got := f.answer(name, released, answered); !slices.Equal(got.ids(), []string{id}) || !f.deliveredOnce(id) {
				t.Fatalf("answered %+v, want %s once", got.PollResponse, id)
			}
		})
	}
}

// startBuild는 앱의 첫 배포를 시작해 빌드 명령을 만든다.
func (f *pollFixture) startBuild() (id string) {
	f.t.Helper()
	ctx, q := f.t.Context(), f.a.q
	if _, err := q.Poll(ctx, f.machine, "agent-1", nil, slots(8, 2)); err != nil {
		f.t.Fatal(err)
	}
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil {
		f.t.Fatal(turn, err)
	}
	job, err := q.StartNext(ctx, *turn)
	if err != nil || job == nil {
		f.t.Fatal(job, err)
	}
	if id, err = q.CreateCommand(ctx, *job, queue.CommandBuild, deploy.BuildRequest{AppID: f.app.ID, AppName: f.app.Name, DeploymentID: job.DeploymentID}); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// 기준 3: 기다리는 중에 취소된 빌드를 바로 알린다. 명령 자리가 없는 에이전트도 같다.
func TestHeldPollReceivesCancel(t *testing.T) {
	f := newPollFixture(t)
	id := f.startBuild()
	if got, err := f.a.q.Poll(t.Context(), f.machine, "agent-1", nil, slots(1, 1)); err != nil || len(got) != 1 {
		t.Fatalf("delivered %+v, %v, want the build", got, err)
	}
	if ok, err := f.a.q.Grant(t.Context(), f.machine, id, "agent-1", "", nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	answered := f.hold(f.a, protocol.PollRequest{InstanceID: "agent-1", Running: []string{id}, Capacity: slots(0, 0), Wait: longHold})
	canceled := time.Now()
	if err := f.b.q.Delete(t.Context(), f.app.ID, f.owner); err != nil {
		t.Fatal(err)
	}
	if got := f.answer("cancel", canceled, answered); !slices.Equal(got.Cancel, []string{id}) || len(got.Commands) != 0 {
		t.Fatalf("answered %+v, want the cancel of %s", got.PollResponse, id)
	}
}

// 기준 5: 명령을 넘긴 답이 사라지면 다음 요청을 붙잡은 채로도 수신 확인 기한(2초)이 지났을 때 다시 넘긴다.
func TestHeldPollRedeliversLostCommand(t *testing.T) {
	f := newPollFixture(t)
	answered := f.hold(f.a, idle("agent-1"))
	created := time.Now()
	id := f.create(f.a)
	f.answer("first delivery", created, answered) // 에이전트에 닿지 않았다
	lost := time.Now()
	got := f.answer("redelivery", lost.Add(time.Second), f.send(t.Context(), f.b, idle("agent-1")))
	if !slices.Equal(got.ids(), []string{id}) {
		t.Fatalf("answered %+v, want %s again", got.PollResponse, id)
	}
}

// 요구 1: 수신 확인이 없는 명령을 자리가 없어 다시 넘기지 못해도 기다리는 동안 DB를 계속 읽지 않는다.
func TestHeldPollDoesNotSpinOnUndeliverableCommand(t *testing.T) {
	f := newPollFixture(t)
	id := f.startBuild()
	if got, err := f.a.q.Poll(t.Context(), f.machine, "agent-1", nil, slots(8, 2)); err != nil || len(got) != 1 {
		t.Fatalf("delivered %+v, %v, want the build", got, err)
	}
	answered := f.hold(f.a, protocol.PollRequest{InstanceID: "agent-1", Capacity: slots(8, 0), Wait: longHold})
	before := f.a.db.Transactions()
	time.Sleep(3 * time.Second) // 수신 확인 기한이 지난다
	if n := f.a.db.Transactions() - before; n > 5 {
		t.Errorf("%d transactions while the lost build %s cannot be delivered, want at most 5", n, id)
	}
	select {
	case got := <-answered:
		t.Fatalf("answered %+v, want the poll to be held", got)
	default:
	}
}

// 기준 6: 더 새로운 요청이 온 뒤에는 어느 서버가 붙잡고 있든 옛 요청은 명령을 가져가지 않고, 새 요청의 보고를 바꾸지 않는다.
func TestOldPollTakesNothing(t *testing.T) {
	f := newPollFixture(t)
	for name, tc := range map[string]struct {
		newer    *pollServer
		instance string
	}{
		"next poll on the same server":        {f.a, "agent-1"},
		"next poll on the other server":       {f.b, "agent-1"},
		"restarted agent on the same server":  {f.a, "agent-2"},
		"restarted agent on the other server": {f.b, "agent-2"},
	} {
		old := f.hold(f.a, idle("agent-1"))
		// 새 요청은 자리가 없어 명령을 가져가지 않는다. 가져갔다면 옛 요청이다.
		current := f.hold(tc.newer, protocol.PollRequest{InstanceID: tc.instance, Capacity: slots(0, 0), Wait: longHold})
		before := f.reported()
		created := time.Now()
		id := f.create(f.b)
		if got := f.answer(name, created, old); len(got.Commands)+len(got.Cancel) != 0 {
			t.Errorf("%s: the old poll was answered with %+v, want nothing", name, got.PollResponse)
		}
		if status := f.commandStatus(id); status != queue.CommandPending {
			t.Errorf("%s: the command is %s, want it still pending", name, status)
		}
		if after := f.reported(); after.instance != tc.instance || !after.seen.Equal(before.seen) || *after.free != 0 || *after.builds != 0 {
			t.Errorf("%s: the report changed from %+v to %+v", name, before, after)
		}
		select {
		case got := <-current:
			t.Fatalf("%s: the new poll ended with %+v", name, got)
		default:
		}
		// 자리가 생긴 다음 요청이 그 명령을 가져가고, 붙잡혀 있던 앞 요청은 다음 신호에 빈 답으로 끝난다.
		if got := f.answer(name, time.Now(), f.send(t.Context(), tc.newer, idle(tc.instance))); !slices.Equal(got.ids(), []string{id}) {
			t.Fatalf("%s: the next poll was answered with %+v, want %s", name, got.PollResponse, id)
		}
		if ok, err := f.a.q.FinishCommand(t.Context(), f.machine, id, tc.instance, queue.OutcomeOK, "", nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
}

// 요구 1과 기준 13: 붙잡는 시간은 에이전트가 보낸 값과 침묵 한도의 4분의 1 가운데 짧은 쪽이고, 보내지 않은 요청은 붙잡지 않는다.
func TestPollHoldTime(t *testing.T) {
	f := newPollFixture(t)
	f.b.q.CommandSilence = 8 * time.Second
	for name, tc := range map[string]struct {
		server *pollServer
		wait   time.Duration
		want   time.Duration
	}{
		"old agent":           {f.a, 0, 0},
		"negative wait":       {f.a, -time.Second, 0},
		"wait of the agent":   {f.a, 2 * time.Second, 2 * time.Second},
		"limit of the server": {f.b, longHold, 2 * time.Second},
	} {
		sent := time.Now()
		got := f.answer(name, sent.Add(tc.want), f.send(t.Context(), tc.server, protocol.PollRequest{InstanceID: "agent-1", Capacity: slots(8, 2), Wait: tc.wait}))
		if len(got.Commands)+len(got.Cancel) != 0 {
			t.Errorf("%s: answered %+v, want nothing", name, got.PollResponse)
		}
	}
}

// 요구 1: 줄 것이 없는 신호에 여러 번 깨어도 처음 정한 시간에 답한다.
func TestWakeUpsDoNotExtendHold(t *testing.T) {
	f := newPollFixture(t)
	const wait = 2 * time.Second
	sent := time.Now()
	answered := f.send(t.Context(), f.a, protocol.PollRequest{InstanceID: "agent-1", Capacity: slots(8, 2), Wait: wait})
	ctx, stop := context.WithCancel(t.Context())
	signaled := make(chan struct{})
	go func() {
		defer close(signaled)
		for ctx.Err() == nil {
			if err := store.Notify(ctx, f.b.st.Pool(), store.SignalMachine(f.machine)); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(wait / 10):
			}
		}
	}()
	defer func() { stop(); <-signaled }()
	if got := f.answer("poll", sent.Add(wait), answered); len(got.Commands)+len(got.Cancel) != 0 {
		t.Errorf("answered %+v, want nothing", got.PollResponse)
	}
}

// failingCancels는 fail이 참인 동안 취소된 빌드를 읽지 못하는 큐다.
type failingCancels struct {
	*queue.Queue
	fail atomic.Bool
}

func (q *failingCancels) CanceledBuilds(ctx context.Context, machine int64, instance string, running []string) ([]string, error) {
	if q.fail.Load() {
		return nil, errors.New("the database did not answer")
	}
	return q.Queue.CanceledBuilds(ctx, machine, instance, running)
}

// 기준 3: 취소를 읽지 못했으면 붙잡지 않고 답해, 다음 요청이 바로 취소를 받게 한다.
func TestPollIsNotHeldWhenCancelsAreUnread(t *testing.T) {
	f := newPollFixture(t)
	id := f.startBuild()
	if got, err := f.a.q.Poll(t.Context(), f.machine, "agent-1", nil, slots(8, 2)); err != nil || len(got) != 1 {
		t.Fatalf("delivered %+v, %v, want the build", got, err)
	}
	if ok, err := f.a.q.Grant(t.Context(), f.machine, id, "agent-1", "", nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	q := &failingCancels{Queue: f.a.q}
	srv := httptest.NewServer(api.New(f.a.st, q, []byte("hook"), "operator", slog.New(slog.DiscardHandler)).Handler())
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	server := &pollServer{url: srv.URL}
	body := protocol.PollRequest{InstanceID: "agent-1", Running: []string{id}, Capacity: slots(7, 1), Wait: longHold}
	answered := f.hold(server, body)
	q.fail.Store(true)
	canceled := time.Now()
	if err := f.b.q.Delete(t.Context(), f.app.ID, f.owner); err != nil {
		t.Fatal(err)
	}
	f.answer("poll that could not read the cancel", canceled, answered)
	q.fail.Store(false)
	if got := f.answer("next poll", canceled, f.send(t.Context(), server, body)); !slices.Equal(got.Cancel, []string{id}) {
		t.Fatalf("answered %+v, want the cancel of %s", got.PollResponse, id)
	}
}

// 기준 9·10과 요구 2: 서버가 종료를 시작하거나 알림 연결이 끊기면 붙잡고 있던 요청에 바로 답하고, 그 뒤의 요청은 붙잡지 않는다.
// 그래도 이미 있는 명령은 준다.
func TestPollIsNotHeldWithoutSignals(t *testing.T) {
	for name, stop := range map[string]func(*pollServer){
		"stopping":        func(s *pollServer) { s.api.Stopping() },
		"lost connection": func(s *pollServer) { s.stopListening() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPollFixture(t)
			answered := f.hold(f.a, idle("agent-1"))
			stopped := time.Now()
			stop(f.a)
			for what, answered := range map[string]<-chan pollAnswer{"held poll": answered, "next poll": f.send(t.Context(), f.a, idle("agent-1"))} {
				if got := f.answer(what, stopped, answered); len(got.Commands)+len(got.Cancel) != 0 {
					t.Errorf("%s: answered %+v, want nothing", what, got.PollResponse)
				}
			}
			id := f.create(f.b)
			if got := f.answer("poll with a command", stopped, f.send(t.Context(), f.a, idle("agent-1"))); !slices.Equal(got.ids(), []string{id}) {
				t.Errorf("answered %+v, want %s", got.PollResponse, id)
			}
		})
	}
}

// 기준 10: 알림 연결이 끊겼다가 돌아오면 다시 붙잡는다.
func TestPollIsHeldAgainAfterReconnect(t *testing.T) {
	f := newPollFixture(t)
	answered := f.hold(f.a, idle("agent-1"))
	cut := time.Now()
	if _, err := f.st.Pool().Exec(t.Context(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND application_name = 'liftoff-listen'`); err != nil {
		t.Fatal(err)
	}
	f.answer("held poll", cut, answered)
	f.eventually("the listeners are back", func() bool {
		var n int
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND application_name = 'liftoff-listen' AND query LIKE 'LISTEN%' AND state = 'idle'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 2
	})
	// 서버가 연결된 것을 알 때까지는 바로 답할 수 있다.
	f.eventually("the poll is held", func() bool {
		answered = f.hold(f.a, idle("agent-1"))
		select {
		case <-answered:
			return false
		case <-time.After(300 * time.Millisecond):
			return true
		}
	})
	created := time.Now()
	id := f.create(f.b)
	if got := f.answer("new command", created, answered); !slices.Equal(got.ids(), []string{id}) {
		t.Fatalf("answered %+v, want %s", got.PollResponse, id)
	}
}

// receiver는 받은 조회 명령마다 알리는 실제 에이전트를 s에 붙인다.
func (f *pollFixture) receiver(url string) <-chan time.Time {
	f.t.Helper()
	received := make(chan time.Time, 10)
	a := &agent.Agent{Server: agent.NewHTTPServer(url, f.token), InstanceID: "agent-1", Log: slog.New(slog.DiscardHandler),
		Proxy: observedProxy{received: received}}
	f.run(a)
	return received
}

// run은 시험이 끝날 때까지 에이전트를 돌린다.
func (f *pollFixture) run(a *agent.Agent) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.Run(ctx) }()
	f.t.Cleanup(func() { cancel(); <-done })
}

// observedProxy는 조회 명령을 실행한 때를 알리고 실패로 답한다.
type observedProxy struct {
	agent.ProxyDriver
	received chan<- time.Time
}

func (p observedProxy) Instance(context.Context) (string, error) {
	p.received <- time.Now()
	return "", errors.New("no proxy")
}

// 기준 10: 알림이 끊겨 있으면 1초, 끊긴 것을 아직 모르면 붙잡는 시간(5초)에 1초를 더한 안에 새 명령을 받는다.
func TestAgentReceivesCommandsWithoutSignals(t *testing.T) {
	for name, tc := range map[string]struct {
		known bool
		limit time.Duration
	}{"known": {true, time.Second}, "unknown": {false, 6 * time.Second}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPollFixture(t)
			if tc.known {
				f.a.stopListening()
			}
			received := f.receiver(f.a.url)
			f.eventually("the agent polls", func() bool { return f.reported().instance == "agent-1" })
			created := time.Now()
			// 알림 없이 만든 명령이다.
			if _, err := f.b.st.Pool().Exec(t.Context(), `INSERT INTO commands (machine_id, app_id, generation, kind, payload) VALUES ($1, $2, $3, 'observe', '{}')`,
				f.machine, f.app.ID, f.generation()); err != nil {
				t.Fatal(err)
			}
			select {
			case at := <-received:
				t.Logf("received after %s", at.Sub(created))
			case <-time.After(tc.limit + 3*time.Second):
				t.Fatalf("the command was not received within %s", tc.limit)
			}
		})
	}
}

// 기준 7: 붙잡힌 요청(5초) 다음의 요청이 제한 시간(10초)까지 멈췄다가 실패해도 침묵 한도(20초) 안에 다시 보고한다.
// 도는 빌드를 잃은 것으로 보지 않는다.
func TestStalledPollAfterHeldPollKeepsAgent(t *testing.T) {
	t.Parallel()
	f := newPollFixture(t)
	f.a.q.CommandSilence = queue.DefaultCommandSilence
	id := f.startBuild()
	held, stalled, resumed := make(chan time.Time, 1), make(chan time.Time, 1), make(chan time.Time, 1)
	var polls int // 빌드를 받은 뒤의 폴링. 에이전트는 폴링을 하나씩 보낸다.
	started := make(chan struct{})
	upstream := f.a.api.Handler()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/v1/poll" {
			upstream.ServeHTTP(w, r)
			return
		}
		select {
		case <-started:
			polls++
		default:
		}
		switch polls {
		case 2:
			// 앞 요청이 붙잡혔다가 끝났다. 이 요청은 서버에 닿지 못한다.
			stalled <- time.Now()
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		case 1:
			held <- time.Now()
		case 3:
			resumed <- time.Now()
		}
		upstream.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { relay.CloseClientConnections(); relay.Close() })
	f.run(&agent.Agent{Server: agent.NewHTTPServer(relay.URL, f.token), InstanceID: "agent-1", Log: slog.New(slog.DiscardHandler),
		Builder: heldBuild{started, make(chan struct{})}})
	lost := make(chan error, 1)
	go func() { _, err := f.a.q.WaitCommand(t.Context(), id); lost <- err }()

	wait := func(what string, c <-chan time.Time) time.Time {
		t.Helper()
		select {
		case at := <-c:
			return at
		case err := <-lost:
			t.Fatalf("%s: the running build was given up: %v", what, err)
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: did not happen", what)
		}
		return time.Time{}
	}
	first := wait("the held poll", held)
	if waited := wait("the stalled poll", stalled).Sub(first); waited < 4*time.Second {
		t.Fatalf("the poll before the stalled one was held for %s, want 5s", waited)
	}
	silent := f.reported().seen
	wait("the next poll", resumed)
	f.eventually("the agent reports again", func() bool { return f.reported().seen.After(silent) })
	gap := f.reported().seen.Sub(silent)
	t.Logf("silent for %s", gap)
	if gap >= queue.DefaultCommandSilence {
		t.Errorf("the agent was silent for %s, want less than %s", gap, queue.DefaultCommandSilence)
	}
	select {
	case err := <-lost:
		t.Errorf("the running build was given up: %v", err)
	case <-time.After(2 * time.Second):
	}
}
