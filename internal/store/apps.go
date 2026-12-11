package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// App은 등록된 앱이다.
type App struct {
	ID                  int64
	Name                string
	RepoURL             string
	RepoKey             string
	Branch              string
	HealthPath          string
	Port                int
	ServingDeploymentID *int64
	ProxyMismatch       bool
	// AutoDeployPaused가 true면 push를 받아도 배포하지 않고 건너뜀으로 기록한다.
	AutoDeployPaused bool
	// DeployTimeoutSeconds와 StopTimeoutSeconds는 앱마다 정한 헬스체크 대기와 이전 컨테이너 종료 대기(초)다.
	// 0이면 정하지 않은 것이라 에이전트의 설정을 따른다.
	DeployTimeoutSeconds int
	StopTimeoutSeconds   int
	CreatedAt            time.Time
	// Container는 주기 점검이 마지막으로 본 서비스 중인 컨테이너의 상태다. 본 적이 없으면 nil이다.
	Container *ContainerCheck
}

// ContainerCheck는 주기 점검이 본 컨테이너 상태다.
type ContainerCheck struct {
	Name      string
	State     string
	CheckedAt time.Time
	// RestartAt은 마지막으로 restart 명령의 실행을 허락한 시각이다. 허락한 적이 없으면 nil이다.
	RestartAt *time.Time
}

// NewApp은 앱 등록에 필요한 값이다. 형식 검증은 호출하는 쪽에서 끝낸다.
type NewApp struct {
	Name       string
	RepoURL    string
	RepoKey    string
	Branch     string
	HealthPath string
	Port       int
	// DeployTimeoutSeconds와 StopTimeoutSeconds는 0이면 정하지 않는다.
	DeployTimeoutSeconds int
	StopTimeoutSeconds   int
}

// AppUpdate는 앱 수정 요청이다. nil인 값은 바꾸지 않고, 0은 정하지 않은 상태로 되돌린다.
type AppUpdate struct {
	DeployTimeoutSeconds *int
	StopTimeoutSeconds   *int
}

const appColumns = `id, name, repo_url, repo_key, branch, health_path, port,
	serving_deployment_id, proxy_mismatch, auto_deploy_paused,
	COALESCE(deploy_timeout_seconds, 0), COALESCE(stop_timeout_seconds, 0), created_at,
	container_name, container_state, container_checked_at, container_restart_at`

func scanApp(row pgx.Row) (App, error) {
	var (
		a         App
		name      *string
		state     *string
		checkedAt *time.Time
		restartAt *time.Time
	)
	err := row.Scan(&a.ID, &a.Name, &a.RepoURL, &a.RepoKey, &a.Branch, &a.HealthPath, &a.Port,
		&a.ServingDeploymentID, &a.ProxyMismatch, &a.AutoDeployPaused, &a.DeployTimeoutSeconds, &a.StopTimeoutSeconds, &a.CreatedAt,
		&name, &state, &checkedAt, &restartAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return App{}, ErrNotFound
	}
	if err == nil && name != nil && state != nil && checkedAt != nil {
		a.Container = &ContainerCheck{Name: *name, State: *state, CheckedAt: *checkedAt, RestartAt: restartAt}
	}
	return a, err
}

// CreateApp은 앱을 등록해 기본 머신에 배치한다. 같은 이름이 있으면 ErrAppNameTaken을 돌려준다.
func (s *Store) CreateApp(ctx context.Context, in NewApp) (App, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, deploy_timeout_seconds, stop_timeout_seconds, machine_id)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, 0), NULLIF($8, 0), (SELECT id FROM machines WHERE name = 'default'))
		RETURNING `+appColumns,
		in.Name, in.RepoURL, in.RepoKey, in.Branch, in.HealthPath, in.Port, in.DeployTimeoutSeconds, in.StopTimeoutSeconds)
	app, err := scanApp(row)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "apps_name_key" {
		return App{}, ErrAppNameTaken
	}
	return app, err
}

// AppByName은 이름으로 앱을 찾는다. 없으면 ErrNotFound를 돌려준다.
func (s *Store) AppByName(ctx context.Context, name string) (App, error) {
	return scanApp(s.pool.QueryRow(ctx, `SELECT `+appColumns+` FROM apps WHERE name = $1`, name))
}

// UpdateApp은 앱의 설정을 바꾸고 바뀐 앱을 돌려준다. 없으면 ErrNotFound를 돌려준다.
// 진행 중인 배포는 작업 차례를 잡을 때 읽은 값으로 끝까지 가고, 바뀐 값은 다음 작업 차례부터 쓴다.
func (s *Store) UpdateApp(ctx context.Context, name string, in AppUpdate) (App, error) {
	return scanApp(s.pool.QueryRow(ctx, `
		UPDATE apps SET
			deploy_timeout_seconds = CASE WHEN $2::integer IS NULL THEN deploy_timeout_seconds ELSE NULLIF($2::integer, 0) END,
			stop_timeout_seconds   = CASE WHEN $3::integer IS NULL THEN stop_timeout_seconds ELSE NULLIF($3::integer, 0) END
		WHERE name = $1
		RETURNING `+appColumns,
		name, in.DeployTimeoutSeconds, in.StopTimeoutSeconds))
}
