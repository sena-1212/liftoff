package store

import (
	"context"
	"database/sql"
	"time"
)

// MigrateTo는 version까지만 마이그레이션한다. 이전 스키마의 데이터를 만드는 시험이 쓴다.
func (s *Store) MigrateTo(ctx context.Context, version int64) error { return s.migrate(ctx, version) }

// MigrationDB는 마이그레이션이 쓰는 것과 같은 설정의 연결을 연다. 닫는 것은 부른 쪽이 한다.
func (s *Store) MigrationDB() *sql.DB { return s.migrationDB() }

// SetListenTimes는 조용한 LISTEN 연결을 확인하는 주기와, 연결과 확인의 제한 시간을 줄인다.
func (s *Store) SetListenTimes(check, limit time.Duration) {
	s.listenCheck, s.listenTimeout = check, limit
}

// PoolConfig는 Open이 쓰는 풀 설정을 DB 연결 없이 만든다.
var PoolConfig = poolConfig

const (
	SQLSupersededKinds = sqlSupersededKinds
	SQLSourceEnvKinds  = sqlSourceEnvKinds
)

// KindLists는 성질이 적힌 종류 전체와, 이미지를 다시 쓰는 종류, 새 push가 건너뛰는 종류, 원본의 환경 변수를 쓰는 종류다.
func KindLists() (all, image, superseded, sourceEnv []string) {
	for kind, traits := range kinds {
		all = append(all, string(kind))
		if traits.reusesImage {
			image = append(image, string(kind))
		}
		if traits.superseded {
			superseded = append(superseded, string(kind))
		}
		if traits.usesSourceEnv {
			sourceEnv = append(sourceEnv, string(kind))
		}
	}
	return all, image, superseded, sourceEnv
}
