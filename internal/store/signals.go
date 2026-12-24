package store

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Signal은 서버끼리 PostgreSQL 알림으로 주고받는 신호다. 기다리는 쪽을 깨우기만 하고, 판단은 DB를 다시 읽어 한다.
// 버전이 다른 서버와도 주고받으므로 값의 뜻을 바꾸지 않는다.
type Signal string

const (
	SignalWork   Signal = "work"   // Runner가 찾을 일이 생겼다
	SignalAccess Signal = "access" // 저장소 접근 확인을 요청했다
	SignalBuilds Signal = "builds" // 멈춰야 할 외부 빌드가 생겼을 수 있다

	commandSignal = "command:"
	machineSignal = "machine:"
)

// SignalCommand는 명령의 결과가 왔다는 신호다.
func SignalCommand(id string) Signal { return Signal(commandSignal + id) }

// SignalMachine은 머신에 넘길 명령이 생겼거나 취소됐다는 신호다.
func SignalMachine(id int64) Signal { return Signal(machineSignal + strconv.FormatInt(id, 10)) }

// NotifySQL은 payload(SQL 식)를 알리는 식이다. 결과는 text라 CASE에 넣을 수 있다.
func NotifySQL(payload string) string {
	return `pg_notify('` + signalChannel + `', ` + payload + `)::text`
}

const signalChannel = "liftoff"

// Notify는 tx가 커밋되면 신호를 보낸다. 되돌려지면 가지 않는다.
func Notify(ctx context.Context, tx interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, signals ...Signal) error {
	_, err := tx.Exec(ctx, `SELECT `+NotifySQL(`s`)+` FROM unnest($1::text[]) s`, signals)
	return err
}

const (
	defaultListenCheck   = 30 * time.Second
	defaultListenTimeout = 5 * time.Second
	listenRetryMin       = 500 * time.Millisecond
	listenRetryMax       = 5 * time.Second
)

type subscription struct{ ch chan struct{} }

// signals는 받은 신호를 이 서버에서 기다리는 쪽에 나눠 준다.
type signals struct {
	mu   sync.Mutex
	subs map[Signal]map[*subscription]struct{}
	lost chan struct{} // 신호를 받는 동안 열려 있다. 받지 않으면 nil이다
}

// closed는 늘 닫혀 있는 채널이다.
var closed = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

func (s *signals) untilLost() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost == nil {
		return closed
	}
	return s.lost
}

func (s *signals) connected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost = make(chan struct{})
}

func (s *signals) disconnected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.lost)
	s.lost = nil
}

func (s *signals) subscribe(sig Signal) (<-chan struct{}, func()) {
	sub := &subscription{ch: make(chan struct{}, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subs == nil {
		s.subs = map[Signal]map[*subscription]struct{}{}
	}
	if s.subs[sig] == nil {
		s.subs[sig] = map[*subscription]struct{}{}
	}
	s.subs[sig][sub] = struct{}{}
	return sub.ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.subs[sig], sub)
		if len(s.subs[sig]) == 0 {
			delete(s.subs, sig)
		}
	}
}

// wake는 쌓이지 않게 하나만 남긴다. 받는 쪽이 읽는 중이어도 다음에 한 번 더 깬다.
func (sub *subscription) wake() {
	select {
	case sub.ch <- struct{}{}:
	default:
	}
}

// deliver는 모르는 신호를 SignalWork로 본다. 다음 버전의 서버가 보낸 것일 수 있다.
func (s *signals) deliver(sig Signal) {
	known := sig == SignalWork || sig == SignalAccess || sig == SignalBuilds ||
		strings.HasPrefix(string(sig), commandSignal) || strings.HasPrefix(string(sig), machineSignal)
	if !known {
		sig = SignalWork
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for sub := range s.subs[sig] {
		sub.wake()
	}
}

func (s *signals) wakeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, subs := range s.subs {
		for sub := range subs {
			sub.wake()
		}
	}
}

// Subscribe는 sig가 올 때 깨우는 채널과 그만 받는 함수를 돌려준다. 여러 번 와도 한 번으로 합쳐질 수 있다.
// Listen이 연결돼 있지 않으면 오지 않으므로, 부른 쪽은 늘 시간을 정해 DB를 다시 읽는다.
func (s *Store) Subscribe(sig Signal) (<-chan struct{}, func()) { return s.signals.subscribe(sig) }

// ListenLost는 Listen의 연결이 끊기면 닫히는 채널을 돌려준다. 연결돼 있지 않으면 이미 닫혀 있다.
func (s *Store) ListenLost() <-chan struct{} { return s.signals.untilLost() }

// Listen은 ctx가 끝날 때까지 풀과 따로 연 연결 하나로 신호를 받는다. 끊기면 다시 연결하고 기다리던 쪽을 모두 깨운다.
func (s *Store) Listen(ctx context.Context, log *slog.Logger) {
	delay := listenRetryMin
	down := false
	for ctx.Err() == nil {
		connected, err := s.listenOnce(ctx, func() {
			if down {
				log.Info("listening for database notifications again")
				down = false
			}
		})
		if ctx.Err() != nil {
			return
		}
		if connected {
			delay = listenRetryMin
		}
		if !down {
			log.Warn("lost the connection for database notifications; work is found by periodic reads until it is back", "error", err)
			down = true
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, listenRetryMax)
	}
}

// listenOnce는 연결 하나가 끊길 때까지 신호를 나눠 준다. 연결했으면 true다.
func (s *Store) listenOnce(ctx context.Context, onConnect func()) (connected bool, err error) {
	conn, err := s.listenConn(ctx)
	if err != nil {
		return false, err
	}
	s.signals.connected()
	defer func() {
		s.signals.disconnected()
		// 응답 없는 연결을 닫느라 다시 연결하는 것이 늦어지지 않게 한다.
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closing)
	}()
	onConnect()
	s.signals.wakeAll() // 연결되기 전의 신호는 받지 못했다.
	for {
		wait, cancel := context.WithTimeout(ctx, s.listenCheck)
		n, err := conn.WaitForNotification(wait)
		quiet := wait.Err() != nil
		cancel()
		switch {
		case n != nil:
			s.signals.deliver(Signal(n.Payload))
		case ctx.Err() != nil:
			return true, ctx.Err()
		case !quiet:
			return true, err
		}
		if err == nil {
			continue
		}
		// 한동안 조용했다. 상대가 사라진 연결은 읽기만 해서는 알 수 없다.
		check, cancel := context.WithTimeout(ctx, s.listenTimeout)
		err = conn.Ping(check)
		cancel()
		if err != nil {
			return true, err
		}
	}
}

func (s *Store) listenConn(ctx context.Context) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, s.listenTimeout)
	defer cancel()
	cfg := s.conn.Copy()
	if cfg.RuntimeParams["application_name"] == "" {
		cfg.RuntimeParams["application_name"] = "liftoff-listen"
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err = setUnsetTimeouts(serverParams)(ctx, conn); err == nil {
		_, err = conn.Exec(ctx, `LISTEN `+signalChannel)
	}
	if err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return conn, nil
}
