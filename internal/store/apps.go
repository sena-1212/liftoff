package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/webhook"
)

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
	// AutoDeployPaused면 push를 배포하지 않고 건너뜀으로 적는다.
	AutoDeployPaused bool
	// 헬스체크 대기와 종료 대기(초). 0이면 에이전트의 설정을 따른다.
	DeployTimeoutSeconds int
	StopTimeoutSeconds   int
	CreatedAt            time.Time
	// Container는 점검이나 보고가 마지막으로 본 컨테이너의 상태다. 본 적이 없으면 nil이다.
	Container *ContainerCheck
}

type ContainerCheck struct {
	Name      string
	State     string
	CheckedAt time.Time
	// RestartAt은 마지막으로 restart를 허락한 시각이다. 없으면 nil이다.
	RestartAt *time.Time
}

// NewApp은 앱 등록에 필요한 값이다. 형식은 호출하는 쪽에서 검증한다.
type NewApp struct {
	Name                 string
	RepoURL              string
	RepoKey              string
	Branch               string
	HealthPath           string
	Port                 int
	DeployTimeoutSeconds int
	StopTimeoutSeconds   int
}

// AppUpdate는 앱 수정 요청이다. nil인 값은 바꾸지 않고, 0은 정하지 않은 상태로 되돌린다.
type AppUpdate struct {
	// ExpectedID가 있으면 같은 이름으로 다시 만든 앱에는 적용하지 않는다.
	ExpectedID           *int64
	DeployTimeoutSeconds *int
	StopTimeoutSeconds   *int
}

const appColumns = `id, name, repo_url, repo_key, branch, health_path, port,
	serving_deployment_id, proxy_mismatch, auto_deploy_paused,
	COALESCE(deploy_timeout_seconds, 0), COALESCE(stop_timeout_seconds, 0), created_at,
	container_name, container_state, ` + sqlContainerCheckedAt + `, container_restart_at`

// sqlContainerCheckedAt은 적힌 컨테이너 상태를 마지막으로 확인한 시각이다. 서비스 중인 컨테이너이고 점검·일시 중지·삭제할 것도 잡힌 차례도 없으면,
// 머신의 마지막 보고도 그 상태를 확인한 것이다. 그 보고가 다른 상태를 말했는데 적지 못했으면(report_skipped) 아니다.
const sqlContainerCheckedAt = `CASE WHEN turn_holder IS NULL AND NOT check_wanted AND taken_down_at IS NULL AND deleted_at IS NULL
		AND container_name = (SELECT d.container FROM deployments d WHERE d.id = apps.serving_deployment_id)
	THEN greatest(container_checked_at, (SELECT m.reported_at FROM machines m WHERE m.id = apps.machine_id AND apps.id = ANY(m.report_skipped) IS NOT TRUE))
	ELSE container_checked_at END`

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

// AppNameReservation은 삭제한 앱의 이름을 같은 주인만 다시 쓸 수 있는 기간이다.
const AppNameReservation = 7 * 24 * time.Hour

// SQLAppDeployable은 앱 a가 배포를 받을 수 있는지다. 일시 중지했거나 삭제를 요청했으면 아니다.
const SQLAppDeployable = `(a.taken_down_at IS NULL AND a.deleted_at IS NULL)`

const (
	// sqlHasImage는 배포 d에 빌드 없이 띄울 이미지가 적혀 있는지다.
	sqlHasImage = `(d.kind IN ` + SQLImageKinds + ` AND COALESCE(d.image, '') <> '')`
	// SQLNeedsBuild는 앱 a의 배포 d가 빌드해야 하는지다. 대기 중인 환경 변수 변경은 시작할 때 sqlEnvNeedsBuild로 정한다.
	SQLNeedsBuild = `(CASE WHEN d.kind = 'env_change' AND d.status = 'queued' THEN ` + sqlEnvNeedsBuild + ` ELSE NOT ` + sqlHasImage + ` END)`
	// SQLResumable은 중단되면 이어받을 배포 d인지다. 앱 a의 차례를 누가 쥐고 있는지는 보지 않는다.
	// verifying은 이 기능이 없던 서버가 빌드 중에 멈추며 남긴 것이다.
	SQLResumable = `(d.status IN ('running', 'verifying') AND d.completed_stage IS NULL AND NOT ` + sqlHasImage + ` AND ` + SQLAppDeployable + `)`
	// SQLContinuable은 빌드 뒤에 중단돼 진행 중으로 되돌린 배포 d인지다. 다음 시도나 배포 자리를 기다린다.
	SQLContinuable = `(d.status = 'running' AND d.retry_at IS NOT NULL AND NOT ` + SQLResumable + ` AND ` + SQLAppDeployable + `)`
	// SQLBuildAttempt는 배포 d의 지금 빌드 시도를 구별하는 세대다. 버린 시도면 NULL이다.
	SQLBuildAttempt = `CASE WHEN d.retry_at IS NULL THEN coalesce(d.build_generation, d.generation) END`
)

// 앱 이름 advisory lock의 첫 번째 키. 두 번째 키는 이름의 해시다.
const appNameLockClass = 0x6c66746f

// LockAppName은 tx가 끝날 때까지 그 이름의 생성과 삭제 완료를 하나씩만 하게 한다. 트랜잭션의 첫 문장으로 부른다.
func LockAppName(ctx context.Context, tx pgx.Tx, name string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1::integer, hashtext($2))`, appNameLockClass, name)
	return err
}

// reserveAppName은 이름을 잠근다. 다른 주인에게 예약된 이름이면 ErrAppNameTaken이다. 토큰으로 등록하면 owner가 nil이다.
func (s *Store) reserveAppName(ctx context.Context, tx pgx.Tx, name string, owner *int64) error {
	if err := LockAppName(ctx, tx, name); err != nil {
		return err
	}
	var reserved bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM apps
		               WHERE name = $1 AND delete_finished_at > coalesce($3::timestamptz, now()) - make_interval(secs => $4)
		                 AND owner_id IS DISTINCT FROM $2::bigint)`,
		name, owner, s.Now(), AppNameReservation.Seconds()).Scan(&reserved)
	if err != nil {
		return err
	}
	if reserved {
		return ErrAppNameTaken
	}
	return nil
}

// nameTaken은 err가 같은 이름의 앱이 있어서 난 유일성 위반인지다.
func nameTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "apps_name_key"
}

// CreateApp은 앱을 등록해 기본 머신에 배치한다. 쓸 수 없는 이름이면 ErrAppNameTaken이다.
func (s *Store) CreateApp(ctx context.Context, in NewApp) (App, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return App{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.reserveAppName(ctx, tx, in.Name, nil); err != nil {
		return App{}, err
	}
	app, err := scanApp(tx.QueryRow(ctx, `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, deploy_timeout_seconds, stop_timeout_seconds, machine_id)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, 0), NULLIF($8, 0), (SELECT id FROM machines WHERE name = 'default'))
		RETURNING `+appColumns,
		in.Name, in.RepoURL, in.RepoKey, in.Branch, in.HealthPath, in.Port, in.DeployTimeoutSeconds, in.StopTimeoutSeconds))
	if nameTaken(err) {
		return App{}, ErrAppNameTaken
	}
	if err != nil {
		return App{}, err
	}
	return app, tx.Commit(ctx)
}

// AppByName은 이름으로 앱을 찾는다. 없거나 삭제가 끝났으면 ErrNotFound다.
func (s *Store) AppByName(ctx context.Context, name string) (App, error) {
	return scanApp(s.pool.QueryRow(ctx, `SELECT `+appColumns+` FROM apps WHERE name = $1 AND delete_finished_at IS NULL`, name))
}

// UpdateApp은 앱의 설정을 바꾸고 바뀐 앱을 돌려준다. 진행 중인 배포에는 영향이 없다. 없으면 ErrNotFound다.
func (s *Store) UpdateApp(ctx context.Context, name string, in AppUpdate) (App, error) {
	return scanApp(s.pool.QueryRow(ctx, `
		UPDATE apps SET
			deploy_timeout_seconds = CASE WHEN $2::integer IS NULL THEN deploy_timeout_seconds ELSE NULLIF($2::integer, 0) END,
			stop_timeout_seconds   = CASE WHEN $3::integer IS NULL THEN stop_timeout_seconds ELSE NULLIF($3::integer, 0) END
		WHERE name = $1 AND delete_finished_at IS NULL AND ($4::bigint IS NULL OR id = $4)
		RETURNING `+appColumns,
		name, in.DeployTimeoutSeconds, in.StopTimeoutSeconds, in.ExpectedID))
}

var ErrAppLimit = errors.New("store: app limit reached")

// AppState는 일시 중지·삭제가 어디까지 갔는지다. 화면과 API에 그대로 나간다.
type AppState string

const (
	AppActive     AppState = "active"
	AppTakingDown AppState = "taking_down" // 관리자가 일시 중지했고 아직 주소나 컨테이너가 남아 있을 수 있다
	AppDown       AppState = "down"        // 일시 중지한 앱의 경로와 컨테이너를 지운 것을 확인했다
	AppRestoring  AppState = "restoring"   // 재개했고 일시 중지 전 버전을 다시 띄우는 중이다
	AppDeleting   AppState = "deleting"    // 주인이 삭제를 요청했고 정리가 끝나지 않았다
)

type Takedown struct {
	Reason  string
	At      time.Time
	ByLogin string
}

type UserApp struct {
	NewApp
	ID, OwnerID, RepoID, InstallationID int64
	FullName, AccessLostReason          string
	// Serving은 서비스 중으로 보일지다. 일시 중지한 앱은 경로를 지우기 전에도 아니다.
	Serving        bool
	ServingVersion *Deployment
	Last           *Deployment
	State          AppState
	Takedown       *Takedown
	// CountsTowardLimit은 앱 수 상한에 드는지다. 삭제 중인 앱은 주소가 응답하지 않는 것을 확인할 때까지 든다.
	CountsTowardLimit bool
	// EnvUnapplied는 서비스 중인 버전에 적용되지 않은 환경 변수의 변경이 있는지다.
	EnvUnapplied bool
	// EnvNeedsBuild는 저장된 환경 변수를 방법을 고르지 않고 배포하면 새로 빌드하는지다.
	EnvNeedsBuild bool
	// EnvDeploying은 지금 저장된 환경 변수를 쓰는 배포가 대기 중이거나 진행 중인지다.
	EnvDeploying bool
}

// AdminApp은 관리자가 보는 사용자 앱이다.
type AdminApp struct {
	UserApp
	OwnerLogin string
	// Version은 일시 중지·재개마다 오른다. 화면이 본 뒤에 바뀐 앱을 다시 바꾸지 않게 한다.
	Version int64
}

const (
	sqlCountsTowardLimit = `NOT (a.deleted_at IS NOT NULL AND a.offline_at IS NOT NULL)`
	sqlAppState          = `CASE WHEN a.deleted_at IS NOT NULL THEN 'deleting'
	     WHEN a.taken_down_at IS NOT NULL AND a.offline_at IS NULL THEN 'taking_down'
	     WHEN a.taken_down_at IS NOT NULL THEN 'down'
	     WHEN a.restore_wanted THEN 'restoring'
	     ELSE 'active' END`
	sqlServing    = `a.serving_deployment_id IS NOT NULL AND NOT a.proxy_mismatch AND a.taken_down_at IS NULL AND a.deleted_at IS NULL AND NOT a.restore_wanted`
	userAppSelect = `SELECT a.id,a.owner_id,a.name,a.repo_url,a.repo_key,a.branch,a.health_path,a.port,
 a.github_repo_id,a.github_installation_id,a.repo_full_name,COALESCE(a.access_lost_reason,''),
 ` + sqlServing + `,
 ` + sqlAppState + `,` + sqlCountsTowardLimit + `,` + SQLEnvUnapplied + `, NOT ` + SQLEnvBaseImageFits + `,` + sqlEnvDeploying + `,
 a.taken_down_at,COALESCE(a.takedown_reason,''),COALESCE(tb.github_login,''),o.github_login,a.removal_version,
 d.id,d.status,d.commit_sha,d.created_at,coalesce(d.kind,''),d.origin,d.source_deployment_id,
 coalesce(d.commit_message,''),d.started_at,d.finished_at,coalesce(d.reason_code,''),d.reason_detail,d.waiting_reason,d.logs_pruned_at,d.env_version_id IS NOT NULL,
 v.id,coalesce(v.commit_sha,''),coalesce(v.commit_message,''),v.finished_at
 FROM apps a JOIN users o ON o.id=a.owner_id LEFT JOIN users tb ON tb.id=a.taken_down_by
 LEFT JOIN deployments v ON v.id=a.serving_deployment_id
 LEFT JOIN LATERAL (SELECT * FROM deployments WHERE app_id=a.id ORDER BY id DESC LIMIT 1) d ON true`
)

// scanUserApp은 userAppSelect를 읽는다. 보관 기간이 지난 출력은 내지 않는다.
func (s *Store) scanUserApp(row pgx.Row) (AdminApp, error) {
	var (
		a             AdminApp
		downAt        *time.Time
		downReason    string
		downBy        string
		id            *int64
		status        *Status
		sha           *string
		at            *time.Time
		last, serving Deployment
		servingID     *int64
	)
	err := row.Scan(&a.ID, &a.OwnerID, &a.Name, &a.RepoURL, &a.RepoKey, &a.Branch, &a.HealthPath, &a.Port,
		&a.RepoID, &a.InstallationID, &a.FullName, &a.AccessLostReason, &a.Serving, &a.State, &a.CountsTowardLimit, &a.EnvUnapplied, &a.EnvNeedsBuild, &a.EnvDeploying,
		&downAt, &downReason, &downBy, &a.OwnerLogin, &a.Version, &id, &status, &sha, &at, &last.Kind, &last.Origin, &last.SourceDeploymentID, &last.CommitMessage, &last.StartedAt, &last.FinishedAt, &last.ReasonCode, &last.ReasonDetail, &last.WaitingReason, &last.LogsPrunedAt, &last.HasEnv,
		&servingID, &serving.CommitSHA, &serving.CommitMessage, &serving.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminApp{}, ErrNotFound
	}
	if err != nil {
		return AdminApp{}, err
	}
	if downAt != nil {
		a.Takedown = &Takedown{Reason: downReason, At: *downAt, ByLogin: downBy}
	}
	if id != nil {
		last.ID, last.AppID, last.Status, last.CommitSHA, last.CreatedAt = *id, a.ID, *status, *sha, *at
		s.hideExpiredOutput(&last)
		a.Last = &last
	}
	if servingID != nil && a.State == AppActive {
		serving.ID = *servingID
		a.ServingVersion = &serving
	}
	return a, nil
}

// CreateUserApp은 사용자 앱과 첫 배포를 만든다. 상한은 주인 행을 잠그고 확인한다.
// 쓸 수 없는 이름이면 ErrAppNameTaken, 상한을 넘으면 ErrAppLimit이다.
func (s *Store) CreateUserApp(ctx context.Context, a UserApp, sha string, limit int, messages ...string) (UserApp, error) {
	defaults := DefaultLimits()
	defaults.AppLimit = limit
	var message string
	if len(messages) > 0 {
		message = messages[0]
	}
	return s.CreateUserAppWithLimits(ctx, a, sha, message, defaults)
}

func (s *Store) CreateUserAppWithLimits(ctx context.Context, a UserApp, sha, message string, defaults LimitDefaults) (UserApp, error) {
	return s.CreateUserAppWithEnv(ctx, a, sha, message, defaults, nil, appenv.Change{})
}

// CreateUserAppWithEnv는 CreateUserApp과 같고, 첫 배포부터 쓸 환경 변수를 함께 저장한다. 넣을 수 없는 변수가 있으면 *appenv.Error다.
func (s *Store) CreateUserAppWithEnv(ctx context.Context, a UserApp, sha, message string, defaults LimitDefaults, box *secretbox.Box, env appenv.Change) (UserApp, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UserApp{}, err
	}
	defer tx.Rollback(ctx)
	if err = s.reserveAppName(ctx, tx, a.Name, &a.OwnerID); err != nil {
		return UserApp{}, err
	}
	limits, err := s.CheckBuildBudget(ctx, tx, a.OwnerID, defaults)
	if err != nil {
		return UserApp{}, err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM apps a WHERE a.owner_id=$1 AND `+sqlCountsTowardLimit, a.OwnerID).Scan(&count); err != nil {
		return UserApp{}, err
	}
	if count >= limits.AppLimit {
		return UserApp{}, ErrAppLimit
	}
	err = tx.QueryRow(ctx, `INSERT INTO apps (name,repo_url,repo_key,branch,health_path,port,machine_id,
 owner_id,github_repo_id,github_installation_id,repo_full_name)
 VALUES ($1,$2,$3,$4,$5,$6,(SELECT id FROM machines WHERE name='default'),$7,$8,$9,$10) RETURNING id`,
		a.Name, a.RepoURL, a.RepoKey, a.Branch, a.HealthPath, a.Port, a.OwnerID, a.RepoID, a.InstallationID, a.FullName).Scan(&a.ID)
	if nameTaken(err) {
		return UserApp{}, ErrAppNameTaken
	}
	if err != nil {
		return UserApp{}, err
	}
	if len(env.Set) > 0 {
		v, err := appenv.Apply(box, a.ID, appenv.Version{}, env)
		if err != nil {
			return UserApp{}, err
		}
		if err := s.setAppEnv(ctx, tx, a.ID, v); err != nil {
			return UserApp{}, err
		}
	}
	d, err := scanDeployment(tx.QueryRow(ctx, `INSERT INTO deployments(origin, app_id,commit_sha,kind,status,commit_message)
 VALUES ('app_create', $1,$2,'deploy_latest','queued',nullif($3,'')) RETURNING `+deploymentColumns, a.ID, sha, message))
	if err != nil {
		return UserApp{}, err
	}
	a.Last = &d
	a.State, a.CountsTowardLimit, a.EnvDeploying = AppActive, true, true
	if err := Notify(ctx, tx, SignalWork); err != nil {
		return UserApp{}, err
	}
	return a, tx.Commit(ctx)
}

// ListUserApps는 주인의 앱을 최근에 만든 순서로 돌려준다. 삭제가 끝난 앱은 뺀다.
func (s *Store) ListUserApps(ctx context.Context, owner int64) ([]UserApp, error) {
	rows, err := s.pool.Query(ctx, userAppSelect+` WHERE a.owner_id=$1 AND a.delete_finished_at IS NULL ORDER BY a.id DESC`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (UserApp, error) {
		a, err := s.scanUserApp(row)
		return a.UserApp, err
	})
}

// UserAppByName은 주인의 앱을 이름으로 찾는다. 없거나 삭제가 끝났으면 ErrNotFound다.
func (s *Store) UserAppByName(ctx context.Context, owner int64, name string) (UserApp, error) {
	a, err := s.scanUserApp(s.pool.QueryRow(ctx, userAppSelect+` WHERE a.owner_id=$1 AND a.name=$2 AND a.delete_finished_at IS NULL`, owner, name))
	return a.UserApp, err
}

// AdminAppByID는 사용자 앱을 ID로 찾는다. 삭제가 끝난 앱도 돌려준다. 토큰으로 등록했거나 없으면 ErrNotFound다.
func (s *Store) AdminAppByID(ctx context.Context, id int64) (AdminApp, error) {
	return s.scanUserApp(s.pool.QueryRow(ctx, userAppSelect+` WHERE a.id=$1`, id))
}

type AdminAppFilter struct {
	TakenDown bool
	Offset    int64
	Limit     int
}

// ListAllUserApps는 모든 사용자 앱의 한 쪽과 전체 수를 돌려준다. 삭제가 끝난 앱은 뺀다.
// 목록과 수가 어긋나지 않게 같은 스냅숏에서 읽는다.
func (s *Store) ListAllUserApps(ctx context.Context, f AdminAppFilter) ([]AdminApp, int, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)

	const matching = ` WHERE a.owner_id IS NOT NULL AND a.delete_finished_at IS NULL AND (NOT $1 OR a.taken_down_at IS NOT NULL)`
	var total int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM apps a`+matching, f.TakenDown).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, userAppSelect+matching+` ORDER BY a.id DESC OFFSET $2 LIMIT $3`, f.TakenDown, f.Offset, f.Limit)
	if err != nil {
		return nil, 0, err
	}
	apps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (AdminApp, error) { return s.scanUserApp(row) })
	return apps, total, err
}

type AccessCheck struct {
	AppID, RepoID, InstallationID int64
	FullName                      string
	Started                       time.Time
	Requested                     *time.Time
	Attempts                      int
}

// RequestAccessCheck는 설치나 저장소에 맞는 앱에 접근 확인을 요청한다.
func (s *Store) RequestAccessCheck(ctx context.Context, installation int64, repos []int64) error {
	_, err := s.pool.Exec(ctx, `WITH requested AS (UPDATE apps SET access_check_requested_at=coalesce($3::timestamptz, clock_timestamp()),
 access_check_after=NULL,access_check_attempts=0
 WHERE owner_id IS NOT NULL AND deleted_at IS NULL AND (github_installation_id=$1 OR github_repo_id=ANY($2::bigint[])) RETURNING id)
 SELECT `+NotifySQL(`'`+string(SignalAccess)+`'`)+` FROM requested LIMIT 1`, installation, repos, s.Now())
	return err
}

func (s *Store) ClaimAccessCheck(ctx context.Context) (AccessCheck, error) {
	var c AccessCheck
	err := s.pool.QueryRow(ctx, `UPDATE apps SET access_check_lease_until=coalesce($1::timestamptz, now())+interval '30 seconds'
 WHERE id=(SELECT id FROM apps WHERE access_check_requested_at IS NOT NULL AND deleted_at IS NULL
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

// NextAccessCheck는 요청된 접근 확인 가운데 가장 먼저 할 수 있는 것까지 남은 시간이다. 지났으면 0이고, 요청이 없으면 false다.
func (s *Store) NextAccessCheck(ctx context.Context) (time.Duration, bool, error) {
	var seconds *float64
	err := s.pool.QueryRow(ctx, `SELECT extract(epoch FROM min(greatest(access_check_requested_at,access_check_after,access_check_lease_until))
 -coalesce($1::timestamptz, clock_timestamp()))::float8
 FROM apps WHERE access_check_requested_at IS NOT NULL AND deleted_at IS NULL`, s.Now()).Scan(&seconds)
	if err != nil || seconds == nil {
		return 0, false, err
	}
	return max(0, time.Duration(*seconds*float64(time.Second))), true, nil
}

func (s *Store) RetryAccessCheck(ctx context.Context, c AccessCheck, delay time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE apps SET access_check_after=coalesce($4::timestamptz, now())+make_interval(secs=>$3),
 access_check_attempts=access_check_attempts+1,access_check_lease_until=NULL
 WHERE id=$1 AND access_check_requested_at=$2`, c.AppID, c.Requested, delay.Seconds(), s.Now())
	return err
}

// SaveAccess는 접근 확인의 결과를 적는다. 그사이 들어온 새 요청은 남긴다.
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

type AppUsage struct {
	UsedMinutes  int       `json:"used_minutes"`
	LimitMinutes int       `json:"limit_minutes"`
	ResetAt      time.Time `json:"reset_at"`
}

// AppOverview는 앱, 한도, 사용량을 같은 스냅숏에서 읽는다. 이름을 비우면 전체 목록이다.
func (s *Store) AppOverview(ctx context.Context, owner int64, name string, defaults LimitDefaults) ([]UserApp, LimitDefaults, AppUsage, error) {
	var usage AppUsage
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, LimitDefaults{}, usage, err
	}
	defer tx.Rollback(ctx)
	limits, err := LimitsFor(ctx, tx, owner, defaults)
	if err != nil {
		return nil, limits, usage, err
	}
	u, err := BuildUsage(ctx, tx, owner, s.Now())
	if err != nil {
		return nil, limits, usage, err
	}
	usage = AppUsage{u.UsedMinutes, limits.MonthlyBuildMinutes, u.ResetAt}
	rows, err := tx.Query(ctx, userAppSelect+` WHERE a.owner_id=$1 AND a.delete_finished_at IS NULL AND ($2='' OR a.name=$2) ORDER BY a.id DESC`, owner, name)
	if err != nil {
		return nil, limits, usage, err
	}
	apps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (UserApp, error) { a, err := s.scanUserApp(row); return a.UserApp, err })
	if err == nil && name != "" && len(apps) == 0 {
		err = ErrNotFound
	}
	return apps, limits, usage, err
}
