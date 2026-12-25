package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/secretbox"
)

// ErrAppDeleting은 삭제를 요청한 앱이라 바꿀 수 없다는 뜻이다.
var ErrAppDeleting = errors.New("store: the app is being deleted")

const (
	// SQLAppEnv와 SQLAppBuildEnv는 앱 a에 저장된 변수의 전체 지문과 빌드 지문이다. 변수가 없으면 빈 문자열이다.
	SQLAppEnv      = `coalesce((SELECT e.fingerprint FROM app_env_versions e WHERE e.id = a.env_version_id), '')`
	SQLAppBuildEnv = `coalesce((SELECT e.build_fingerprint FROM app_env_versions e WHERE e.id = a.env_version_id), '')`
	// SQLServingEnv는 앱 a가 서비스 중인 배포가 쓰는 변수의 지문이다.
	SQLServingEnv = `coalesce((SELECT e.fingerprint FROM deployments s JOIN app_env_versions e ON e.id = s.env_version_id WHERE s.id = a.serving_deployment_id), '')`
	// SQLEnvUnapplied는 앱 a의 서비스 중인 버전에 적용되지 않은 변경이 있는지다. 서비스 중인 버전이 없으면 거짓이다.
	SQLEnvUnapplied = `(a.serving_deployment_id IS NOT NULL AND ` + SQLAppEnv + ` <> ` + SQLServingEnv + `)`
	// SQLEnvBase는 앱 a의 환경 변수 변경이 커밋과 이미지를 따르는 배포의 ID다. 서비스 중인 버전이고, 없으면 재개하려던 버전이다. 둘 다 없으면 NULL이다.
	SQLEnvBase = `coalesce(a.serving_deployment_id, CASE WHEN a.restore_wanted THEN a.restore_deployment_id END)`
	// SQLEnvBaseImageFits는 그 배포의 이미지를 저장된 변수로 다시 빌드하지 않고 쓸 수 있는지다.
	SQLEnvBaseImageFits = `EXISTS (SELECT 1 FROM deployments s LEFT JOIN app_env_versions e ON e.id = s.env_version_id
	     WHERE s.id = ` + SQLEnvBase + ` AND coalesce(s.image, '') <> '' AND coalesce(e.build_fingerprint, '') = ` + SQLAppBuildEnv + `)`
	// sqlEnvBaseHasImage는 그 배포에 다시 띄울 이미지가 있는지다.
	sqlEnvBaseHasImage = `EXISTS (SELECT 1 FROM deployments s WHERE s.id = ` + SQLEnvBase + ` AND coalesce(s.image, '') <> '')`
	// sqlEnvNeedsBuild는 앱 a의 환경 변수 변경 d를 빌드해야 하는지다. 메뉴에서 고른 방법을 따르고, 고르지 않았으면 일반 변수가 바뀌었을 때 빌드한다.
	sqlEnvNeedsBuild = `(NOT ` + sqlEnvBaseHasImage + ` OR coalesce(d.rebuild, NOT ` + SQLEnvBaseImageFits + `))`
	// SQLStartEnv는 앱 a의 배포 d가 시작할 때 고정할 환경 변수의 버전이다.
	SQLStartEnv = `(CASE WHEN d.kind IN ` + sqlSourceEnvKinds + ` THEN (SELECT s.env_version_id FROM deployments s WHERE s.id = d.source_deployment_id)
	     ELSE a.env_version_id END)`
	// sqlEnvDeploying은 앱 a에 지금 저장된 변수를 쓰는 배포가 대기 중이거나 진행 중인지다.
	sqlEnvDeploying = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status IN ('queued', 'running', 'verifying')
	     AND coalesce((SELECT e.fingerprint FROM app_env_versions e WHERE e.id = CASE WHEN d.status = 'queued' THEN ` + SQLStartEnv + ` ELSE d.env_version_id END), '') = ` + SQLAppEnv + `)`
	// SQLStartPort는 그때 고정할 포트다. PORT 변수가 없으면 앱을 만들 때 정한 포트다.
	SQLStartPort = `coalesce((SELECT e.port FROM app_env_versions e WHERE e.id = ` + SQLStartEnv + `), a.port)`
)

// AppEnv는 주인의 앱 ID와 저장된 변수를 돌려준다. 없거나 삭제가 끝난 앱이면 ErrNotFound다.
func (s *Store) AppEnv(ctx context.Context, owner int64, name string) (int64, appenv.Version, error) {
	var (
		id int64
		v  appenv.Version
	)
	err := s.pool.QueryRow(ctx, `SELECT a.id, coalesce(e.vars, '[]'), coalesce(e.fingerprint, ''), coalesce(e.build_fingerprint, ''), e.port
		FROM apps a LEFT JOIN app_env_versions e ON e.id = a.env_version_id
		WHERE a.owner_id = $1 AND a.name = $2 AND a.delete_finished_at IS NULL`, owner, name).
		Scan(&id, &v.Vars, &v.Fingerprint, &v.BuildFingerprint, &v.Port)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return id, v, err
}

// SaveAppEnv는 주인의 앱에 저장된 변수에 change를 합쳐 새 버전으로 저장한다. 배포는 만들지 않는다.
// 앱이 없으면 ErrNotFound, 삭제 중이면 ErrAppDeleting, 넣을 수 없는 변수가 있으면 *appenv.Error다.
func (s *Store) SaveAppEnv(ctx context.Context, box *secretbox.Box, owner, appID int64, name string, change appenv.Change) (appenv.Version, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return appenv.Version{}, err
	}
	defer tx.Rollback(ctx)
	var (
		versionID *int64
		deleting  bool
		current   appenv.Version
	)
	err = tx.QueryRow(ctx, `SELECT env_version_id, deleted_at IS NOT NULL FROM apps
		WHERE id = $1 AND owner_id = $2 AND name = $3 AND delete_finished_at IS NULL FOR NO KEY UPDATE`, appID, owner, name).Scan(&versionID, &deleting)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return appenv.Version{}, ErrNotFound
	case err != nil:
		return appenv.Version{}, err
	case deleting:
		return appenv.Version{}, ErrAppDeleting
	}
	if versionID != nil {
		if err := tx.QueryRow(ctx, `SELECT vars, fingerprint, build_fingerprint, port FROM app_env_versions WHERE id = $1`, *versionID).
			Scan(&current.Vars, &current.Fingerprint, &current.BuildFingerprint, &current.Port); err != nil {
			return appenv.Version{}, err
		}
	}
	next, err := appenv.Apply(box, appID, current, change)
	if err != nil {
		return appenv.Version{}, err
	}
	if next.Fingerprint == current.Fingerprint {
		return current, nil
	}
	if err := s.setAppEnv(ctx, tx, appID, next); err != nil {
		return appenv.Version{}, err
	}
	if versionID != nil {
		if _, err := tx.Exec(ctx, `UPDATE app_env_versions e SET `+sqlClearEnv+`
			WHERE e.id = $1 AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = $2 AND d.env_version_id = e.id)`,
			*versionID, appID, s.Now()); err != nil {
			return appenv.Version{}, err
		}
	}
	// 자리를 기다리던 배포가 새 값으로는 빌드하지 않아도 될 수 있다.
	if err := Notify(ctx, tx, SignalWork); err != nil {
		return appenv.Version{}, err
	}
	return next, tx.Commit(ctx)
}

// setAppEnv는 v를 앱에 저장된 버전으로 적는다. 변수가 없으면 버전을 만들지 않고 NULL로 둔다.
func (s *Store) setAppEnv(ctx context.Context, tx pgx.Tx, appID int64, v appenv.Version) error {
	if len(v.Vars) == 0 {
		_, err := tx.Exec(ctx, `UPDATE apps SET env_version_id = NULL WHERE id = $1`, appID)
		return err
	}
	_, err := tx.Exec(ctx, `WITH v AS (
			INSERT INTO app_env_versions (app_id, vars, fingerprint, build_fingerprint, port, created_at)
			VALUES ($1, $2, $3, $4, $5, coalesce($6::timestamptz, now())) RETURNING id)
		UPDATE apps SET env_version_id = v.id FROM v WHERE apps.id = $1`,
		appID, v.Vars, v.Fingerprint, v.BuildFingerprint, v.Port, s.Now())
	return err
}

// sqlClearEnv는 버전의 변수를 비운다. 비운 시각은 변수가 없던 버전과 구별하는 데 쓴다. $3은 시험 시각이다.
const sqlClearEnv = `vars = '[]', cleared_at = coalesce($3::timestamptz, now())`

// ClearAppEnv는 keep에 없는 앱의 버전을 모두 비운다. 앱 행을 잠근 뒤 부른다.
func (s *Store) ClearAppEnv(ctx context.Context, tx pgx.Tx, appID int64, keep []int64) error {
	_, err := tx.Exec(ctx, `UPDATE app_env_versions SET `+sqlClearEnv+`
		WHERE app_id = $1 AND cleared_at IS NULL AND id <> ALL(coalesce($2::bigint[], '{}'))`, appID, keep, s.Now())
	return err
}

// PruneDeletedEnv는 삭제가 끝난 앱에 남은 환경 변수를 비우고 비운 버전의 수를 돌려준다. 이 기능 전의 서버가 끝낸 삭제가 남길 수 있다.
func (s *Store) PruneDeletedEnv(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE app_env_versions e SET vars = '[]', cleared_at = coalesce($1::timestamptz, now())
		FROM apps a WHERE a.id = e.app_id AND a.delete_finished_at IS NOT NULL AND e.cleared_at IS NULL`, s.Now())
	return tag.RowsAffected(), err
}
