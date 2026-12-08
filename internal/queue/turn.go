package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// 앱 a의 상태를 묻는 조건. 가져가기 쿼리들이 함께 쓴다.
const (
	sqlHasQueued    = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'queued')`
	sqlHasRunning   = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'running')`
	sqlHasVerifying = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status = 'verifying')`
	sqlHasActive    = `EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.status IN ('running', 'verifying'))`
	// 허락받고 결과가 아직 없는 프록시 호출(전환, 재등록). 작업 차례가 비었는데 남아 있으면 그 호출을 시킨 실행이 멈춘 것이다.
	sqlHasOpenCall = `EXISTS (SELECT 1 FROM commands c WHERE c.app_id = a.id AND c.kind IN ('switch', 'register') AND c.status = 'started')`
	// 확정할 것이 있다: 확인 중인 기록이나 끝났는지 모르는 프록시 호출.
	sqlUnsettled = `(` + sqlHasVerifying + ` OR ` + sqlHasOpenCall + `)`
	// 점검할 것이 있는 앱: 서비스 중인 버전이 있거나, 서비스한 적이 없어도 컨테이너를 만든 기록이 있다(남은 컨테이너 정리).
	sqlCheckDue = `((a.serving_deployment_id IS NOT NULL
	                  OR EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.container IS NOT NULL))
	                 AND (a.next_check_at IS NULL OR a.next_check_at <= now()))`
)

// Purpose는 작업 차례를 잡은 까닭이다.
type Purpose string

const (
	// PurposeSettle: 중단된 작업의 결과를 확정한다. 다른 일보다 먼저 한다.
	PurposeSettle Purpose = "settle"
	// PurposeWork: 대기 중인 기록을 실행한다. 실행 전에 프록시를 점검한다.
	PurposeWork Purpose = "work"
	// PurposeCheck: 할 일이 없는 앱의 프록시를 점검한다.
	PurposeCheck Purpose = "check"
)

// Turn은 잡은 작업 차례다. 차례를 잡은 동안 그 앱의 배포, 롤백, 확정, 프록시 점검은 이 서버만 한다.
type Turn struct {
	AppID      int64
	MachineID  int64
	Generation int64
	AppName    string
	HealthPath string
	Port       int
	// ServingID와 ServingContainer는 차례를 잡았을 때 기록상 서비스 중인 기록과 그 컨테이너다. 없으면 0과 빈 값이다.
	ServingID        int64
	ServingContainer string
	Purpose          Purpose
}

// Job은 이 차례로 명령을 만들고 임대를 갱신할 때 쓰는 값이다. 배포 기록은 없다.
func (t Turn) Job() Job {
	return Job{
		AppID: t.AppID, MachineID: t.MachineID, Generation: t.Generation,
		AppName: t.AppName, HealthPath: t.HealthPath, Port: t.Port,
		PreviousContainer: t.ServingContainer,
	}
}

// takeTurn은 잠근 앱의 세대를 올리고 작업 차례를 잡는다. 이전 세대의 실행 시작 전 명령은 무효가 된다.
func (q *Queue) takeTurn(ctx context.Context, tx pgx.Tx, appID int64) (Turn, error) {
	turn := Turn{AppID: appID}
	var servingID *int64
	if err := tx.QueryRow(ctx, `
		UPDATE apps
		SET generation = generation + 1, turn_holder = $2, turn_expires_at = now() + make_interval(secs => $3)
		WHERE id = $1
		RETURNING generation, machine_id, name, health_path, port, serving_deployment_id`,
		appID, q.owner, q.Lease.Seconds()).Scan(&turn.Generation, &turn.MachineID, &turn.AppName,
		&turn.HealthPath, &turn.Port, &servingID); err != nil {
		return Turn{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE commands SET status = 'void', finished_at = now()
		WHERE app_id = $1 AND status IN ('pending', 'delivered') AND generation < $2`, appID, turn.Generation); err != nil {
		return Turn{}, err
	}
	if servingID != nil {
		turn.ServingID = *servingID
		var container *string
		if err := tx.QueryRow(ctx, `SELECT container FROM deployments WHERE id = $1`, *servingID).Scan(&container); err != nil {
			return Turn{}, err
		}
		if container != nil {
			turn.ServingContainer = *container
		}
	}
	return turn, nil
}

// startNext는 차례를 잡은 앱에서 가장 오래 기다린 기록을 진행 중으로 바꾼다. 대기 중인 기록이 없으면 nil이다.
func startNext(ctx context.Context, tx pgx.Tx, turn Turn) (*Job, error) {
	job := turn.Job()
	// 롤백은 대상 기록이 서비스했던 이미지를 갖고 있다. 다른 종류는 대기 중일 때 이미지가 없다.
	err := tx.QueryRow(ctx, `
		SELECT d.id, d.commit_sha, d.kind, CASE WHEN d.kind = 'rollback' THEN COALESCE(d.image, '') ELSE '' END,
		       a.repo_url, a.branch
		FROM deployments d JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND d.status = 'queued'
		ORDER BY d.id LIMIT 1`, turn.AppID).Scan(&job.DeploymentID, &job.CommitSHA, &job.Kind, &job.Image,
		&job.RepoURL, &job.Branch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'running', started_at = now(), generation = $2, waiting_reason = NULL
		WHERE id = $1 AND status = 'queued'`, job.DeploymentID, job.Generation)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, fmt.Errorf("queue: deployment %d was not queued any more", job.DeploymentID)
	}
	return &job, nil
}

// ClaimTurn은 손볼 것이 있는 앱 하나의 작업 차례를 잡는다. 없으면 nil을 돌려준다.
// 확정할 것이 있는 앱을 가장 먼저, 다음으로 대기 중인 기록이 있는 앱, 마지막으로 프록시 점검 때가 된 앱을 고른다.
// 확정할 것이 남은 앱에서는 다른 일을 시작하지 않는다. 에이전트가 연결되지 않은 머신의 앱은 고르지 않는다.
func (q *Queue) ClaimTurn(ctx context.Context) (*Turn, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var appID int64
	err = tx.QueryRow(ctx, `
		SELECT a.id
		FROM apps a
		JOIN machines m ON m.id = a.machine_id
		WHERE a.turn_holder IS NULL
		  AND m.agent_seen_at > now() - make_interval(secs => $1)
		  AND NOT `+sqlHasRunning+`
		  AND (a.retry_after IS NULL OR a.retry_after <= now())
		  AND (`+sqlUnsettled+` OR `+sqlHasQueued+` OR `+sqlCheckDue+`)
		ORDER BY `+sqlUnsettled+` DESC, `+sqlHasQueued+` DESC, a.next_check_at NULLS FIRST, a.id
		LIMIT 1
		FOR NO KEY UPDATE OF a SKIP LOCKED`, AgentTimeout.Seconds()).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// 앱 행을 잠근 뒤 새 문장으로 다시 본다. 위의 조건은 잠금을 얻기 전의 모습일 수 있다.
	var free, unsettled, queued, checkDue bool
	if err := tx.QueryRow(ctx, `
		SELECT a.turn_holder IS NULL AND NOT `+sqlHasRunning+` AND (a.retry_after IS NULL OR a.retry_after <= now()),
		       `+sqlUnsettled+`, `+sqlHasQueued+`, `+sqlCheckDue+`
		FROM apps a WHERE a.id = $1`, appID).Scan(&free, &unsettled, &queued, &checkDue); err != nil {
		return nil, err
	}
	var purpose Purpose
	switch {
	case !free:
		return nil, nil
	case unsettled:
		purpose = PurposeSettle
	case queued:
		purpose = PurposeWork
	case checkDue:
		purpose = PurposeCheck
	default:
		return nil, nil
	}
	turn, err := q.takeTurn(ctx, tx, appID)
	if err != nil {
		return nil, err
	}
	turn.Purpose = purpose
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &turn, nil
}

// StartNext는 잡고 있는 차례로 가장 오래 기다린 기록을 진행 중으로 바꿔 돌려준다. 대기 중인 기록이 없거나
// 그 앱에 확정할 것이 남아 있으면 nil이다. 차례를 잃었으면 ErrLost를 돌려준다.
func (q *Queue) StartNext(ctx context.Context, turn Turn) (*Job, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return nil, err
	}
	// 확정할 것이 남은 앱에서는 다음 작업을 시작하지 않는다.
	var unsettled bool
	if err := tx.QueryRow(ctx, `SELECT `+sqlUnsettled+` FROM apps a WHERE a.id = $1`, turn.AppID).Scan(&unsettled); err != nil {
		return nil, err
	}
	if unsettled {
		return nil, nil
	}
	job, err := startNext(ctx, tx, turn)
	if err != nil || job == nil {
		return nil, err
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
func (q *Queue) ReleaseTurn(ctx context.Context, turn Turn, nextCheck, retryAfter time.Duration, waitReason string) error {
	_, err := q.pool.Exec(ctx, `
		UPDATE apps
		SET turn_holder = NULL, turn_expires_at = NULL,
		    next_check_at = CASE WHEN $4 >= 0 THEN now() + make_interval(secs => $4) ELSE next_check_at END,
		    retry_after = CASE WHEN $5 > 0 THEN now() + make_interval(secs => $5) ELSE NULL END,
		    wait_reason = NULLIF($6, '')
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`,
		turn.AppID, turn.Generation, q.owner, nextCheck.Seconds(), retryAfter.Seconds(), waitReason)
	return err
}

// PruneCheckCommands는 배포 기록에 속하지 않는 끝난 명령(점검의 조회·정리, 확정의 조회) 가운데 오래된 것을 지운다.
// 점검은 주기적으로 돌므로 지우지 않으면 명령이 끝없이 쌓인다.
func (q *Queue) PruneCheckCommands(ctx context.Context, turn Turn, olderThan time.Duration) error {
	_, err := q.pool.Exec(ctx, `
		DELETE FROM commands
		WHERE app_id = $1 AND deployment_id IS NULL AND status IN ('finished', 'void')
		  AND finished_at < now() - make_interval(secs => $2)`, turn.AppID, olderThan.Seconds())
	return err
}

// Verifying은 확인 중인 기록이다.
type Verifying struct {
	ID             int64
	Kind           store.Kind
	CompletedStage deploy.Stage // 끝낸 마지막 단계. 없으면 빈 값
	Reason         string       // 확인 중이 된 까닭
	Image          string
}

// Unsettled는 한 앱에서 확정해야 할 것이다.
type Unsettled struct {
	// Deployment는 확인 중인 기록이다. 없으면 nil이다.
	Deployment *Verifying
	// Switch는 그 기록의 전환 명령이다(상태와 무관). 전환 명령을 만든 적이 없으면 nil이다.
	Switch *Command
	// OpenCalls는 허락받고 결과가 아직 없는 프록시 호출(전환, 재등록)이다.
	OpenCalls []Command
}

// AbortAttempted는 그 앱에서 그 컨테이너를 일시 정지하는 abort 명령을 만든 적이 있는지다.
// 있으면 그 컨테이너가 정지된 채로 남았을 수 있다.
func (q *Queue) AbortAttempted(ctx context.Context, turn Turn, container string) (bool, error) {
	var attempted bool
	err := q.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM commands WHERE app_id = $1 AND kind = 'abort' AND payload->>'container' = $2)`,
		turn.AppID, container).Scan(&attempted)
	return attempted, err
}

// Unsettled는 차례를 잡은 앱에서 확정해야 할 것을 읽는다.
func (q *Queue) Unsettled(ctx context.Context, turn Turn) (Unsettled, error) {
	var u Unsettled
	rows, err := q.pool.Query(ctx, `
		SELECT `+commandColumns+` FROM commands
		WHERE app_id = $1 AND kind IN ('switch', 'register') AND status = 'started'
		ORDER BY created_at`, turn.AppID)
	if err != nil {
		return u, err
	}
	u.OpenCalls, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Command, error) { return scanCommand(row) })
	if err != nil {
		return u, err
	}

	var v Verifying
	err = q.pool.QueryRow(ctx, `
		SELECT id, kind, COALESCE(completed_stage, ''), COALESCE(waiting_reason, ''), COALESCE(image, '')
		FROM deployments WHERE app_id = $1 AND status = 'verifying'`, turn.AppID).Scan(&v.ID, &v.Kind, &v.CompletedStage, &v.Reason, &v.Image)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	u.Deployment = &v
	cmd, err := scanCommand(q.pool.QueryRow(ctx, `
		SELECT `+commandColumns+` FROM commands
		WHERE deployment_id = $1 AND kind = 'switch'
		ORDER BY created_at DESC LIMIT 1`, v.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	u.Switch = &cmd
	return u, nil
}

// SettleCommand는 끝난 것을 조회로 확인한 프록시 호출을 끝난 것으로 적는다. 그 호출의 실제 결과는
// 조회 결과(observation)에 있다. 에이전트가 뒤늦게 보내는 같은 명령의 결과는 반영하지 않는다.
func (q *Queue) SettleCommand(ctx context.Context, turn Turn, commandID string, observation json.RawMessage) error {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE commands
		SET status = 'finished', outcome = 'unknown', result = $3, finished_at = now(),
		    reason = 'settled by observation after the run that issued it stopped'
		WHERE id = $1 AND app_id = $2 AND status = 'started'`, commandID, turn.AppID, observation); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FinishVerifying은 확인 중인 기록의 결과(성공 또는 실패)를 한 번 기록한다. 성공이면 그 기록을 서비스 중으로 표시한다.
// 자동 배포의 멈춤은 건드리지 않는다. 성공이고 drainGrace가 0보다 크면 그동안 그 앱의 남은 컨테이너 정리를 미룬다.
// 전환으로 밀려난 대상이 드레인 중일 수 있어서다. 서버는 프록시가 실제로 무엇을 밀어냈는지 모르므로(기록과 다를 수 있다)
// 컨테이너가 아니라 앱 단위로 미루고, 차례를 놓기 전에 서버가 죽어도 남게 성공과 같은 트랜잭션에 적는다.
func (q *Queue) FinishVerifying(ctx context.Context, turn Turn, deploymentID int64, res deploy.Result, drainGrace time.Duration) error {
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
		SET status = $3, finished_at = now(), failure_stage = $4, failure_reason = $5, waiting_reason = NULL,
		    container = COALESCE(NULLIF($6, ''), container),
		    completed_stage = CASE WHEN $3 = 'succeeded' THEN 'switch' ELSE completed_stage END,
		    keep_container = $7
		WHERE id = $1 AND app_id = $2 AND status = 'verifying'`,
		deploymentID, turn.AppID, string(status), stage, reason, res.Container, res.KeepContainer)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	if res.Outcome == deploy.Succeeded {
		// 잠금을 기다린 시간만큼 유예가 짧아지지 않게 트랜잭션 시작 시각(now()) 대신 지금 시각으로 센다.
		// GREATEST는 NULL을 무시하므로 이미 더 늦은 값이 있으면 그대로 남는다.
		if _, err := tx.Exec(ctx, `
			UPDATE apps
			SET serving_deployment_id = $2, proxy_mismatch = false,
			    sweep_after = CASE WHEN $3::float8 > 0
			                       THEN GREATEST(sweep_after, clock_timestamp() + make_interval(secs => $3::float8))
			                       ELSE sweep_after END
			WHERE id = $1`,
			turn.AppID, deploymentID, drainGrace.Seconds()); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RecordProxyCheck는 프록시 점검 결과를 적는다: 프록시의 대상이 기록상 서비스 중인 버전과 다른지.
func (q *Queue) RecordProxyCheck(ctx context.Context, turn Turn, mismatch bool) error {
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
	// ids는 후보 컨테이너의 기록 ID다.
	ids map[string]int64
	// startKnown은 그 후보 기록의 컨테이너 실행 결과가 확실한지다(sqlStartKnown). 확실하지 않으면 컨테이너가 나중에 생길 수 있다.
	startKnown map[string]bool
}

// Empty는 지울 후보가 없는지다.
func (s Sweep) Empty() bool { return len(s.ids) == 0 }

// SweepPlan은 남은 컨테이너를 정리할 때 지울 후보를 돌려준다: 성공·실패·취소로 끝났고, 서비스 중이 아니고,
// 허락받은 컨테이너 실행 명령이 끝나지 않은 것이 없고, 아직 없음을 확인하지 않은 기록의 컨테이너다.
// 진행 중·확인 중·대기·건너뜀 기록과 기록에 없는 컨테이너는 후보가 아니다. 드레인 유예가 지나지 않았으면 ErrSweepLater다.
func (q *Queue) SweepPlan(ctx context.Context, turn Turn) (Sweep, error) {
	var later bool
	err := q.pool.QueryRow(ctx, `SELECT COALESCE(sweep_after > now(), false) FROM apps WHERE id = $1`,
		turn.AppID).Scan(&later)
	if err != nil {
		return Sweep{}, err
	}
	if later {
		return Sweep{}, ErrSweepLater
	}
	rows, err := q.pool.Query(ctx, `
		SELECT d.id, `+sqlStartKnown+`, d.keep_container, CASE WHEN d.keep_container THEN COALESCE((
			SELECT `+sqlCallProxy+` FROM commands c
			WHERE c.deployment_id = d.id AND c.kind = 'switch' AND c.granted_at IS NOT NULL
			ORDER BY c.created_at DESC LIMIT 1), '') ELSE '' END
		FROM deployments d JOIN apps a ON a.id = d.app_id
		WHERE d.app_id = $1 AND d.status IN ('succeeded', 'failed', 'canceled') AND NOT d.container_removed
		  AND d.id IS DISTINCT FROM a.serving_deployment_id
		  AND NOT `+sqlStartOpen+`
		ORDER BY d.id`, turn.AppID)
	if err != nil {
		return Sweep{}, err
	}
	defer rows.Close()
	plan := Sweep{Remove: []string{}, RemoveUnlessProxy: map[string]string{}, ids: map[string]int64{}, startKnown: map[string]bool{}}
	for rows.Next() {
		var (
			id         int64
			startKnown bool
			keep       bool
			instance   string
		)
		if err := rows.Scan(&id, &startKnown, &keep, &instance); err != nil {
			return Sweep{}, err
		}
		name := deploy.ContainerName(turn.AppName, id)
		plan.ids[name] = id
		plan.startKnown[name] = startKnown
		if keep {
			plan.RemoveUnlessProxy[name] = instance
		} else {
			plan.Remove = append(plan.Remove, name)
		}
	}
	return plan, rows.Err()
}

// MarkContainersRemoved는 정리가 지운 컨테이너(removed)와 이미 없던 컨테이너(absent)의 기록에 표시해 다음부터 후보로
// 보내지 않는다. 이미 없던 것은 컨테이너 실행 결과가 확실한 기록만 표시한다. 결과를 모르는 기록은 컨테이너가 나중에
// 생길 수 있으므로 다음 정리에서 다시 본다. plan의 후보가 아닌 이름은 무시한다.
// 세대가 바뀌었으면(다른 쪽이 넘겨받았으면) 아무것도 하지 않는다.
func (q *Queue) MarkContainersRemoved(ctx context.Context, turn Turn, plan Sweep, removed, absent []string) error {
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
