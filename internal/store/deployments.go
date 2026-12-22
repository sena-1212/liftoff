package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sena-1212/liftoff/internal/deploy"
)

// Kind는 배포 기록의 종류다.
type Kind string

const (
	KindAuto         Kind = "auto"
	KindRollback     Kind = "rollback"
	KindRedeploy     Kind = "redeploy"
	KindDeployLatest Kind = "deploy_latest"
	// KindRestore는 일시 중지한 앱을 재개할 때 일시 중지 전에 서비스하던 기록의 이미지로 빌드 없이 다시 띄우는 기록이다.
	KindRestore Kind = "restore"
)

// TakenDownSkipReason은 일시 중지한 앱이 받은 push를 건너뛴 기록에 남기는 이유다.
const TakenDownSkipReason = "the app is taken down"

// Status는 배포 기록의 상태다.
type Status string

const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusVerifying Status = "verifying"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusSkipped   Status = "skipped"
	StatusCanceled  Status = "canceled"
)

// Deployment는 배포 기록 한 건이다.
type Deployment struct {
	CommitMessage string
	ReasonCode    deploy.ReasonCode
	ReasonDetail  *deploy.ReasonDetail
	ID            int64
	Origin        *string
	AppID         int64
	CommitSHA     string
	Kind          Kind
	Status        Status
	DeliveryID    *string
	FailureStage  *string
	FailureReason *string
	WaitingReason *string
	// SourceDeploymentID는 롤백의 대상 기록, 다시 배포한 원래 기록, 재개 때 고른 기록이다.
	SourceDeploymentID *int64
	CreatedAt          time.Time
	StartedAt          *time.Time
	FinishedAt         *time.Time
	// LogsPrunedAt은 보관 기간이 지나 로그와 출력 끝부분을 지운 시각이다.
	LogsPrunedAt *time.Time
}

const deploymentColumns = `id, origin, app_id, commit_sha, coalesce(commit_message,''), kind, status, delivery_id, coalesce(reason_code,''),reason_detail,
	failure_stage, failure_reason, waiting_reason, source_deployment_id, created_at, started_at, finished_at, logs_pruned_at`

func scanDeployment(row pgx.Row) (Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.Origin, &d.AppID, &d.CommitSHA, &d.CommitMessage, &d.Kind, &d.Status, &d.DeliveryID, &d.ReasonCode, &d.ReasonDetail,
		&d.FailureStage, &d.FailureReason, &d.WaitingReason, &d.SourceDeploymentID, &d.CreatedAt, &d.StartedAt, &d.FinishedAt, &d.LogsPrunedAt)
	return d, err
}

// Push는 웹훅에서 읽은, 배포를 만들 push다.
type Push struct {
	RepoID     int64
	DeliveryID string
	RepoKey    string
	Branch     string
	CommitSHA  string
}

// SkipQueuedBranchDeployments는 앱 행을 잠근 트랜잭션에서 이전 대기 배포(자동 배포, 최신 배포, 다시 배포)를
// 건너뜀으로 바꾼다. 이 셋은 앱마다 가장 나중에 대기로 들어온 하나만 남는다. 롤백은 따로 다룬다.
func (s *Store) SkipQueuedBranchDeployments(ctx context.Context, tx pgx.Tx, appID int64) error {
	_, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'skipped', reason_code = 'superseded', finished_at = coalesce($2::timestamptz, now()), waiting_reason = NULL
		WHERE app_id = $1 AND kind IN ('auto', 'deploy_latest', 'redeploy') AND status = 'queued'`, appID, s.Now())
	return err
}

// CreateAutoDeployments는 push의 저장소와 브랜치를 등록한 앱마다 대기 상태의 자동 배포를 만든다.
// 그 앱에 아직 시작하지 않은 자동 배포·최신 배포·다시 배포가 있으면 건너뜀으로 바꾼다(마지막 하나만 대기).
// 자동 배포가 멈춘 앱에는 건너뜀 상태의 기록을 만든다.
// 관리자가 일시 중지한 앱에도 건너뜀 기록만 만들되 자동 배포 재개 후보로 표시하지 않는다. 관리자가 재개해도 그때의 커밋은 배포되지 않는다.
// 삭제를 요청한 앱은 push를 받지 않는다.
// 맞는 앱이 없으면 빈 목록을 돌려주고 전달 ID만 남긴다: 그 전달은 나중에 다시 와도 배포를 만들지 않는다.
// 이미 받은 전달 ID면 ErrDuplicateDelivery를 돌려준다. 전달 ID는 DeliveryRetention 동안 보관한다.
// 서버 여러 대가 같은 전달을 동시에 받아도 전달 ID의 유일 제약 때문에 한 대만 배포를 만든다.
func (s *Store) CreateAutoDeployments(ctx context.Context, push Push) ([]Deployment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx,
		`INSERT INTO webhook_deliveries (delivery_id, received_at) VALUES ($1, coalesce($2::timestamptz, now())) ON CONFLICT DO NOTHING`, push.DeliveryID, s.Now())
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrDuplicateDelivery
	}

	// 앱 행을 잠가, 같은 앱의 접수가 한 번에 하나씩 처리되게 한다.
	type target struct {
		ID        int64
		Paused    bool
		TakenDown bool
	}
	rows, err := tx.Query(ctx, `
		SELECT a.id, a.auto_deploy_paused, a.taken_down_at IS NOT NULL FROM apps a
		WHERE a.branch = $2 AND a.deleted_at IS NULL
		  AND (($3::bigint = 0 AND a.owner_id IS NULL AND a.repo_key = $1) OR
            (a.owner_id IS NOT NULL AND a.github_repo_id = $3)) ORDER BY a.id FOR NO KEY UPDATE`,
		push.RepoKey, push.Branch, push.RepoID)
	if err != nil {
		return nil, err
	}
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, tx.Commit(ctx) // 전달 ID는 남긴다
	}

	created := make([]Deployment, 0, len(targets))
	for _, app := range targets {
		if push.RepoID != 0 {
			var active bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM deployments WHERE app_id=$1
                AND commit_sha=$2 AND status IN ('queued','running','verifying'))`, app.ID, push.CommitSHA).Scan(&active)
			if err != nil {
				return nil, err
			}
			if active {
				continue
			}
		}
		var row pgx.Row
		if app.TakenDown {
			row = tx.QueryRow(ctx, `
				INSERT INTO deployments (origin, app_id, commit_sha, kind, status, delivery_id, finished_at, failure_reason, reason_code)
				VALUES ('push', $1, $2, 'auto', 'skipped', $3, coalesce($4::timestamptz, now()), $5, 'taken_down')
				RETURNING `+deploymentColumns,
				app.ID, push.CommitSHA, push.DeliveryID, s.Now(), TakenDownSkipReason)
		} else if app.Paused {
			// 멈춘 동안의 push는 빌드하지 않는다. 재개 때 고를 수 있게 표시해 둔다.
			row = tx.QueryRow(ctx, `
				INSERT INTO deployments (origin, app_id, commit_sha, kind, status, delivery_id, finished_at, held_by_pause, reason_code)
				VALUES ('push', $1, $2, 'auto', 'skipped', $3, coalesce($4::timestamptz, now()), true, 'auto_deploy_paused')
				RETURNING `+deploymentColumns,
				app.ID, push.CommitSHA, push.DeliveryID, s.Now())
		} else {
			// 앱 행을 잠근 상태이므로 가져가기와 겹치지 않는다: 이미 진행 중이 된 기록은 건너뛰지 않는다.
			if err := s.SkipQueuedBranchDeployments(ctx, tx, app.ID); err != nil {
				return nil, err
			}
			row = tx.QueryRow(ctx, `
				INSERT INTO deployments (origin, app_id, commit_sha, kind, status, delivery_id)
				VALUES ('push', $1, $2, 'auto', 'queued', $3)
				RETURNING `+deploymentColumns,
				app.ID, push.CommitSHA, push.DeliveryID)
		}
		d, err := scanDeployment(row)
		if err != nil {
			return nil, err
		}
		created = append(created, d)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return created, nil
}

// ListDeployments는 앱의 배포 기록을 최신순으로 돌려준다.
// 커서 $2는 bigint로 명시한다(생략하면 32비트로 추론돼 큰 ID에서 오류).
// beforeID가 0보다 크면 그보다 오래된 기록만 돌려준다.
func (s *Store) ListDeployments(ctx context.Context, appID int64, beforeID int64, limit int) ([]Deployment, error) {
	return listDeployments(ctx, s.pool, appID, beforeID, limit)
}

func listDeployments(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, appID int64, beforeID int64, limit int) ([]Deployment, error) {
	rows, err := q.Query(ctx, `
		SELECT `+deploymentColumns+`
		FROM deployments
		WHERE app_id = $1 AND ($2::bigint <= 0 OR id < $2::bigint)
		ORDER BY id DESC
		LIMIT $3`, appID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Deployment, error) {
		return scanDeployment(row)
	})
}

// History는 한 시점에 읽은 앱의 배포 이력이다.
type History struct {
	// ServingID는 지금 서비스 중인 기록이다. 없으면 nil이다.
	ServingID *int64
	// ProxyMismatch는 프록시의 대상이 기록상 서비스 중인 버전과 다를 때 true다.
	ProxyMismatch bool
	Deployments   []Deployment
}

// History는 앱의 배포 이력(ListDeployments와 같은 순서와 범위)을 서비스 중 표시와 함께 읽는다.
// 둘을 같은 스냅숏에서 읽으므로, 배포가 끝나는 순간에도 성공으로 기록됐는데 서비스 중이 아닌 것처럼 보이지 않는다.
// 보관 기간이 지난 배포의 출력 끝부분은 정리 전이라도 내지 않는다.
func (s *Store) History(ctx context.Context, appID int64, beforeID int64, limit int) (History, error) {
	var h History
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return h, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `SELECT serving_deployment_id, proxy_mismatch FROM apps WHERE id = $1`,
		appID).Scan(&h.ServingID, &h.ProxyMismatch); err != nil {
		return h, err
	}
	h.Deployments, err = listDeployments(ctx, tx, appID, beforeID, limit)
	for i := range h.Deployments {
		s.hideExpiredOutput(&h.Deployments[i])
	}
	return h, err
}
