package queue

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sena-1212/liftoff/internal/store"
)

// CommandsOpen은 지금 에이전트의 미완료 명령을 확인한다. 경로 삭제 exec는 차례를 잡은 뒤
// 인스턴스가 바뀌어도 프록시에 남을 수 있어 settle이 닫기 전까지 기다린다.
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

// ReserveBuild는 외부 호출 전에 실행 권한과 시작 중임을 한 번에 기록한다.
// 취소와 경합하면 앱 잠금을 먼저 잡은 쪽이 결정한다.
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

// RecordBuild는 취소된 뒤에 도착한 ID도 보관한다. 종료를 확인했을 때만 비운다.
func (q *Queue) RecordBuild(ctx context.Context, deploymentID int64, id string) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, `UPDATE deployments SET external_build_id=NULLIF($2,''),
 external_build_until=CASE WHEN $2<>'' THEN external_build_until END WHERE id=$1`, deploymentID, id)
	return err
}

// ExternalBuilds는 아직 ID를 모르는 빌드가 있으면 starting도 돌려준다.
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

// retryRestore는 실패 기록과 다음 시도를 함께 커밋한다. 확정 도중 다시 일시 중지했다 재개했으면 새 요청을 그대로 둔다.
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
	// 접근 확인과 같은 간격으로 다시 시도한다.
	delay := min(10*time.Second<<min(attempts, 5), 5*time.Minute)
	_, err = tx.Exec(ctx, `
		INSERT INTO deployments(origin, app_id, commit_sha, kind, status, source_deployment_id, image, check_attempts, restore_after,commit_message)
		SELECT 'system', app_id, commit_sha, $2, 'queued', source_deployment_id, image, check_attempts+1,
		       coalesce($3::timestamptz,now())+make_interval(secs=>$4),commit_message
		FROM deployments WHERE id=$1`, id, store.KindRestore, q.st.Now(), delay.Seconds())
	return err
}

// CanceledBuilds는 이미 허락한 빌드 중 배포가 더는 진행 중이 아닌 것(취소, 무응답·서버 교대로 실패 확정 등)을 실행한
// 에이전트에만 돌려준다. 진행 중이 아닌 기록의 빌드 결과는 세대 확인으로 어차피 반영되지 않는다.
// 응답이 유실되면 다음 폴링에서 다시 알린다. 결과가 오기 전에 명령을 닫지는 않는다.
func (q *Queue) CanceledBuilds(ctx context.Context, machineID int64, instance string, running []string) ([]string, error) {
	rows, err := q.pool.Query(ctx, `
 SELECT c.id::text FROM commands c JOIN deployments d ON d.id=c.deployment_id
 WHERE c.machine_id=$1 AND c.agent_instance_id=$2 AND c.id=ANY($3::uuid[])
 AND c.status='started' AND c.kind='build' AND d.status<>'running'`, machineID, instance, running)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
