package queue

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// CommandsOpen은 지금 에이전트의 미완료 명령이 있는지다. 경로 삭제는 에이전트가 바뀌어도 프록시에 남을 수 있어 함께 본다.
func (q *Queue) CommandsOpen(ctx context.Context, turn Turn) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var open bool
	err := q.pool.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM commands c JOIN machines m ON m.id=c.machine_id
 WHERE c.app_id=$1 AND c.status='started' AND (
     (c.kind='retire' AND c.handle IS NOT NULL) OR
     (c.agent_instance_id IS NOT DISTINCT FROM m.agent_instance_id AND (c.kind='retire' OR $2))))`, turn.AppID, turn.Purpose == PurposeOffline || turn.Restoring).Scan(&open)
	return open, err
}

// ReserveBuild는 외부 빌드를 부르기 전에 실행 권한과 시작 중임을 함께 적는다. 차례를 잃었으면 ErrLost다.
func (q *Queue) ReserveBuild(ctx context.Context, job Job, within time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	generation, err := lockApp(ctx, tx, job.AppID)
	if err != nil {
		return err
	}
	if generation != job.Generation {
		return ErrLost
	}
	tag, err := tx.Exec(ctx, `UPDATE deployments SET external_build_until=coalesce($3::timestamptz,now())+make_interval(secs=>$2)
 WHERE id=$1 AND status='running' AND generation=$4 AND external_build_id IS NULL`, job.DeploymentID, within.Seconds(), q.st.Now(), job.Generation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return tx.Commit(ctx)
}

// RecordBuild는 외부 빌드의 ID를 적는다. 취소된 뒤에 도착한 ID도 보관한다.
// 빈 ID는 예약까지 지우므로, 빌드가 끝났거나 시작되지 않은 것이 확실할 때만 넘긴다. 그사이 버린 시도거나 자리를 놓았으면 ErrLost다.
func (q *Queue) RecordBuild(ctx context.Context, job Job, id string) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var appID int64
	err = tx.QueryRow(ctx, `UPDATE deployments d SET external_build_id=NULLIF($2,''),
 external_build_until=CASE WHEN $2<>'' THEN external_build_until END WHERE d.id=$1 AND d.build_finished_at IS NULL AND `+store.SQLBuildAttempt+`=$3
 RETURNING d.app_id`,
		job.DeploymentID, id, job.BuildGeneration).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLost
	}
	if err != nil {
		return err
	}
	if id == "" {
		err = store.Notify(ctx, tx, store.SignalWork) // 취소된 배포면 예약하던 빌드 자리가 빈다.
	} else {
		err = notifyBuilds(ctx, tx, appID)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ExternalBuilds는 외부 빌드의 ID를 돌려준다. 아직 ID를 모르는 빌드가 있으면 starting이다.
func (q *Queue) ExternalBuilds(ctx context.Context, turn Turn) (map[int64]string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	rows, err := q.pool.Query(ctx, `SELECT id,coalesce(external_build_id,'') FROM deployments
 WHERE app_id=$1 AND (external_build_id IS NOT NULL OR external_build_until IS NOT NULL)
 AND (external_build_until IS NULL OR external_build_until>coalesce($2::timestamptz,now()))`, turn.AppID, q.st.Now())
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	ids := map[int64]string{}
	starting := false
	for rows.Next() {
		var dep int64
		var id string
		if err := rows.Scan(&dep, &id); err != nil {
			return nil, false, err
		}
		if id == "" {
			starting = true
		} else {
			ids[dep] = id
		}
	}
	return ids, starting, rows.Err()
}

// retryRestore는 복원 실패와 다음 시도를 함께 적는다. 그사이 새로 들어온 재개 요청은 바꾸지 않는다.
func (q *Queue) retryRestore(ctx context.Context, tx pgx.Tx, appID, id int64, permanent bool) error {
	var attempts int
	var wanted, serving bool
	err := tx.QueryRow(ctx, `SELECT d.check_attempts, a.serving_deployment_id IS NOT NULL, a.restore_wanted
 AND d.kind='restore' AND d.source_deployment_id IS NOT DISTINCT FROM a.restore_deployment_id
 AND NOT EXISTS (SELECT 1 FROM deployments WHERE app_id=a.id AND kind='restore' AND status='queued')
 FROM apps a JOIN deployments d ON d.app_id=a.id WHERE a.id=$1 AND d.id=$2`, appID, id).Scan(&attempts, &serving, &wanted)
	if err != nil || !wanted {
		return err
	}
	if permanent || serving {
		_, err = tx.Exec(ctx, `UPDATE apps SET restore_wanted=false,restore_deployment_id=NULL WHERE id=$1`, appID)
		return err
	}
	delay := min(10*time.Second<<min(attempts, 5), 5*time.Minute)
	_, err = tx.Exec(ctx, `
		INSERT INTO deployments(origin, app_id, commit_sha, kind, status, source_deployment_id, image, check_attempts, restore_after,commit_message)
		SELECT 'system', app_id, commit_sha, $2, 'queued', source_deployment_id, image, check_attempts+1,
		       coalesce($3::timestamptz,now())+make_interval(secs=>$4),commit_message
		FROM deployments WHERE id=$1`, id, store.KindRestore, q.st.Now(), delay.Seconds())
	return err
}

// CanceledBuilds는 멈춰야 할 빌드를 그 빌드를 실행한 에이전트에만 돌려준다. 결과가 올 때까지 폴링마다 다시 알린다.
func (q *Queue) CanceledBuilds(ctx context.Context, machineID int64, instance string, running []string) ([]string, error) {
	rows, err := q.pool.Query(ctx, `
 SELECT c.id::text FROM commands c JOIN deployments d ON d.id=c.deployment_id
 WHERE c.machine_id=$1 AND c.agent_instance_id=$2 AND c.id=ANY($3::uuid[])
 AND c.status='started' AND c.kind='build'
 AND ((d.status<>'running' AND NOT EXISTS (SELECT FROM apps a WHERE a.id=d.app_id AND `+store.SQLResumable+`))
      OR `+store.SQLBuildAttempt+` IS DISTINCT FROM c.generation)`, machineID, instance, running)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CompleteBuild는 끝난 외부 빌드의 자리를 반환한다. 취소된 배포도 같다.
// attempt는 그 빌드를 시작한 세대이고, 이미 버린 시도면 아무것도 적지 않는다. 0이면 보지 않는다.
func (q *Queue) CompleteBuild(ctx context.Context, id, attempt int64, timing *deploy.BuildTiming) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := q.completeBuild(ctx, tx, id, attempt, timing); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// 잠금 순서는 앱, 주인이다. 늦게 온 결과는 먼저 정한 면제를 바꾸지 않는다.
// 배포가 진행 중이면 외부 빌드의 ID를 남긴다. 결과를 적기 전에 서버가 멈춰도 다시 읽을 수 있어야 한다.
func (q *Queue) completeBuild(ctx context.Context, tx pgx.Tx, id, attempt int64, timing *deploy.BuildTiming) error {
	var owner *int64
	var origin *string
	if err := tx.QueryRow(ctx, `SELECT a.owner_id,d.origin FROM apps a JOIN deployments d ON d.app_id=a.id
 WHERE d.id=$1 FOR NO KEY UPDATE OF a`, id).Scan(&owner, &origin); err != nil {
		return err
	}
	if owner != nil {
		if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, *owner); err != nil {
			return err
		}
	}
	var finished *time.Time
	minutes := timing.Minutes()
	if minutes > 0 && owner != nil && origin != nil && *origin != "token" {
		finished = &timing.FinishedAt
	}
	_, err := tx.Exec(ctx, `UPDATE deployments d SET
 external_build_id=CASE WHEN status='running' THEN external_build_id END,
 external_build_until=CASE WHEN status='running' THEN external_build_until END,
 build_finished_at=coalesce($2::timestamptz,statement_timestamp()),
 build_minutes=CASE WHEN build_charge IS NULL AND $3::timestamptz IS NOT NULL THEN $4::integer ELSE build_minutes END,
 build_charged_at=CASE WHEN build_charge IS NULL THEN $3 ELSE build_charged_at END,
 build_charge=coalesce(build_charge,CASE WHEN $3 IS NULL THEN 'waived' ELSE 'charged' END)
 WHERE id=$1 AND build_finished_at IS NULL AND ($5::bigint=0 OR `+store.SQLBuildAttempt+`=$5)`, id, q.st.Now(), finished, minutes, attempt)
	if err != nil {
		return err
	}
	return store.Notify(ctx, tx, store.SignalWork) // 동시 빌드 자리가 비었다.
}
