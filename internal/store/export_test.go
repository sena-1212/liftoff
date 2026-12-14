package store

import (
	"context"
	"database/sql"
	"maps"
	"testing"
)

// MigrateTo는 version까지만 마이그레이션한다. 이전 스키마의 데이터를 만드는 시험이 쓴다.
func (s *Store) MigrateTo(ctx context.Context, version int64) error { return s.migrate(ctx, version) }

// MigrationDB는 마이그레이션이 쓰는 것과 같은 설정의 연결을 연다. 닫는 것은 부른 쪽이 한다.
func (s *Store) MigrationDB() *sql.DB { return s.migrationDB() }

// SetTimeouts는 시험 동안 서버 연결과 마이그레이션 연결의 제한 시간을 바꾸고 끝나면 되돌린다.
// nil이 아닌 값만 바꾼다. 전역 값을 바꾸므로 t.Parallel 시험에서 쓰지 않는다.
func SetTimeouts(t *testing.T, server, migration map[string]string) {
	t.Helper()
	oldServer, oldMigration := serverParams, migrationParams
	t.Cleanup(func() { serverParams, migrationParams = oldServer, oldMigration })
	if server != nil {
		serverParams = maps.Clone(server)
	}
	if migration != nil {
		migrationParams = maps.Clone(migration)
	}
}

// PoolConfig는 Open이 쓰는 풀 설정을 DB 연결 없이 만든다.
var PoolConfig = poolConfig
