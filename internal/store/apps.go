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
	CreatedAt        time.Time
}

// NewApp은 앱 등록에 필요한 값이다. 형식 검증은 호출하는 쪽에서 끝낸다.
type NewApp struct {
	Name       string
	RepoURL    string
	RepoKey    string
	Branch     string
	HealthPath string
	Port       int
}

const appColumns = `id, name, repo_url, repo_key, branch, health_path, port,
	serving_deployment_id, proxy_mismatch, auto_deploy_paused, created_at`

func scanApp(row pgx.Row) (App, error) {
	var a App
	err := row.Scan(&a.ID, &a.Name, &a.RepoURL, &a.RepoKey, &a.Branch, &a.HealthPath, &a.Port,
		&a.ServingDeploymentID, &a.ProxyMismatch, &a.AutoDeployPaused, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return App{}, ErrNotFound
	}
	return a, err
}

// CreateApp은 앱을 등록해 기본 머신에 배치한다. 같은 이름이 있으면 ErrAppNameTaken을 돌려준다.
func (s *Store) CreateApp(ctx context.Context, in NewApp) (App, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id)
		VALUES ($1, $2, $3, $4, $5, $6, (SELECT id FROM machines WHERE name = 'default'))
		RETURNING `+appColumns,
		in.Name, in.RepoURL, in.RepoKey, in.Branch, in.HealthPath, in.Port)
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
