package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// 앱 a의 상태를 묻는 조건. 가져가기 쿼리들이 함께 쓴다.
const (
	// 복원 재시도만 미룬다. 그동안 새 push가 성공하면 serve가 복원을 건너뛴다.
	sqlDue          = `(d.status = 'queued' AND (d.restore_after IS NULL OR d.restore_after <= coalesce($3::timestamptz, now())))`
	sqlHasQueued    = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'queued' AND d.reason_code IS DISTINCT FROM 'wait_build_slot')`
	sqlHasRunning   = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'running')`
	sqlHasVerifying = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'verifying')`
	sqlHasActive    = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status IN ('running', 'verifying'))`
	// 기록 d가 빌드해야 하는지. 이미지가 있는 롤백과 복원만 빌드하지 않는다. 시작(startNext), 빌드 자리 예약(StartNext),
	// 차례 후보(readyWork), 폴링의 빌드 자리 계산(Poll)이 같은 기준을 쓰도록 이 조각을 함께 쓴다.
	sqlNeedsBuild = `NOT (d.kind IN ('rollback', 'restore') AND COALESCE(d.image, '') <> '')`
	// 일시 중지했거나 삭제를 요청한 앱이다. 배포를 시작하지 않고, 일반 점검(재등록·재시작·정리)도 하지 않는다.
	sqlRemoved = `NOT ` + store.SQLAppDeployable
	// 허락받고 결과가 아직 없는 프록시 호출(전환, 재등록). 작업 차례가 비었는데 남아 있으면 그 호출을 시킨 실행이 멈춘 것이다.
	// retire는 에이전트가 실행 중이면 컨테이너 정리까지 기다린다. 결과를 잃었거나 인스턴스가 바뀐 때만 exec를 조회한다.
	sqlOpenCall = `c.status = 'started' AND (c.kind IN ('switch', 'register') OR
    (c.kind = 'retire' AND c.handle IS NOT NULL AND (c.outcome = 'unknown' OR c.agent_instance_id IS DISTINCT FROM
       (SELECT m.agent_instance_id FROM machines m WHERE m.id=c.machine_id))))`
	sqlHasOpenCall = `EXISTS (SELECT 1 FROM commands c WHERE c.app_id = a.id AND ` + sqlOpenCall + `)`
	// 허락받고 결과가 아직 없는 restart. 허락된 Docker 시작은 서버가 차례를 잃은 뒤에도 계속될 수 있으므로, 확실한 결과가
	// 오거나 확정 절차가 기한 뒤에 확정할 때까지 배포와 점검을 막는다. 상태는 허락할 때 started가 되므로 늘 허락받은 것이다.
	sqlHasOpenRestart = `EXISTS (SELECT 1 FROM commands c WHERE c.app_id = a.id AND c.kind = 'restart' AND c.status = 'started')`
	// 자동 재시작을 해도 되는 앱: 대기 중인 기록이 없다. 배포·롤백이 컨테이너를 바꾸거나 다시 서비스하므로 먼저다.
	// 재시작이 결과 모름으로 끝나기를 되풀이해도(확정 기한마다 차단) 대기 중인 배포가 시작하지 못하는 일이 없게 한다.
	sqlRestartAllowed = `NOT ` + sqlHasQueued
	// 확정할 것이 있다: 확인 중인 기록, 끝났는지 모르는 프록시 호출이나 restart.
	sqlUnsettled = `(` + sqlHasVerifying + ` OR ` + sqlHasOpenCall + ` OR ` + sqlHasOpenRestart + `)`
	// 점검 기한이 됐다.
	sqlNextCheckDue = `(a.next_check_at IS NULL OR a.next_check_at <= coalesce($3::timestamptz, now()))`
	// 일시 중지·삭제를 실제 상태에 맞출 때가 된 앱: 경로와 컨테이너를 지운 것을 아직 확인하지 못했거나, 삭제의 정리가 남았거나,
	// 일시 중지한 앱을 다시 맞출 점검 기한이 됐다. 일시 중지한 앱은 지운 것을 확인한 뒤에도 점검 주기마다 다시 본다.
	sqlOfflineDue = `(` + sqlRemoved + ` AND (a.offline_at IS NULL OR a.deleted_at IS NOT NULL OR ` + sqlNextCheckDue + `))`
	// 점검할 것이 있는 앱: 서비스 중인 버전이 있거나, 서비스한 적이 없어도 컨테이너를 만든 기록이 있다(남은 컨테이너 정리).
	// 점검 기한을 먼저 본다. 기한이 안 된 앱에서 배포 이력을 읽지 않게 한다(sqlPruneDue도 같다).
	// 일시 중지하거나 삭제한 앱은 빼서, 점검이 그 앱을 다시 등록하거나 다시 시작하지 않게 한다(sqlPruneDue도 같다).
	sqlCheckDue = `(` + store.SQLAppDeployable + ` AND ` + sqlNextCheckDue + `
	                AND (a.serving_deployment_id IS NOT NULL
	                     OR EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.container IS NOT NULL)))`
	// 이미지를 정리할 때가 된 앱: 끝난 기록이 있고, 마지막 정리 뒤에 끝난 기록이 있거나 정리한 지 정리 주기($2초)가 지났다.
	// 컨테이너를 만들기 전에 실패한 첫 배포처럼 점검할 것이 없는 앱도 빌드한 이미지는 남으므로 고른다.
	// 점검 기한도 함께 보므로, 정리를 끝내지 못하고 차례를 놓은 앱은 다음 점검 때까지 다시 고르지 않는다.
	sqlPruneDue = `(` + store.SQLAppDeployable + ` AND ` + sqlNextCheckDue + `
	                AND EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.finished_at IS NOT NULL
	                            AND (a.pruned_at IS NULL OR d.finished_at > a.pruned_at
	                                 OR a.pruned_at < coalesce($3::timestamptz, now()) - make_interval(secs => $2))))`
)

// readyWork는 앱 a(머신 m)에 지금 시작할 수 있는 기록이 있는지 묻는 조건이다. 외부에서 빌드하면 빌드 자리와 상관없다.
func (q *Queue) readyWork() string {
	return `(` + store.SQLAppDeployable + ` AND coalesce((SELECT
 (` + strconv.FormatBool(q.externalBuilds) + ` OR coalesce(m.free_builds,1)>0 OR NOT ` + sqlNeedsBuild + `)
 AND ` + q.slotCandidate() + ` FROM deployments d WHERE d.app_id=a.id AND ` + sqlDue + ` ORDER BY d.id LIMIT 1),false))`
}

// DefaultPruneInterval은 새로 끝난 기록이 없어도 앱의 이미지를 다시 정리하는 주기다.
const DefaultPruneInterval = time.Hour

// Purpose는 작업 차례를 잡은 까닭이다.
type Purpose string

const (
	// PurposeSettle: 중단된 작업의 결과를 확정한다. 다른 일보다 먼저 한다.
	PurposeSettle Purpose = "settle"
	// PurposeOffline: 일시 중지했거나 삭제를 요청한 앱의 경로와 컨테이너를 지우고, 삭제면 남은 정리를 마친다. 일시 중지한 앱은 지운 뒤에도
	// 점검 주기마다 다시 맞춘다. 끝나면 일반 점검으로 넘어가지 않고 차례를 놓는다.
	PurposeOffline Purpose = "offline"
	// PurposeWork: 대기 중인 기록을 실행한다. 실행 전에 프록시를 점검한다.
	PurposeWork Purpose = "work"
	// PurposeCheck: 할 일이 없는 앱의 프록시를 점검한다.
	PurposeCheck Purpose = "check"
)

// Turn은 잡은 작업 차례다. 차례를 잡은 동안 그 앱의 배포, 롤백, 확정, 프록시 점검은 이 서버만 한다.
type Turn struct {
	Restoring  bool
	OwnerID    int64
	AppID      int64
	MachineID  int64
	Generation int64
	AppName    string
	HealthPath string
	Port       int
	// ServingID와 ServingContainers는 차례를 잡았을 때 기록상 서비스 중인 기록과 그 컨테이너다. 없으면 0과 빈 목록이다.
	ServingID         int64
	ServingContainers []string
	// ServingDeployTimeout은 프록시 복구 등록에 쓰는 서비스 중인 배포의 헬스체크 대기다.
	ServingDeployTimeout time.Duration
	// ServingStopTimeout은 서비스 중인 기록이 시작할 때 고정한 종료 대기다. 그 컨테이너를 멈출 때 쓴다. 0이면 정하지 않았다.
	ServingStopTimeout time.Duration
	Purpose            Purpose
	// PruneDue는 차례를 잡을 때 이 앱의 이미지를 정리할 때였는지다(sqlPruneDue). 할 일이 없으면 정리한다.
	PruneDue bool
}

// ClaimFilter는 이 서버에 남은 자리로 잡을 수 있는 차례다.
type ClaimFilter struct {
	// Work는 배포 자리가 있는지다. 없으면 대기 중인 기록을 까닭으로 차례를 잡지 않고, 잡더라도 목적은 work가 아니다.
	Work bool
	// Maintenance는 확정·일시 중지·점검·정리 자리가 있는지다. 없으면 확정할 것이 남은 앱은 고르지 않는다(확정 전에는 배포를 시작하지 않는다).
	Maintenance bool
}

// Job은 이 차례로 명령을 만들고 임대를 갱신할 때 쓰는 값이다. 배포 기록은 없다.
func (t Turn) Job() Job {
	return Job{
		AppID: t.AppID, MachineID: t.MachineID, Generation: t.Generation,
		AppName: t.AppName, OwnerID: t.OwnerID, HealthPath: t.HealthPath, Port: t.Port,
		PreviousContainers: t.ServingContainers, PreviousStopTimeout: t.ServingStopTimeout,
	}
}

// takeTurn은 잠근 앱의 세대를 올리고 작업 차례를 잡는다. 이전 세대의 실행 시작 전 명령은 무효가 된다.
func (q *Queue) takeTurn(ctx context.Context, tx pgx.Tx, appID int64) (Turn, error) {
	turn := Turn{AppID: appID}
	var servingID *int64
	if err := tx.QueryRow(ctx, `
		UPDATE apps
		SET generation = generation + 1, turn_holder = $2, turn_expires_at = coalesce($4::timestamptz, now()) + make_interval(secs => $3)
		WHERE id = $1
		RETURNING generation, machine_id, name, health_path, port, serving_deployment_id, COALESCE(owner_id,0), restore_wanted`,
		appID, q.owner, q.Lease.Seconds(), q.st.Now()).Scan(&turn.Generation, &turn.MachineID, &turn.AppName,
		&turn.HealthPath, &turn.Port, &servingID, &turn.OwnerID, &turn.Restoring); err != nil {
		return Turn{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE commands SET status = 'void', finished_at = coalesce($3::timestamptz, now())
		WHERE app_id = $1 AND status IN ('pending', 'delivered') AND generation < $2`, appID, turn.Generation, q.st.Now()); err != nil {
		return Turn{}, err
	}
	if servingID != nil {
		turn.ServingID = *servingID
		var container *string
		var deploySeconds, stopSeconds int
		if err := tx.QueryRow(ctx, `
			SELECT container, COALESCE(deploy_timeout_seconds, 0), COALESCE(stop_timeout_seconds, 0)
			FROM deployments WHERE id = $1`, *servingID).Scan(&container, &deploySeconds, &stopSeconds); err != nil {
			return Turn{}, err
		}
		turn.ServingDeployTimeout = time.Duration(deploySeconds) * time.Second
		turn.ServingStopTimeout = time.Duration(stopSeconds) * time.Second
		turn.ServingContainers = containersIn(container)
	}
	return turn, nil
}

// startNext는 차례를 잡은 앱에서 가장 오래 기다린 기록을 진행 중으로 바꾼다. 대기 중인 기록이 없으면 nil이다.
// 일시 중지하거나 삭제한 앱에서는 복원 기록을 포함해 아무것도 시작하지 않는다.
func (q *Queue) startNext(ctx context.Context, tx pgx.Tx, turn Turn, checkedID int64, sha, message string) (*Job, error) {
	job := turn.Job()
	var limited bool
	// 롤백과 복원은 대상 기록이 서비스했던 이미지를 갖고 있다. 다른 종류는 대기 중일 때 이미지가 없다.
	err := tx.QueryRow(ctx, `
		SELECT d.id, d.commit_sha, d.kind, CASE WHEN `+sqlNeedsBuild+` THEN '' ELSE d.image END,
		       a.repo_url, a.branch, coalesce(d.origin <> 'token',false)
		FROM deployments d JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND a.generation=$2 AND `+sqlDue+` AND `+store.SQLAppDeployable+`
		ORDER BY d.id LIMIT 1`, turn.AppID, turn.Generation, q.st.Now()).Scan(&job.DeploymentID, &job.CommitSHA, &job.Kind, &job.Image,
		&job.RepoURL, &job.Branch, &limited)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if checkedID != 0 && job.DeploymentID != checkedID {
		return nil, nil
	}
	if limited && turn.OwnerID != 0 && job.Image == "" {
		ok, err := q.allowBuild(ctx, tx, turn, job.DeploymentID)
		if err != nil || !ok {
			return nil, err
		}
	}
	if sha != "" {
		job.CommitSHA = sha
	}
	// 시작하는 이 문장에서 앱의 헬스체크 대기와 종료 대기를 읽어 기록에 고정한다. 차례를 잡은 뒤 재등록 등으로 오래
	// 걸렸더라도 그 사이에 성공한 수정이 이 배포에 반영되고, 시작한 뒤의 수정은 이 배포에 영향이 없다.
	var deploySeconds, stopSeconds int
	err = tx.QueryRow(ctx, `
		UPDATE deployments d
		SET status = 'running', reason_code = NULL, started_at = coalesce($5::timestamptz, now()), generation = $2, waiting_reason = NULL,
		    build_started_at=CASE WHEN $8 THEN coalesce($5::timestamptz,statement_timestamp()) END,agent_build = $3, commit_sha=$4, commit_message=CASE WHEN $6 THEN nullif($7,'') ELSE d.commit_message END,
		    deploy_timeout_seconds = a.deploy_timeout_seconds, stop_timeout_seconds = a.stop_timeout_seconds
		FROM apps a
		WHERE d.id = $1 AND d.status = 'queued' AND a.id = d.app_id
		RETURNING COALESCE(d.deploy_timeout_seconds, 0), COALESCE(d.stop_timeout_seconds, 0)`,
		job.DeploymentID, job.Generation, !q.externalBuilds, job.CommitSHA, q.st.Now(), sha != "", message, job.Image == "").Scan(&deploySeconds, &stopSeconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("queue: deployment %d was not queued any more", job.DeploymentID)
	}
	if err != nil {
		return nil, err
	}
	job.Containers = containersOf(job.AppName, job.DeploymentID)
	job.DeployTimeout = time.Duration(deploySeconds) * time.Second
	job.StopTimeout = time.Duration(stopSeconds) * time.Second
	return &job, nil
}

// ClaimTurn은 손볼 것이 있는 앱 하나의 작업 차례를 filter의 자리 안에서 잡는다. 없으면 nil을 돌려준다.
// 확정할 것이 있는 앱을 가장 먼저, 다음으로 일시 중지하거나 삭제할 앱, 대기 중인 기록이 있는 앱, 마지막으로 점검이나 이미지 정리
// 때가 된 앱을 고른다. 일시 중지하거나 삭제한 앱도 확정이 먼저다. 전환을 보낸 배포의 실제 결과를 알아야 무엇을 지울지 정해진다.
// 삭제가 끝난 앱은 고르지 않는다. 점검과 정리는 둘 다 점검 기한(next_check_at)에 묶여 있으므로 한 종류의 후보로 보고 기한이 오래 지난 앱부터
// 고른다. 점검을 먼저 고르면 점검할 앱이 늘 있을 때 정리만 필요한 앱이 차례를 얻지 못한다.
// 확정할 것이 남은 앱에서는 다른 일을 시작하지 않는다.
// 에이전트가 연결되지 않은 머신의 앱과, 에이전트가 마지막 폴링에서 남은 자리가 없다고 알린 머신의 앱은 고르지 않는다.
// 명령을 보내도 가져가지 않으므로 차례가 이 서버의 자리만 쥐게 된다. 자리를 알리지 않는 옛 에이전트의 머신은 지금처럼 고른다.
// 빌드 자리가 없으면 첫 대기 기록을 에이전트가 빌드하는 앱은 work로 잡지 않는다. 점검과 기존 이미지로의 롤백은 할 수 있다.
// 목적이 work면 배포 자리를, settle·offline·check면 확정·점검·정리 자리를 쓴다.
func (q *Queue) ClaimTurn(ctx context.Context, filter ClaimFilter) (*Turn, error) {
	if !filter.Work && !filter.Maintenance {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	readyWork := q.readyWork()
	// 후보 조건은 잠근 뒤 목적을 정하는 아래 switch와 같아야 한다. 다르면 고른 앱을 그냥 놓거나 자리 밖의 일을 잡는다.
	// $3은 시험 시각, $4는 확정·점검·정리 자리, $5는 배포 자리가 있는지다.
	var appID int64
	err = tx.QueryRow(ctx, `
		SELECT a.id
		FROM apps a
		JOIN machines m ON m.id = a.machine_id
		WHERE a.turn_holder IS NULL AND a.delete_finished_at IS NULL
		  AND m.agent_seen_at > coalesce($3::timestamptz, now()) - make_interval(secs => $1)
		  AND (m.free_commands IS NULL OR m.free_commands > 0)
		  AND NOT `+sqlHasRunning+`
		  AND (a.retry_after IS NULL OR a.retry_after <= coalesce($3::timestamptz, now()))
		  AND ($4 OR NOT `+sqlUnsettled+`)
		  AND (($4 AND (`+sqlUnsettled+` OR `+sqlOfflineDue+` OR `+sqlCheckDue+` OR `+sqlPruneDue+`)) OR ($5 AND `+readyWork+`))
		ORDER BY `+sqlUnsettled+` DESC, `+sqlOfflineDue+` DESC, ($5 AND `+readyWork+`) DESC, a.next_check_at NULLS FIRST, a.id
		LIMIT 1
		FOR NO KEY UPDATE OF a SKIP LOCKED`,
		AgentTimeout.Seconds(), q.PruneInterval.Seconds(), q.st.Now(), filter.Maintenance, filter.Work).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// 앱 행을 잠근 뒤 새 문장으로 다시 본다. 위의 조건은 잠금을 얻기 전의 모습일 수 있다.
	// free_commands와 agent_seen_at은 후보를 좁히는 참고값이다. 사이에 전체 자리가 차면 유지보수 명령은 전달 기한으로 차례를 놓지만,
	// work 차례의 배포 명령은 전달 기한이 없어 배포처럼 에이전트 자리가 날 때까지 기다린다.
	var free, unsettled, offlineDue, ready, checkDue, pruneDue bool
	if err := tx.QueryRow(ctx, `
		SELECT a.turn_holder IS NULL AND a.delete_finished_at IS NULL AND NOT `+sqlHasRunning+`
		       AND (a.retry_after IS NULL OR a.retry_after <= coalesce($3::timestamptz, now())),
		       `+sqlUnsettled+`, `+sqlOfflineDue+`, `+readyWork+`, `+sqlCheckDue+`, `+sqlPruneDue+`
		FROM apps a JOIN machines m ON m.id = a.machine_id
		WHERE a.id = $1`, appID, q.PruneInterval.Seconds(), q.st.Now()).Scan(&free, &unsettled, &offlineDue, &ready, &checkDue, &pruneDue); err != nil {
		return nil, err
	}
	var purpose Purpose
	switch {
	case !free:
		return nil, nil
	case unsettled && filter.Maintenance:
		purpose = PurposeSettle
	case unsettled:
		return nil, nil
	case offlineDue && filter.Maintenance:
		purpose = PurposeOffline
	case ready && filter.Work:
		purpose = PurposeWork
	case (checkDue || pruneDue) && filter.Maintenance:
		purpose = PurposeCheck
	default:
		return nil, nil
	}
	turn, err := q.takeTurn(ctx, tx, appID)
	if err != nil {
		return nil, err
	}
	turn.Purpose = purpose
	turn.PruneDue = pruneDue
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &turn, nil
}

// StartNext는 잡고 있는 차례로 가장 오래 기다린 기록을 진행 중으로 바꿔 돌려준다. 대기 중인 기록이 없거나
// 그 앱에 확정할 것이 남아 있거나 필요한 빌드 자리가 없으면 nil이다. 차례를 잃었으면 ErrLost를 돌려준다.
func (q *Queue) StartNext(ctx context.Context, turn Turn) (*Job, error) {
	return q.StartChecked(ctx, turn, 0, "", "")
}

// StartChecked는 확인하는 동안 다음 배포가 바뀌었으면 아무것도 시작하지 않는다.
func (q *Queue) StartChecked(ctx context.Context, turn Turn, checkedID int64, sha, message string) (*Job, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return nil, err
	}
	// 점검 차례에서도 시작할 수 있으므로 빌드 자리를 다시 본다.
	var ready bool
	if err := tx.QueryRow(ctx, `
		SELECT NOT `+sqlUnsettled+` AND `+q.readyWork()+`
		FROM apps a JOIN machines m ON m.id = a.machine_id WHERE a.id = $1 AND a.generation=$2`, turn.AppID, turn.Generation, q.st.Now()).Scan(&ready); err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	job, err := q.startNext(ctx, tx, turn, checkedID, sha, message)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, tx.Commit(ctx)
	}
	// startNext는 sqlNeedsBuild로 이미지를 정하므로, 이미지가 비었으면 빌드하는 기록이다.
	if job.Image == "" && !q.externalBuilds {
		// 다른 앱도 같은 머신에서 시작할 수 있으므로 빌드 자리 하나를 원자적으로 예약한다. 빌드 명령을 넘기기 전의
		// 폴링도 이 배포를 빼고 자리를 적으므로(Poll), 예약은 빌드 명령이 에이전트에게 넘어갈 때까지 이어진다.
		tag, err := tx.Exec(ctx, `
			UPDATE machines SET free_builds = free_builds - 1
			WHERE id = $1 AND (free_builds > 0 OR free_builds IS NULL)`, job.MachineID)
		if err != nil || tag.RowsAffected() == 0 {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return job, nil
}

// lockTurn은 앱 행을 잠그고 이 서버가 그 세대의 차례를 아직 잡고 있는지 본다. 아니면 ErrLost다.
func (q *Queue) lockTurn(ctx context.Context, tx pgx.Tx, turn Turn) error {
	var (
		generation int64
		holder     *string
	)
	if err := tx.QueryRow(ctx, `SELECT generation, turn_holder FROM apps WHERE id = $1 FOR NO KEY UPDATE`,
		turn.AppID).Scan(&generation, &holder); err != nil {
		return err
	}
	if generation != turn.Generation || holder == nil || *holder != q.owner {
		return ErrLost
	}
	return nil
}

// ReleaseTurn은 차례를 놓는다. nextCheck가 0 이상이면 그만큼 뒤에 프록시를 점검하게 하고(0이면 바로),
// 음수면 점검 시각을 그대로 둔다. retryAfter가 0보다 크면 그동안은 이 앱의 차례를 다시 잡지 않는다
// (아직 확정하거나 점검할 수 없었을 때 잠깐 쉬었다 다시 하려고 쓴다).
// waitReason은 대기 중인 작업을 시작하지 못한 까닭이다. 비어 있지 않으면 그 앱의 대기 중인 기록에 대기 사유로 보인다.
// 세대가 바뀌었으면(다른 쪽이 넘겨받았으면) 아무것도 하지 않는다.
// PostgreSQL이 0과 비교하는 간격을 정수로 추론하면 초 미만이 잘리므로 초는 float8로 받는다.
func (q *Queue) ReleaseTurn(ctx context.Context, turn Turn, nextCheck, retryAfter time.Duration, waitReason string) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, `
		UPDATE apps
		SET turn_holder = NULL, turn_expires_at = NULL,
		    next_check_at = CASE WHEN $4::float8 >= 0 THEN coalesce($7::timestamptz, now()) + make_interval(secs => $4) ELSE next_check_at END,
		    retry_after = CASE WHEN $5::float8 > 0 THEN coalesce($7::timestamptz, now()) + make_interval(secs => $5) ELSE NULL END,
		    removal_attempts = CASE WHEN $8 AND $5::float8 <= 0 THEN 0 ELSE removal_attempts END,
		    wait_reason = NULLIF($6, '')
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`,
		turn.AppID, turn.Generation, q.owner, nextCheck.Seconds(), retryAfter.Seconds(), waitReason, q.st.Now(),
		turn.Purpose == PurposeOffline)
	return err
}

// DeferRemoval은 일시 중지·삭제 정리를 마치지 못한 offline 차례를 놓고 다시 시도할 때를 정한다. 간격은 연달아 미룬 횟수마다
// first에서 두 배씩 늘어 most에서 멈춘다. 횟수는 offline 차례를 미루지 않고 놓거나(정리를 마침) 새 요청을 받을 때만
// 0이 된다. 그 사이의 확정 차례(허락 뒤 실패한 retire를 닫는 것)는 횟수를 그대로 둔다. 간격은 갱신하는 문장에서
// 지금 횟수로 계산해, 차례 도중에 들어온 새 요청이 되돌린 횟수를 옛 값으로 덮지 않는다.
func (q *Queue) DeferRemoval(ctx context.Context, turn Turn, first, most time.Duration, waitReason string) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, `
		UPDATE apps
		SET turn_holder = NULL, turn_expires_at = NULL,
		    retry_after = coalesce($5::timestamptz, now())
		                  + make_interval(secs => LEAST($4::float8 * power(2, LEAST(removal_attempts, 30)), $6::float8)),
		    removal_attempts = removal_attempts + 1, wait_reason = NULLIF($7, '')
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`,
		turn.AppID, turn.Generation, q.owner, first.Seconds(), q.st.Now(), most.Seconds(), waitReason)
	return err
}

// PruneCheckCommands는 배포 기록에 속하지 않는 끝난 명령(점검의 조회·정리, 확정의 조회) 가운데 오래된 것을 지운다.
// 점검은 주기적으로 돌므로 지우지 않으면 명령이 끝없이 쌓인다.
func (q *Queue) PruneCheckCommands(ctx context.Context, turn Turn, olderThan time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, `
		DELETE FROM commands
		WHERE app_id = $1 AND deployment_id IS NULL AND status IN ('finished', 'void')
		  AND finished_at < coalesce($3::timestamptz, now()) - make_interval(secs => $2)`, turn.AppID, olderThan.Seconds(), q.st.Now())
	return err
}

// Verifying은 확인 중인 기록이다.
type Verifying struct {
	ID             int64
	Kind           store.Kind
	CompletedStage deploy.Stage // 끝낸 마지막 단계. 없으면 빈 값
	Reason         string       // 확인 중이 된 까닭
	Image          string
	Containers     []string // 그 기록의 컨테이너(containersOf). 띄우지 않았을 수도 있다
	// DeployTimeout과 StopTimeout은 그 기록을 시작할 때 고정한 헬스체크 대기와 종료 대기다. 0이면 정하지 않았다.
	DeployTimeout time.Duration
	StopTimeout   time.Duration
}

// Unsettled는 한 앱에서 확정해야 할 것이다.
type Unsettled struct {
	// Deployment는 확인 중인 기록이다. 없으면 nil이다.
	Deployment *Verifying
	// Switch는 그 기록의 전환 명령이다(상태와 무관). 전환 명령을 만든 적이 없으면 nil이다.
	Switch *Command
	// OpenCalls는 허락받고 결과가 아직 없는 프록시 호출(전환, 재등록, 경로 삭제)이다.
	OpenCalls []Command
	// OpenRestarts는 허락받고 결과가 아직 없는 restart 명령이다.
	OpenRestarts []OpenRestart
}

// OpenRestart는 허락받고 결과가 아직 없는 restart 명령이다.
type OpenRestart struct {
	Command
	// Wait는 확정할 수 있을 때(허락 시각 + GrantTimeout + RestartSettleMargin)까지 남은 시간이다. DB 시각으로 잰다.
	// 0이면 지금 확정할 수 있다.
	Wait time.Duration
}

// AbortAttempted는 그 앱에서 그 컨테이너를 일시 정지하는 abort 명령을 만든 적이 있는지다.
// 있으면 그 컨테이너가 정지된 채로 남았을 수 있다.
func (q *Queue) AbortAttempted(ctx context.Context, turn Turn, container string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var attempted bool
	err := q.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'abort' AND payload->>'container' = $2)`,
		turn.AppID, container).Scan(&attempted)
	return attempted, err
}

// Unsettled는 차례를 잡은 앱에서 확정해야 할 것을 읽는다.
func (q *Queue) Unsettled(ctx context.Context, turn Turn) (Unsettled, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var u Unsettled
	rows, err := q.pool.Query(ctx, `
		SELECT `+commandColumns+` FROM commands c
		WHERE app_id = $1 AND `+sqlOpenCall+`
		ORDER BY created_at, id`, turn.AppID)
	if err != nil {
		return u, err
	}
	u.OpenCalls, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Command, error) { return scanCommand(row) })
	if err != nil {
		return u, err
	}
	rows, err = q.pool.Query(ctx, `
		SELECT `+commandColumns+`,
		       GREATEST(extract(epoch FROM granted_at + make_interval(secs => $2) - coalesce($3::timestamptz, now())), 0)::float8
		FROM commands
		WHERE app_id = $1 AND kind = 'restart' AND status = 'started'
		ORDER BY granted_at`, turn.AppID, restartSettleAfter.Seconds(), q.st.Now())
	if err != nil {
		return u, err
	}
	u.OpenRestarts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (OpenRestart, error) {
		var wait float64
		cmd, err := scanCommand(row, &wait)
		return OpenRestart{Command: cmd, Wait: time.Duration(wait * float64(time.Second))}, err
	})
	if err != nil {
		return u, err
	}

	var v Verifying
	var deploySeconds, stopSeconds int
	err = q.pool.QueryRow(ctx, `
		SELECT id, kind, COALESCE(completed_stage, ''), COALESCE(waiting_reason, ''), COALESCE(image, ''),
		       COALESCE(deploy_timeout_seconds, 0), COALESCE(stop_timeout_seconds, 0)
		FROM deployments WHERE app_id = $1 AND status = 'verifying'`, turn.AppID).Scan(
		&v.ID, &v.Kind, &v.CompletedStage, &v.Reason, &v.Image, &deploySeconds, &stopSeconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	v.Containers = containersOf(turn.AppName, v.ID)
	v.DeployTimeout = time.Duration(deploySeconds) * time.Second
	v.StopTimeout = time.Duration(stopSeconds) * time.Second
	u.Deployment = &v
	cmd, err := scanCommand(q.pool.QueryRow(ctx, `
		SELECT `+commandColumns+` FROM commands
		WHERE deployment_id = $1 AND kind = 'switch'
		ORDER BY created_at DESC, id DESC LIMIT 1`, v.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	u.Switch = &cmd
	return u, nil
}

// SettleCommand는 끝난 것을 조회로 확인한 프록시 호출이나, 결과가 오지 않고 확정 기한(OpenRestart.Wait)이 지난
// restart를 끝난 것으로 적는다(결과는 unknown). 실제 결과는 조회 결과(observation)에 있다. restart는 조회하지 못했으면
// observation이 nil이고, 그 사실을 사유에 적는다. 에이전트가 뒤늦게 보내는 같은 명령의 결과는 반영하지 않는다.
// 기한 전의 restart는 적지 않고 오류를 돌려준다. settled는 이 호출이 적었는지다. 그 사이 에이전트의 결과로 이미
// 끝났으면 false다.
func (q *Queue) SettleCommand(ctx context.Context, turn Turn, commandID string, observation json.RawMessage) (settled bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE commands
		SET status = 'finished', outcome = 'unknown', result = $3, finished_at = coalesce($5::timestamptz, now()),
		    reason = CASE
		        WHEN kind <> 'restart' THEN 'settled by observation after the run that issued it stopped'
		        WHEN $3::jsonb IS NULL THEN 'settled after the restart result did not arrive in time; the container state could not be read'
		        ELSE 'settled by reading the container state after the restart result did not arrive in time' END
		WHERE id = $1 AND app_id = $2 AND status = 'started'
		  AND (kind <> 'restart' OR granted_at <= coalesce($5::timestamptz, now()) - make_interval(secs => $4))`,
		commandID, turn.AppID, observation, restartSettleAfter.Seconds(), q.st.Now())
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		// 그 사이 에이전트의 결과로 끝났으면 할 일이 없다. 아직 started면 기한 전의 restart다.
		var open bool
		err := tx.QueryRow(ctx, `SELECT status = 'started' FROM commands WHERE id = $1 AND app_id = $2`,
			commandID, turn.AppID).Scan(&open)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if open {
			return false, fmt.Errorf("queue: restart command %s cannot be settled until %s after its grant", commandID, restartSettleAfter)
		}
		return false, nil
	}
	return true, tx.Commit(ctx)
}

// FinishVerifying은 확인 중인 기록의 결과(성공 또는 실패)를 한 번 기록한다. 성공이면 그 기록을 서비스 중으로 표시한다.
// 자동 배포의 멈춤은 건드리지 않는다. 성공이고 drainGrace가 0보다 크면 그동안 그 앱의 남은 컨테이너 정리를 미룬다.
// 전환으로 밀려난 대상이 드레인 중일 수 있어서다. 서버는 프록시가 실제로 무엇을 밀어냈는지 모르므로(기록과 다를 수 있다)
// 컨테이너가 아니라 앱 단위로 미루고, 차례를 놓기 전에 서버가 죽어도 남게 성공과 같은 트랜잭션에 적는다.
func (q *Queue) FinishVerifying(ctx context.Context, turn Turn, deploymentID int64, res deploy.Result, drainGrace time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var status store.Status
	switch res.Outcome {
	case deploy.Succeeded:
		status = store.StatusSucceeded
	case deploy.Failed:
		status = store.StatusFailed
	default:
		return fmt.Errorf("queue: cannot settle a deployment as %q", res.Outcome)
	}
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return err
	}
	var stage, reason *string
	if res.Outcome == deploy.Failed {
		s, r := string(res.Stage), res.Reason
		stage, reason = &s, &r
	}
	tag, err := tx.Exec(ctx, `
		UPDATE deployments
		SET status = $3, finished_at = coalesce($8::timestamptz, now()), failure_stage = $4, failure_reason = $5, reason_code = NULLIF($9,''), reason_detail = $10, waiting_reason = NULL,
		    container = COALESCE(NULLIF($6, ''), container),
		    completed_stage = CASE WHEN $3 = 'succeeded' THEN 'switch' ELSE completed_stage END,
		    keep_container = $7
		WHERE id = $1 AND app_id = $2 AND status = 'verifying'`,
		deploymentID, turn.AppID, string(status), stage, reason, containerColumn(res.Containers), res.KeepContainer, q.st.Now(), res.FailureCode(), res.Detail)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	switch res.Outcome {
	case deploy.Succeeded:
		if err := q.serve(ctx, tx, turn.AppID, deploymentID, drainGrace); err != nil {
			return err
		}
	case deploy.Failed:
		if err := q.retryRestore(ctx, tx, turn.AppID, deploymentID, res.Permanent); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Removal은 앱의 일시 중지·삭제 상태다.
type Removal struct {
	TakenDown bool // 관리자가 일시 중지했다
	Deleting  bool // 주인이 삭제를 요청했다
	Offline   bool // 경로와 컨테이너를 지운 것을 확인했다(offline_at)
}

// Wanted는 그 앱을 일시 중지해 두어야 하는지다.
func (r Removal) Wanted() bool { return r.TakenDown || r.Deleting }

const removalColumns = `taken_down_at IS NOT NULL, deleted_at IS NOT NULL, offline_at IS NOT NULL`

// Removal은 차례를 잡은 앱의 일시 중지·삭제 상태를 읽는다. 차례를 잡은 동안에도 재개와 삭제 요청은 들어오므로, 지우기 전과
// 지운 뒤에 다시 읽는다. 차례를 잃었으면 ErrLost다.
func (q *Queue) Removal(ctx context.Context, turn Turn) (Removal, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var r Removal
	err := q.pool.QueryRow(ctx, `
		SELECT `+removalColumns+` FROM apps WHERE id = $1 AND generation = $2 AND turn_holder = $3`,
		turn.AppID, turn.Generation, q.owner).Scan(&r.TakenDown, &r.Deleting, &r.Offline)
	if errors.Is(err, pgx.ErrNoRows) {
		return Removal{}, ErrLost
	}
	return r, err
}

// BeginOffline은 일시 중지하거나 삭제할 앱의 경로와 컨테이너를 지우기 직전에 부른다. 서비스 중인 기록 표시를 먼저 비워,
// 지우는 명령의 결과를 받지 못하고 이 서버가 멈춰도 기록이 지워진 컨테이너를 서비스 중이라고 하지 않게 한다.
// 재개할 때 다시 띄울 기록은 일시 중지를 접수할 때 따로 적어 두었다(restore_deployment_id). 그 사이 재개돼서 일시 중지해 둘 앱이
// 아니면 아무것도 바꾸지 않는다. 돌려준 상태가 Wanted일 때만 지운다. 차례를 잃었으면 ErrLost다.
func (q *Queue) BeginOffline(ctx context.Context, turn Turn) (Removal, error) {
	return q.recordOffline(ctx, turn, `
		UPDATE apps a SET serving_deployment_id = NULL, proxy_mismatch = false WHERE a.id = $1 AND `+sqlRemoved, turn.AppID)
}

// MarkOffline은 경로와 컨테이너가 남아 있지 않은 것을 확인한 뒤에 부른다. 일시 중지해 둘 앱이면 확인한 시각을 적는다.
// 처음 확인한 시각을 남기므로 다시 맞출 때 불러도 바뀌지 않는다. 지우는 동안 재개됐으면 적지 않는다. 그 앱은 대기 중인
// 복원 기록이 다시 띄운다. 차례를 잃었으면 ErrLost다.
func (q *Queue) MarkOffline(ctx context.Context, turn Turn) (Removal, error) {
	return q.recordOffline(ctx, turn, `
		UPDATE apps a SET offline_at = COALESCE(a.offline_at, coalesce($2::timestamptz, now()))
		WHERE a.id = $1 AND `+sqlRemoved, turn.AppID, q.st.Now())
}

// recordOffline은 차례를 확인한 트랜잭션에서 update(일시 중지해 둘 앱일 때만 바꾸는 문장)를 실행하고, 그 뒤의 일시 중지·삭제 상태를 돌려준다.
func (q *Queue) recordOffline(ctx context.Context, turn Turn, update string, args ...any) (Removal, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return Removal{}, err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return Removal{}, err
	}
	if _, err := tx.Exec(ctx, update, args...); err != nil {
		return Removal{}, err
	}
	var r Removal
	if err := tx.QueryRow(ctx, `SELECT `+removalColumns+` FROM apps WHERE id = $1`, turn.AppID).Scan(
		&r.TakenDown, &r.Deleting, &r.Offline); err != nil {
		return Removal{}, err
	}
	return r, tx.Commit(ctx)
}

// ErrNotOffline은 경로와 컨테이너를 지운 것을 확인하지 않은 앱의 삭제를 끝내려 할 때 돌려준다.
var ErrNotOffline = errors.New("queue: the app is not confirmed offline yet")

// FinishDelete는 삭제를 요청한 앱의 정리가 모두 끝났다고 적고 차례를 놓는다. 이때부터 그 앱은 목록과 차례에서 빠지고
// 이름의 예약 기간(store.AppNameReservation)이 시작된다. 앱 만들기와 같은 이름 단위 잠금을 먼저 잡으므로, 같은 이름의
// 생성은 이 완료의 앞이나 뒤 가운데 한쪽으로만 판정된다. 잠그는 순서는 이름, 앱 행이다(만들기는 앱 행을 잠그지 않는다).
// 차례를 함께 놓으므로 그 앱의 남은 명령은 더는 허락되지 않는다. 차례를 잃었으면 ErrLost다.
func (q *Queue) FinishDelete(ctx context.Context, turn Turn) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockAppName(ctx, tx, turn.AppName); err != nil {
		return err
	}
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE apps
		SET delete_finished_at = coalesce($2::timestamptz, now()), turn_holder = NULL, turn_expires_at = NULL, retry_after = NULL
		WHERE id = $1 AND deleted_at IS NOT NULL AND offline_at IS NOT NULL`, turn.AppID, q.st.Now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotOffline
	}
	// 삭제가 끝나면 점검 차례가 더 오지 않는다. 배포 기록에 속한 명령은 보존한다.
	if _, err := tx.Exec(ctx, `DELETE FROM commands WHERE app_id=$1 AND deployment_id IS NULL AND status IN ('finished','void')`, turn.AppID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RecordProxyCheck는 프록시 점검 결과를 적는다: 프록시의 대상이 기록상 서비스 중인 버전과 다른지.
func (q *Queue) RecordProxyCheck(ctx context.Context, turn Turn, mismatch bool) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tag, err := q.pool.Exec(ctx, `
		UPDATE apps SET proxy_mismatch = $4
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`, turn.AppID, turn.Generation, q.owner, mismatch)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return nil
}

// RecordContainerState는 주기 점검이 본 서비스 중인 컨테이너(container)의 상태와 그 시각(DB 시각)을 적는다.
// 차례를 잃었으면 ErrLost다.
func (q *Queue) RecordContainerState(ctx context.Context, turn Turn, container, state string) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tag, err := q.pool.Exec(ctx, `
		UPDATE apps SET container_name = $4, container_state = $5, container_checked_at = coalesce($6::timestamptz, now())
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`, turn.AppID, turn.Generation, q.owner, container, state, q.st.Now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return nil
}

// RestartDue는 그 앱의 restart 명령을 지금 만들 만한지다: 대기 중인 기록이 없고, 마지막으로 실행을 허락한 때에서
// RestartRetry가 지났거나 허락한 적이 없다. 아무것도 적지 않는다. 같은 조건을 허락(Grant)이 다시 확인하고 적으므로,
// 여기서는 허락받지 못할 명령을 점검마다 만들지 않으려고 본다.
func (q *Queue) RestartDue(ctx context.Context, turn Turn) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var due bool
	err := q.pool.QueryRow(ctx, `
		SELECT `+sqlRestartAllowed+` AND (a.container_restart_at IS NULL OR a.container_restart_at <= coalesce($3::timestamptz, now()) - make_interval(secs => $2))
		FROM apps a WHERE a.id = $1`, turn.AppID, q.RestartRetry.Seconds(), q.st.Now()).Scan(&due)
	return due, err
}

// RestartOpen은 그 앱에 허락받고 결과가 아직 없는 restart가 있는지다.
func (q *Queue) RestartOpen(ctx context.Context, turn Turn) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var open bool
	err := q.pool.QueryRow(ctx, `SELECT `+sqlHasOpenRestart+` FROM apps a WHERE a.id = $1`, turn.AppID).Scan(&open)
	return open, err
}

// sqlCallProxy는 전환 호출(commands c)이 돈 프록시 인스턴스다. 확정 때 적어 둔 조회 결과에 호출이 남긴 값이 있으면
// 그 값이고, 없으면 허락 때 에이전트가 알려 준 값이다. 판정(deploy.JudgeSwitch)이 쓰는 값과 같아야 한다.
const sqlCallProxy = `COALESCE(NULLIF(c.result->>'CallProxy', ''), c.grant_info->>'proxy_instance')`

// ErrSweepLater는 드레인 유예(apps.sweep_after)가 지나지 않아 지금은 그 앱의 남은 컨테이너를 정리하지 않을 때 돌려준다.
var ErrSweepLater = errors.New("queue: the app is not swept until its drain grace has passed")

// Sweep은 남은 컨테이너 정리에서 지울 후보다. 끝난 것이 기록으로 확인된 기록의 컨테이너만 들어 있다.
type Sweep struct {
	// Remove는 지울 컨테이너다.
	Remove []string
	// RemoveUnlessProxy는 프록시 인스턴스가 그 값이 아닐 때만 지울 컨테이너다(컨테이너 → 그 전환 호출이 돈 프록시 인스턴스).
	// 시간 경과로 실패를 정한 전환은 그 프록시가 살아 있는 동안 늦게 넘어갈 수 있어서다.
	RemoveUnlessProxy map[string]string
	// StopTimeouts는 후보 컨테이너마다의 종료 대기다. 그 컨테이너를 만든 기록이 시작할 때 고정한 값이고, 0이면 정하지 않았다.
	// 앱의 현재 값이나 나중에 시작한 배포의 값이 아니므로, 앱을 고쳐도 이미 만든 컨테이너를 멈추는 시간은 바뀌지 않는다.
	StopTimeouts map[string]time.Duration
	// ids는 후보 컨테이너의 기록 ID다.
	ids map[string]int64
	// startKnown은 그 후보 기록의 컨테이너 실행 결과가 확실한지다(sqlStartKnown). 확실하지 않으면 컨테이너가 나중에 생길 수 있다.
	startKnown map[string]bool
}

// Empty는 지울 후보가 없는지다.
func (s Sweep) Empty() bool { return len(s.Remove) == 0 && len(s.RemoveUnlessProxy) == 0 }

// SweepPlan은 남은 컨테이너를 정리할 때 지울 후보를 돌려준다: 성공·실패·취소로 끝났고, 서비스 중이 아니고,
// 허락받은 컨테이너 실행 명령이 끝나지 않은 것이 없고, 아직 없음을 확인하지 않은 기록의 컨테이너다.
// 진행 중·확인 중·대기·건너뜀 기록과 기록에 없는 컨테이너는 후보가 아니다. 드레인 유예가 지나지 않았으면 ErrSweepLater다.
func (q *Queue) SweepPlan(ctx context.Context, turn Turn) (Sweep, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var later bool
	err := q.pool.QueryRow(ctx, `SELECT COALESCE(sweep_after > coalesce($2::timestamptz, now()), false) FROM apps WHERE id = $1`,
		turn.AppID, q.st.Now()).Scan(&later)
	if err != nil {
		return Sweep{}, err
	}
	// 드레인 유예는 이전 버전의 정리에만 적용한다. 앱을 일시 중지할 때는 모든 컨테이너의 종료 대기가 필요하다.
	if later && turn.Purpose != PurposeOffline {
		return Sweep{}, ErrSweepLater
	}
	rows, err := q.pool.Query(ctx, `
		SELECT d.id, `+sqlStartKnown+`, d.keep_container, CASE WHEN d.keep_container THEN COALESCE((
			SELECT `+sqlCallProxy+` FROM commands c
			WHERE c.deployment_id = d.id AND c.kind = 'switch' AND c.granted_at IS NOT NULL
			ORDER BY c.created_at DESC, c.id DESC LIMIT 1), '') ELSE '' END,
		       COALESCE(d.stop_timeout_seconds, 0)
		FROM deployments d JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND d.status IN ('succeeded', 'failed', 'canceled') AND NOT d.container_removed
		  AND d.id IS DISTINCT FROM a.serving_deployment_id
		  AND NOT `+sqlStartOpen+`
		ORDER BY d.id`, turn.AppID)
	if err != nil {
		return Sweep{}, err
	}
	defer rows.Close()
	plan := Sweep{Remove: []string{}, RemoveUnlessProxy: map[string]string{}, StopTimeouts: map[string]time.Duration{}, ids: map[string]int64{}, startKnown: map[string]bool{}}
	for rows.Next() {
		var (
			id         int64
			startKnown bool
			keep       bool
			instance   string
			stop       int
		)
		if err := rows.Scan(&id, &startKnown, &keep, &instance, &stop); err != nil {
			return Sweep{}, err
		}
		for _, name := range containersOf(turn.AppName, id) {
			plan.ids[name] = id
			plan.startKnown[name] = startKnown
			plan.StopTimeouts[name] = time.Duration(stop) * time.Second
			if keep {
				plan.RemoveUnlessProxy[name] = instance
			} else {
				plan.Remove = append(plan.Remove, name)
			}
		}
	}
	return plan, rows.Err()
}

// MarkContainersRemoved는 정리가 지운 컨테이너(removed)와 이미 없던 컨테이너(absent)의 기록에 표시해 다음부터 후보로
// 보내지 않는다. 이미 없던 것은 컨테이너 실행 결과가 확실한 기록만 표시한다. 결과를 모르는 기록은 컨테이너가 나중에
// 생길 수 있으므로 다음 정리에서 다시 본다. plan의 후보가 아닌 이름은 무시한다.
// 세대가 바뀌었으면(다른 쪽이 넘겨받았으면) 아무것도 하지 않는다.
func (q *Queue) MarkContainersRemoved(ctx context.Context, turn Turn, plan Sweep, removed, absent []string) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	ids := []int64{}
	for _, name := range removed {
		if id, ok := plan.ids[name]; ok {
			ids = append(ids, id)
		}
	}
	for _, name := range absent {
		if id, ok := plan.ids[name]; ok && plan.startKnown[name] {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := q.pool.Exec(ctx, `
		UPDATE deployments d SET container_removed = true
		FROM apps a
		WHERE a.id = $1 AND a.generation = $2 AND a.turn_holder = $3
		  AND d.app_id = a.id AND d.id = ANY($4::bigint[])`,
		turn.AppID, turn.Generation, q.owner, ids)
	return err
}

// PrunePlan은 차례를 잡은 앱의 이미지 가운데 남길 것(keep)을 정해 돌려준다: 지금 서비스 중인 이미지와 재개할 때 다시 띄울
// 기록(restore_deployment_id)의 이미지, 그 전에 서비스한 서로 다른 이미지 가운데 최근 것 retain개(그 이미지를 쓴 기록이
// 마지막으로 끝난 때 기준), 대기·진행·확인 중인 기록이 쓰는 이미지.
// 서비스한 적이 있는데 남기지 않는 이미지는 같은 트랜잭션에서 롤백할 수 없는 이미지(retired_images)로 적는다.
// 롤백 접수(RequestRollback)와 같은 앱 행 잠금을 쓰므로, 먼저 접수된 롤백의 이미지는 대기 중인 기록의 이미지로 남고,
// 여기서 적은 이미지로의 롤백은 그 뒤에 거절된다. 다시 서비스한 이미지만 정리 대상 기록을 푼다.
// 서비스 중이거나 대기 중인 기록의 이미지는 정리 대상으로 적혀 있어도 남긴다.
// retired는 이렇게 적힌 이미지 가운데 남기지 않는 것 전부다(앞선 정리가 적은 것도 들어 있다).
// 차례를 잃었으면 ErrLost다.
func (q *Queue) PrunePlan(ctx context.Context, turn Turn, retain int) (keep, retired []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `
		WITH serving AS (
			SELECT d.image FROM apps a
			JOIN deployments d ON d.id IN (a.serving_deployment_id, a.restore_deployment_id)
			WHERE a.id = $1 AND d.image IS NOT NULL
		), previous AS (
			SELECT d.image FROM deployments d
			WHERE d.app_id = $1 AND d.status = 'succeeded' AND d.image IS NOT NULL
			  AND d.image NOT IN (SELECT image FROM serving)
			  AND d.image NOT IN (SELECT image FROM retired_images WHERE app_id = $1)
			GROUP BY d.image
			ORDER BY max(d.finished_at) DESC, d.image
			LIMIT $2
		), pending AS (
			SELECT d.image FROM deployments d
			WHERE d.app_id = $1 AND d.status IN ('queued', 'running', 'verifying') AND d.image IS NOT NULL
		)
		SELECT image FROM serving UNION SELECT image FROM previous UNION SELECT image FROM pending
		ORDER BY image`, turn.AppID, max(retain, 0))
	if err != nil {
		return nil, nil, err
	}
	keep, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	if keep == nil {
		keep = []string{}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO retired_images (app_id, image)
		SELECT DISTINCT $1::bigint, d.image FROM deployments d
		WHERE d.app_id = $1 AND d.status = 'succeeded' AND d.image IS NOT NULL AND d.image <> ALL($2::text[])
		ON CONFLICT DO NOTHING`, turn.AppID, keep); err != nil {
		return nil, nil, err
	}
	rows, err = tx.Query(ctx, `
		SELECT image FROM retired_images WHERE app_id = $1 AND image <> ALL($2::text[]) ORDER BY image`, turn.AppID, keep)
	if err != nil {
		return nil, nil, err
	}
	if retired, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return keep, retired, nil
}

// MarkPruned는 이미지를 정리했다고 적는다. 정리 명령이 실패했거나 에이전트가 모르는 명령이었어도 부른다.
// 그러면 새로 끝난 기록이 없는 한 정리 주기가 지난 뒤에 다시 한다(옛 에이전트에 점검마다 보내지 않는다).
// 차례를 잃었으면 ErrLost다.
func (q *Queue) MarkPruned(ctx context.Context, turn Turn) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tag, err := q.pool.Exec(ctx, `
		UPDATE apps SET pruned_at = coalesce($4::timestamptz, now())
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`, turn.AppID, turn.Generation, q.owner, q.st.Now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return nil
}

type Pending struct {
	store.AccessCheck
	Kind                  store.Kind
	OwnerID, DeploymentID int64
	Branch, ServingSHA    string
}

func (q *Queue) Pending(ctx context.Context, turn Turn) (*Pending, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	p := Pending{OwnerID: turn.OwnerID}
	err := q.pool.QueryRow(ctx, `SELECT a.id,a.github_repo_id,a.github_installation_id,a.repo_full_name,
 coalesce($3::timestamptz, clock_timestamp()),a.branch,d.id,d.kind,d.check_attempts,COALESCE(serving.commit_sha,'')
 FROM apps a JOIN deployments d ON d.app_id=a.id
 LEFT JOIN deployments serving ON serving.id=a.serving_deployment_id
 WHERE a.id=$1 AND a.generation=$2 AND a.turn_holder=$4 AND `+sqlDue+`
 ORDER BY d.id LIMIT 1`, turn.AppID, turn.Generation, q.st.Now(), q.owner).Scan(&p.AppID, &p.RepoID, &p.InstallationID, &p.FullName, &p.Started, &p.Branch, &p.DeploymentID, &p.Kind, &p.Attempts, &p.ServingSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}

type Decision struct {
	Message      string
	Code         deploy.ReasonCode
	SHA, Failure string
	Skip         bool
	RetryAfter   time.Duration
}

// DeferOrFinish는 확인한 기록이 아직 대기 중일 때만 미루거나 끝낸다.
// 재시도 횟수와 다음 차례의 시각을 함께 저장하고 차례를 놓는다.
func (q *Queue) DeferOrFinish(ctx context.Context, turn Turn, id int64, d Decision) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = q.lockTurn(ctx, tx, turn); err != nil {
		return err
	}
	var delay time.Duration
	var waiting string
	if d.RetryAfter > 0 {
		tag, err := tx.Exec(ctx, `UPDATE deployments SET check_attempts=check_attempts+1,reason_code='wait_github'
 WHERE id=$1 AND app_id=$2 AND status='queued'`, id, turn.AppID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			delay = d.RetryAfter
			waiting = "GitHub 확인 대기"
		}
	} else {
		_, err = tx.Exec(ctx, `UPDATE deployments SET status=CASE WHEN $3 THEN 'skipped' ELSE 'failed' END,
 commit_sha=COALESCE(NULLIF($4,''),commit_sha),commit_message=CASE WHEN $4<>'' THEN nullif($8,'') ELSE commit_message END,failure_stage=CASE WHEN NOT $3 THEN 'check' END,
 reason_code=CASE WHEN $3 THEN 'already_serving' ELSE coalesce(NULLIF($7,''),'liftoff') END,
 failure_reason=NULLIF($5,''),finished_at=coalesce($6::timestamptz, now()),waiting_reason=NULL
 WHERE id=$1 AND app_id=$2 AND status='queued'`, id, turn.AppID, d.Skip, d.SHA, d.Failure, q.st.Now(), d.Code, d.Message)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE apps SET turn_holder=NULL,turn_expires_at=NULL,
 retry_after=CASE WHEN $2::float8>0 THEN coalesce($4::timestamptz, now())+make_interval(secs=>$2) END,wait_reason=NULLIF($3,'')
 WHERE id=$1`, turn.AppID, delay.Seconds(), waiting, q.st.Now())
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
