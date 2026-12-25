package queue

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// 앱 a의 기록 d 말고 같은 주인의 자리를 쓰고 있는 빌드 수.
const sqlBuilding = `(SELECT count(*) FROM apps x JOIN deployments b ON b.app_id=x.id
  WHERE x.owner_id=a.owner_id AND b.id<>d.id AND b.origin <> 'token'
    AND b.build_started_at IS NOT NULL AND b.build_finished_at IS NULL)`

// 앱 a의 기록 d보다 먼저 자리를 쓸 기록 수. 실행할 수 없는 앞 앱은 뒤 앱을 막지 않는다.
const sqlAhead = `(` + sqlBuilding + ` + waiting_retries +
 (SELECT count(*) FROM apps x JOIN machines m2 ON m2.id=x.machine_id JOIN deployments b ON b.app_id=x.id
  WHERE x.owner_id=a.owner_id AND b.id<d.id AND b.status='queued' AND b.origin <> 'token'
    AND needs_build AND x.deleted_at IS NULL AND x.taken_down_at IS NULL
    AND (x.retry_after IS NULL OR x.retry_after<=coalesce($3::timestamptz,now()))
    AND m2.agent_seen_at > coalesce($3::timestamptz,now()) - interval 'agent_timeout milliseconds'
    AND coalesce(m2.free_commands,1)>0 AND (external_builder OR coalesce(m2.free_builds,1)>0)
    AND NOT EXISTS (SELECT FROM deployments p WHERE p.app_id=x.id AND
      (p.status IN ('running','verifying') OR (p.status='queued' AND p.id<b.id AND
       (p.restore_after IS NULL OR p.restore_after<=coalesce($3::timestamptz,now())))))
    AND NOT EXISTS (SELECT FROM commands c WHERE c.app_id=x.id AND c.kind IN ('restart','register','switch') AND c.status='started'))
)`

var (
	aliasD = regexp.MustCompile(`\bd\.`)
	aliasA = regexp.MustCompile(`\ba\.`)
	// sqlNeedsBuildAhead는 앱 x의 기록 b에 대한 store.SQLNeedsBuild다.
	sqlNeedsBuildAhead = aliasA.ReplaceAllString(aliasD.ReplaceAllString(store.SQLNeedsBuild, "b."), "x.")
)

func (q *Queue) ahead() string {
	return strings.NewReplacer("needs_build", sqlNeedsBuildAhead, "waiting_retries", q.waitingRetries(""), "external_builder", strconv.FormatBool(q.externalBuilds), "agent_timeout", strconv.FormatInt(q.CommandSilence.Milliseconds(), 10)).Replace(sqlAhead)
}

// 후보만 거른다. 최종 판정은 주인 잠금 안에서 다시 한다.
func (q *Queue) slotCandidate() string {
	return `(d.reason_code IS DISTINCT FROM 'wait_build_slot' OR NOT ` + store.SQLNeedsBuild + ` OR ` + q.Limits.BuildCandidateSQL(q.ahead()) + `)`
}

func (q *Queue) allowBuild(ctx context.Context, tx pgx.Tx, turn Turn, id int64) (bool, error) {
	limits, err := q.st.CheckBuildBudget(ctx, tx, turn.OwnerID, q.Limits)
	var exhausted *store.ErrBuildMinutesExhausted
	if errors.As(err, &exhausted) {
		_, err = tx.Exec(ctx, `UPDATE deployments SET status='skipped',reason_code='build_minutes_exhausted',
    reason_detail=$2, finished_at=$3,waiting_reason=NULL WHERE id=$1`, id, deploy.ReasonDetail{ResetAt: &exhausted.ResetAt}, exhausted.Now)
		return false, err
	}
	if err != nil {
		return false, err
	}
	var available bool
	err = tx.QueryRow(ctx, `SELECT `+q.ahead()+` < $2 FROM deployments d JOIN apps a ON a.id=d.app_id WHERE d.id=$1`, id, limits.BuildConcurrency, q.st.Now()).Scan(&available)
	if err != nil || available {
		return available, err
	}
	_, err = tx.Exec(ctx, `UPDATE deployments SET reason_code='wait_build_slot',waiting_reason=NULL WHERE id=$1`, id)
	return false, err
}

// 이미 허락한 에이전트 명령과 외부 빌드 예약은 끝나거나 유실될 때까지 자리를 쓴다.
func (q *Queue) releaseInterrupted(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, appID int64) error {
	_, err := db.Exec(ctx, notifyChanged(`UPDATE deployments d SET build_charge=coalesce(build_charge,'waived'),build_finished_at=coalesce($2::timestamptz,now())
 WHERE ($1::bigint=0 OR d.app_id=$1) AND d.build_started_at IS NOT NULL AND d.build_finished_at IS NULL AND d.status<>'running'
 AND NOT EXISTS (SELECT FROM apps a WHERE a.id=d.app_id AND `+store.SQLResumable+`)
 AND (d.external_build_until<=coalesce($2::timestamptz,now()) OR (d.external_build_until IS NULL AND d.external_build_id IS NULL))
 AND NOT EXISTS (SELECT FROM commands c JOIN machines m ON m.id=c.machine_id WHERE c.deployment_id=d.id AND c.kind='build'
   AND c.status='started' AND c.agent_instance_id=m.agent_instance_id AND c.reported_at>=coalesce($2::timestamptz,now())-make_interval(secs=>$3))`), appID, q.st.Now(), q.CommandSilence.Seconds())
	return err
}

// 배포가 끝나거나 취소돼 멈춰야 할 외부 빌드.
const sqlInterruptedBuilds = ` FROM deployments d JOIN apps a ON a.id=d.app_id
 WHERE d.status<>'running' AND NOT ` + store.SQLResumable + ` AND d.build_started_at IS NOT NULL
 AND d.build_finished_at IS NULL AND d.external_build_id IS NOT NULL`

// InterruptedBuilds는 배포가 취소됐거나 실패해 멈춰야 할 외부 빌드의 ID다.
func (q *Queue) InterruptedBuilds(ctx context.Context) (map[int64]string, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	rows, err := q.pool.Query(ctx, `SELECT d.id,d.external_build_id`+sqlInterruptedBuilds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[int64]string{}
	for rows.Next() {
		var id int64
		var external string
		if err := rows.Scan(&id, &external); err != nil {
			return nil, err
		}
		ids[id] = external
	}
	return ids, rows.Err()
}

func (q *Queue) requestOrigin(ctx context.Context, tx pgx.Tx, appID int64, conditions []AppCondition) (string, error) {
	if _, err := lockDeployable(ctx, tx, appID, conditions); err != nil {
		return "", err
	}
	for _, c := range conditions {
		if c.OwnerID != 0 {
			_, err := q.st.CheckBuildBudget(ctx, tx, c.OwnerID, q.Limits)
			return "user", err
		}
	}
	return "token", nil
}
