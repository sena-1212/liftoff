// Package queue는 배포 기록을 작업 큐로 쓴다. 앱마다 하나씩 실행하고, 세대 번호로 늦은 명령과 결과를 막는다.
// 앱의 상태는 앱 행을 잠그고(FOR NO KEY UPDATE) 상태와 세대를 조건으로 바꾸며, 시각은 DB의 now()만 쓴다.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/store"
)

// GrantTimeout은 허락받은 에이전트가 실행을 시작해야 하는 시간이다.
const GrantTimeout = deploy.GrantTimeout

// RestartSettleMargin은 결과가 없는 restart를 확정하기 전에 허락 기한 뒤로 더 기다리는 시간이다.
// 연결이 끊긴 뒤에도 Docker가 시작을 마칠 수 있다.
const RestartSettleMargin = 2 * time.Minute

const restartSettleAfter = GrantTimeout + RestartSettleMargin

const (
	// DefaultLease 안에 갱신하지 않은 작업 차례는 다른 서버가 넘겨받는다.
	DefaultLease = 15 * time.Second
	// DefaultCommandSilence 동안 폴링이 없으면 에이전트가 연결되지 않은 것으로, 실행 중이라는 보고가 없으면 명령의 결과를 알 수 없다고 본다.
	DefaultCommandSilence = 20 * time.Second
	// DefaultRestartRetry는 멈춘 컨테이너를 다시 시작하는 최소 간격이다. Docker 재시작 정책의 최대 대기와 같다.
	DefaultRestartRetry = time.Minute
	// DefaultCheckInterval은 같은 앱을 다시 점검하기까지의 간격이다.
	DefaultCheckInterval = 30 * time.Second

	// callTimeout은 메서드 하나의 DB 작업에 거는 제한이다. statement_timeout은 끊긴 연결에 듣지 않아 클라이언트에서도 끊는다.
	// 끊은 호출이 DB에는 반영됐을 수 있다.
	callTimeout = 10 * time.Second
	// 로그 시작의 제한. callTimeout 안에 명령을 커밋할 시간을 남긴다.
	logLockTimeout, logStatementTimeout = "1s", "2s"
	// 한 번 멈춰도 임대 안에서 다시 할 수 있게 callTimeout보다 짧다.
	leaseCallTimeout = 5 * time.Second
	// waitingForGitHub는 GitHub 확인을 미룬 앱의 대기 사유다. 이전 서버도 이 문구로 사유 코드를 정하므로 바꾸지 않는다.
	waitingForGitHub = "GitHub 확인 대기"
	// defaultCommandPoll은 알림이 없어도 기다리는 명령을 다시 읽는 간격이다.
	defaultCommandPoll = time.Second
)

// ErrLost는 이 실행이 그 기록을 더는 맡고 있지 않다는 뜻이다.
var ErrLost = errors.New("queue: deployment is no longer owned by this run")

// ErrAgentLost는 명령을 가져간 에이전트를 잃었다는 뜻이다. 명령이 실행됐는지는 알 수 없다.
var ErrAgentLost = errors.New("queue: the agent that took the command restarted or stopped reporting it")

// Queue는 배포 기록과 명령을 다룬다. 여러 서버가 같은 DB로 함께 쓴다.
type Queue struct {
	Limits         store.LimitDefaults
	st             *store.Store
	pool           *pgxpool.Pool
	owner          string
	Lease          time.Duration
	CommandSilence time.Duration
	// CommandPoll은 결과의 알림이 없어도 기다리는 명령을 다시 읽는 간격이다.
	CommandPoll   time.Duration
	PruneInterval time.Duration
	// RestartRetry는 앱마다 restart를 허락하는 최소 간격이다.
	RestartRetry time.Duration
	// CheckInterval과 RestartEnabled는 Runner의 값과 같아야 한다. 보고를 처리할 때 쓴다.
	CheckInterval  time.Duration
	RestartEnabled bool
	// externalBuilds가 참이면 머신의 빌드 자리를 보지도 예약하지도 않는다.
	externalBuilds bool
	Log            *slog.Logger

	// 시험이 줄인다.
	callTimeout      time.Duration
	leaseCallTimeout time.Duration
}

// New의 owner는 이 서버 프로세스를 구별하는 값이다.
func New(st *store.Store, owner string) *Queue {
	return &Queue{Limits: store.DefaultLimits(), pool: st.Pool(), st: st, owner: owner, Lease: DefaultLease, CommandSilence: DefaultCommandSilence,
		PruneInterval: DefaultPruneInterval, RestartRetry: DefaultRestartRetry, CheckInterval: DefaultCheckInterval, Log: slog.Default(),
		callTimeout: callTimeout, leaseCallTimeout: leaseCallTimeout, CommandPoll: defaultCommandPoll}
}

func (q *Queue) LeaseDuration() time.Duration { return q.Lease }

// SetExternalBuilds는 Runner가 작업을 시작하기 전에 한 번 호출한다.
func (q *Queue) SetExternalBuilds(enabled bool) { q.externalBuilds = enabled }

// Job은 가져간 배포 기록 한 건이다.
type Job struct {
	DeploymentID int64
	AppID        int64
	MachineID    int64
	Generation   int64
	// BuildGeneration은 지금 빌드 시도를 시작한 세대다. 이어받은 빌드면 Generation보다 앞선다.
	BuildGeneration int64
	Kind            store.Kind
	AppName         string
	OwnerID         int64 // 사용자 앱의 주인. 토큰 API로 등록한 앱이면 0
	RepoURL         string
	Branch          string
	CommitSHA       string
	HealthPath      string
	Port            int
	// HasEnv는 이 배포가 고정한 환경 변수가 있는지다.
	HasEnv bool
	// PreviousPackages는 이 앱의 마지막 자동 빌드가 쓴 언어 버전이고, Packages는 이 빌드가 쓴 것이다. 자동 빌드가 아니면 nil이다.
	PreviousPackages, Packages map[string]string
	// DeployTimeout과 StopTimeout은 시작할 때 고정한 헬스체크 대기와 종료 대기다. 0이면 에이전트의 설정을 쓴다.
	DeployTimeout time.Duration
	StopTimeout   time.Duration
	// PreviousStopTimeout은 PreviousContainers를 만든 배포가 고정한 종료 대기다.
	PreviousStopTimeout time.Duration
	Image               string   // 롤백이 쓸 이미지. 빌드하는 작업이면 빈 값
	Containers          []string // 이 기록이 띄울 컨테이너(containersOf). 차례만 잡은 값이면 비어 있다
	PreviousContainers  []string // 지금 서비스 중인 컨테이너. 첫 배포면 비어 있다
}

// DeployJob은 배포 흐름에 넘길 값으로 바꾼다.
func (j Job) DeployJob(appDomain string) deploy.Job {
	return deploy.Job{
		DeploymentID:        j.DeploymentID,
		AppID:               j.AppID,
		AppName:             j.AppName,
		Host:                deploy.AppHost(j.AppName, appDomain),
		RepoURL:             j.RepoURL,
		Branch:              j.Branch,
		CommitSHA:           j.CommitSHA,
		Port:                j.Port,
		HealthPath:          j.HealthPath,
		DeployTimeout:       j.DeployTimeout,
		StopTimeout:         j.StopTimeout,
		PreviousStopTimeout: j.PreviousStopTimeout,
		Image:               j.Image,
		Containers:          j.Containers,
		PreviousContainers:  j.PreviousContainers,
	}
}

// containersOf는 기록의 컨테이너 이름을 정한다.
// 둘 이상을 돌려주려면 일부만 교체된 배포를 되돌리는 처리가 먼저 있어야 한다(plan/app-instances.md).
func containersOf(appName string, deploymentID int64) []string {
	return []string{deploy.ContainerName(appName, deploymentID)}
}

// containerColumn은 deployments.container에 적을 값이다. 이름 하나만 적을 수 있다.
func containerColumn(containers []string) string {
	if len(containers) == 0 {
		return ""
	}
	return containers[0]
}

func containersIn(column *string) []string {
	if column == nil || *column == "" {
		return nil
	}
	return []string{*column}
}

// Release는 작업 차례를 놓는다. 다른 서버가 넘겨받았으면 아무것도 하지 않는다.
func (q *Queue) Release(ctx context.Context, job Job) error {
	_, err := q.pool.Exec(ctx, notifyChanged(`
		UPDATE apps SET turn_holder = NULL, turn_expires_at = NULL, retry_after = NULL
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`),
		job.AppID, job.Generation, q.owner)
	return err
}

// Renew는 작업 차례의 임대를 늘린다. 만료됐거나 다른 서버가 넘겨받았으면 ErrLost다.
func (q *Queue) Renew(ctx context.Context, job Job) error {
	ctx, cancel := context.WithTimeout(ctx, q.leaseCallTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// now()는 트랜잭션을 시작한 때라, 앱 행을 잠근 뒤의 시각으로 만료를 본다.
	if _, err := lockApp(ctx, tx, job.AppID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE apps SET turn_expires_at = coalesce($5::timestamptz, clock_timestamp()) + make_interval(secs => $4)
		WHERE id = $1 AND generation = $2 AND turn_holder = $3 AND turn_expires_at >= coalesce($5::timestamptz, clock_timestamp())`,
		job.AppID, job.Generation, q.owner, q.Lease.Seconds(), q.st.Now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return tx.Commit(ctx)
}

// sqlExpired는 TakeOverExpired가 넘겨받을 앱 a의 조건이다. $3은 시험 시각이다.
const sqlExpired = `(a.turn_holder IS NOT NULL AND a.turn_expires_at < coalesce($3::timestamptz, now())
	 AND NOT ` + sqlHasRunningBuild + ` AND NOT ` + sqlHasContinuable + `)`

// sqlHousekeeping은 TakeOverExpired나 UpdateWaitingReasons가 바꿀 것이 있을 수 있는지 읽는 조회문이다.
// 끝나지 않은 빌드는 정렬해 하나만 읽어 deployments_building을 타게 한다. EXISTS로는 배포 표 전체를 훑는다.
var sqlHousekeeping = `SELECT EXISTS (SELECT 1 FROM apps a WHERE ` + strings.ReplaceAll(sqlExpired, "$3", "$1") + `)
	OR EXISTS (SELECT 1 FROM deployments WHERE status = 'queued')
	OR (SELECT 1 FROM deployments WHERE build_started_at IS NOT NULL AND build_finished_at IS NULL AND status <> 'running'
	    ORDER BY app_id LIMIT 1) IS NOT NULL`

// HousekeepingDue는 TakeOverExpired와 UpdateWaitingReasons를 불러야 하는지다. 둘 다 할 일이 없는 때가 많아 한 번에 본다.
func (q *Queue) HousekeepingDue(ctx context.Context) (due bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	err = q.pool.QueryRow(ctx, sqlHousekeeping, q.st.Now()).Scan(&due)
	return due, err
}

// TakeOverExpired는 임대가 만료된 작업 차례 하나를 넘겨받고, 진행 중이던 기록을 확인 중으로 바꾼다. 넘겨받았으면 true다.
// 빌드 중에 멈춘 배포와 진행 중으로 되돌린 배포는 ClaimTurn이 이어받으므로 건드리지 않는다.
func (q *Queue) TakeOverExpired(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var appID int64
	err = tx.QueryRow(ctx, `
		SELECT a.id FROM apps a
		WHERE `+strings.ReplaceAll(sqlExpired, "$3", "$1")+`
		ORDER BY a.turn_expires_at
		LIMIT 1
		FOR NO KEY UPDATE SKIP LOCKED`, q.st.Now()).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// 고른 뒤 잠그기 전에 갱신됐거나 놓였을 수 있어 다시 확인한다.
	var expired bool
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(`+strings.ReplaceAll(sqlExpired, "$3", "$2")+`, false)
		FROM apps a WHERE a.id = $1`,
		appID, q.st.Now()).Scan(&expired); err != nil {
		return false, err
	}
	if !expired {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments
		SET status = 'verifying', build_charge=CASE WHEN build_started_at IS NOT NULL THEN coalesce(build_charge,'waived') END, reason_code = 'wait_liftoff', waiting_reason = 'the server that ran this deployment stopped responding'
		WHERE app_id = $1 AND status = 'running'`, appID); err != nil {
		return false, err
	}
	// 멈춘 서버가 배포를 끝내고 정리를 남겼을 수 있다.
	if _, err := tx.Exec(ctx, `UPDATE apps SET check_wanted = true WHERE id = $1`, appID); err != nil {
		return false, err
	}
	if err := q.bumpGeneration(ctx, tx, appID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// UpdateWaitingReasons는 대기 중인 기록에 에이전트 연결을 기다린다는 사유를 적거나 지운다.
func (q *Queue) UpdateWaitingReasons(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	if err := q.releaseInterrupted(ctx, q.pool, 0); err != nil {
		return err
	}
	_, err := q.pool.Exec(ctx, `
		UPDATE deployments d
		SET waiting_reason = COALESCE(w.agent_reason, w.wait_reason),
 reason_code = CASE WHEN w.agent_reason IS NOT NULL THEN 'wait_liftoff'
 WHEN w.wait_reason = '`+waitingForGitHub+`' THEN 'wait_github'
 WHEN w.wait_reason IS NOT NULL THEN 'wait_liftoff'
 WHEN d.reason_code='wait_build_slot' THEN d.reason_code END
		FROM (
			SELECT d2.id,
			       CASE WHEN m.agent_seen_at > coalesce($2::timestamptz, now()) - make_interval(secs => $1) THEN NULL
			            ELSE 'the agent is not connected' END AS agent_reason,
			       CASE WHEN `+sqlHasOpenRestart+` THEN 'waiting for the container restart result'
			            ELSE a.wait_reason END AS wait_reason
			FROM deployments d2
			JOIN apps a ON a.id = d2.app_id
			JOIN machines m ON m.id = a.machine_id
			WHERE d2.status = 'queued'
		) w
		WHERE d.id = w.id AND d.status = 'queued'
		  AND d.waiting_reason IS DISTINCT FROM COALESCE(w.agent_reason, w.wait_reason)`,
		q.CommandSilence.Seconds(), q.st.Now())
	return err
}

func lockApp(ctx context.Context, tx pgx.Tx, appID int64) (generation int64, err error) {
	err = tx.QueryRow(ctx, `SELECT generation FROM apps WHERE id = $1 FOR NO KEY UPDATE`, appID).Scan(&generation)
	return generation, err
}

// StageCompleted는 끝낸 단계와 그때까지 정해진 이미지·컨테이너·커밋을 적는다.
func (q *Queue) StageCompleted(ctx context.Context, job Job, stage deploy.Stage, res deploy.Result) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var packages any // nil인 map은 JSON null이 되므로 NULL과 구별한다.
	if job.Packages != nil {
		packages = job.Packages
	}
	// 빌드가 끝나면 사용자의 동시 빌드 자리가 비었을 수 있어 알린다.
	tag, err := q.pool.Exec(ctx, `
		WITH done AS (UPDATE deployments
		SET completed_stage = $3, build_charge=CASE WHEN build_started_at IS NOT NULL THEN coalesce(build_charge,'waived') END,build_finished_at=CASE WHEN build_started_at IS NOT NULL THEN coalesce(build_finished_at,$7::timestamptz,now()) END,
		    image = COALESCE(NULLIF($4, ''), image),
		    container = COALESCE(NULLIF($5, ''), container),
		    commit_sha = COALESCE(NULLIF(commit_sha, ''), $6),
		    build_packages = COALESCE($8::jsonb, build_packages),
		    external_build_id = NULL, external_build_until = NULL
		WHERE id = $1 AND status = 'running' AND generation = $2 RETURNING 1)
		SELECT CASE WHEN $3 = 'build' THEN `+store.NotifySQL(`'`+string(store.SignalWork)+`'`)+` END FROM done`,
		job.DeploymentID, job.Generation, string(stage), res.Image, containerColumn(res.Containers), res.CommitSHA, q.st.Now(), packages)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return nil
}

// Finish는 배포의 결과를 적는다. 성공이면 같은 트랜잭션에서 서비스 중으로 표시한다.
// 끝난 것을 확인하지 못한 외부 빌드의 ID는 남겨, InterruptedBuilds가 마저 멈추게 한다.
func (q *Queue) Finish(ctx context.Context, job Job, res deploy.Result) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var status store.Status
	switch res.Outcome {
	case deploy.Succeeded:
		status = store.StatusSucceeded
	case deploy.Failed:
		status = store.StatusFailed
	case deploy.Canceled:
		status = store.StatusCanceled
	default:
		return fmt.Errorf("queue: cannot record outcome %q", res.Outcome)
	}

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
	var stage, reason *string
	if res.Outcome == deploy.Failed {
		s, r := string(res.Stage), stripNUL(res.Reason)
		stage, reason = &s, &r
	}
	tag, err := tx.Exec(ctx, `
		UPDATE deployments
		SET status = $3, finished_at = coalesce($10::timestamptz, now()), failure_stage = $4, failure_reason = $5, reason_code = NULLIF($11,''), reason_detail = $12,
		    image = COALESCE(NULLIF($6, ''), image),
		    container = COALESCE(NULLIF($7, ''), container),
		    completed_stage = CASE WHEN $3 = 'succeeded' THEN 'switch' ELSE completed_stage END,
		    keep_container = $8,
		    commit_sha = COALESCE(NULLIF(commit_sha, ''), $9),
		    external_build_id = CASE WHEN build_finished_at IS NULL THEN external_build_id END,
		    external_build_until = CASE WHEN build_finished_at IS NULL THEN external_build_until END,
		    build_charge = CASE WHEN $13 AND build_started_at IS NOT NULL THEN coalesce(build_charge, 'waived') ELSE build_charge END
		WHERE id = $1 AND status = 'running' AND generation = $2`,
		job.DeploymentID, job.Generation, string(status), stage, reason, res.Image, containerColumn(res.Containers), res.KeepContainer, res.CommitSHA, q.st.Now(), res.FailureCode(), res.Detail,
		res.Outcome == deploy.Failed && res.FailureCode().WaivesBuild()) // 아직 도는 빌드의 시간도 세지 않는다
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	if err := q.releaseInterrupted(ctx, tx, job.AppID); err != nil {
		return err
	}
	if res.Outcome == deploy.Succeeded {
		if err := q.serve(ctx, tx, job.AppID, job.DeploymentID, 0); err != nil {
			return err
		}
	} else if job.Kind == store.KindRestore {
		if err := q.retryRestore(ctx, tx, job.AppID, job.DeploymentID, res.Permanent); err != nil {
			return err
		}
	}
	if err := notifyBuilds(ctx, tx, job.AppID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// serve는 서비스 중인 기록을 적고 복원 정보를 맞춘다. drainGrace 동안은 남은 컨테이너 정리를 미룬다.
// 일시 중지한 앱이면 재개할 기록을 이것으로 바꾸고, 아니면 남은 복원 기록을 건너뛰어 이 버전을 덮지 않게 한다.
func (q *Queue) serve(ctx context.Context, tx pgx.Tx, appID, deploymentID int64, drainGrace time.Duration) error {
	// now() 대신 지금 시각으로 세어, 잠금을 기다린 만큼 유예가 짧아지지 않게 한다.
	if _, err := tx.Exec(ctx, `
		UPDATE apps
		SET serving_deployment_id = $2, proxy_mismatch = false, offline_at = NULL, restore_wanted = false,
		    restore_deployment_id = CASE WHEN taken_down_at IS NOT NULL THEN $2::bigint END,
		    sweep_after = CASE WHEN $3::float8 > 0
		                       THEN GREATEST(sweep_after, coalesce($4::timestamptz, clock_timestamp()) + make_interval(secs => $3::float8))
		                       ELSE sweep_after END
		WHERE id = $1`,
		appID, deploymentID, drainGrace.Seconds(), q.st.Now()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments
		SET status = 'skipped', reason_code = 'superseded', finished_at = coalesce($3::timestamptz, now()), waiting_reason = NULL
		WHERE app_id = $1 AND kind = 'restore' AND status = 'queued' AND id <> $2`, appID, deploymentID, q.st.Now()); err != nil {
		return err
	}
	return unretireServingImage(ctx, tx, appID, deploymentID)
}

// PostgreSQL text는 빌드 출력에 섞일 수 있는 NUL을 거절한다.
func stripNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// 다시 서비스한 이미지는 디스크에 있으므로 롤백할 수 있다.
func unretireServingImage(ctx context.Context, tx pgx.Tx, appID, deploymentID int64) error {
	_, err := tx.Exec(ctx, `
		DELETE FROM retired_images r USING deployments d
		WHERE r.app_id = $1 AND d.id = $2 AND d.app_id = r.app_id AND d.image = r.image`, appID, deploymentID)
	return err
}

// MarkVerifying은 결과를 모르게 된 기록을 확인 중으로 바꾸고, 아직 허락하지 않은 명령을 무효로 한다.
func (q *Queue) MarkVerifying(ctx context.Context, job Job, reason string) error {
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
	tag, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'verifying', build_charge=CASE WHEN build_started_at IS NOT NULL THEN coalesce(build_charge,'waived') END, reason_code = 'wait_liftoff', waiting_reason = $3
		WHERE id = $1 AND status = 'running' AND generation = $2`,
		job.DeploymentID, job.Generation, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	if err := q.bumpGeneration(ctx, tx, job.AppID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// bumpGeneration은 세대를 올리고 차례를 비우며 이전 세대의 명령을 무효로 한다. 앱 행을 잠근 뒤 부른다.
func (q *Queue) bumpGeneration(ctx context.Context, tx pgx.Tx, appID int64) error {
	var machineID int64
	if err := tx.QueryRow(ctx, `
		UPDATE apps SET generation = generation + 1, turn_holder = NULL, turn_expires_at = NULL WHERE id = $1
		RETURNING machine_id`, appID).Scan(&machineID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE commands SET status = 'void', finished_at = coalesce($2::timestamptz, now())
		WHERE app_id = $1 AND status IN ('pending', 'delivered')
		  AND generation < (SELECT generation FROM apps WHERE id = $1)`, appID, q.st.Now())
	if err != nil {
		return err
	}
	if err := q.releaseInterrupted(ctx, tx, appID); err != nil {
		return err
	}
	if err := notifyBuilds(ctx, tx, appID); err != nil {
		return err
	}
	return store.Notify(ctx, tx, store.SignalWork, store.SignalMachine(machineID))
}

type CommandKind string

const (
	CommandBuild    CommandKind = protocol.KindBuild
	CommandStart    CommandKind = protocol.KindStart
	CommandSwitch   CommandKind = protocol.KindSwitch
	CommandRemove   CommandKind = protocol.KindRemove
	CommandObserve  CommandKind = protocol.KindObserve  // 전환 호출과 프록시 대상의 조회
	CommandRegister CommandKind = protocol.KindRegister // 프록시가 잃은 대상의 재등록
	CommandSweep    CommandKind = protocol.KindSweep    // 남은 컨테이너 정리
	CommandAbort    CommandKind = protocol.KindAbort    // 끝났는지 모르는 전환의 새 컨테이너를 멈춰 결과를 확정
	CommandPrune    CommandKind = protocol.KindPrune    // 앱의 쓰지 않는 이미지 정리
	CommandRestart  CommandKind = protocol.KindRestart  // 멈춘 채 남은 서비스 중인 컨테이너를 다시 시작
	CommandRetire   CommandKind = protocol.KindRetire   // 일시 중지하거나 삭제하는 앱의 경로·컨테이너(삭제면 이미지·네트워크도) 정리
)

// NeedsGrant는 실행 직전에 서버의 허락을 받아야 하는 명령인지다.
func (k CommandKind) NeedsGrant() bool {
	switch k {
	case CommandBuild, CommandStart, CommandSwitch, CommandRemove, CommandRegister, CommandSweep, CommandAbort, CommandPrune,
		CommandRestart, CommandRetire:
		return true
	}
	return false
}

// needsRunningDeployment는 진행 중인 배포 기록이 있어야 만들 수 있는 명령인지다.
func (k CommandKind) needsRunningDeployment() bool {
	return k == CommandBuild || k == CommandStart || k == CommandSwitch
}

const (
	CommandPending   = "pending"   // 에이전트가 가져가기를 기다린다
	CommandDelivered = "delivered" // 에이전트가 가져갔다
	CommandStarted   = "started"   // 실행 시작을 허락했다
	CommandFinished  = "finished"  // 결과를 받았다
	CommandVoid      = "void"      // 무효. 실행되지 않는다
)

const (
	OutcomeOK      = protocol.OutcomeOK
	OutcomeFailed  = protocol.OutcomeFailed  // 확실히 실패했고 효력이 남지 않았다
	OutcomeUnknown = protocol.OutcomeUnknown // 실행됐는지 알 수 없다
)

type Command struct {
	ID         string
	Kind       CommandKind
	Payload    json.RawMessage
	Status     string
	Handle     string
	GrantInfo  json.RawMessage
	GrantedAt  *time.Time
	Outcome    string
	Reason     string
	Result     json.RawMessage
	FinishedAt *time.Time
	CreatedAt  time.Time // 명령을 만든 때의 DB 시각. 에이전트는 이보다 뒤에 실행한다
}

const commandColumns = `id::text, kind, payload, status, COALESCE(handle, ''), grant_info, granted_at,
	COALESCE(outcome, ''), COALESCE(reason, ''), result, finished_at, created_at`

// scanCommand는 commandColumns와 그 뒤에 더 고른 열(extra)을 읽는다.
func scanCommand(row pgx.Row, extra ...any) (Command, error) {
	var c Command
	dest := append([]any{&c.ID, &c.Kind, &c.Payload, &c.Status, &c.Handle, &c.GrantInfo, &c.GrantedAt,
		&c.Outcome, &c.Reason, &c.Result, &c.FinishedAt, &c.CreatedAt}, extra...)
	err := row.Scan(dest...)
	return c, err
}

// CreateCommand는 job의 머신에 보낼 명령을 만든다. 세대가 바뀌었으면 ErrLost다.
// 빌드·컨테이너 실행·전환은 기록이 진행 중일 때만 만들고, 나머지는 결과를 적은 뒤의 정리에도 쓰므로 세대만 본다.
func (q *Queue) CreateCommand(ctx context.Context, job Job, kind CommandKind, payload any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	generation, err := lockApp(ctx, tx, job.AppID)
	if err != nil {
		return "", err
	}
	if generation != job.Generation {
		return "", ErrLost
	}
	if kind.needsRunningDeployment() {
		var status store.Status
		err := tx.QueryRow(ctx, `SELECT status FROM deployments WHERE id = $1`, job.DeploymentID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && status != store.StatusRunning) {
			return "", ErrLost
		}
		if err != nil {
			return "", err
		}
	}
	var deploymentID *int64
	if job.DeploymentID != 0 {
		deploymentID = &job.DeploymentID
	}
	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO commands (machine_id, app_id, deployment_id, generation, kind, payload, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, now()))
		RETURNING id::text`,
		job.MachineID, job.AppID, deploymentID, job.Generation, string(kind), data, q.st.Now()).Scan(&id); err != nil {
		return "", err
	}
	if kind == CommandBuild && job.DeploymentID != 0 {
		q.startBuildLog(ctx, tx, job)
	}
	if err := store.Notify(ctx, tx, store.SignalMachine(job.MachineID)); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return id, nil
}

// startBuildLog는 빌드 로그를 명령과 같은 트랜잭션에서 시작한다. 실패해도 빌드는 하도록 세이브포인트로 감싼다.
func (q *Queue) startBuildLog(ctx context.Context, tx pgx.Tx, job Job) {
	err := func() error {
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		defer sp.Rollback(ctx)
		var lockTimeout, statementTimeout string
		if err := sp.QueryRow(ctx, `SELECT current_setting('lock_timeout'), current_setting('statement_timeout'),
			set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`,
			logLockTimeout, logStatementTimeout).Scan(&lockTimeout, &statementTimeout, nil, nil); err != nil {
			return err
		}
		if _, err := q.st.StartBuildLog(ctx, sp, job.DeploymentID, job.BuildGeneration); err != nil {
			return err
		}
		if _, err := sp.Exec(ctx, `SELECT set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`,
			lockTimeout, statementTimeout); err != nil {
			return err
		}
		return sp.Commit(ctx)
	}()
	if err != nil && q.Log != nil {
		q.Log.WarnContext(ctx, "could not start the build log", "deployment_id", job.DeploymentID, "error", err)
	}
}

// StartExternalLog는 외부 빌더가 덧붙일 로그를 시작한다. 이 실행이 그 기록을 맡고 있을 때만 한다.
func (q *Queue) StartExternalLog(ctx context.Context, job Job) error {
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
	var running bool
	if err := tx.QueryRow(ctx, `SELECT coalesce(d.status = 'running' AND d.generation = $2 AND `+store.SQLBuildAttempt+` = $3, false) FROM deployments d WHERE d.id = $1`,
		job.DeploymentID, job.Generation, job.BuildGeneration).Scan(&running); err != nil {
		return err
	}
	if generation != job.Generation || !running {
		return ErrLost
	}
	if _, err := q.st.StartBuildLog(ctx, tx, job.DeploymentID, job.BuildGeneration); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// WaitCommand는 명령이 끝나거나 무효가 될 때까지 기다린다. 에이전트를 잃으면 그때까지의 명령과 ErrAgentLost를 돌려준다.
func (q *Queue) WaitCommand(ctx context.Context, id string) (Command, error) {
	return q.WaitCommandWithin(ctx, id, 0)
}

// ErrNotDelivered는 에이전트가 기한 안에 가져가지 않아 무효로 바꿨다는 뜻이다. 명령은 실행되지 않는다.
var ErrNotDelivered = errors.New("queue: the agent did not take the command in time")

// WaitCommandWithin은 WaitCommand와 같지만, deliverWithin 안에 전달되지 않은 명령을 무효로 바꾸고 ErrNotDelivered를 돌려준다.
// 결과의 알림을 받으면 바로, 없어도 CommandPoll마다 읽는다. DB 조회가 실패해도 다시 조회하고, Lease 넘게 이어질 때만 오류를 돌려준다.
func (q *Queue) WaitCommandWithin(ctx context.Context, id string, deliverWithin time.Duration) (Command, error) {
	finished, unsubscribe := q.st.Subscribe(store.SignalCommand(id))
	defer unsubscribe()
	var (
		failingSince time.Time // 연속으로 실패한 조회 가운데 첫 조회를 시작한 때
		voidUnknown  bool      // 무효로 바꾸는 요청이 실패한 적이 있다. 응답만 잃고 바뀌었을 수 있다
	)
	for {
		started := time.Now()
		callCtx, cancel := context.WithTimeout(ctx, q.leaseCallTimeout)
		cmd, agentLost, late, err := q.readCommand(callCtx, id, deliverWithin)
		var voided bool
		if err == nil && late && !agentLost {
			voided, err = q.voidPending(callCtx, id)
			voidUnknown = voidUnknown || err != nil
		}
		cancel()
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) || ctx.Err() != nil {
				return Command{}, err
			}
			if failingSince.IsZero() {
				failingSince = started
				q.Log.Warn("reading a command failed; retrying", "command", id, "error", err)
			}
			if time.Since(failingSince) > q.Lease {
				return Command{}, err
			}
		} else {
			if !failingSince.IsZero() {
				q.Log.Info("reading a command recovered", "command", id, "after", time.Since(failingSince))
				failingSince = time.Time{}
			}
			switch {
			case voided, voidUnknown && cmd.Status == CommandVoid:
				cmd.Status = CommandVoid
				return cmd, ErrNotDelivered
			case cmd.Status == CommandFinished, cmd.Status == CommandVoid:
				return cmd, nil
			case agentLost:
				return cmd, ErrAgentLost
			}
		}
		select {
		case <-ctx.Done():
			return Command{}, ctx.Err()
		case <-finished:
		case <-time.After(q.CommandPoll):
		}
	}
}

// sqlCommandLost는 넘긴 명령의 결과를 더 기다릴 수 없는지다. $2는 침묵 한도(초), $4는 시험 시각이다.
const sqlCommandLost = `(
	agent_instance_id IS DISTINCT FROM (SELECT m.agent_instance_id FROM machines m WHERE m.id = commands.machine_id)
	OR reported_at < coalesce($4::timestamptz, now()) - make_interval(secs => $2)
	OR outcome IS NOT NULL)`

// readCommand는 명령과 함께 에이전트를 잃었는지(agentLost), 전달 기한이 지났는지(late)를 돌려준다.
func (q *Queue) readCommand(ctx context.Context, id string, deliverWithin time.Duration) (cmd Command, agentLost, late bool, err error) {
	cmd, err = scanCommand(q.pool.QueryRow(ctx, `
		SELECT `+commandColumns+`,
		       status IN ('delivered', 'started') AND `+sqlCommandLost+`
		       OR status = 'pending' AND COALESCE(
		           (SELECT m.agent_seen_at FROM machines m WHERE m.id = commands.machine_id)
		               < coalesce($4::timestamptz, now()) - make_interval(secs => $2), true),
		       status = 'pending' AND $3::float8 > 0 AND created_at < coalesce($4::timestamptz, now()) - make_interval(secs => $3::float8)
		FROM commands WHERE id = $1`, id, q.CommandSilence.Seconds(), deliverWithin.Seconds(), q.st.Now()), &agentLost, &late)
	return cmd, agentLost, late, err
}

// voidPending은 아직 전달되지 않은 명령을 무효로 바꾼다. 바꿨으면 true다.
func (q *Queue) voidPending(ctx context.Context, id string) (bool, error) {
	tag, err := q.pool.Exec(ctx, `
		UPDATE commands SET status = 'void', finished_at = coalesce($2::timestamptz, now()) WHERE id = $1 AND status = 'pending'`, id, q.st.Now())
	return tag.RowsAffected() == 1, err
}

// MaxPollCommands는 폴링 한 번에 넘기는 명령 수의 상한이다.
const MaxPollCommands = 16

type Capacity = protocol.Capacity

// HasFreeCommands는 에이전트에 명령을 받을 자리가 있는지다. 모르면 true다.
func (q *Queue) HasFreeCommands(ctx context.Context, machineID int64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var available bool
	err := q.pool.QueryRow(ctx, `SELECT free_commands IS DISTINCT FROM 0 FROM machines WHERE id = $1`, machineID).Scan(&available)
	return available, err
}

// HeldPoll은 보고를 적은 폴링이다. 기다리다 명령을 가져갈 때(TakeHeld) 쓴다.
type HeldPoll struct {
	machineID  int64
	instanceID string
	capacity   *Capacity
	seenAt     time.Time // 이 폴링이 적은 agent_seen_at
	// RedeliverIn은 수신 확인이 없는 명령을 다시 넘길 때까지 남은 시간이다. 없으면 0이다.
	RedeliverIn time.Duration
}

// SeenAt은 이 폴링을 받은 DB 시각이다.
func (p *HeldPoll) SeenAt() time.Time { return p.seenAt }

// Poll은 기다리지 않는 폴링이다. OpenPoll의 명령만 돌려준다.
func (q *Queue) Poll(ctx context.Context, machineID int64, instanceID string, running []string, capacity *Capacity) ([]Command, error) {
	commands, _, err := q.OpenPoll(ctx, machineID, instanceID, running, capacity)
	return commands, err
}

// OpenPoll은 에이전트의 보고를 적고, 대기 중인 명령을 자리만큼 오래된 순으로 넘긴다. 유실된 명령을 먼저 다시 넘긴다.
// capacity가 nil이면(옛 에이전트) MaxPollCommands개까지 넘긴다. 자리가 0이어도 보고는 적는다.
func (q *Queue) OpenPoll(ctx context.Context, machineID int64, instanceID string, running []string, capacity *Capacity) ([]Command, *HeldPoll, error) {
	p := &HeldPoll{machineID: machineID, instanceID: instanceID, capacity: capacity}
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	// 보고하던 머신이 끊겼다가 돌아오면 최근에 보고한 것으로 보는 때를 돌아온 때부터 센다.
	// 끊겼던 에이전트가 돌아왔거나, 인스턴스가 바뀌었거나, 없던 자리가 생기면 기다리던 일을 할 수 있다.
	var returned, noCommands, noBuilds bool
	err = tx.QueryRow(ctx, `
		UPDATE machines m SET agent_instance_id = $2, agent_seen_at = coalesce($3::timestamptz, now()),
		    reports_until = CASE WHEN coalesce(old.agent_seen_at <= coalesce($3::timestamptz, now()) - make_interval(secs => $4), true)
		                         THEN coalesce($3::timestamptz, now()) + make_interval(secs => old.report_window)
		                         ELSE m.reports_until END
		FROM (SELECT * FROM machines WHERE id = $1 FOR NO KEY UPDATE) old
		WHERE m.id = old.id
		RETURNING m.agent_seen_at,
		          coalesce(old.agent_instance_id <> $2 OR old.agent_seen_at <= m.agent_seen_at - make_interval(secs => $4), true),
		          coalesce(old.free_commands = 0, false), coalesce(old.free_builds = 0, false)`,
		machineID, instanceID, q.st.Now(), q.CommandSilence.Seconds()).Scan(&p.seenAt, &returned, &noCommands, &noBuilds)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, err
	}
	if len(running) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE commands SET acknowledged = true, reported_at = coalesce($4::timestamptz, statement_timestamp())
			WHERE id = ANY($1::uuid[]) AND machine_id = $2 AND agent_instance_id = $3
			  AND status IN ('delivered', 'started')`,
			running, machineID, instanceID, q.st.Now()); err != nil {
			return nil, nil, err
		}
	}
	commands, err := q.deliver(ctx, tx, p)
	if err != nil {
		return nil, nil, err
	}
	if err := q.recordFree(ctx, tx, p, commands, returned, noCommands, noBuilds); err != nil {
		return nil, nil, err
	}
	return commands, p, tx.Commit(ctx)
}

// TakeHeld는 기다리던 폴링에 새로 생긴 명령을 넘긴다. 보고는 다시 적지 않고, 넘겨서 줄어든 자리만 적는다.
// 그 뒤에 같은 머신의 다른 폴링이 왔으면 아무것도 바꾸지 않고 current가 false다.
func (q *Queue) TakeHeld(ctx context.Context, p *HeldPoll) (commands []Command, current bool, err error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	var noCommands, noBuilds bool
	err = tx.QueryRow(ctx, `
		SELECT coalesce(free_commands = 0, false), coalesce(free_builds = 0, false) FROM machines
		WHERE id = $1 AND agent_instance_id = $2 AND agent_seen_at = $3 FOR NO KEY UPDATE`,
		p.machineID, p.instanceID, p.seenAt).Scan(&noCommands, &noBuilds)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if commands, err = q.deliver(ctx, tx, p); err != nil || len(commands) == 0 {
		return nil, true, err
	}
	if err := q.recordFree(ctx, tx, p, commands, false, noCommands, noBuilds); err != nil {
		return nil, false, err
	}
	return commands, true, tx.Commit(ctx)
}

// recordFree는 commands를 넘긴 뒤의 남은 자리를 적는다. 자리를 알리지 않는 옛 에이전트면 NULL이다.
// 에이전트가 돌아왔거나(returned) 없던 자리가 생겼으면 할 일을 알린다.
func (q *Queue) recordFree(ctx context.Context, tx pgx.Tx, p *HeldPoll, commands []Command, returned, noCommands, noBuilds bool) error {
	var free, freeBuilds *int
	if p.capacity != nil {
		// integer 열의 범위를 넘기지 않는다.
		n := min(max(max(p.capacity.Commands, 0)-len(commands), 0), math.MaxInt32)
		b := min(max(max(p.capacity.Builds, 0)-countBuilds(commands), 0), math.MaxInt32)
		free = &n
		freeBuilds = &b
	}
	// StartNext가 예약했지만 아직 빌드 명령을 넘기지 않은 배포도 빼야 자리보다 많은 빌드가 시작되지 않는다.
	var commandsLeft, buildsLeft bool
	err := tx.QueryRow(ctx, `
		UPDATE machines SET free_commands = $2,
		    free_builds = CASE WHEN $3::integer IS NULL THEN NULL ELSE GREATEST($3::integer - (
		        SELECT count(*) FROM deployments d JOIN apps a ON a.id = d.app_id
		        WHERE a.machine_id = $1 AND d.status = 'running'
		          AND d.agent_build AND d.retry_at IS NULL AND `+store.SQLNeedsBuild+`
		          AND NOT EXISTS (SELECT 1 FROM commands c
		                          WHERE c.deployment_id = d.id AND c.kind = 'build' AND c.status <> 'pending'
		                            AND c.generation = `+store.SQLBuildAttempt+`)
		    ), 0) END
		WHERE id = $1
		RETURNING free_commands IS DISTINCT FROM 0, free_builds IS DISTINCT FROM 0`, p.machineID, free, freeBuilds).Scan(&commandsLeft, &buildsLeft)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil && (returned || noCommands && commandsLeft || noBuilds && buildsLeft) {
		err = store.Notify(ctx, tx, store.SignalWork)
	}
	return err
}

// deliver는 p의 자리만큼 유실된 명령과 대기 중인 명령을 넘기고 p.RedeliverIn을 적는다. 머신을 잠근 뒤 부른다.
func (q *Queue) deliver(ctx context.Context, tx pgx.Tx, p *HeldPoll) ([]Command, error) {
	limit, builds := MaxPollCommands, MaxPollCommands
	if p.capacity != nil {
		limit = min(max(p.capacity.Commands, 0), MaxPollCommands)
		builds = min(max(p.capacity.Builds, 0), limit)
	}
	p.RedeliverIn = 0
	if limit == 0 {
		return []Command{}, nil
	}
	var err error
	if p.RedeliverIn, err = q.nextRedelivery(ctx, tx, p.machineID, p.instanceID, builds > 0); err != nil {
		return nil, err
	}
	commands, err := q.lostCommands(ctx, tx, p.machineID, p.instanceID, limit, builds)
	if err != nil {
		return nil, err
	}
	limit -= len(commands)
	builds = min(builds-countBuilds(commands), limit)
	// 빌드와 나머지를 따로 뽑아, 빌드가 쌓여 있어도 다른 명령이 넘어가게 한다.
	rows, err := tx.Query(ctx, `
		WITH builds AS (
			SELECT id, created_at FROM commands
			WHERE machine_id = $1 AND status = 'pending' AND kind = 'build'
			ORDER BY created_at, id
			LIMIT $4
			FOR UPDATE SKIP LOCKED
		), others AS (
			SELECT id, created_at FROM commands
			WHERE machine_id = $1 AND status = 'pending' AND kind <> 'build'
			ORDER BY created_at, id
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		), picked AS (
			SELECT id FROM (SELECT * FROM builds UNION ALL SELECT * FROM others) c
			ORDER BY created_at, id
			LIMIT $3
		), delivered AS (
			UPDATE commands SET status = 'delivered', agent_instance_id = $2,
			    delivered_at = coalesce($5::timestamptz, now()), reported_at = coalesce($5::timestamptz, now()),
			    acknowledged = false, ack_deadline = coalesce($5::timestamptz, statement_timestamp()) + make_interval(secs => $6)
			WHERE id IN (SELECT id FROM picked)
			RETURNING *
		)
		SELECT `+commandColumns+` FROM delivered ORDER BY delivered.created_at, delivered.id`,
		p.machineID, p.instanceID, limit, builds, q.st.Now(), q.ackLease().Seconds())
	if err != nil {
		return nil, err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Command, error) { return scanCommand(row) })
	return append(commands, pending...), err
}

func countBuilds(commands []Command) int {
	n := 0
	for _, cmd := range commands {
		if cmd.Kind == CommandBuild {
			n++
		}
	}
	return n
}

// Grant는 에이전트가 명령을 시작해도 되는지 정한다. 명령을 가져간 인스턴스이고 보낸 서버가 차례를 쥐고 있을 때만 허락한다.
// 허락하지 않으면 무효로 바꾸고, 같은 인스턴스가 GrantTimeout 안에 다시 물으면 같은 답을 준다.
func (q *Queue) Grant(ctx context.Context, machineID int64, commandID, instanceID, handle string, info json.RawMessage) (bool, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var appID int64
	err = tx.QueryRow(ctx, `SELECT app_id FROM commands WHERE id = $1 AND machine_id = $2`, commandID, machineID).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := lockApp(ctx, tx, appID); err != nil {
		return false, err
	}
	var (
		kind       CommandKind
		status     string
		generation int64
		agent      *string
		grantedAt  *time.Time
	)
	if err := tx.QueryRow(ctx, `
		SELECT kind, status, generation, agent_instance_id, granted_at
		FROM commands WHERE id = $1 FOR UPDATE`,
		commandID).Scan(&kind, &status, &generation, &agent, &grantedAt); err != nil {
		return false, err
	}
	// 세대만 보면 차례를 놓았거나 임대가 만료된 뒤의 명령도 허락된다.
	// 만료는 잠금을 모두 얻은 뒤 새 문장의 시각으로 본다.
	var current bool
	var grantTime time.Time
	if err := tx.QueryRow(ctx, `
		SELECT generation = $2 AND turn_holder IS NOT NULL AND turn_expires_at >= coalesce($3::timestamptz, statement_timestamp()),
		       coalesce($3::timestamptz, statement_timestamp())
		FROM apps WHERE id = $1`, appID, generation, q.st.Now()).Scan(&current, &grantTime); err != nil {
		return false, err
	}
	sameAgent := agent != nil && *agent == instanceID

	// 간격은 실제로 허락한 때부터 잰다. 대기 중인 배포가 있으면 배포가 먼저다.
	restartDue := true
	if status == CommandDelivered && sameAgent && current && kind == CommandRestart {
		var err error
		if restartDue, err = q.markRestart(ctx, tx, appID, grantTime); err != nil {
			return false, err
		}
	}
	switch {
	case status == CommandDelivered && sameAgent && current && restartDue:
		if _, err := tx.Exec(ctx, `
			UPDATE commands SET status = 'started', granted_at = $4, handle = NULLIF($2, ''), grant_info = $3
			WHERE id = $1`, commandID, handle, info, grantTime); err != nil {
			return false, err
		}
		return true, tx.Commit(ctx)
	case status == CommandStarted && sameAgent && current && grantedAt != nil && grantedAt.After(grantTime.Add(-GrantTimeout)):
		return true, nil
	case status == CommandPending || status == CommandDelivered:
		if _, err := tx.Exec(ctx, `UPDATE commands SET status = 'void', finished_at = coalesce($2::timestamptz, now()) WHERE id = $1`, commandID, q.st.Now()); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	default:
		return false, nil
	}
}

// markRestart는 지금 restart를 허락해도 되면 그 시각을 적고 true를 돌려준다. 앱 행을 잠근 뒤 부른다.
func (q *Queue) markRestart(ctx context.Context, tx pgx.Tx, appID int64, grantTime time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE apps a SET container_restart_at = $2
		WHERE a.id = $1 AND `+sqlRestartAllowed+`
		  AND (a.container_restart_at IS NULL OR a.container_restart_at <= $2::timestamptz - make_interval(secs => $3))`,
		appID, grantTime, q.RestartRetry.Seconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// FinishCommand는 에이전트의 결과를 한 번만 적는다. 무효인 명령이거나 다른 인스턴스가 가져간 명령이면 false다.
func (q *Queue) FinishCommand(ctx context.Context, machineID int64, commandID, instanceID, outcome, reason string, result json.RawMessage) (bool, error) {
	reason = stripNUL(reason)
	if outcome == OutcomeUnknown {
		// 프록시 호출이나 재시작이 계속될 수 있으므로 끝난 것으로 적지 않는다.
		tag, err := q.pool.Exec(ctx, `
			WITH unknown AS (
				UPDATE commands SET outcome = 'unknown', reason = NULLIF($4, '')
				WHERE id = $1 AND machine_id = $2 AND agent_instance_id = $3
				  AND status = 'started' AND (kind IN ('switch', 'register', 'restart') OR (kind='retire' AND handle IS NOT NULL))
				RETURNING id
			) SELECT `+store.NotifySQL(`'command:' || id`)+` FROM unknown`,
			commandID, machineID, instanceID, reason)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() == 1 {
			return true, nil
		}
	}
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// Grant와 같이 앱, 명령 순서로 잠근다.
	var dep *int64
	var attempt int64
	err = tx.QueryRow(ctx, `
 WITH locked AS MATERIALIZED (
    SELECT a.id FROM commands c JOIN apps a ON a.id=c.app_id
    WHERE c.id=$1 AND c.kind='build' AND c.machine_id=$2 AND c.agent_instance_id=$3
    FOR NO KEY UPDATE OF a
 )
 UPDATE commands SET status='finished',outcome=$4,reason=NULLIF($5,''),result=$6,finished_at=coalesce($7::timestamptz,now())
 WHERE id=$1 AND machine_id=$2 AND agent_instance_id=$3 AND status IN ('delivered','started')
   AND (kind<>'build' OR app_id IN (SELECT id FROM locked))
 RETURNING CASE WHEN kind='build' AND granted_at IS NOT NULL THEN deployment_id END, generation`,
		commandID, machineID, instanceID, outcome, reason, result, q.st.Now()).Scan(&dep, &attempt)
	if err == nil {
		if dep != nil {
			var built protocol.BuildResult
			if json.Unmarshal(result, &built) != nil || (outcome == OutcomeFailed && built.Code.WaivesBuild()) {
				built.Timing = nil
			}
			if err := q.completeBuild(ctx, tx, *dep, attempt, built.Timing); err != nil {
				return false, err
			}
		}
		if err := store.Notify(ctx, tx, store.SignalCommand(commandID)); err != nil {
			return false, err
		}
		return true, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	var already bool
	err = tx.QueryRow(ctx, `
		SELECT status = 'finished' AND agent_instance_id = $3
		FROM commands WHERE id = $1 AND machine_id = $2`, commandID, machineID, instanceID).Scan(&already)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return already, err
}
