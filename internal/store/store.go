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
	// ErrNotFound는 찾는 행이 없을 때 돌려준다.
	ErrNotFound = errors.New("store: not found")
	// ErrAppNameTaken은 같은 이름의 앱이 이미 있을 때 돌려준다.
	ErrAppNameTaken = errors.New("store: app name already taken")
	// ErrDuplicateDelivery는 이미 처리한 전달 ID의 웹훅일 때 돌려준다.
	ErrDuplicateDelivery = errors.New("store: webhook delivery already processed")
)

// 연결마다 거는 제한 시간이다. PostgreSQL은 셋 다 기본값이 0(제한 없음)이다.
// 연결 직후 값이 0인 설정에만 건다. 연결 문자열·options=-c·ALTER ROLE/DATABASE ... SET으로
// 운영팀이 정한 값은 그대로 둔다. 시험은 값을 줄여 쓴다.
// 세션 값으로 걸므로 DB 연결 하나가 세션 하나라는 전제다. 트랜잭션 모드 풀러(PgBouncer 등)를 앞에 두면
// 세션이 여러 클라이언트에 나뉘어 값이 새거나 걸리지 않으므로, 그때는 ALTER ROLE ... SET으로 건다.
// 마이그레이션은 세션 잠금(goose)도 쓰므로 풀러를 두더라도 DB에 직접 또는 세션 모드로 연결해야 한다.
var (
	// serverParams는 서버가 요청을 처리하는 연결 풀에 건다.
	serverParams = map[string]string{
		"statement_timeout":                   "15s",
		"lock_timeout":                        "10s",
		"idle_in_transaction_session_timeout": "60s",
	}
	// migrationParams는 마이그레이션 전용 연결에 건다. 마이그레이션은 요청보다 오래 걸릴 수 있다.
	migrationParams = map[string]string{
		"statement_timeout": "1h",
		"lock_timeout":      "10s",
	}
)

// defaultMaxConns는 연결 문자열에 pool_max_conns가 없을 때 서버 인스턴스 하나가 여는 최대 연결 수다.
// pgxpool의 기본값(4와 CPU 수 중 큰 값)은 작은 VM에서 4라서, 동시 배포·유지보수의 명령 대기 조회와 차례 임대 갱신,
// 에이전트 폴링이 연결을 기다리다 임대 갱신이 밀릴 수 있다. 8은 가장 작은 Cloud SQL 등급(db-f1-micro, 최대 25)에서
// 서버 두 대와 마이그레이션 연결, 관리용 접속을 더해도 한도 안에 든다. 더 큰 DB에서는 연결 문자열로 늘린다.
const defaultMaxConns = 8

// defaultPingTimeout은 연결 문자열에 pool_ping_timeout이 없을 때, 쉬던 연결을 꺼내며 살아 있는지 확인하는 제한 시간이다.
// pgxpool의 기본값은 제한 없음이라, 응답 없이 죽은 연결을 꺼낸 호출이 새 연결로 넘어가지 못한다.
const defaultPingTimeout = 2 * time.Second

// poolConfig는 연결 문자열로 풀 설정을 만든다. 연결 문자열(서비스 파일 포함)이 pool_max_conns나 pool_ping_timeout을
// 정하지 않았으면 위의 기본값을 쓴다. 정했는지는 pgx가 해석한 결과로 본다. pgxpool.ParseConfig는 그 키를 해석한 뒤 지우므로
// 같은 문자열을 pgx.ParseConfig로 한 번 더 해석해 확인한다.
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
	return cfg, nil
}

// Clock은 시험에서만 시각을 지정한다. nil이면 SQL에서 DB 시각을 쓴다.
type Clock interface {
	Now() *time.Time
}

// Store는 연결 풀을 감싼다. 여러 고루틴이 함께 써도 된다.
type Store struct {
	Clock Clock
	pool  *pgxpool.Pool
	// conn은 연결 문자열을 해석한 연결 설정이다. 마이그레이션 연결이 복사해 쓴다.
	conn *pgx.ConnConfig
}

// Now는 SQL의 시각 인자다. Clock은 Store를 공유하기 전에 설정한다.
func (s *Store) Now() *time.Time {
	if s.Clock == nil {
		return nil
	}
	return s.Clock.Now()
}

// Open은 DB에 연결하고 연결을 확인한다.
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
	return &Store{pool: pool, conn: conn}, nil
}

// setUnsetTimeouts는 연결 직후 params 중 현재 값이 0(설정되지 않음)인 것만 세션 값으로 거는 함수를 돌려준다.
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

// migrationDB는 마이그레이션만 쓰고 닫는 연결을 연다. 서버 풀과 같은 연결 설정에서 시작해
// 서버용 제한 시간 대신 마이그레이션용 제한 시간을 건다.
func (s *Store) migrationDB() *sql.DB {
	return stdlib.OpenDB(*s.conn.Copy(), stdlib.OptionAfterConnect(setUnsetTimeouts(migrationParams)))
}

// Pool은 연결 풀을 돌려준다. 트랜잭션이 필요한 패키지(queue)가 쓴다.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Close는 연결 풀을 닫는다.
func (s *Store) Close() { s.pool.Close() }

// Migrate는 바이너리에 포함된 마이그레이션을 끝까지 적용한다.
// 서버 여러 대가 동시에 시작해도 한 대만 적용하도록 세션 잠금을 쓴다.
func (s *Store) Migrate(ctx context.Context) error { return s.migrate(ctx, 0) }

// migrate는 version까지(0이면 끝까지) 적용한다. 0이 아닌 값은 이전 스키마의 데이터를 만드는 시험이 쓴다.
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
