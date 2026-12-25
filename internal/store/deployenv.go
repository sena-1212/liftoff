package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/appenv"
)

// ErrDeploymentNotRunning은 그 명령이나 빌드가 진행 중이 아니라 환경 변수를 줄 수 없다는 뜻이다.
var ErrDeploymentNotRunning = errors.New("store: the deployment work is not running")

// DeploymentEnv는 배포가 고정한 환경 변수다. 비운 버전이면 Vars가 비어 있다.
type DeploymentEnv struct {
	AppID, DeploymentID int64
	Vars                []appenv.Var
}

// 명령이나 외부 빌드 b의 배포가 고정한 변수와, 지금 줘도 되는지를 읽는다. 빌드의 조건은 sqlSourceBuild와 같다.
const sqlDeploymentEnv = `
	SELECT a.id, d.id, coalesce(e.vars, '[]'),
	       b.active AND d.status = 'running' AND a.generation = d.generation AND
	       CASE WHEN b.build THEN d.build_finished_at IS NULL AND ` + SQLBuildAttempt + ` = b.generation ELSE a.generation = b.generation END
	FROM b JOIN deployments d ON d.id = b.deployment_id JOIN apps a ON a.id = d.app_id
	LEFT JOIN app_env_versions e ON e.id = d.env_version_id
	WHERE a.owner_id IS NOT NULL`

// AgentEnv는 빌드·실행 명령의 배포가 고정한 환경 변수를 찾는다.
// 그 머신의 사용자 앱 명령이 아니면 ErrNotFound, 그 에이전트가 받아 진행 중인 것이 아니면 ErrDeploymentNotRunning이다.
func (s *Store) AgentEnv(ctx context.Context, machineID int64, commandID, instanceID string) (DeploymentEnv, error) {
	return s.deploymentEnv(ctx, `WITH b AS (SELECT deployment_id, generation, kind = 'build' AS build,
		agent_instance_id = $3 AND (status = 'started' OR (kind = 'start' AND status = 'delivered')) AS active
		FROM commands WHERE id = $1 AND machine_id = $2 AND kind IN ('build', 'start'))`, commandID, machineID, instanceID)
}

// ExternalBuildEnv는 외부 빌드의 배포가 고정한 환경 변수를 찾는다. 그 ID가 아직 기록되지 않았거나 끝났으면 ErrNotFound다.
func (s *Store) ExternalBuildEnv(ctx context.Context, buildID string) (DeploymentEnv, error) {
	return s.deploymentEnv(ctx, `WITH b AS (SELECT d.id AS deployment_id, `+SQLBuildAttempt+` AS generation, true AS build, true AS active
		FROM deployments d WHERE d.external_build_id = $1)`, buildID)
}

func (s *Store) deploymentEnv(ctx context.Context, work string, args ...any) (DeploymentEnv, error) {
	var (
		env     DeploymentEnv
		running *bool
	)
	err := s.pool.QueryRow(ctx, work+sqlDeploymentEnv, args...).Scan(&env.AppID, &env.DeploymentID, &env.Vars, &running)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return DeploymentEnv{}, ErrNotFound
	case err != nil:
		return DeploymentEnv{}, err
	case running == nil || !*running:
		return DeploymentEnv{}, ErrDeploymentNotRunning
	}
	return env, nil
}
