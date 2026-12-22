package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type UserDeploymentFilter struct {
	AppID    int64
	Statuses []Status
}

type UserDeployment struct {
	Deployment
	AppName, Branch, RepoURL string
	Serving                  bool
}

type UserDeploymentDetail struct {
	UserDeployment
	Latest         bool
	ServingVersion *Deployment
	// 아래는 진행 단계를 정하는 값이다. 빌드하지 않은 배포는 BuildStartedAt이 없다.
	BuildStartedAt, BuildFinishedAt *time.Time
	CompletedStage                  *string
	// Log는 저장한 빌드 로그의 상태다. 이 기능 전에 만든 배포나 빌드하지 않은 배포는 nil이다. 보관 기간이 지나 지운
	// 로그는 끝난 것으로 보고 빌드 단계 경계만 남는다.
	Log *BuildLogState
	// LogsExpired는 보관 기간이 지나 로그와 출력 끝부분을 보이지 않는다는 뜻이다.
	LogsExpired bool
}

const userDeploymentColumns = `a.id,a.name,a.branch,a.repo_url,
	(` + sqlServing + `) AND a.serving_deployment_id=d.id,
	d.id,d.status,d.commit_sha,d.created_at,d.kind,d.origin,d.source_deployment_id,
	coalesce(d.commit_message,''),d.started_at,d.finished_at,coalesce(d.reason_code,''),d.waiting_reason,d.logs_pruned_at`

func (d *UserDeployment) scanTargets() []any {
	return []any{&d.AppID, &d.AppName, &d.Branch, &d.RepoURL, &d.Serving,
		&d.ID, &d.Status, &d.CommitSHA, &d.CreatedAt, &d.Kind, &d.Origin, &d.SourceDeploymentID,
		&d.CommitMessage, &d.StartedAt, &d.FinishedAt, &d.ReasonCode, &d.WaitingReason, &d.LogsPrunedAt, &d.ReasonDetail}
}

// ListUserDeployments는 앱별로 (상태를 고르면 앱·상태별로) 최대 limit+1건만 모아 최신순으로 합친다.
// 다음 페이지가 있으면 마지막으로 돌려준 배포의 ID를 커서로 쓴다.
func (s *Store) ListUserDeployments(ctx context.Context, owner int64, filter UserDeploymentFilter, beforeID int64, limit int) ([]UserDeployment, *int64, error) {
	if limit <= 0 {
		return nil, nil, nil
	}
	args := pgx.NamedArgs{"owner": owner, "count": limit + 1}
	var statuses, condition, app string
	if len(filter.Statuses) > 0 {
		statuses = ` CROSS JOIN (SELECT DISTINCT unnest(@statuses::text[]) AS status) f`
		condition = ` AND status=f.status`
		args["statuses"] = filter.Statuses
	}
	if beforeID > 0 {
		condition += ` AND id < @before`
		args["before"] = beforeID
	}
	if filter.AppID > 0 {
		app = ` AND a.id=@app`
		args["app"] = filter.AppID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+userDeploymentColumns+`,CASE WHEN d.reason_code <> 'build_failed' THEN d.reason_detail END
		FROM apps a`+statuses+`
		CROSS JOIN LATERAL (
			SELECT * FROM deployments WHERE app_id=a.id`+condition+`
			ORDER BY id DESC LIMIT @count
		) d
		WHERE a.owner_id=@owner AND a.delete_finished_at IS NULL`+app+`
		ORDER BY d.id DESC LIMIT @count`, args)
	if err != nil {
		return nil, nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (UserDeployment, error) {
		var d UserDeployment
		err := row.Scan(d.scanTargets()...)
		return d, err
	})
	if err != nil {
		return nil, nil, err
	}
	if len(items) > limit {
		return items[:limit], &items[limit-1].ID, nil
	}
	return items, nil, nil
}

// GetUserDeployment는 이 배포보다 새 기록이 있는지와 현재 서비스 중인 버전, 빌드 로그 상태를 같은 시점에 읽는다.
// 보관 기간이 지난 배포의 출력 끝부분은 정리 전이라도 내지 않는다.
func (s *Store) GetUserDeployment(ctx context.Context, owner, id int64) (UserDeploymentDetail, error) {
	var d UserDeploymentDetail
	var v Deployment
	var servingID *int64
	var hasLog bool
	var log BuildLogState
	row := s.pool.QueryRow(ctx, `
		SELECT `+userDeploymentColumns+`,d.reason_detail,
			NOT EXISTS (SELECT 1 FROM deployments WHERE app_id=a.id AND id>d.id),
			v.id,coalesce(v.commit_sha,''),coalesce(v.commit_message,''),v.finished_at,
			d.build_started_at,d.build_finished_at,d.failure_stage,d.completed_stage,
			l.deployment_id IS NOT NULL OR d.pruned_log,coalesce(l.build_stage_at,d.pruned_build_stage_at),
			l.ended_seq IS NOT NULL OR (l.deployment_id IS NULL AND d.pruned_log),coalesce(l.gap,false),coalesce(l.trimmed_before_line,0)
		FROM deployments d JOIN apps a ON a.id=d.app_id
		LEFT JOIN deployments v ON v.id=a.serving_deployment_id AND `+sqlServing+`
		LEFT JOIN build_logs l ON l.deployment_id=d.id
		WHERE a.owner_id=$1 AND a.delete_finished_at IS NULL AND d.id=$2`, owner, id)
	err := row.Scan(append(d.scanTargets(), &d.Latest, &servingID, &v.CommitSHA, &v.CommitMessage, &v.FinishedAt,
		&d.BuildStartedAt, &d.BuildFinishedAt, &d.FailureStage, &d.CompletedStage,
		&hasLog, &log.BuildStageAt, &log.Ended, &log.Gap, &log.TrimmedBeforeLine)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserDeploymentDetail{}, ErrNotFound
	}
	if err != nil {
		return UserDeploymentDetail{}, err
	}
	if servingID != nil {
		v.ID = *servingID
		d.ServingVersion = &v
	}
	if hasLog {
		late := d.FinishedAt != nil && !s.clockNow().Before(d.FinishedAt.Add(LogLateWindow))
		log.Missing = log.Gap || (late && !log.Ended)
		d.Log = &log
	}
	d.LogsExpired = s.logsExpired(d.FinishedAt, d.LogsPrunedAt)
	s.hideExpiredOutput(&d.Deployment)
	return d, nil
}
