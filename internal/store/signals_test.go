package store_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// listen은 st가 신호를 받게 하고, 연결된 뒤에 돌아온다.
func listen(t *testing.T, st *store.Store) { listenWith(t, st, slog.DiscardHandler) }

func listenWith(t *testing.T, st *store.Store, log slog.Handler) {
	t.Helper()
	connected, unsubscribe := st.Subscribe("test")
	defer unsubscribe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); st.Listen(ctx, slog.New(log)) }()
	t.Cleanup(func() { cancel(); <-done })
	awaitSignal(t, connected, 10*time.Second, "the listener connects")
}

func awaitSignal(t *testing.T, c <-chan struct{}, within time.Duration, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(within):
		t.Fatalf("no signal within %s: %s", within, what)
	}
}

func drained(c <-chan struct{}) bool {
	select {
	case <-c:
		return false
	default:
		return true
	}
}

// 기준 2: 웹훅 push와 앱을 만들 때의 첫 배포, 접근 확인 요청은 다른 서버를 바로 깨운다.
func TestAcceptedWorkWakesOtherServers(t *testing.T) {
	st, dsn := storetest.New(t)
	ctx := t.Context()
	other, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	listen(t, st)
	if _, err := other.CreateApp(ctx, store.NewApp{Name: "blog", RepoURL: "/r", RepoKey: "/r", Branch: "main", Port: 80}); err != nil {
		t.Fatal(err)
	}
	u, err := other.SignInUser(ctx, 1, "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		signal store.Signal
		accept func() error
	}{
		{"push", store.SignalWork, func() error {
			_, err := other.CreateAutoDeployments(ctx, store.Push{DeliveryID: "1", RepoKey: "/r", Branch: "main", CommitSHA: "a"})
			return err
		}},
		{"user app", store.SignalWork, func() error {
			_, err := other.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "site", Branch: "main", Port: 80}, OwnerID: u.ID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "a", 3)
			return err
		}},
		{"access check", store.SignalAccess, func() error { return other.RequestAccessCheck(ctx, 2, nil) }},
	} {
		woken, unsubscribe := st.Subscribe(tc.signal)
		if err := tc.accept(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		awaitSignal(t, woken, 500*time.Millisecond, tc.name)
		unsubscribe()
	}
}

// 기준 9와 요구 1: 되돌린 트랜잭션의 신호는 가지 않고, 모르는 신호는 할 일로 본다.
func TestSignalFollowsItsTransaction(t *testing.T) {
	st, _ := storetest.New(t)
	ctx := t.Context()
	listen(t, st)
	command, stopCommand := st.Subscribe(store.SignalCommand("1"))
	defer stopCommand()
	work, stopWork := st.Subscribe(store.SignalWork)
	defer stopWork()

	undone := errors.New("undone")
	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
		return errors.Join(store.Notify(ctx, tx, store.SignalCommand("1")), undone)
	}); !errors.Is(err, undone) {
		t.Fatal(err)
	}
	// 신호는 커밋한 순서로 오므로, 뒤에 커밋한 것이 왔으면 앞의 것은 오지 않는다.
	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error { return store.Notify(ctx, tx, "from-a-later-version") }); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, work, 5*time.Second, "an unknown signal means work")
	if !drained(command) {
		t.Fatal("a signal arrived from a transaction that was rolled back")
	}
}

// warnings는 경고를 남긴 때를 채널로 알린다.
type warnings struct {
	slog.Handler
	at chan time.Time
}

func (w warnings) Enabled(context.Context, slog.Level) bool { return true }
func (w warnings) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn {
		w.at <- time.Now()
	}
	return nil
}

// 기준 8: 끊긴 LISTEN 연결은 다시 연결되고, 그사이의 신호를 놓쳤을 수 있으므로 기다리던 쪽을 모두 깨운다.
// 응답 없이 멈춘 연결은 점검 주기와 제한 시간을 더한 시간 안에 알아차린다.
func TestListenRecovers(t *testing.T) {
	for name, stalled := range map[string]bool{"cut": false, "stalled": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, dsn := storetest.New(t)
			st, db := storetest.OpenProxied(t, dsn)
			const check, limit = 500 * time.Millisecond, 500 * time.Millisecond
			st.SetListenTimes(check, limit)
			direct, err := store.Open(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(direct.Close)
			log := warnings{slog.DiscardHandler, make(chan time.Time, 10)}
			listenWith(t, st, log)
			woken, unsubscribe := st.Subscribe(store.SignalWork)
			defer unsubscribe()

			lost, within := time.Now(), time.Second
			if stalled {
				db.Stall()
				within += check + limit
			} else {
				db.Cut()
			}
			select {
			case at := <-log.at:
				if took := at.Sub(lost); took > within {
					t.Fatalf("noticed after %s, want at most %s", took, within)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("did not notice the lost connection")
			}
			if err := pgx.BeginFunc(t.Context(), direct.Pool(), func(tx pgx.Tx) error { return store.Notify(t.Context(), tx, store.SignalWork) }); err != nil {
				t.Fatal(err)
			}
			db.Restore()
			// 이미 다시 연결하는 중이었으면 그 시도가 끝나고(limit) 다음 간격이 지나야 한다.
			awaitSignal(t, woken, limit+3*time.Second, "the reconnected listener wakes everyone")
		})
	}
}

// 요구 5: 연결하지 못해도 기다리지 않고, 연결되면 신호를 받는다.
func TestListenStartsWithoutDatabase(t *testing.T) {
	_, dsn := storetest.New(t)
	st, db := storetest.OpenProxied(t, dsn)
	db.Cut()
	woken, unsubscribe := st.Subscribe(store.SignalWork)
	defer unsubscribe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); st.Listen(ctx, slog.New(slog.DiscardHandler)) }()
	<-db.Rejected()
	db.Restore()
	awaitSignal(t, woken, 5*time.Second, "connected")
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Listen did not stop")
	}
}

// LISTEN 연결은 서버마다 하나이고 구별되는 이름을 쓴다(운영에서 이름으로 찾는다).
func TestListenUsesOneNamedConnection(t *testing.T) {
	st, _ := storetest.New(t)
	listen(t, st)
	rows, err := st.Pool().Query(t.Context(), `SELECT query FROM pg_stat_activity WHERE datname = current_database() AND application_name = 'liftoff-listen'`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, []string{"LISTEN liftoff"}) {
		t.Fatalf("listening connections = %q, %v, want one", got, err)
	}
}
