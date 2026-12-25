package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// 앱 a의 상태를 묻는 조건.
const (
	// 복원 재시도만 미룬다.
	sqlDue          = `(d.status = 'queued' AND (d.restore_after IS NULL OR d.restore_after <= coalesce($3::timestamptz, now())))`
	sqlHasQueued    = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'queued' AND d.reason_code IS DISTINCT FROM 'wait_build_slot')`
	sqlHasRunning   = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'running')`
	sqlHasVerifying = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'verifying' AND NOT ` + store.SQLResumable + `)`
	sqlHasActive    = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status IN ('running', 'verifying'))`
	// 빌드 중인 배포. 중단되면 확정하지 않고 이어받는다(claimResume).
	sqlHasRunningBuild = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'running' AND ` + store.SQLResumable + `)`
	// 빌드 뒤에 중단돼 이어갈 배포. 만료된 차례로 남겨 두고 claimResume이 잡는다.
	sqlHasContinuable = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND ` + store.SQLContinuable + `)`
	sqlHasBuild       = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND ` + store.SQLResumable + `)`
	// 일시 중지했거나 삭제를 요청한 앱.
	sqlRemoved = `NOT ` + store.SQLAppDeployable
	// 허락받고 결과가 없는 프록시 호출. retire는 에이전트가 실행 중이면 끝날 때까지 기다린다.
	sqlOpenCall = `c.status = 'started' AND (c.kind IN ('switch', 'register') OR
    (c.kind = 'retire' AND c.handle IS NOT NULL AND (c.outcome = 'unknown' OR c.agent_instance_id IS DISTINCT FROM
       (SELECT m.agent_instance_id FROM machines m WHERE m.id=c.machine_id))))`
	sqlHasOpenCall = `EXISTS (SELECT 1 FROM commands c WHERE c.app_id = a.id AND ` + sqlOpenCall + `)`
	// 허락받고 결과가 없는 restart. Docker 시작이 계속될 수 있어 배포와 점검을 막는다.
	sqlHasOpenRestart = `EXISTS (SELECT 1 FROM commands c WHERE c.app_id = a.id AND c.kind = 'restart' AND c.status = 'started')`
	// 자동 재시작을 해도 되는 앱. 대기 중인 배포가 먼저다.
	sqlRestartAllowed = `NOT ` + sqlHasQueued
	// 확정할 것이 있는 앱.
	sqlUnsettled    = `(` + sqlHasVerifying + ` OR ` + sqlHasOpenCall + ` OR ` + sqlHasOpenRestart + `)`
	sqlNextCheckDue = `(a.next_check_at IS NULL OR a.next_check_at <= coalesce($3::timestamptz, now()))`
	// 앱 a의 머신 m이 최근에 상태를 보고했다. 점검할 앱은 보고가 표시한다.
	sqlReporting = `coalesce(m.reports_until > coalesce($3::timestamptz, now()), false)`
	// 표시가 없어도 점검 주기마다 보는 앱까지 넣은 점검 대상.
	sqlCheckWanted = `(a.check_wanted OR NOT ` + sqlReporting + `)`
	// 일시 중지·삭제를 아직 실제 상태에 맞추지 않은 앱.
	sqlRemoving = `(` + sqlRemoved + ` AND (a.offline_at IS NULL OR a.deleted_at IS NOT NULL))`
	// 일시 중지·삭제를 실제 상태에 맞출 때가 된 앱. 일시 중지한 앱은 지운 뒤에도 되살아났으면 다시 지운다.
	sqlOfflineDue = `(` + sqlRemoving + ` OR ` + sqlRemoved + ` AND ` + sqlNextCheckDue + ` AND ` + sqlCheckWanted + `)`
	// 점검할 때가 된 앱. 배포 이력을 덜 읽도록 싼 조건을 먼저 본다.
	sqlCheckDue = `(` + store.SQLAppDeployable + ` AND ` + sqlNextCheckDue + `
	                AND (a.check_wanted OR NOT ` + sqlReporting + `
	                     AND (a.serving_deployment_id IS NOT NULL
	                          OR EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.container IS NOT NULL))))`
	// 마지막 이미지 정리 뒤에 끝난 기록이 있는 앱.
	sqlUnpruned = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.finished_at IS NOT NULL
	                        AND (a.pruned_at IS NULL OR d.finished_at > a.pruned_at))`
	// 이미지를 정리할 앱. 끝난 기록이 새로 생겼거나 정리 주기($2초)가 지났다. 배포가 끝난 앱은 표시가 있으므로 이력보다 먼저 본다.
	sqlPruneDue = `(` + store.SQLAppDeployable + ` AND ` + sqlNextCheckDue + `
	                AND (` + sqlCheckWanted + ` OR a.pruned_at IS NULL
	                     OR a.pruned_at < coalesce($3::timestamptz, now()) - make_interval(secs => $2))
	                AND EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.finished_at IS NOT NULL
	                            AND (a.pruned_at IS NULL OR d.finished_at > a.pruned_at
	                                 OR a.pruned_at < coalesce($3::timestamptz, now()) - make_interval(secs => $2))))`
)

// readyWork는 앱 a에 지금 시작할 수 있는 기록이 있는지 묻는 조건이다.
func (q *Queue) readyWork() string {
	return `(` + store.SQLAppDeployable + ` AND coalesce((SELECT
 (` + strconv.FormatBool(q.externalBuilds) + ` OR coalesce(m.free_builds,1)>0 OR NOT ` + store.SQLNeedsBuild + `)
 AND ` + q.slotCandidate() + ` FROM deployments d WHERE d.app_id=a.id AND ` + sqlDue + ` ORDER BY d.id LIMIT 1),false))`
}

// DefaultPruneInterval은 새로 끝난 기록이 없어도 이미지를 다시 정리하는 주기다.
const DefaultPruneInterval = time.Hour

// Purpose는 작업 차례를 잡은 까닭이다.
type Purpose string

const (
	// 중단된 작업의 결과를 확정한다. 다른 일보다 먼저다.
	PurposeSettle Purpose = "settle"
	// 중단된 배포를 이어받는다. 배포 자리를 쓴다.
	PurposeResume Purpose = "resume"
	// 일시 중지했거나 삭제하는 앱의 경로와 컨테이너를 지운다.
	PurposeOffline Purpose = "offline"
	// 대기 중인 기록을 실행한다. 먼저 프록시를 점검한다.
	PurposeWork Purpose = "work"
	// 할 일이 없는 앱의 프록시를 점검한다.
	PurposeCheck Purpose = "check"
)

// Turn은 잡은 작업 차례다. 차례를 쥔 서버만 그 앱을 배포·확정·점검한다.
type Turn struct {
	Restoring  bool
	OwnerID    int64
	AppID      int64
	MachineID  int64
	Generation int64
	AppName    string
	HealthPath string
	Port       int
	// 차례를 잡았을 때 서비스 중인 기록과 컨테이너. 없으면 0과 빈 목록이다.
	ServingID            int64
	ServingContainers    []string
	ServingPort          int // 서비스 중인 기록이 고정한 포트
	ServingDeployTimeout time.Duration
	// ServingStopTimeout은 서비스 중인 기록이 고정한 종료 대기다. 0이면 정하지 않았다.
	ServingStopTimeout time.Duration
	Purpose            Purpose
	PruneDue           bool
	// Resume은 이어받은 배포다. PurposeResume일 때만 있다.
	Resume *Resume
}

// ClaimFilter는 이 서버에 남은 자리로 잡을 수 있는 차례다.
type ClaimFilter struct {
	// Work는 배포 자리가 있는지다.
	Work bool
	// Maintenance는 확정·일시 중지·점검·정리 자리가 있는지다.
	Maintenance bool
}

// Job은 명령을 만들고 임대를 갱신할 때 쓰는 값이다. 배포 기록은 없다.
func (t Turn) Job() Job {
	return Job{
		AppID: t.AppID, MachineID: t.MachineID, Generation: t.Generation,
		AppName: t.AppName, OwnerID: t.OwnerID, HealthPath: t.HealthPath, Port: t.Port,
		PreviousContainers: t.ServingContainers, PreviousStopTimeout: t.ServingStopTimeout,
	}
}

// takeTurn은 세대를 올리고 작업 차례를 잡는다. 이전 세대의 시작 전 명령은 무효가 된다. 앱 행을 잠근 뒤 부른다.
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
			SELECT container, COALESCE(port, $2), COALESCE(deploy_timeout_seconds, 0), COALESCE(stop_timeout_seconds, 0)
			FROM deployments WHERE id = $1`, *servingID, turn.Port).Scan(&container, &turn.ServingPort, &deploySeconds, &stopSeconds); err != nil {
			return Turn{}, err
		}
		turn.ServingDeployTimeout = time.Duration(deploySeconds) * time.Second
		turn.ServingStopTimeout = time.Duration(stopSeconds) * time.Second
		turn.ServingContainers = containersIn(container)
	}
	return turn, nil
}

// startNext는 가장 오래 기다린 기록을 진행 중으로 바꾼다. 없거나 일시 중지·삭제한 앱이면 nil이다.
func (q *Queue) startNext(ctx context.Context, tx pgx.Tx, turn Turn, checkedID int64, sha, message string) (*Job, error) {
	job := turn.Job()
	var limited bool
	var base struct{ sha, message, image string }
	err := tx.QueryRow(ctx, `
		SELECT d.id, d.commit_sha, d.kind, CASE WHEN `+store.SQLNeedsBuild+` THEN '' ELSE coalesce(d.image, '') END,
		       a.repo_url, a.branch, coalesce(d.origin <> 'token',false),
		       coalesce(base.commit_sha, ''), coalesce(base.commit_message, ''), CASE WHEN `+store.SQLNeedsBuild+` THEN '' ELSE coalesce(base.image, '') END
		FROM deployments d JOIN apps a ON a.id = d.app_id
		LEFT JOIN deployments base ON base.id = `+store.SQLEnvBase+`
		WHERE d.app_id = $1 AND a.generation=$2 AND `+sqlDue+` AND `+store.SQLAppDeployable+`
		ORDER BY d.id LIMIT 1`, turn.AppID, turn.Generation, q.st.Now()).Scan(&job.DeploymentID, &job.CommitSHA, &job.Kind, &job.Image,
		&job.RepoURL, &job.Branch, &limited, &base.sha, &base.message, &base.image)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if checkedID != 0 && job.DeploymentID != checkedID {
		return nil, nil
	}
	if job.Kind == store.KindEnvChange {
		// 접수한 뒤 다른 배포가 끝났을 수 있어 지금 서비스 중이거나 재개하려던 버전으로 정한다. 없으면 넘겨받은 최신 커밋을 빌드한다.
		job.CommitSHA, job.Image = "", base.image
		if base.sha != "" {
			sha, message = base.sha, base.message
		}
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
	// 헬스체크 대기, 종료 대기, 환경 변수, 포트를 이때 고정한다. 그 뒤의 앱 수정은 이 배포에 영향이 없다.
	var deploySeconds, stopSeconds int
	err = tx.QueryRow(ctx, `
		UPDATE deployments d
		SET status = 'running', reason_code = NULL, started_at = coalesce($5::timestamptz, now()), generation = $2, build_generation = $2, waiting_reason = NULL,
		    build_started_at=CASE WHEN $8 THEN coalesce($5::timestamptz,statement_timestamp()) END,agent_build = $3, commit_sha=$4, commit_message=CASE WHEN $6 THEN nullif($7,'') ELSE d.commit_message END,
		    deploy_timeout_seconds = a.deploy_timeout_seconds, stop_timeout_seconds = a.stop_timeout_seconds,
		    image = coalesce(nullif($9, ''), d.image), env_version_id = `+store.SQLStartEnv+`, port = `+store.SQLStartPort+`
		FROM apps a
		WHERE d.id = $1 AND d.status = 'queued' AND a.id = d.app_id
		RETURNING COALESCE(d.deploy_timeout_seconds, 0), COALESCE(d.stop_timeout_seconds, 0), d.env_version_id IS NOT NULL, d.port`,
		job.DeploymentID, job.Generation, !q.externalBuilds, job.CommitSHA, q.st.Now(), sha != "", message, job.Image == "", job.Image).Scan(&deploySeconds, &stopSeconds, &job.HasEnv, &job.Port)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("queue: deployment %d was not queued any more", job.DeploymentID)
	}
	if err != nil {
		return nil, err
	}
	if job.Image == "" {
		if job.PreviousPackages, err = lastPackages(ctx, tx, job.AppID); err != nil {
			return nil, err
		}
	}
	job.BuildGeneration = job.Generation
	job.Containers = containersOf(job.AppName, job.DeploymentID)
	job.DeployTimeout = time.Duration(deploySeconds) * time.Second
	job.StopTimeout = time.Duration(stopSeconds) * time.Second
	return &job, nil
}

// lastPackages는 앱에서 배포까지 성공한 마지막 자동 빌드의 언어 버전이다. 없으면 nil이다.
func lastPackages(ctx context.Context, tx pgx.Tx, appID int64) (map[string]string, error) {
	var packages map[string]string
	err := tx.QueryRow(ctx, `SELECT build_packages FROM deployments WHERE app_id = $1 AND build_packages IS NOT NULL AND status = 'succeeded' ORDER BY id DESC LIMIT 1`, appID).Scan(&packages)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return packages, err
}

const sqlTurnFrom = ` FROM apps a JOIN machines m ON m.id = a.machine_id WHERE `

// turnCandidate는 지금 차례를 잡을 앱 a의 조건이다. ClaimTurn의 switch와 같아야 한다.
// $1은 침묵 한도(초), $2는 정리 주기(초), $3은 시험 시각, $4는 점검 자리, $5는 배포 자리다.
func (q *Queue) turnCandidate() string {
	return `(a.turn_holder IS NULL AND a.delete_finished_at IS NULL
		  AND m.agent_seen_at > coalesce($3::timestamptz, now()) - make_interval(secs => $1)
		  AND (m.free_commands IS NULL OR m.free_commands > 0)
		  AND NOT ` + sqlHasRunning + ` AND NOT ` + sqlHasBuild + `
		  AND (a.retry_after IS NULL OR a.retry_after <= coalesce($3::timestamptz, now()))
		  AND ($4 OR NOT ` + sqlUnsettled + `)
		  AND (($4 AND (` + sqlUnsettled + ` OR ` + sqlOfflineDue + ` OR ` + sqlCheckDue + ` OR ` + sqlPruneDue + `)) OR ($5 AND ` + q.readyWork() + `)))`
}

// sqlClaim은 차례를 잡을 앱 하나를 고르는 조회문이다. 인자는 turnCandidate와 같다.
func (q *Queue) sqlClaim() string {
	return `
		SELECT a.id` + sqlTurnFrom + q.turnCandidate() + `
		ORDER BY ` + sqlUnsettled + ` DESC, ` + sqlRemoving + ` DESC, ($5 AND ` + q.readyWork() + `) DESC, a.check_wanted DESC, ` + sqlOfflineDue + ` DESC, a.next_check_at NULLS FIRST, a.id
		LIMIT 1
		FOR NO KEY UPDATE OF a SKIP LOCKED`
}

// ClaimTurn은 할 일이 있는 앱 하나의 차례를 잡는다. 없으면 nil이다.
// 이어받기, 확정, 일시 중지·삭제, 배포, 점검할 앱으로 표시된 앱, 나머지 점검·정리 순서로 고른다.
// 에이전트가 연결되지 않았거나 자리가 없는 머신의 앱은 서버의 자리만 쥐므로 고르지 않는다.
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
	defer func() { _ = tx.Rollback(ctx) }()
	if filter.Work {
		turn, clean, err := q.claimResume(ctx, tx)
		if err != nil || turn != nil {
			return turn, err
		}
		if !clean {
			// 고른 배포를 그사이 이어갈 수 없게 됐다. 잠근 앱을 놓고 다른 일을 찾는다.
			if err := tx.Rollback(ctx); err != nil {
				return nil, err
			}
			again, err := q.pool.Begin(ctx)
			if err != nil {
				return nil, err
			}
			tx = again
		}
	}

	readyWork := q.readyWork()
	var appID int64
	err = tx.QueryRow(ctx, q.sqlClaim(),
		q.CommandSilence.Seconds(), q.PruneInterval.Seconds(), q.st.Now(), filter.Maintenance, filter.Work).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// 위의 조건은 잠금 전의 모습일 수 있어 다시 본다.
	var free, unsettled, offlineDue, ready, checkDue, pruneDue bool
	if err := tx.QueryRow(ctx, `
		SELECT a.turn_holder IS NULL AND a.delete_finished_at IS NULL AND NOT `+sqlHasRunning+` AND NOT `+sqlHasBuild+`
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

// StartNext는 가장 오래 기다린 기록을 진행 중으로 바꾼다. 시작할 수 없으면 nil, 차례를 잃었으면 ErrLost다.
func (q *Queue) StartNext(ctx context.Context, turn Turn) (*Job, error) {
	return q.StartChecked(ctx, turn, 0, "", "")
}

// StartChecked는 StartNext와 같지만, 다음 기록이 checkedID가 아니면 시작하지 않는다.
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
	var ready bool
	if err := tx.QueryRow(ctx, `
		SELECT NOT `+sqlUnsettled+` AND `+q.readyWork()+`
		FROM apps a JOIN machines m ON m.id = a.machine_id WHERE a.id = $1 AND a.generation=$2`, turn.AppID, turn.Generation, q.st.Now()).Scan(&ready); err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	// 점검 차례가 도중에 얻은 배포 자리로 이어받을 배포를 앞지르지 않는다.
	if waiting, err := q.resumeWaiting(ctx, tx); err != nil || waiting {
		return nil, err
	}
	job, err := q.startNext(ctx, tx, turn, checkedID, sha, message)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, tx.Commit(ctx)
	}
	if job.Image == "" && !q.externalBuilds {
		// 다른 앱도 같은 머신에서 시작할 수 있어 빌드 자리를 원자적으로 예약한다. 빌드 명령이 넘어갈 때까지 이어진다.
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

// lockTurn은 앱 행을 잠그고 이 서버가 차례를 쥐고 있는지 본다. 아니면 ErrLost다.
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

// ReleaseTurn은 차례를 놓는다. nextCheck 뒤에 점검하고(음수면 그대로), retryAfter 동안 다시 잡지 않으며, waitReason을 대기 사유로 적는다.
// 다른 서버가 곧 할 일이 남을 때만 알린다. 이 서버는 자리를 돌려받으며 깬다.
// PostgreSQL이 정수로 추론하면 초 미만이 잘리므로 초는 float8로 받는다.
func (q *Queue) ReleaseTurn(ctx context.Context, turn Turn, nextCheck, retryAfter time.Duration, waitReason string) error {
	return q.releaseTurn(ctx, turn, nextCheck, retryAfter, waitReason, nil)
}

// ReleaseChecked는 ReleaseTurn처럼 차례를 놓으며 점검할 앱 표시를 바꾼다. 점검을 마쳤으면 wanted가 거짓이다.
// 새로 끝난 기록의 이미지를 아직 정리하지 못했으면 표시를 남긴다.
func (q *Queue) ReleaseChecked(ctx context.Context, turn Turn, nextCheck time.Duration, wanted bool) error {
	return q.releaseTurn(ctx, turn, nextCheck, 0, "", &wanted)
}

func (q *Queue) releaseTurn(ctx context.Context, turn Turn, nextCheck, retryAfter time.Duration, waitReason string, wanted *bool) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	// 묶음은 한 트랜잭션이고 문장마다 새로 읽는다. 앞 문장이 앱의 잠금을 기다리는 동안 접수된 배포도 뒤 문장은 본다.
	var batch pgx.Batch
	batch.Queue(`
		UPDATE apps a
		SET turn_holder = NULL, turn_expires_at = NULL,
		    check_wanted = CASE WHEN $9::boolean IS NULL THEN check_wanted
		                        ELSE $9 OR `+store.SQLAppDeployable+` AND `+sqlUnpruned+` END,
		    next_check_at = CASE WHEN $4::float8 >= 0 THEN coalesce($7::timestamptz, now()) + make_interval(secs => $4) ELSE next_check_at END,
		    retry_after = CASE WHEN $5::float8 > 0 THEN coalesce($7::timestamptz, now()) + make_interval(secs => $5) ELSE NULL END,
		    removal_attempts = CASE WHEN $8 AND $5::float8 <= 0 THEN 0 ELSE removal_attempts END,
		    wait_reason = NULLIF($6, '')
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`,
		turn.AppID, turn.Generation, q.owner, nextCheck.Seconds(), retryAfter.Seconds(), waitReason, q.st.Now(),
		turn.Purpose == PurposeOffline, wanted)
	batch.Queue(`
		SELECT `+store.NotifySQL(`'`+string(store.SignalWork)+`'`)+` FROM apps a
		WHERE a.id = $1 AND a.generation = $2 AND a.turn_holder IS NULL
		  AND (a.retry_after IS NOT NULL OR a.next_check_at IS NULL OR a.next_check_at <= coalesce($3::timestamptz, now())
		   OR EXISTS (SELECT FROM deployments d WHERE d.app_id = a.id AND d.status = 'queued')
		   OR `+sqlRemoved+` AND (a.offline_at IS NULL OR a.deleted_at IS NOT NULL))`,
		turn.AppID, turn.Generation, q.st.Now())
	return q.pool.SendBatch(ctx, &batch).Close()
}

// DeferRemoval은 정리를 마치지 못한 차례를 놓고 다시 시도할 때를 정한다. 간격은 first에서 두 배씩 most까지 는다.
// 차례 도중에 새 요청이 되돌린 횟수를 덮지 않게 갱신하는 문장에서 계산한다.
func (q *Queue) DeferRemoval(ctx context.Context, turn Turn, first, most time.Duration, waitReason string) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, notifyChanged(`
		UPDATE apps
		SET turn_holder = NULL, turn_expires_at = NULL,
		    retry_after = coalesce($5::timestamptz, now())
		                  + make_interval(secs => LEAST($4::float8 * power(2, LEAST(removal_attempts, 30)), $6::float8)),
		    removal_attempts = removal_attempts + 1, wait_reason = NULLIF($7, '')
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`),
		turn.AppID, turn.Generation, q.owner, first.Seconds(), q.st.Now(), most.Seconds(), waitReason)
	return err
}

// PruneCheckCommands는 배포 기록에 속하지 않는 오래된 명령을 지운다.
func (q *Queue) PruneCheckCommands(ctx context.Context, turn Turn, olderThan time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, `
		DELETE FROM commands
		WHERE app_id = $1 AND deployment_id IS NULL AND status IN ('finished', 'void')
		  AND finished_at < coalesce($3::timestamptz, now()) - make_interval(secs => $2)`, turn.AppID, olderThan.Seconds(), q.st.Now())
	return err
}

type Verifying struct {
	ID             int64
	Kind           store.Kind
	CompletedStage deploy.Stage // 끝낸 마지막 단계. 없으면 빈 값
	Reason         string       // 확인 중이 된 까닭
	Image          string
	Containers     []string // 그 기록의 컨테이너(containersOf). 띄우지 않았을 수도 있다
	// DeployTimeout과 StopTimeout은 시작할 때 고정한 값이다. 0이면 정하지 않았다.
	DeployTimeout time.Duration
	StopTimeout   time.Duration
	Retries       int // 중단 때문에 다시 시도한 횟수
}

// Unsettled는 한 앱에서 확정해야 할 것이다.
type Unsettled struct {
	Deployment *Verifying
	// Start와 Switch는 컨테이너를 마지막으로 다시 띄우기로 한 뒤의 실행·전환 명령이다. 에이전트가 받은 적이 없으면 nil이다.
	Start, Switch *Command
	// Starting은 허락받은 에이전트가 Start를 아직 하고 있는지다.
	Starting bool
	// OpenCalls는 결과가 없는 프록시 호출이다.
	OpenCalls    []Command
	OpenRestarts []OpenRestart
}

// OpenRestart는 허락받고 결과가 없는 restart다.
type OpenRestart struct {
	Command
	// Wait는 확정할 수 있을 때까지 남은 시간이다. 0이면 지금 할 수 있다.
	Wait time.Duration
}

// AbortAttempted는 그 배포가 마지막으로 띄운 컨테이너에 abort를 보낸 적이 있는지다. 있으면 일시 정지된 채일 수 있다.
func (q *Queue) AbortAttempted(ctx context.Context, turn Turn, deploymentID int64, container string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var attempted bool
	err := q.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND (deployment_id IS NULL OR deployment_id = $3) AND kind = 'abort' AND payload->>'container' = $2
		               AND generation > coalesce((SELECT launch_generation FROM deployments WHERE id = $3), 0))`,
		turn.AppID, container, deploymentID).Scan(&attempted)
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
	var launched int64
	var deploySeconds, stopSeconds int
	err = q.pool.QueryRow(ctx, `
		SELECT id, kind, COALESCE(completed_stage, ''), COALESCE(waiting_reason, ''), COALESCE(image, ''),
		       COALESCE(deploy_timeout_seconds, 0), COALESCE(stop_timeout_seconds, 0), COALESCE(retries, 0), COALESCE(launch_generation, 0)
		FROM deployments WHERE app_id = $1 AND status = 'verifying'`, turn.AppID).Scan(
		&v.ID, &v.Kind, &v.CompletedStage, &v.Reason, &v.Image, &deploySeconds, &stopSeconds, &v.Retries, &launched)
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
	latest := func(kind CommandKind) (*Command, bool, error) {
		var active bool
		cmd, err := scanCommand(q.pool.QueryRow(ctx, `
			SELECT `+commandColumns+`, status = 'started' AND NOT `+sqlCommandLost+` FROM commands
			WHERE deployment_id = $1 AND kind = $3 AND status <> 'void' AND generation > $5
			ORDER BY created_at DESC, id DESC LIMIT 1`, v.ID, q.CommandSilence.Seconds(), string(kind), q.st.Now(), launched), &active)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return &cmd, active, err
	}
	if u.Start, u.Starting, err = latest(CommandStart); err != nil {
		return u, err
	}
	u.Switch, _, err = latest(CommandSwitch)
	return u, err
}

// SettleCommand는 조회로 확인했거나 기한이 지난 명령을 끝난 것으로 적는다. 이 호출이 적었으면 true다.
// 기한 전의 restart는 오류다. observation은 조회 결과이고, 조회하지 못했으면 nil이다.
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
		// 에이전트의 결과로 이미 끝났을 수 있다. 아직 started면 기한 전의 restart다.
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

// FinishVerifying은 확인 중인 기록의 결과를 적는다. 성공이면 서비스 중으로 표시한다.
// 밀려난 컨테이너가 드레인 중일 수 있어 drainGrace 동안 정리를 미룬다. 서버가 죽어도 남게 같은 트랜잭션에 적는다.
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
	if err := notifyBuilds(ctx, tx, turn.AppID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type Removal struct {
	TakenDown bool // 관리자가 일시 중지했다
	Deleting  bool // 주인이 삭제를 요청했다
	Offline   bool // 경로와 컨테이너를 지운 것을 확인했다(offline_at)
}

// Wanted는 일시 중지해 두어야 하는 앱인지다.
func (r Removal) Wanted() bool { return r.TakenDown || r.Deleting }

const removalColumns = `taken_down_at IS NOT NULL, deleted_at IS NOT NULL, offline_at IS NOT NULL`

// Removal은 앱의 일시 중지·삭제 상태를 읽는다. 차례를 쥔 동안에도 바뀔 수 있어 지우기 전후에 다시 읽는다.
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

// BeginOffline은 경로와 컨테이너를 지우기 직전에 서비스 중 표시를 비운다. 돌려준 상태가 Wanted일 때만 지운다.
// 지우는 도중 서버가 멈춰도 지워진 컨테이너를 서비스 중이라고 하지 않게 한다.
func (q *Queue) BeginOffline(ctx context.Context, turn Turn) (Removal, error) {
	return q.recordOffline(ctx, turn, `
		UPDATE apps a SET serving_deployment_id = NULL, proxy_mismatch = false WHERE a.id = $1 AND `+sqlRemoved, turn.AppID)
}

// MarkOffline은 경로와 컨테이너가 없는 것을 확인한 시각을 적는다. 그사이 재개됐으면 적지 않는다.
func (q *Queue) MarkOffline(ctx context.Context, turn Turn) (Removal, error) {
	return q.recordOffline(ctx, turn, `
		UPDATE apps a SET offline_at = COALESCE(a.offline_at, coalesce($2::timestamptz, now()))
		WHERE a.id = $1 AND `+sqlRemoved, turn.AppID, q.st.Now())
}

// recordOffline은 차례를 확인한 트랜잭션에서 update를 실행하고 일시 중지·삭제 상태를 돌려준다.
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

var ErrNotOffline = errors.New("queue: the app is not confirmed offline yet")

// FinishDelete는 앱의 삭제를 끝내고 차례를 놓는다. 이때부터 이름의 예약 기간이 시작된다.
// 앱 만들기와 겹치지 않게 이름, 앱 행 순서로 잠근다.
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
	if _, err := tx.Exec(ctx, `DELETE FROM commands WHERE app_id=$1 AND deployment_id IS NULL AND status IN ('finished','void')`, turn.AppID); err != nil {
		return err
	}
	if err := q.st.ClearAppEnv(ctx, tx, turn.AppID, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RecordProxyCheck는 프록시의 대상이 서비스 중인 버전과 다른지 적는다.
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

// RecordContainerState는 점검이 본 컨테이너의 상태를 적는다. 차례를 잃었으면 ErrLost다.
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

// RestartDue는 지금 restart 명령을 만들 만한지다. 같은 조건을 Grant가 다시 확인한다.
func (q *Queue) RestartDue(ctx context.Context, turn Turn) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var due bool
	err := q.pool.QueryRow(ctx, `
		SELECT `+sqlRestartAllowed+` AND (a.container_restart_at IS NULL OR a.container_restart_at <= coalesce($3::timestamptz, now()) - make_interval(secs => $2))
		FROM apps a WHERE a.id = $1`, turn.AppID, q.RestartRetry.Seconds(), q.st.Now()).Scan(&due)
	return due, err
}

// RestartOpen은 결과가 없는 restart가 있는지다.
func (q *Queue) RestartOpen(ctx context.Context, turn Turn) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var open bool
	err := q.pool.QueryRow(ctx, `SELECT `+sqlHasOpenRestart+` FROM apps a WHERE a.id = $1`, turn.AppID).Scan(&open)
	return open, err
}

// sqlCallProxy는 전환 호출이 돈 프록시 인스턴스다. 판정(deploy.JudgeSwitch)이 쓰는 값과 같아야 한다.
const sqlCallProxy = `COALESCE(NULLIF(c.result->>'CallProxy', ''), c.grant_info->>'proxy_instance')`

const (
	// sqlLeftover는 기록 d의 컨테이너가 앱 a에 남은 것인지다. 끝났고 서비스 중이 아니다.
	sqlLeftover = `d.status IN ('succeeded', 'failed', 'canceled') AND NOT d.container_removed
	               AND d.id IS DISTINCT FROM a.serving_deployment_id AND NOT ` + sqlStartOpen
	// sqlKeptProxy는 기록 d의 컨테이너를 남겨 두어야 하는 프록시 인스턴스다. 남겨 둘 것이 아니면 빈 값이다.
	sqlKeptProxy = `CASE WHEN d.keep_container THEN COALESCE((
			SELECT ` + sqlCallProxy + ` FROM commands c
			WHERE c.deployment_id = d.id AND c.kind = 'switch' AND c.granted_at IS NOT NULL
			ORDER BY c.created_at DESC, c.id DESC LIMIT 1), '') ELSE '' END`
)

// ErrSweepLater는 드레인 유예가 지나지 않아 정리할 때가 아니라는 뜻이다.
var ErrSweepLater = errors.New("queue: the app is not swept until its drain grace has passed")

// Sweep은 지울 컨테이너의 후보다.
type Sweep struct {
	Remove []string
	// RemoveUnlessProxy는 프록시 인스턴스가 그 값이 아닐 때만 지울 컨테이너다. 실패로 정한 전환이 늦게 넘어갈 수 있다.
	RemoveUnlessProxy map[string]string
	// StopTimeouts는 컨테이너마다 만들 때 고정한 종료 대기다. 0이면 정하지 않았다.
	StopTimeouts map[string]time.Duration
	ids          map[string]int64
	// startKnown이 거짓이면 컨테이너가 나중에 생길 수 있다(sqlStartKnown).
	startKnown map[string]bool
}

func (s Sweep) Empty() bool { return len(s.Remove) == 0 && len(s.RemoveUnlessProxy) == 0 }

// SweepPlan은 끝났고 서비스 중이 아닌 기록의 남은 컨테이너를 돌려준다. 드레인 유예 중이면 ErrSweepLater다.
func (q *Queue) SweepPlan(ctx context.Context, turn Turn) (Sweep, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var later bool
	err := q.pool.QueryRow(ctx, `SELECT COALESCE(sweep_after > coalesce($2::timestamptz, now()), false) FROM apps WHERE id = $1`,
		turn.AppID, q.st.Now()).Scan(&later)
	if err != nil {
		return Sweep{}, err
	}
	// 일시 중지할 때는 드레인 유예를 기다리지 않는다.
	if later && turn.Purpose != PurposeOffline {
		return Sweep{}, ErrSweepLater
	}
	rows, err := q.pool.Query(ctx, `
		SELECT d.id, `+sqlStartKnown+`, d.keep_container, `+sqlKeptProxy+`,
		       COALESCE(d.stop_timeout_seconds, 0)
		FROM deployments d JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND `+sqlLeftover+`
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

// MarkContainersRemoved는 지운 컨테이너(removed)와 없던 컨테이너(absent)를 다음 후보에서 뺀다.
// 없던 것은 나중에 생길 수 있어, 실행 결과가 확실한 기록만 표시한다.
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

// PrunePlan은 남길 이미지(keep)와 지울 이미지(retired)를 정하고, 남기지 않는 환경 변수의 버전을 비운다.
// 서비스 중·복원·끝나지 않은 기록의 것과, 이미지와 환경 변수의 쌍으로 최근 retain개를 남긴다.
// 지울 이미지는 롤백할 수 없다고 적는다. 롤백 접수와 같은 앱 행 잠금을 쓴다.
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
			SELECT d.image, d.env_version_id FROM apps a
			JOIN deployments d ON d.id IN (a.serving_deployment_id, a.restore_deployment_id)
			WHERE a.id = $1
		), previous AS (
			SELECT d.image, d.env_version_id FROM deployments d
			LEFT JOIN app_env_versions e ON e.id = d.env_version_id
			WHERE d.app_id = $1 AND d.status = 'succeeded' AND d.image IS NOT NULL AND e.cleared_at IS NULL
			  AND NOT EXISTS (SELECT 1 FROM serving s WHERE s.image = d.image AND s.env_version_id IS NOT DISTINCT FROM d.env_version_id)
			  AND d.image NOT IN (SELECT image FROM retired_images WHERE app_id = $1)
			GROUP BY d.image, d.env_version_id
			ORDER BY max(d.finished_at) DESC, d.image, d.env_version_id
			LIMIT $2
		), pending AS (
			SELECT d.image, d.env_version_id, source.env_version_id AS source_env FROM deployments d
			LEFT JOIN deployments source ON source.id = d.source_deployment_id
			WHERE d.app_id = $1 AND d.status IN ('queued', 'running', 'verifying')
		)
		SELECT image, env_version_id FROM serving UNION SELECT image, env_version_id FROM previous
		UNION SELECT image, env_version_id FROM pending UNION SELECT NULL, source_env FROM pending
		UNION SELECT NULL, env_version_id FROM apps WHERE id = $1`, turn.AppID, max(retain, 0))
	if err != nil {
		return nil, nil, err
	}
	keep, envs := []string{}, []int64{}
	var image *string
	var env *int64
	if _, err := pgx.ForEachRow(rows, []any{&image, &env}, func() error {
		if image != nil {
			keep = append(keep, *image)
		}
		if env != nil {
			envs = append(envs, *env)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	slices.Sort(keep)
	keep = slices.Compact(keep)
	if err := q.st.ClearAppEnv(ctx, tx, turn.AppID, envs); err != nil {
		return nil, nil, err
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

// MarkPruned는 이미지를 정리했다고 적는다. 실패했어도 불러, 정리 주기가 지난 뒤에 다시 하게 한다.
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
	// EnvBaseSHA는 환경 변수 변경이 따를 커밋이다. 서비스 중이거나 재개하려던 버전이 없으면 비어 있다.
	EnvBaseSHA string
	// EnvUnapplied는 서비스 중인 버전에 적용되지 않은 환경 변수의 변경이 있는지다.
	EnvUnapplied bool
}

// NeedsBranchHead는 시작하기 전에 브랜치의 최신 커밋을 읽어야 하는지다.
func (p Pending) NeedsBranchHead() bool {
	return p.Kind.UsesBranchHead() || p.Kind == store.KindEnvChange && p.EnvBaseSHA == ""
}

func (q *Queue) Pending(ctx context.Context, turn Turn) (*Pending, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	p := Pending{OwnerID: turn.OwnerID}
	err := q.pool.QueryRow(ctx, `SELECT a.id,a.github_repo_id,a.github_installation_id,a.repo_full_name,
 coalesce($3::timestamptz, clock_timestamp()),a.branch,d.id,d.kind,d.check_attempts,COALESCE(serving.commit_sha,''),COALESCE(base.commit_sha,''),`+store.SQLEnvUnapplied+`
 FROM apps a JOIN deployments d ON d.app_id=a.id
 LEFT JOIN deployments serving ON serving.id=a.serving_deployment_id
 LEFT JOIN deployments base ON base.id=`+store.SQLEnvBase+`
 WHERE a.id=$1 AND a.generation=$2 AND a.turn_holder=$4 AND `+sqlDue+`
 ORDER BY d.id LIMIT 1`, turn.AppID, turn.Generation, q.st.Now(), q.owner).Scan(&p.AppID, &p.RepoID, &p.InstallationID, &p.FullName, &p.Started, &p.Branch, &p.DeploymentID, &p.Kind, &p.Attempts, &p.ServingSHA, &p.EnvBaseSHA, &p.EnvUnapplied)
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

// DeferOrFinish는 확인한 기록이 아직 대기 중일 때만 미루거나 끝내고 차례를 놓는다. 건너뛸 때 적용되지 않은 환경 변수가 있으면 대기로 둔다.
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
	var unapplied bool
	if d.Skip {
		// 확인하는 동안 환경 변수를 저장했으면 최신 커밋이 서비스 중이어도 배포한다.
		if err := tx.QueryRow(ctx, `SELECT `+store.SQLEnvUnapplied+` FROM apps a WHERE a.id=$1`, turn.AppID).Scan(&unapplied); err != nil {
			return err
		}
	}
	if unapplied {
		// 대기로 둔다. 다음 차례가 새 값을 보고 시작한다.
	} else if d.RetryAfter > 0 {
		tag, err := tx.Exec(ctx, `UPDATE deployments SET check_attempts=check_attempts+1,reason_code='wait_github'
 WHERE id=$1 AND app_id=$2 AND status='queued'`, id, turn.AppID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			delay = d.RetryAfter
			waiting = waitingForGitHub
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
 retry_after=CASE WHEN $2::float8>0 THEN coalesce($4::timestamptz, now())+make_interval(secs=>$2) END,wait_reason=NULLIF($3,''),
 check_wanted=check_wanted OR $2::float8<=0
 WHERE id=$1`, turn.AppID, delay.Seconds(), waiting, q.st.Now())
	if err != nil {
		return err
	}
	if err := store.Notify(ctx, tx, store.SignalWork); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
