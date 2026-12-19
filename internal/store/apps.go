package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sena-1212/liftoff/internal/webhook"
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

var ErrAppLimit = errors.New("store: app limit reached")

type UserApp struct {
	NewApp
	ID, OwnerID, RepoID, InstallationID int64
	FullName, AccessLostReason          string
	Serving                             bool
	Last                                *Deployment
}

func (s *Store) CreateUserApp(ctx context.Context, a UserApp, sha string, limit int) (UserApp, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UserApp{}, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, a.OwnerID).Scan(&a.OwnerID); err != nil {
		return UserApp{}, err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM apps WHERE owner_id=$1`, a.OwnerID).Scan(&count); err != nil {
		return UserApp{}, err
	}
	if count >= limit {
		return UserApp{}, ErrAppLimit
	}
	err = tx.QueryRow(ctx, `INSERT INTO apps (name,repo_url,repo_key,branch,health_path,port,machine_id,
 owner_id,github_repo_id,github_installation_id,repo_full_name)
 VALUES ($1,$2,$3,$4,$5,$6,(SELECT id FROM machines WHERE name='default'),$7,$8,$9,$10) RETURNING id`,
		a.Name, a.RepoURL, a.RepoKey, a.Branch, a.HealthPath, a.Port, a.OwnerID, a.RepoID, a.InstallationID, a.FullName).Scan(&a.ID)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.ConstraintName == "apps_name_key" {
		return UserApp{}, ErrAppNameTaken
	}
	if err != nil {
		return UserApp{}, err
	}
	d, err := scanDeployment(tx.QueryRow(ctx, `INSERT INTO deployments(app_id,commit_sha,kind,status)
 VALUES ($1,$2,'deploy_latest','queued') RETURNING `+deploymentColumns, a.ID, sha))
	if err != nil {
		return UserApp{}, err
	}
	a.Last = &d
	return a, tx.Commit(ctx)
}

func (s *Store) ListUserApps(ctx context.Context, owner int64) ([]UserApp, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id,a.name,a.repo_url,a.repo_key,a.branch,a.health_path,a.port,
 a.github_repo_id,a.github_installation_id,a.repo_full_name,COALESCE(a.access_lost_reason,''),
 a.serving_deployment_id IS NOT NULL AND NOT a.proxy_mismatch,d.id,d.status,d.commit_sha,d.created_at,d.failure_reason
 FROM apps a LEFT JOIN LATERAL (SELECT * FROM deployments WHERE app_id=a.id ORDER BY id DESC LIMIT 1) d ON true
 WHERE a.owner_id=$1 ORDER BY a.id DESC`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (UserApp, error) {
		a := UserApp{OwnerID: owner}
		var id *int64
		var status *Status
		var sha *string
		var at *time.Time
		var reason *string
		err := row.Scan(&a.ID, &a.Name, &a.RepoURL, &a.RepoKey, &a.Branch, &a.HealthPath, &a.Port, &a.RepoID, &a.InstallationID, &a.FullName, &a.AccessLostReason, &a.Serving, &id, &status, &sha, &at, &reason)
		if err == nil && id != nil {
			a.Last = &Deployment{ID: *id, AppID: a.ID, Status: *status, CommitSHA: *sha, CreatedAt: *at, FailureReason: reason}
		}
		return a, err
	})
}

func (s *Store) UserAppByName(ctx context.Context, owner int64, name string) (UserApp, error) {
	apps, err := s.ListUserApps(ctx, owner)
	if err != nil {
		return UserApp{}, err
	}
	for _, a := range apps {
		if a.Name == name {
			return a, nil
		}
	}
	return UserApp{}, ErrNotFound
}

type AccessCheck struct {
	AppID, RepoID, InstallationID int64
	FullName                      string
	Started                       time.Time
	Requested                     *time.Time
	Attempts                      int
}

func (s *Store) RequestAccessCheck(ctx context.Context, installation int64, repos []int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE apps SET access_check_requested_at=coalesce($3::timestamptz, clock_timestamp()),
 access_check_after=NULL,access_check_attempts=0
 WHERE owner_id IS NOT NULL AND (github_installation_id=$1 OR github_repo_id=ANY($2::bigint[]))`, installation, repos, s.Now())
	return err
}

func (s *Store) ClaimAccessCheck(ctx context.Context) (AccessCheck, error) {
	var c AccessCheck
	err := s.pool.QueryRow(ctx, `UPDATE apps SET access_check_lease_until=coalesce($1::timestamptz, now())+interval '30 seconds'
 WHERE id=(SELECT id FROM apps WHERE access_check_requested_at IS NOT NULL
 AND (access_check_after IS NULL OR access_check_after<=coalesce($1::timestamptz, now()))
 AND (access_check_lease_until IS NULL OR access_check_lease_until<=coalesce($1::timestamptz, now()))
 ORDER BY access_check_requested_at LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING id,github_repo_id,github_installation_id,repo_full_name,coalesce($1::timestamptz, clock_timestamp()),access_check_requested_at,access_check_attempts`, s.Now()).Scan(
		&c.AppID, &c.RepoID, &c.InstallationID, &c.FullName, &c.Started, &c.Requested, &c.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *Store) RetryAccessCheck(ctx context.Context, c AccessCheck, delay time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE apps SET access_check_after=coalesce($4::timestamptz, now())+make_interval(secs=>$3),
 access_check_attempts=access_check_attempts+1,access_check_lease_until=NULL
 WHERE id=$1 AND access_check_requested_at=$2`, c.AppID, c.Requested, delay.Seconds(), s.Now())
	return err
}

// SaveAccess는 확인을 시작한 순서로 결과를 반영한다. 새 요청은 남겨 둔다.
func (s *Store) SaveAccess(ctx context.Context, c AccessCheck, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	repoURL := "https://github.com/" + c.FullName
	_, err = tx.Exec(ctx, `UPDATE apps SET access_checked_at=$2,access_lost_reason=NULLIF($3,''),
 github_installation_id=$4,repo_full_name=$5,repo_url=$6,repo_key=$7
 WHERE id=$1 AND (access_checked_at IS NULL OR access_checked_at<$2)`, c.AppID, c.Started, reason, c.InstallationID, c.FullName, repoURL, webhook.RepoKey(repoURL))
	if err != nil {
		return err
	}
	if c.Requested != nil {
		_, err = tx.Exec(ctx, `UPDATE apps SET access_check_requested_at=CASE WHEN access_check_requested_at=$2 THEN NULL ELSE access_check_requested_at END,
 access_check_lease_until=NULL WHERE id=$1`, c.AppID, c.Requested)
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
