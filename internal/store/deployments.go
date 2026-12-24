package store

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sena-1212/liftoff/internal/deploy"
)

type Kind string

const (
	KindAuto         Kind = "auto"
	KindRollback     Kind = "rollback"
	KindRedeploy     Kind = "redeploy"
	KindDeployLatest Kind = "deploy_latest"
	// 재개할 때 전에 서비스하던 이미지를 빌드 없이 다시 띄운다.
	KindRestore Kind = "restore"
)

const TakenDownSkipReason = "the app is taken down"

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
	// SourceDeploymentID는 롤백 대상, 다시 배포한 원본, 재개 때 고른 기록이다.
	SourceDeploymentID *int64
	CreatedAt          time.Time
	StartedAt          *time.Time
	FinishedAt         *time.Time
	LogsPrunedAt       *time.Time
}

const deploymentColumns = `id, origin, app_id, commit_sha, coalesce(commit_message,''), kind, status, delivery_id, coalesce(reason_code,''),reason_detail,
	failure_stage, failure_reason, waiting_reason, source_deployment_id, created_at, started_at, finished_at, logs_pruned_at`

func scanDeployment(row pgx.Row) (Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.Origin, &d.AppID, &d.CommitSHA, &d.CommitMessage, &d.Kind, &d.Status, &d.DeliveryID, &d.ReasonCode, &d.ReasonDetail,
		&d.FailureStage, &d.FailureReason, &d.WaitingReason, &d.SourceDeploymentID, &d.CreatedAt, &d.StartedAt, &d.FinishedAt, &d.LogsPrunedAt)
	return d, err
}

// Push는 웹훅에서 읽은 push다.
type Push struct {
	RepoID     int64
	DeliveryID string
	RepoKey    string
	Branch     string
	CommitSHA  string
}

// SkipQueuedBranchDeployments는 대기 중인 브랜치 배포를 건너뜀으로 바꾼다. 롤백은 빼며, 앱 행을 잠근 뒤 부른다.
func (s *Store) SkipQueuedBranchDeployments(ctx context.Context, tx pgx.Tx, appID int64) error {
	_, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'skipped', reason_code = 'superseded', finished_at = coalesce($2::timestamptz, now()), waiting_reason = NULL
		WHERE app_id = $1 AND kind IN ('auto', 'deploy_latest', 'redeploy') AND status = 'queued'`, appID, s.Now())
	return err
}

// CreateAutoDeployments는 push에 맞는 앱마다 자동 배포를 대기시킨다. 멈췄거나 일시 중지한 앱에는 건너뜀 기록만 만든다.
// 맞는 앱이 없어도 전달 ID는 남긴다. 이미 받은 전달이면 ErrDuplicateDelivery다.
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
			// 자동 배포를 재개할 때 고를 수 있게 표시한다.
			row = tx.QueryRow(ctx, `
				INSERT INTO deployments (origin, app_id, commit_sha, kind, status, delivery_id, finished_at, held_by_pause, reason_code)
				VALUES ('push', $1, $2, 'auto', 'skipped', $3, coalesce($4::timestamptz, now()), true, 'auto_deploy_paused')
				RETURNING `+deploymentColumns,
				app.ID, push.CommitSHA, push.DeliveryID, s.Now())
		} else {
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
	if slices.ContainsFunc(created, func(d Deployment) bool { return d.Status == StatusQueued }) {
		if err := Notify(ctx, tx, SignalWork); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return created, nil
}

// ListDeployments는 앱의 배포 기록을 최신순으로 돌려준다. beforeID가 있으면 그보다 오래된 것만이다.
// $2는 bigint로 적는다. 생략하면 32비트로 추론돼 큰 ID에서 오류가 난다.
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

type History struct {
	// ServingID는 서비스 중인 기록이다. 없으면 nil이다.
	ServingID *int64
	// ProxyMismatch는 프록시의 대상이 서비스 중인 버전과 다르다는 뜻이다.
	ProxyMismatch bool
	Deployments   []Deployment
}

// History는 앱의 배포 이력과 서비스 중 표시를 같은 스냅숏에서 읽는다. 보관 기간이 지난 출력은 내지 않는다.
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
