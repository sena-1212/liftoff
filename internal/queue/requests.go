package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/store"
)

// 사용자의 요청(롤백, 재개, 다시 배포, 최신 배포)을 거절하는 까닭. 거절한 요청은 아무것도 바꾸지 않는다.
var (
	ErrLatestDisabled     = errors.New("queue: latest deployments disabled")
	ErrDeploymentNotFound = errors.New("queue: the app has no such deployment")
	ErrNeverServed        = errors.New("queue: the deployment has never served traffic")
	ErrAlreadyServing     = errors.New("queue: the image of the deployment is serving now")
	ErrRollbackUnfinished = errors.New("queue: the app has a rollback that has not finished")
	ErrSwitchSent         = errors.New("queue: the running deployment has already sent its switch command")
	ErrVerifying          = errors.New("queue: the outcome of a deployment is being verified")
	ErrImageNotRetained   = errors.New("queue: the image of the deployment is no longer kept for rollbacks")

	// 일시 중지·삭제와 겹쳐 거절하는 까닭. 배포·롤백 요청(토큰 API 포함)과 일시 중지·재개·삭제가 함께 쓴다.
	ErrTakenDown = errors.New("queue: an administrator took the app down")
	ErrDeleting  = errors.New("queue: the app is being deleted")
	// ErrStale은 일시 중지·재개 요청이 본 앱의 상태(removal_version)가 지금과 다르다는 뜻이다. 그 사이에 다른 일시 중지·재개가 처리됐다.
	ErrStale = errors.New("queue: the app changed after the request read it")

	// ErrNotRedeployable은 다시 배포할 원본이 맞지 않다는 뜻이다. 까닭은 아래 둘 가운데 하나이고 errors.Is로 함께 걸린다.
	ErrNotRedeployable  = errors.New("queue: the deployment cannot be redeployed")
	ErrSourceUnfinished = fmt.Errorf("%w: it has not finished", ErrNotRedeployable)
	ErrCommitUnresolved = fmt.Errorf("%w: its commit was never resolved", ErrNotRedeployable)
)

// lockedApp은 lockAppRow가 잠그면서 읽은 앱 행이다.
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

// blocked는 배포를 받을 수 없는 앱이면 그 까닭을 돌려준다.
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

// lockAppRow는 앱 행을 잠근다. 앱이 없거나 삭제가 끝났으면 store.ErrNotFound를 돌려준다.
// 삭제 완료도 같은 행을 잠그고 적으므로, 잠금을 기다리는 사이 삭제가 끝난 앱은 여기서 걸러진다.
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

// AppCondition은 배포를 접수할 때 잠근 앱이 만족해야 하는 조건이다.
// 이름으로 받은 요청은 그 이름이 여전히 같은 앱 ID를 가리켜야 한다.
type AppCondition struct {
	LatestDisabled bool
	OwnerID        int64
	Name           string
}

// lockDeployable은 앱 행을 잠그고 배포를 받을 수 있는 앱인지 본다. 일시 중지한 앱이면 ErrTakenDown, 삭제 중이면 ErrDeleting이다.
// 배포를 만드는 네 접수(최신 배포, 롤백, 재개, 다시 배포)가 모두 이것으로 시작한다. push 접수와 시작(startNext)도 같은
// 조건(store.SQLAppDeployable)을 본다.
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

// RequestDeployLatest는 등록한 브랜치의 최신 커밋을 배포하도록 접수한다. 커밋은 빌드에서 정한다.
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
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return id, paused, nil
}

// RequestRollback은 targetID 기록이 서비스했던 이미지로 되돌리는 롤백을 접수하고 그 롤백 기록의 ID를 돌려준다.
//
// 접수하면 같은 트랜잭션에서 그 앱의 자동 배포를 멈추고, 대기 중인 기록은 건너뜀으로,
// 아직 전환 명령을 만들지 않은 진행 중 기록은 취소로 바꾼다. 취소할 때 세대를 올리므로 취소된 실행은
// 더는 명령을 만들거나 기록을 바꿀 수 없다. 전환 명령 생성도 같은 앱 행 잠금 안에서 세대를 확인하므로,
// 취소와 전환 명령 가운데 먼저 잠근 쪽만 이긴다.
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
		status    store.Status
		image     *string
		commitSHA string
	)
	err = tx.QueryRow(ctx, `SELECT status, image, commit_sha FROM deployments WHERE id = $1 AND app_id = $2`,
		targetID, appID).Scan(&status, &image, &commitSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrDeploymentNotFound
	}
	if err != nil {
		return 0, err
	}
	// 성공으로 끝난 기록만 트래픽을 받은 적이 있다.
	if status != store.StatusSucceeded || image == nil {
		return 0, ErrNeverServed
	}
	// 프록시의 대상이 기록과 다른 동안에는 기록상 서비스 중인 버전으로도 되돌릴 수 있다(요구 18).
	if servingID != nil && !proxyMismatch {
		var servingImage *string
		if err := tx.QueryRow(ctx, `SELECT image FROM deployments WHERE id = $1`, *servingID).Scan(&servingImage); err != nil {
			return 0, err
		}
		if servingImage != nil && *servingImage == *image {
			return 0, ErrAlreadyServing
		}
	}
	// 정리 대상으로 정한 이미지는 지워지는 중이거나 지워졌다. 그 정함(PrunePlan)과 이 접수는 같은 앱 행 잠금으로
	// 직렬화되므로, 먼저 접수된 롤백의 이미지는 정리 대상이 되지 않고, 정리 대상이 된 뒤의 요청은 여기서 거절된다.
	var retired bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM retired_images WHERE app_id = $1 AND image = $2)`,
		appID, *image).Scan(&retired); err != nil {
		return 0, err
	}
	if retired {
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
			SELECT EXISTS (SELECT 1 FROM commands WHERE deployment_id = $1 AND kind = 'switch')`,
			activeID).Scan(&switchSent); err != nil {
			return 0, err
		}
		if switchSent {
			return 0, ErrSwitchSent
		}
	}

	// 여기부터는 접수다.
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
	// 롤백이 복원을 취소했어도 롤백 자체가 실패할 수 있다. 뒤에 복원을 남기고 성공하면 serve가 건너뛴다.
	if app.restoreID != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO deployments(origin, app_id,commit_sha,kind,status,source_deployment_id,image,commit_message)
			SELECT 'system', a.id,d.commit_sha,'restore','queued',d.id,d.image,d.commit_message
			FROM apps a JOIN deployments d ON d.id=a.restore_deployment_id
			WHERE a.id=$1 AND a.restore_wanted`, appID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return rollbackID, nil
}

// ResumeAutoDeploy는 멈춘 자동 배포를 재개한다. deployLatest면, 멈춰 있어서 건너뛰거나 취소한 자동 배포 가운데
// 가장 나중에 받은 push의 커밋으로 새 자동 배포를 만든다. 더 나중에 접수된 최신 배포가 대기·진행·확인 중이거나
// 성공했다면 새 배포 없이 재개한다. 새 배포를 만들었으면 그 기록의 ID를 돌려준다.
// push 접수와 같은 앱 행 잠금을 쓰므로, 동시에 도착한 push는 건너뜀과 배포 중 하나로만 기록된다.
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
	// 후보 표시는 이번 멈춤에만 쓴다. 다음에 멈췄을 때 예전 기록을 고르지 않게 지운다.
	if _, err := tx.Exec(ctx, `UPDATE deployments SET held_by_pause = false WHERE app_id = $1 AND held_by_pause`, appID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return created, nil
}

// RequestRedeploy는 끝난 기록(sourceID)의 커밋으로 새 다시 배포 기록을 만들어 대기시키고 그 ID를 돌려준다.
// 원본의 결과와 종류는 묻지 않는다. 빌드는 새로 하고, 커밋은 접수한 것을 그대로 쓴다.
//
// 앞선 작업이 있어도 받아 대기시키며, push·최신 배포와 같은 앱 행 잠금 안에서 이전 대기 기록을 건너뜀으로 바꿔
// 앱마다 가장 나중 요청 하나만 대기한다. 끝나지 않은 롤백이 있으면 최신 배포와 같이 거절한다.
// 자동 배포가 멈춰 있어도 만들며, 멈춤은 그대로다. 접수와 같은 앱 행 잠금 안에서 읽은 멈춤 여부를 함께 돌려준다.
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
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return id, paused, nil
}

// DeletedSkipReason은 삭제를 요청해 시작하지 않았거나 멈춘 배포 기록에 적는 까닭이다. 일시 중지한 앱은 store.TakenDownSkipReason이다.
const DeletedSkipReason = "the app is being deleted"

// lockUserApp은 일시 중지·재개·삭제가 다루는 앱을 잠근다. 앱 ID로 받아 잠근 뒤에 확인하므로, 같은 이름으로 다시 만든 앱에
// 옛 앱의 요청이 닿지 않는다. 토큰으로 등록한 앱과 삭제가 끝난 앱은 store.ErrNotFound다.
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

// stopDeployments는 잠근 앱의 끝나지 않은 배포를 일시 중지·삭제에 맞게 끝낸다. 대기 중인 기록은 건너뜀으로 바꾸고,
// 전환을 아직 허락하지 않은 진행 중 기록은 취소로 바꾼 뒤 세대를 올린다. Grant도 같은 앱 행을 잠근다. 재개 후보로는
// 표시하지 않는다. 전환을 허락했거나 확인 중인 기록은 그대로 둔다. 결과를 모른 채 취소하면 서비스 버전을 잃으므로
// 그 실행이나 확정(settle)이 실제 결과로 끝내고, 그 뒤에 일시 중지한다.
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
		  AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.deployment_id = d.id AND c.kind = 'switch' AND c.granted_at IS NOT NULL)`,
		appID, reason, q.st.Now(), code)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return q.bumpGeneration(ctx, tx, appID)
}

// TakeDown은 관리자(by)가 사용자 앱의 일시 중지를 접수한다. 여기서는 바라는 상태만 적고, 경로와 컨테이너는
// 그 앱의 차례를 잡은 서버가 지운다(PurposeOffline). version은 요청이 본 removal_version이다.
// 삭제 중이면 ErrDeleting, version이 지금과 다르면 ErrStale, 이미 일시 중지한 앱이면 ErrTakenDown이다. 거절한 요청은 아무것도 바꾸지 않는다.
//
// 재개할 때 다시 띄울 기록(restore_deployment_id)은 지금 서비스 중인 기록이다. 서비스 중인 기록이 없으면(앞선 재개의 복원이
// 끝나기 전에 다시 일시 중지) 있던 값을 둔다.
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
	return tx.Commit(ctx)
}

// Restore는 일시 중지한 앱을 재개한다. 일시 중지 전에 서비스하던 기록(restore_deployment_id)이 있으면 그 이미지로 빌드 없이 다시 띄우는
// 복원 기록을 대기시키고 그 ID를 돌려준다. 없으면 배포 없이 재개하고 nil을 돌려준다. 일시 중지한 동안의 push는 자동 배포 재개 후보가 아니므로
// 배포되지 않는다. 삭제 중이면 ErrDeleting, version이 지금과 다르거나 일시 중지한 앱이 아니면 ErrStale이다.
//
// 경로와 컨테이너를 지우는 중에 재개해도 복원 기록은 대기시킨다. 그 차례가 끝난 뒤에 시작하므로 마지막 요청대로 끝난다.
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
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return restoreID, nil
}

// Delete는 주인(ownerID)이 자기 앱을 삭제하도록 접수한다. 여기서는 바라는 상태만 적고, 정리는 그 앱의 차례를 잡은 서버가
// 한다(PurposeOffline). 정리가 끝나야 삭제가 끝난다(FinishDelete). 주인이 아니면 store.ErrNotFound, 일시 중지한 앱이면 ErrTakenDown이다.
// 이미 삭제 중이면 바꾸는 것 없이 성공한다.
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
	// 접근 확인 요청도 지운다. 지우는 앱의 저장소를 더 확인할 까닭이 없다.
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
	return tx.Commit(ctx)
}

// CanceledDeployment는 롤백이 접수될 때 취소한 기록이다.
type CanceledDeployment struct {
	ID         int64
	Containers []string // 그 기록의 컨테이너(containersOf). 띄우지 않았을 수도 있다
	// StopTimeout은 그 기록이 시작할 때 고정한 종료 대기다. 시작한 적이 없거나 정하지 않았으면 0이다.
	StopTimeout time.Duration
}

// CanceledBy는 job(롤백)이 접수될 때 취소한 기록을 돌려준다. 그 기록들의 컨테이너는 이 롤백이 지운다.
func (q *Queue) CanceledBy(ctx context.Context, job Job) ([]CanceledDeployment, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	rows, err := q.pool.Query(ctx, `
		SELECT id, COALESCE(stop_timeout_seconds, 0) FROM deployments WHERE canceled_by_id = $1 ORDER BY id`, job.DeploymentID)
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

// sqlStartOpen은 기록 d의 컨테이너 실행 명령 가운데 허락받고 아직 결과가 없는 것이 있는지다.
// 그런 명령이 남아 있으면 컨테이너가 지금 만들어지는 중일 수 있다. 명령을 가져간 에이전트가 이미 재시작했으면
// 그 명령은 더는 실행 중일 수 없으므로 세지 않는다. 남은 컨테이너 정리의 후보도 이 조건으로 거른다.
const sqlStartOpen = `EXISTS (
	SELECT 1 FROM commands c JOIN machines m ON m.id = c.machine_id
	WHERE c.deployment_id = d.id AND c.kind = 'start' AND c.status = 'started'
	  AND c.agent_instance_id IS NOT DISTINCT FROM m.agent_instance_id)`

// sqlStartKnown은 기록 d의 컨테이너 실행 결과가 확실한지다: 허락받은 컨테이너 실행 명령이 모두 성공이나 확실한 실패로
// 끝났다(허락받은 것이 없으면 참). 에이전트는 Docker가 거절한 오류만 확실한 실패로 알린다. 결과를 모르면(에이전트가 재시작했거나
// 연결 오류) Docker가 생성 요청을 뒤늦게 처리해 컨테이너가 나중에 생길 수 있다. 정리가 "없음"을 표시하는 조건이다.
const sqlStartKnown = `NOT EXISTS (
	SELECT 1 FROM commands c
	WHERE c.deployment_id = d.id AND c.kind = 'start' AND c.granted_at IS NOT NULL
	  AND NOT (c.status = 'finished' AND COALESCE(c.outcome, '') IN ('ok', 'failed')))`

// StartSettled는 그 기록의 컨테이너 실행 명령 가운데 허락받고 아직 결과가 없는 것이 없는지다(sqlStartOpen).
func (q *Queue) StartSettled(ctx context.Context, deploymentID int64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var settled bool
	err := q.pool.QueryRow(ctx, `SELECT NOT `+sqlStartOpen+` FROM (SELECT $1::bigint AS id) d`,
		deploymentID).Scan(&settled)
	return settled, err
}
