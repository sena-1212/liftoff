// Package store는 Liftoff의 PostgreSQL 저장소다.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

var (
	ErrNotFound          = errors.New("store: not found")
	ErrAppNameTaken      = errors.New("store: app name already taken")
	ErrDuplicateDelivery = errors.New("store: webhook delivery already processed")
)

// 연결마다 거는 제한 시간. 연결 문자열이나 ALTER ROLE로 정한 값은 그대로 둔다.
// 세션 값이라 트랜잭션 모드 풀러(PgBouncer 등)를 앞에 두면 새거나 걸리지 않는다.
var (
	serverParams = map[string]string{
		"statement_timeout":                   "15s",
		"lock_timeout":                        "10s",
		"idle_in_transaction_session_timeout": "60s",
	}
	migrationParams = map[string]string{
		"statement_timeout": "1h",
		"lock_timeout":      "10s",
	}
)

// 서버 하나가 여는 최대 연결 수의 기본값. pgxpool의 기본값(4)이면 임대 갱신이 밀릴 수 있다.
// Listen의 연결까지 서버마다 6개로, 가장 작은 Cloud SQL(최대 25, 예약 3)에서 서버 세 대와 관리용 접속이 함께 쓸 수 있는 값이다.
const defaultMaxConns = 5

// 쉬던 연결을 확인하는 제한 시간. pgxpool의 기본값은 제한이 없다.
const defaultPingTimeout = 2 * time.Second

// 이보다 오래 쉰 연결은 끊겼을 수 있어 쓰기 전에 확인한다. 폴링은 실패해도 에이전트가 곧 다시 묻고 5초마다 오므로 더 오래 쉰 것만 확인한다.
const (
	pingAfterIdle     = time.Second
	pollPingAfterIdle = 6 * time.Second
)

type pollKey struct{}

// PollContext는 폴링과 상태 보고의 조회에 쓰는 ctx를 돌려준다. 쉰 연결을 덜 확인해 트랜잭션을 줄인다.
func PollContext(ctx context.Context) context.Context { return context.WithValue(ctx, pollKey{}, true) }

func shouldPing(ctx context.Context, p pgxpool.ShouldPingParams) bool {
	if ctx.Value(pollKey{}) != nil {
		return p.IdleDuration > pollPingAfterIdle
	}
	return p.IdleDuration > pingAfterIdle
}

// poolConfig는 연결 문자열로 풀 설정을 만들고, 정하지 않은 값에 기본값을 넣는다.
// pgxpool.ParseConfig는 해석한 키를 지우므로 pgx.ParseConfig로 정했는지 확인한다.
func poolConfig(databaseURL string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: parse database url: %w", err)
	}
	parsed, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: parse database url: %w", err)
	}
	if _, ok := parsed.RuntimeParams["pool_max_conns"]; !ok {
		cfg.MaxConns = defaultMaxConns
	}
	if _, ok := parsed.RuntimeParams["pool_ping_timeout"]; !ok {
		cfg.PingTimeout = defaultPingTimeout
	}
	cfg.ShouldPing = shouldPing
	if _, ok := parsed.RuntimeParams["jit"]; !ok {
		// 짧은 조회만 하므로 컴파일이 실행보다 오래 걸린다.
		cfg.ConnConfig.RuntimeParams["jit"] = "off"
	}
	return cfg, nil
}

// Clock은 시험에서만 시각을 지정한다. nil이면 DB 시각을 쓴다.
type Clock interface {
	Now() *time.Time
}

// Store는 연결 풀을 감싼다. 여러 고루틴이 함께 써도 된다.
type Store struct {
	Clock Clock
	pool  *pgxpool.Pool
	conn  *pgx.ConnConfig

	signals signals
	// Listen이 조용한 연결을 확인하는 주기와, 연결과 확인의 제한 시간. 시험이 줄인다.
	listenCheck, listenTimeout time.Duration
}

// Now는 SQL의 시각 인자다.
func (s *Store) Now() *time.Time {
	if s.Clock == nil {
		return nil
	}
	return s.Clock.Now()
}

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := poolConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	conn := cfg.ConnConfig.Copy()
	cfg.AfterConnect = setUnsetTimeouts(serverParams)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{pool: pool, conn: conn, listenCheck: defaultListenCheck, listenTimeout: defaultListenTimeout}, nil
}

// setUnsetTimeouts는 params 중 현재 값이 0인 것만 세션 값으로 건다.
func setUnsetTimeouts(params map[string]string) func(context.Context, *pgx.Conn) error {
	names := make([]string, 0, len(params))
	values := make([]string, 0, len(params))
	for k, v := range params {
		names = append(names, k)
		values = append(values, v)
	}
	return func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `
			SELECT set_config(n, v, false)
			FROM unnest($1::text[], $2::text[]) AS d(n, v)
			WHERE current_setting(n) = '0'`, names, values)
		if err != nil {
			return fmt.Errorf("store: set timeouts: %w", err)
		}
		return nil
	}
}

// migrationDB는 마이그레이션용 제한 시간을 건 연결을 연다.
func (s *Store) migrationDB() *sql.DB {
	return stdlib.OpenDB(*s.conn.Copy(), stdlib.OptionAfterConnect(setUnsetTimeouts(migrationParams)))
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) Close() { s.pool.Close() }

// Migrate는 마이그레이션을 끝까지 적용한다. 여러 서버가 함께 시작해도 세션 잠금으로 한 대만 적용한다.
func (s *Store) Migrate(ctx context.Context) error { return s.migrate(ctx, 0) }

// migrate는 version까지(0이면 끝까지) 적용한다.
func (s *Store) migrate(ctx context.Context, version int64) error {
	files, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	db := s.migrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, files, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("store: migrations: %w", err)
	}
	if version > 0 {
		_, err = provider.UpTo(ctx, version)
	} else {
		_, err = provider.Up(ctx)
	}
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return nil
}
