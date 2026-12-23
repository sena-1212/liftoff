package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrBuildNotRunning은 빌드가 끝났거나 취소됐거나 다른 서버가 넘겨받아 저장소 자격 증명이나 로그 토큰을 줄 수 없을 때 돌려준다.
var ErrBuildNotRunning = errors.New("store: the build is not running")

// sqlSourceBuild는 빌드 시도 b(deployment_id, generation, active)의 앱과, 그 빌드가 지금 실행 중인지를 읽는다. $1은 시험 시각이다.
// 토큰 API로 등록한 앱은 자격 증명 없이 소스를 받으므로 찾지 않는다.
const sqlSourceBuild = `
	SELECT a.id, a.github_repo_id, a.github_installation_id, a.repo_full_name, coalesce($1::timestamptz, clock_timestamp()),
	       b.active AND d.status = 'running' AND d.build_finished_at IS NULL AND d.generation = b.generation AND a.generation = b.generation
	FROM b JOIN deployments d ON d.id = b.deployment_id JOIN apps a ON a.id = d.app_id
	WHERE a.owner_id IS NOT NULL`

// AgentSourceBuild는 에이전트의 빌드 명령이 받을 저장소를 찾는다. 그 머신의 사용자 앱 빌드 명령이 아니면 ErrNotFound,
// 이 인스턴스가 실행 중인 빌드가 아니면 ErrBuildNotRunning이다.
func (s *Store) AgentSourceBuild(ctx context.Context, machineID int64, commandID, instanceID string) (AccessCheck, error) {
	return s.sourceBuild(ctx, `WITH b AS (SELECT deployment_id, generation, status = 'started' AND agent_instance_id = $4 AS active
		FROM commands WHERE id = $2 AND machine_id = $3 AND kind = 'build')`, commandID, machineID, instanceID)
}

// ExternalSourceBuild는 외부 빌드가 받을 저장소를 찾는다. 그 ID로 기록된 사용자 앱의 빌드가 없으면 ErrNotFound다. 빌드를 시작한
// 서버가 ID를 기록하기 전이거나, 끝난 것을 확인하고 ID를 비운 뒤다.
func (s *Store) ExternalSourceBuild(ctx context.Context, buildID string) (AccessCheck, error) {
	return s.sourceBuild(ctx, `WITH b AS (SELECT id AS deployment_id, generation, true AS active FROM deployments WHERE external_build_id = $2)`, buildID)
}

func (s *Store) sourceBuild(ctx context.Context, build string, args ...any) (AccessCheck, error) {
	var (
		c       AccessCheck
		running *bool
	)
	err := s.pool.QueryRow(ctx, build+sqlSourceBuild, append([]any{s.Now()}, args...)...).Scan(
		&c.AppID, &c.RepoID, &c.InstallationID, &c.FullName, &c.Started, &running)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessCheck{}, ErrNotFound
	}
	if err != nil {
		return AccessCheck{}, err
	}
	if running == nil || !*running {
		return AccessCheck{}, ErrBuildNotRunning
	}
	return c, nil
}

// ExternalLogToken은 외부 빌드가 자기 시도의 로그에 덧붙일 새 토큰을 만든다. 로그를 아직 시작하지 않았으면 시작하고, 앞서 만든
// 토큰은 더 쓸 수 없다. 오류는 ExternalSourceBuild와 같다. 토큰 API로 등록한 앱의 빌드도 로그를 보내므로 앱의 주인은 보지 않는다.
func (s *Store) ExternalLogToken(ctx context.Context, buildID string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var (
		ref        BuildLogRef
		generation int64
		running    bool
	)
	// 앱 행을 잠근 뒤에 배포를 읽어, 그사이 취소되거나 다른 서버가 넘겨받은 빌드에 토큰을 주지 않는다.
	err = tx.QueryRow(ctx, `SELECT generation FROM apps WHERE id = (SELECT app_id FROM deployments WHERE external_build_id = $1)
		FOR NO KEY UPDATE`, buildID).Scan(&generation)
	if err == nil {
		err = tx.QueryRow(ctx, `SELECT id, coalesce(generation, 0),
			coalesce(status = 'running' AND build_finished_at IS NULL AND generation = $2, false)
			FROM deployments WHERE external_build_id = $1`, buildID, generation).Scan(&ref.DeploymentID, &ref.Generation, &running)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if !running {
		return "", ErrBuildNotRunning
	}
	token, err := s.StartBuildLog(ctx, tx, ref.DeploymentID, ref.Generation)
	if err != nil {
		return "", err
	}
	if token == "" { // 그사이 더 새 시도가 시작했다.
		return "", ErrBuildNotRunning
	}
	return token, tx.Commit(ctx)
}
