package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/store"
)

// 사용자의 요청을 거절하는 까닭.
var (
	ErrLatestDisabled     = errors.New("queue: latest deployments disabled")
	ErrDeploymentNotFound = errors.New("queue: the app has no such deployment")
	ErrNeverServed        = errors.New("queue: the deployment has never served traffic")
	ErrAlreadyServing     = errors.New("queue: the image and the variables of the deployment are serving now")
	ErrRollbackUnfinished = errors.New("queue: the app has a rollback that has not finished")
	ErrSwitchSent         = errors.New("queue: the running deployment has already sent its switch command")
	ErrVerifying          = errors.New("queue: the outcome of a deployment is being verified")
	ErrImageNotRetained   = errors.New("queue: the image or the variables of the deployment are no longer kept for rollbacks")

	ErrTakenDown = errors.New("queue: an administrator took the app down")
	ErrDeleting  = errors.New("queue: the app is being deleted")
	// ErrStale은 요청이 본 뒤로 다른 일시 중지·재개가 처리됐다는 뜻이다.
	ErrStale = errors.New("queue: the app changed after the request read it")

	// 다시 배포할 원본이 맞지 않는다는 뜻이다. 아래 두 까닭도 이 오류로 걸린다.
	ErrNotRedeployable  = errors.New("queue: the deployment cannot be redeployed")
	ErrSourceUnfinished = fmt.Errorf("%w: it has not finished", ErrNotRedeployable)
	ErrCommitUnresolved = fmt.Errorf("%w: its commit was never resolved", ErrNotRedeployable)
)

type lockedApp struct {
	name           string
	servingID      *int64
	proxyMismatch  bool
	ownerID        *int64 // 토큰으로 등록한 앱이면 nil
	takenDown      bool
	deleting       bool
	removalVersion int64
	restoreID      *int64
	deployable     bool // store.SQLAppDeployable
}

func (a lockedApp) blocked() error {
	switch {
	case a.deployable:
		return nil
	case a.deleting:
		return ErrDeleting
	default:
		return ErrTakenDown
	}
}

// lockAppRow는 앱 행을 잠근다. 앱이 없거나 삭제가 끝났으면 store.ErrNotFound다.
func lockAppRow(ctx context.Context, tx pgx.Tx, appID int64) (lockedApp, error) {
	var a lockedApp
	err := tx.QueryRow(ctx, `
		SELECT a.name, a.serving_deployment_id, a.proxy_mismatch, a.owner_id, a.taken_down_at IS NOT NULL, a.deleted_at IS NOT NULL,
		       a.removal_version, a.restore_deployment_id, `+store.SQLAppDeployable+`
		FROM apps a WHERE a.id = $1 AND a.delete_finished_at IS NULL FOR NO KEY UPDATE`,
		appID).Scan(&a.name, &a.servingID, &a.proxyMismatch, &a.ownerID, &a.takenDown, &a.deleting, &a.removalVersion, &a.restoreID, &a.deployable)
	if errors.Is(err, pgx.ErrNoRows) {
		return lockedApp{}, store.ErrNotFound
	}
	return a, err
}

// AppCondition은 배포를 접수할 때 앱이 만족해야 하는 조건이다. 이름으로 받은 요청은 앱 ID도 확인한다.
type AppCondition struct {
	LatestDisabled bool
	OwnerID        int64
	Name           string
}

// lockDeployable은 앱 행을 잠그고 배포를 받을 수 있는지 본다. 일시 중지했으면 ErrTakenDown, 삭제 중이면 ErrDeleting이다.
func lockDeployable(ctx context.Context, tx pgx.Tx, appID int64, conditions []AppCondition) (lockedApp, error) {
	app, err := lockAppRow(ctx, tx, appID)
	if err != nil {
		return lockedApp{}, err
	}
	for _, condition := range conditions {
		if app.name != condition.Name || (condition.OwnerID != 0 && (app.ownerID == nil || *app.ownerID != condition.OwnerID)) {
			return lockedApp{}, store.ErrNotFound
		}
	}
	for _, c := range conditions {
		if c.LatestDisabled {
			return lockedApp{}, ErrLatestDisabled
		}
	}
	return app, app.blocked()
}

func hasUnfinishedRollback(ctx context.Context, tx pgx.Tx, appID int64) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM deployments
		               WHERE app_id = $1 AND kind = 'rollback' AND status IN ('queued', 'running', 'verifying'))`,
		appID).Scan(&exists)
	return exists, err
}

// RequestDeployLatest는 등록한 브랜치의 최신 커밋 배포를 접수한다. 커밋은 빌드에서 정한다.
func (q *Queue) RequestDeployLatest(ctx context.Context, appID int64, conditions ...AppCondition) (int64, bool, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	origin, err := q.requestOrigin(ctx, tx, appID, conditions)
	if err != nil {
		return 0, false, err
	}
	if unfinished, err := hasUnfinishedRollback(ctx, tx, appID); err != nil {
		return 0, false, err
	} else if unfinished {
		return 0, false, ErrRollbackUnfinished
	}
	if err := q.st.SkipQueuedBranchDeployments(ctx, tx, appID); err != nil {
		return 0, false, err
	}
	var id int64
	var paused bool
	if err := tx.QueryRow(ctx, `
		INSERT INTO deployments (origin, app_id, commit_sha, kind, status)
		VALUES ($2, $1, '', 'deploy_latest', 'queued')
		RETURNING id, (SELECT auto_deploy_paused FROM apps WHERE id = $1)`, appID, origin).Scan(&id, &paused); err != nil {
		return 0, false, err
	}
	if err := store.Notify(ctx, tx, store.SignalWork); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return id, paused, nil
}

// RequestRollback은 targetID가 서비스했던 이미지로 되돌리는 롤백을 접수하고 그 ID를 돌려준다.
// 자동 배포를 멈추고, 대기 중인 기록은 건너뛰며, 전환 명령을 만들지 않은 진행 중 기록은 취소한다(만들었으면 ErrSwitchSent).
func (q *Queue) RequestRollback(ctx context.Context, appID, targetID int64, conditions ...AppCondition) (int64, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	app, err := lockDeployable(ctx, tx, appID, conditions)
	if err != nil {
		return 0, err
	}
	servingID, proxyMismatch := app.servingID, app.proxyMismatch

	var (
		status     store.Status
		image      *string
		commitSHA  string
		env        string
		envCleared bool
	)
	err = tx.QueryRow(ctx, `SELECT d.status, d.image, d.commit_sha, coalesce(e.fingerprint, ''), e.cleared_at IS NOT NULL
		FROM deployments d LEFT JOIN app_env_versions e ON e.id = d.env_version_id WHERE d.id = $1 AND d.app_id = $2`,
		targetID, appID).Scan(&status, &image, &commitSHA, &env, &envCleared)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrDeploymentNotFound
	}
	if err != nil {
		return 0, err
	}
	// 성공한 기록만 트래픽을 받은 적이 있다.
	if status != store.StatusSucceeded || image == nil {
		return 0, ErrNeverServed
	}
	// 프록시의 대상이 기록과 다르면 기록상 서비스 중인 버전으로도 되돌릴 수 있다.
	if servingID != nil && !proxyMismatch {
		var servingImage *string
		var servingEnv string
		if err := tx.QueryRow(ctx, `SELECT d.image, coalesce(e.fingerprint, '') FROM deployments d
			LEFT JOIN app_env_versions e ON e.id = d.env_version_id WHERE d.id = $1`, *servingID).Scan(&servingImage, &servingEnv); err != nil {
			return 0, err
		}
		if servingImage != nil && *servingImage == *image && servingEnv == env {
			return 0, ErrAlreadyServing
		}
	}
	// 정리 대상 이미지는 지워졌을 수 있고, 비운 환경 변수로는 띄울 수 없다. PrunePlan과 같은 앱 행 잠금으로 직렬화된다.
	var retired bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM retired_images WHERE app_id = $1 AND image = $2)`,
		appID, *image).Scan(&retired); err != nil {
		return 0, err
	}
	if retired || envCleared {
		return 0, ErrImageNotRetained
	}
	if unfinished, err := hasUnfinishedRollback(ctx, tx, appID); err != nil {
		return 0, err
	} else if unfinished {
		return 0, ErrRollbackUnfinished
	}

	var (
		activeID     int64
		activeStatus store.Status
		hasActive    = true
	)
	err = tx.QueryRow(ctx, `
		SELECT id, status FROM deployments WHERE app_id = $1 AND status IN ('running', 'verifying')`,
		appID).Scan(&activeID, &activeStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		hasActive = false
	} else if err != nil {
		return 0, err
	}
	if hasActive {
		if activeStatus == store.StatusVerifying {
			return 0, ErrVerifying
		}
		var switchSent bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM commands c JOIN deployments d ON d.id = c.deployment_id
			               WHERE d.id = $1 AND c.kind = 'switch' AND c.generation = d.generation)`,
			activeID).Scan(&switchSent); err != nil {
			return 0, err
		}
		if switchSent {
			return 0, ErrSwitchSent
		}
	}

	var rollbackID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO deployments (origin, app_id, commit_sha, kind, status, source_deployment_id, image,commit_message)
		VALUES ('token', $1, $2, 'rollback', 'queued', $3, $4,(select commit_message from deployments where id=$3))
		RETURNING id`, appID, commitSHA, targetID, *image).Scan(&rollbackID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE apps SET auto_deploy_paused = true WHERE id = $1`, appID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments
		SET status = 'skipped', finished_at = coalesce($3::timestamptz, now()), waiting_reason = NULL, reason_code = 'rollback_superseded', held_by_pause = (kind = 'auto')
		WHERE app_id = $1 AND status = 'queued' AND id <> $2`, appID, rollbackID, q.st.Now()); err != nil {
		return 0, err
	}
	if hasActive {
		tag, err := tx.Exec(ctx, `
			UPDATE deployments
			SET status = 'canceled', finished_at = coalesce($3::timestamptz, now()), canceled_by_id = $2, reason_code = 'rollback_superseded', held_by_pause = (kind = 'auto')
			WHERE id = $1 AND status = 'running'`, activeID, rollbackID, q.st.Now())
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() != 1 {
			return 0, errors.New("queue: running deployment changed while the app row was locked")
		}
		if err := q.bumpGeneration(ctx, tx, appID); err != nil {
			return 0, err
		}
	}
	// 롤백이 실패할 수 있으므로 복원을 뒤에 남긴다. 롤백이 성공하면 serve가 건너뛴다.
	if app.restoreID != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO deployments(origin, app_id,commit_sha,kind,status,source_deployment_id,image,commit_message)
			SELECT 'system', a.id,d.commit_sha,'restore','queued',d.id,d.image,d.commit_message
			FROM apps a JOIN deployments d ON d.id=a.restore_deployment_id
			WHERE a.id=$1 AND a.restore_wanted`, appID); err != nil {
			return 0, err
		}
	}
	if err := store.Notify(ctx, tx, store.SignalWork); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return rollbackID, nil
}

// ResumeAutoDeploy는 자동 배포를 재개한다. deployLatest면 멈춘 동안 가장 나중에 받은 push를 배포하고 그 ID를 돌려준다.
// 더 나중에 접수된 최신 배포가 끝나지 않았거나 성공했으면 새로 배포하지 않는다.
func (q *Queue) ResumeAutoDeploy(ctx context.Context, appID int64, deployLatest bool, conditions ...AppCondition) (*int64, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := lockDeployable(ctx, tx, appID, conditions); err != nil {
		return nil, err
	}
	if unfinished, err := hasUnfinishedRollback(ctx, tx, appID); err != nil {
		return nil, err
	} else if unfinished {
		return nil, ErrRollbackUnfinished
	}

	var created *int64
	if deployLatest {
		var (
			heldID    int64
			commitSHA string
		)
		err := tx.QueryRow(ctx, `
			SELECT held.id, held.commit_sha
			FROM (
				SELECT id, commit_sha FROM deployments
				WHERE app_id = $1 AND kind = 'auto' AND held_by_pause
				ORDER BY id DESC LIMIT 1
			) held
			WHERE NOT EXISTS (
				SELECT 1 FROM deployments
				WHERE app_id = $1 AND id > held.id AND kind = 'deploy_latest'
				  AND status IN ('queued', 'running', 'verifying', 'succeeded')
			)`, appID).Scan(&heldID, &commitSHA)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			if err := q.st.SkipQueuedBranchDeployments(ctx, tx, appID); err != nil {
				return nil, err
			}
			var id int64
			if err := tx.QueryRow(ctx, `
				INSERT INTO deployments (origin, app_id, commit_sha, kind, status, source_deployment_id)
				VALUES ('token', $1, $2, 'auto', 'queued', $3)
				RETURNING id`, appID, commitSHA, heldID).Scan(&id); err != nil {
				return nil, err
			}
			created = &id
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE apps SET auto_deploy_paused = false WHERE id = $1`, appID); err != nil {
		return nil, err
	}
	// 다음에 멈췄을 때 예전 기록을 고르지 않게 지운다.
	if _, err := tx.Exec(ctx, `UPDATE deployments SET held_by_pause = false WHERE app_id = $1 AND held_by_pause`, appID); err != nil {
		return nil, err
	}
	if created != nil {
		if err := store.Notify(ctx, tx, store.SignalWork); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return created, nil
}

// RequestRedeploy는 끝난 기록의 커밋을 새로 빌드하는 배포를 접수하고, 그 ID와 자동 배포가 멈췄는지를 돌려준다.
// 이전 대기 기록은 건너뛴다. 끝나지 않은 롤백이 있으면 거절한다.
func (q *Queue) RequestRedeploy(ctx context.Context, appID, sourceID int64, conditions ...AppCondition) (int64, bool, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	origin, err := q.requestOrigin(ctx, tx, appID, conditions)
	if err != nil {
		return 0, false, err
	}
	var (
		status    store.Status
		commitSHA string
	)
	err = tx.QueryRow(ctx, `SELECT status, commit_sha FROM deployments WHERE id = $1 AND app_id = $2`,
		sourceID, appID).Scan(&status, &commitSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, ErrDeploymentNotFound
	}
	if err != nil {
		return 0, false, err
	}
	switch {
	case status == store.StatusQueued || status == store.StatusRunning || status == store.StatusVerifying:
		return 0, false, ErrSourceUnfinished
	case commitSHA == "":
		return 0, false, ErrCommitUnresolved
	}
	if unfinished, err := hasUnfinishedRollback(ctx, tx, appID); err != nil {
		return 0, false, err
	} else if unfinished {
		return 0, false, ErrRollbackUnfinished
	}
	if err := q.st.SkipQueuedBranchDeployments(ctx, tx, appID); err != nil {
		return 0, false, err
	}
	var (
		id     int64
		paused bool
	)
	if err := tx.QueryRow(ctx, `
		INSERT INTO deployments (origin, app_id, commit_sha, kind, status, source_deployment_id,commit_message)
		VALUES ($4, $1, $2, 'redeploy', 'queued', $3,(select commit_message from deployments where id=$3))
		RETURNING id, (SELECT auto_deploy_paused FROM apps WHERE id = $1)`, appID, commitSHA, sourceID, origin).Scan(&id, &paused); err != nil {
		return 0, false, err
	}
	if err := store.Notify(ctx, tx, store.SignalWork); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return id, paused, nil
}

// RequestEnvDeploy는 서비스 중이거나 재개하려던 커밋을 저장된 환경 변수로 배포하도록 접수하고, 그 ID와 자동 배포가 멈췄는지를 돌려준다.
// rebuild는 새로 빌드할지 고른 것이고(nil이면 시작할 때 정한다), 이미 대기 중인 환경 변수 변경이 있으면 그 방법을 바꾼다.
func (q *Queue) RequestEnvDeploy(ctx context.Context, appID int64, rebuild *bool, conditions ...AppCondition) (int64, bool, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	app, err := lockDeployable(ctx, tx, appID, conditions)
	if err != nil {
		return 0, false, err
	}
	if app.ownerID == nil {
		return 0, false, store.ErrNotFound
	}
	if unfinished, err := hasUnfinishedRollback(ctx, tx, appID); err != nil {
		return 0, false, err
	} else if unfinished {
		return 0, false, ErrRollbackUnfinished
	}
	var (
		id           int64
		kind         store.Kind
		paused       bool
		built, build bool // 대기 중이던 기록이 빌드하려던 것인지와, 이제 빌드하는지
	)
	if err := tx.QueryRow(ctx, `
		SELECT a.auto_deploy_paused, coalesce(d.id, 0), coalesce(d.kind, ''), coalesce(`+store.SQLNeedsBuild+`, false)
		FROM apps a LEFT JOIN LATERAL (SELECT * FROM deployments d WHERE d.app_id = a.id AND d.status = 'queued'
		    AND d.kind IN `+store.SQLSupersededKinds+` ORDER BY d.id DESC LIMIT 1) d ON true
		WHERE a.id = $1`, appID).Scan(&paused, &id, &kind, &built); err != nil {
		return 0, false, err
	}
	switch {
	case id == 0:
		built = false
		// 커밋은 시작할 때 다시 정한다. 이 종류를 모르는 이전 서버는 여기 적은 커밋을 빌드한다.
		err = tx.QueryRow(ctx, `
			INSERT INTO deployments (origin, app_id, commit_sha, kind, status, commit_message, rebuild)
			SELECT 'user', a.id, coalesce(s.commit_sha, ''), $2, 'queued', s.commit_message, $3
			FROM apps a LEFT JOIN deployments s ON s.id = `+store.SQLEnvBase+` WHERE a.id = $1
			RETURNING id`, appID, store.KindEnvChange, rebuild).Scan(&id)
	case kind == store.KindEnvChange:
		_, err = tx.Exec(ctx, `UPDATE deployments SET rebuild = $2 WHERE id = $1`, id, rebuild)
	default: // 대기 중인 커밋을 새 값으로 빌드한다.
		return id, paused, nil
	}
	if err != nil {
		return 0, false, err
	}
	if err := tx.QueryRow(ctx, `SELECT `+store.SQLNeedsBuild+` FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.id = $1`, id).Scan(&build); err != nil {
		return 0, false, err
	}
	if !build {
		if _, err := tx.Exec(ctx, `UPDATE deployments SET reason_code = NULL WHERE id = $1 AND reason_code = 'wait_build_slot'`, id); err != nil {
			return 0, false, err
		}
	}
	if build && !built {
		if _, err := q.st.CheckBuildBudget(ctx, tx, *app.ownerID, q.Limits); err != nil {
			return 0, false, err
		}
	}
	if err := store.Notify(ctx, tx, store.SignalWork); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return id, paused, nil
}

// DeletedSkipReason은 앱을 삭제해서 멈춘 배포 기록에 적는 까닭이다.
const DeletedSkipReason = "the app is being deleted"

// lockUserApp은 사용자 앱을 ID로 잠근다. 토큰으로 등록했거나 삭제가 끝난 앱은 store.ErrNotFound다.
func lockUserApp(ctx context.Context, tx pgx.Tx, appID int64) (lockedApp, error) {
	app, err := lockAppRow(ctx, tx, appID)
	if err != nil {
		return lockedApp{}, err
	}
	if app.ownerID == nil {
		return lockedApp{}, store.ErrNotFound
	}
	return app, nil
}

// stopDeployments는 앱의 대기 중인 기록을 건너뛰고, 전환 전인 진행 중 기록을 취소한다.
// 전환을 허락했거나 확인 중인 기록은 실제 결과로 끝나게 그대로 둔다.
func (q *Queue) stopDeployments(ctx context.Context, tx pgx.Tx, appID int64, reason, code string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE deployments
		SET status = 'skipped', finished_at = coalesce($3::timestamptz, now()), waiting_reason = NULL, failure_reason = $2, reason_code = $4
		WHERE app_id = $1 AND status = 'queued'`, appID, reason, q.st.Now(), code); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE deployments d
		SET status = 'canceled', finished_at = coalesce($3::timestamptz, now()), failure_reason = $2, reason_code = $4
		WHERE d.app_id = $1 AND d.status = 'running'
		  AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.deployment_id = d.id AND c.kind = 'switch'
		                    AND c.generation = d.generation AND c.granted_at IS NOT NULL)`,
		appID, reason, q.st.Now(), code)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return q.bumpGeneration(ctx, tx, appID)
}

// TakeDown은 관리자의 일시 중지를 접수한다. 경로와 컨테이너는 차례를 잡은 서버가 지운다.
// 삭제 중이면 ErrDeleting, version이 다르면 ErrStale, 이미 일시 중지했으면 ErrTakenDown이다.
func (q *Queue) TakeDown(ctx context.Context, appID int64, reason string, by, version int64) error {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	app, err := lockUserApp(ctx, tx, appID)
	switch {
	case err != nil:
		return err
	case app.deleting:
		return ErrDeleting
	case app.removalVersion != version:
		return ErrStale
	case app.takenDown:
		return ErrTakenDown
	}
	if _, err := tx.Exec(ctx, `
		UPDATE apps
		SET taken_down_at = coalesce($4::timestamptz, now()), takedown_reason = $2, taken_down_by = $3,
		    removal_version = removal_version + 1, offline_at = NULL, restore_wanted = false,
		    restore_deployment_id = COALESCE(serving_deployment_id, restore_deployment_id), retry_after = NULL, removal_attempts = 0
		WHERE id = $1`, appID, reason, by, q.st.Now()); err != nil {
		return err
	}
	if err := q.stopDeployments(ctx, tx, appID, store.TakenDownSkipReason, "taken_down"); err != nil {
		return err
	}
	if err := notifyRemoval(ctx, tx, appID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Restore는 일시 중지한 앱을 재개하고, 전에 서비스하던 이미지를 다시 띄우는 복원 기록의 ID를 돌려준다. 없으면 nil이다.
// 삭제 중이면 ErrDeleting, version이 다르거나 일시 중지한 앱이 아니면 ErrStale이다.
func (q *Queue) Restore(ctx context.Context, appID, version int64) (*int64, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	app, err := lockUserApp(ctx, tx, appID)
	switch {
	case err != nil:
		return nil, err
	case app.deleting:
		return nil, ErrDeleting
	case app.removalVersion != version, !app.takenDown:
		return nil, ErrStale
	}
	var restoreID *int64
	if app.restoreID != nil {
		var id int64
		err := tx.QueryRow(ctx, `
			INSERT INTO deployments (origin, app_id, commit_sha, kind, status, source_deployment_id, image,commit_message)
			SELECT 'admin', app_id, commit_sha, 'restore', 'queued', id, image,commit_message FROM deployments
			WHERE id = $1 AND app_id = $2 AND COALESCE(image, '') <> ''
			RETURNING id`, *app.restoreID, appID).Scan(&id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			restoreID = &id
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE apps
		SET taken_down_at = NULL, takedown_reason = NULL, taken_down_by = NULL, offline_at = NULL,
		    removal_version = removal_version + 1, restore_wanted = $2, retry_after = NULL, removal_attempts = 0
		WHERE id = $1`, appID, restoreID != nil); err != nil {
		return nil, err
	}
	if err := store.Notify(ctx, tx, store.SignalWork); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return restoreID, nil
}

// Delete는 주인의 앱 삭제를 접수한다. 정리는 차례를 잡은 서버가 한다. 이미 삭제 중이면 성공이다.
// 주인이 아니면 store.ErrNotFound, 일시 중지한 앱이면 ErrTakenDown이다.
func (q *Queue) Delete(ctx context.Context, appID, ownerID int64) error {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	app, err := lockUserApp(ctx, tx, appID)
	switch {
	case err != nil:
		return err
	case *app.ownerID != ownerID:
		return store.ErrNotFound
	case app.takenDown:
		return ErrTakenDown
	case app.deleting:
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE apps
		SET deleted_at = coalesce($3::timestamptz, now()), deleted_by = $2, offline_at = NULL,
		    restore_wanted = false, restore_deployment_id = NULL, retry_after = NULL, removal_attempts = 0,
		    access_check_requested_at = NULL, access_check_after = NULL, access_check_lease_until = NULL
		WHERE id = $1`, appID, ownerID, q.st.Now()); err != nil {
		return err
	}
	if err := q.stopDeployments(ctx, tx, appID, DeletedSkipReason, "deleting"); err != nil {
		return err
	}
	if err := notifyRemoval(ctx, tx, appID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type CanceledDeployment struct {
	ID          int64
	Containers  []string // 그 기록의 컨테이너(containersOf). 띄우지 않았을 수도 있다
	StopTimeout time.Duration
}

// CanceledBy는 job(롤백)이 취소한 기록을 돌려준다. 그 컨테이너는 이 롤백이 지운다.
func (q *Queue) CanceledBy(ctx context.Context, job Job) ([]CanceledDeployment, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	rows, err := q.pool.Query(ctx, `
		SELECT id, COALESCE(stop_timeout_seconds, 0) FROM deployments
		WHERE app_id = $2 AND status = 'canceled' AND canceled_by_id = $1 ORDER BY id`, job.DeploymentID, job.AppID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CanceledDeployment, error) {
		var d CanceledDeployment
		var seconds int
		err := row.Scan(&d.ID, &seconds)
		d.Containers = containersOf(job.AppName, d.ID)
		d.StopTimeout = time.Duration(seconds) * time.Second
		return d, err
	})
}

// sqlStartOpen은 기록 d의 컨테이너가 지금 만들어지는 중일 수 있는지다. 재시작한 에이전트의 명령은 세지 않는다.
const sqlStartOpen = `EXISTS (
	SELECT 1 FROM commands c JOIN machines m ON m.id = c.machine_id
	WHERE c.deployment_id = d.id AND c.kind = 'start' AND c.status = 'started'
	  AND c.agent_instance_id IS NOT DISTINCT FROM m.agent_instance_id)`

// sqlStartKnown은 기록 d의 컨테이너를 마지막으로 띄운 결과가 확실한지다. 결과를 모르면 Docker가 컨테이너를 나중에 만들 수 있다.
const sqlStartKnown = `NOT EXISTS (
	SELECT 1 FROM commands c
	WHERE c.deployment_id = d.id AND c.kind = 'start' AND c.granted_at IS NOT NULL
	  AND c.generation > COALESCE(d.launch_generation, 0)
	  AND NOT (c.status = 'finished' AND COALESCE(c.outcome, '') IN ('ok', 'failed')))`

// openStart는 sqlStartOpen에 맞는 명령 하나의 ID다. 없으면 빈 값이다.
func (q *Queue) openStart(ctx context.Context, deploymentID int64) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var id string
	err := q.pool.QueryRow(ctx, `SELECT coalesce(min(c.id::text), '') FROM commands c JOIN machines m ON m.id = c.machine_id
	 WHERE c.deployment_id = $1 AND c.kind = 'start' AND c.status = 'started'
	   AND c.agent_instance_id IS NOT DISTINCT FROM m.agent_instance_id`, deploymentID).Scan(&id)
	return id, err
}

// WaitStartSettled는 허락받은 컨테이너 실행이 끝나기를 within까지 기다린다. 읽지 못하면 다시 읽는다.
func (q *Queue) WaitStartSettled(ctx context.Context, deploymentID int64, within time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var (
		waiting     string
		finished    <-chan struct{}
		unsubscribe = func() {}
	)
	defer func() { unsubscribe() }()
	for {
		id, err := q.openStart(ctx, deploymentID)
		if err == nil && id == "" {
			return
		}
		if err == nil && id != waiting {
			unsubscribe()
			waiting = id
			finished, unsubscribe = q.st.Subscribe(store.SignalCommand(id))
			continue // 알림을 받기 전에 끝났을 수 있어 다시 읽는다.
		}
		select {
		case <-ctx.Done():
			return
		case <-finished:
		case <-time.After(q.CommandPoll):
		}
	}
}
