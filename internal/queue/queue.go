// Package queue는 배포 기록을 작업 큐로 쓴다: 앱마다 한 번에 하나씩 가져가 실행하고,
// 에이전트에게 시킬 명령을 쌓고, 세대 번호로 늦은 명령과 늦은 결과를 막는다.
//
// 규칙을 지키는 방법은 셋이다.
//   - 한 앱의 상태를 바꾸는 트랜잭션은 먼저 그 앱 행을 잠근다(FOR NO KEY UPDATE).
//   - 상태 변경은 현재 상태와 세대를 조건으로 한 UPDATE로 하고 바뀐 행 수를 확인한다.
//   - 시각은 DB의 now()만 쓴다.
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
	"github.com/sena-1212/liftoff/internal/store"
)

// GrantTimeout은 실행 시작을 허락한 뒤 에이전트가 실행을 시작할 수 있는 시간이다.
// 에이전트는 이보다 짧은 시간 안에 시작하지 못하면 실행하지 않는다.
const GrantTimeout = deploy.GrantTimeout

// RestartSettleMargin은 결과가 오지 않은 restart를 서버가 확정하기 전에 허락 기한(GrantTimeout) 뒤로 더 기다리는 시간이다.
// 에이전트는 허락을 요청하고 몇 초 안에만 Docker 시작을 요청하지만, 연결이 끊긴 뒤에도 Docker가 시작을 마칠 수 있고
// 머신의 시계가 다를 수 있다. 이 시간이 지나면 늦은 시작은 없다고 본다.
const RestartSettleMargin = 2 * time.Minute

// restartSettleAfter는 허락한 때부터 결과가 오지 않은 restart를 확정할 수 있을 때까지의 시간이다.
const restartSettleAfter = GrantTimeout + RestartSettleMargin

const (
	// DefaultLease는 작업 차례의 임대 시간이다. 차례를 잡은 서버가 이 시간 안에 갱신하지 않으면 다른 서버가 넘겨받는다.
	DefaultLease = 15 * time.Second
	// AgentTimeout 동안 에이전트가 명령을 가져가지 않으면 연결되지 않은 것으로 본다.
	AgentTimeout = 5 * time.Second
	// DefaultCommandSilence 동안 에이전트가 가져간 명령을 실행 중이라고 알리지 않으면 그 명령의 결과를 알 수 없다고 본다.
	DefaultCommandSilence = 20 * time.Second
	// DefaultRestartRetry는 멈춘 컨테이너를 다시 시작하는 명령의 실행 사이에 두는 최소 간격이다. Docker 재시작 정책의
	// 최대 대기(1분)와 같게 둔다.
	DefaultRestartRetry = time.Minute

	// callTimeout은 Runner가 부르는 메서드 하나의 DB 작업 전체에 거는 제한 시간이다(임대 갱신과 명령 결과 조회는
	// leaseCallTimeout). 서버의 statement_timeout은 DB에 닿지 않는 연결에는 듣지 않으므로, 응답 없이 멈춘 연결이 주 루프나
	// 앱의 작업 차례를 붙잡지 않게 클라이언트에서도 끊는다. 끊은 호출이 DB에는 반영됐을 수 있다.
	callTimeout = 10 * time.Second
	// leaseCallTimeout은 임대 갱신과 명령 결과 조회의 제한 시간이다. 한 번 멈춰도 임대 안에서 다시 해 볼 수 있게 더 짧다.
	leaseCallTimeout = 5 * time.Second
)

// ErrLost는 이 실행이 더는 그 기록을 맡고 있지 않을 때 돌려준다(세대가 바뀌었거나 상태가 달라졌다).
var ErrLost = errors.New("queue: deployment is no longer owned by this run")

// ErrAgentLost는 명령을 가져간 에이전트가 재시작했거나 그 명령을 실행 중이라고 알리지 않을 때 돌려준다.
// 명령이 실행됐는지는 알 수 없다.
var ErrAgentLost = errors.New("queue: the agent that took the command restarted or stopped reporting it")

// Queue는 배포 기록과 명령을 다룬다. 여러 서버가 같은 DB로 함께 써도 된다.
type Queue struct {
	pool  *pgxpool.Pool
	owner string
	// Lease는 작업 차례의 임대 시간이다.
	Lease time.Duration
	// CommandSilence는 에이전트가 가져간 명령을 실행 중이라고 알리지 않아도 기다리는 시간이다.
	CommandSilence time.Duration
	// PruneInterval은 새로 끝난 기록이 없어도 앱의 이미지를 다시 정리하는 주기다.
	PruneInterval time.Duration
	// RestartRetry는 앱마다 restart 명령의 실행을 허락하는 최소 간격이다(마지막으로 허락한 때부터). 허락(Grant)과
	// 명령을 만들기 전의 확인(RestartDue)이 함께 쓴다.
	RestartRetry time.Duration
	// ExternalBuilds는 이 서버가 시작하는 배포를 에이전트가 아닌 외부에서 빌드하는지다. 참이면 머신의 빌드 자리를
	// 보지도 예약하지도 않는다. Runner가 시작할 때 정한다.
	ExternalBuilds bool
	// Log는 명령 결과 조회의 DB 장애와 복구를 남긴다.
	Log *slog.Logger

	// 시험이 줄인다.
	callTimeout      time.Duration
	leaseCallTimeout time.Duration
}

// New는 Queue를 만든다. owner는 이 서버 프로세스를 구별하는 값이며, 앱의 작업 차례를 잡을 때 적는다.
func New(pool *pgxpool.Pool, owner string) *Queue {
	return &Queue{pool: pool, owner: owner, Lease: DefaultLease, CommandSilence: DefaultCommandSilence,
		PruneInterval: DefaultPruneInterval, RestartRetry: DefaultRestartRetry, Log: slog.Default(),
		callTimeout: callTimeout, leaseCallTimeout: leaseCallTimeout}
}

// Job은 가져간 배포 기록 한 건이다.
type Job struct {
	DeploymentID int64
	AppID        int64
	MachineID    int64
	Generation   int64
	Kind         store.Kind
	AppName      string
	RepoURL      string
	Branch       string
	CommitSHA    string
	HealthPath   string
	Port         int
	// DeployTimeout과 StopTimeout은 앱에 정한 헬스체크 대기와 종료 대기다. 0이면 정하지 않았다(에이전트의 설정을 쓴다).
	// 배포를 시작할 때 그 기록에 고정한 값이라 그 뒤에 앱 설정을 바꿔도 이 작업에는 영향이 없다.
	DeployTimeout time.Duration
	StopTimeout   time.Duration
	// PreviousStopTimeout은 PreviousContainers를 만든 배포가 시작할 때 고정한 종료 대기다. 컨테이너는 그것을 만든 배포의 값으로 멈춘다.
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

// containersOf는 기록 하나의 컨테이너 이름이다. 컨테이너 이름은 여기서만 정한다.
// 둘 이상을 돌려주려면 일부만 교체된 배포를 되돌리고 확정하는 처리부터 있어야 한다(plan/app-instances.md).
func containersOf(appName string, deploymentID int64) []string {
	return []string{deploy.ContainerName(appName, deploymentID)}
}

// containerColumn은 컨테이너 목록을 deployments.container에 적을 값으로 바꾼다. 이 열에는 이름 하나만 적는다. 없으면 빈 값이다.
func containerColumn(containers []string) string {
	if len(containers) == 0 {
		return ""
	}
	return containers[0]
}

// containersIn은 deployments.container에서 읽은 값을 컨테이너 목록으로 바꾼다.
func containersIn(column *string) []string {
	if column == nil || *column == "" {
		return nil
	}
	return []string{*column}
}

// ClaimNext는 작업 차례가 비어 있고 확인 중인 작업이 없는 앱에서 가장 오래 기다린 기록을 가져가 진행 중으로 바꾸고,
// 그 앱의 작업 차례를 잡는다. 차례는 Release를 부를 때까지 잡고 있으며, 그동안 Renew로 임대를 갱신해야 한다.
// 앱이 배치된 머신의 에이전트가 연결되어 있지 않으면 그 앱의 기록은 가져가지 않는다.
// 가져갈 것이 없으면 nil을 돌려준다. 다른 서버가 잠근 앱은 기다리지 않고 건너뛴다.
//
// ClaimTurn과 StartNext를 한 트랜잭션으로 묶은 것이다. 실행 전에 프록시를 점검하는 서버는 그 둘을 따로 쓴다.
func (q *Queue) ClaimNext(ctx context.Context) (*Job, error) {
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
		  AND `+sqlHasQueued+`
		  AND NOT `+sqlHasActive+`
		  AND NOT `+sqlHasOpenCall+`
		  AND NOT `+sqlHasOpenRestart+`
		ORDER BY (SELECT min(d.id) FROM deployments d WHERE d.app_id = a.id AND d.status = 'queued')
		LIMIT 1
		FOR NO KEY UPDATE OF a SKIP LOCKED`, AgentTimeout.Seconds()).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// 앱 행을 잠근 뒤 새 문장으로 다시 확인한다. 위의 조건은 잠금을 얻기 전의 모습일 수 있다.
	var busy bool
	if err := tx.QueryRow(ctx, `
		SELECT a.turn_holder IS NOT NULL OR `+sqlHasActive+` OR `+sqlHasOpenCall+` OR `+sqlHasOpenRestart+`
		FROM apps a WHERE a.id = $1`,
		appID).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, nil
	}
	turn, err := q.takeTurn(ctx, tx, appID)
	if err != nil {
		return nil, err
	}
	job, err := q.startNext(ctx, tx, turn, 0, "")
	if err != nil || job == nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return job, nil
}

// Release는 job이 잡은 작업 차례를 놓는다. 결과를 기록하고 컨테이너 정리까지 끝난 뒤에 부른다.
// 세대가 바뀌었으면(다른 쪽이 넘겨받았으면) 아무것도 하지 않는다.
func (q *Queue) Release(ctx context.Context, job Job) error {
	_, err := q.pool.Exec(ctx, `
		UPDATE apps SET turn_holder = NULL, turn_expires_at = NULL, retry_after = NULL
		WHERE id = $1 AND generation = $2 AND turn_holder = $3`,
		job.AppID, job.Generation, q.owner)
	return err
}

// Renew는 job이 잡은 작업 차례의 임대를 늘린다. 이미 만료됐거나 다른 쪽이 넘겨받았으면 ErrLost를 돌려준다.
// 만료된 임대는 아직 아무도 넘겨받지 않았더라도 갱신하지 않는다.
func (q *Queue) Renew(ctx context.Context, job Job) error {
	ctx, cancel := context.WithTimeout(ctx, q.leaseCallTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// 앱 행을 잠근 뒤의 시각으로 만료를 본다. now()는 트랜잭션을 시작한 때라, 잠금을 기다리는 동안 만료된 임대를 갱신할 수 있다.
	if _, err := lockApp(ctx, tx, job.AppID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE apps SET turn_expires_at = clock_timestamp() + make_interval(secs => $4)
		WHERE id = $1 AND generation = $2 AND turn_holder = $3 AND turn_expires_at >= clock_timestamp()`,
		job.AppID, job.Generation, q.owner, q.Lease.Seconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return tx.Commit(ctx)
}

// TakeOverExpired는 임대가 만료된 작업 차례 하나를 넘겨받는다. 세대를 올려 이전 서버의 명령과 기록을 막고,
// 진행 중이던 기록은 다시 실행하지 않고 확인 중으로 바꾼다. 넘겨받은 것이 있으면 true를 돌려준다.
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
		SELECT id FROM apps
		WHERE turn_holder IS NOT NULL AND turn_expires_at < now()
		ORDER BY turn_expires_at
		LIMIT 1
		FOR NO KEY UPDATE SKIP LOCKED`).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// 잠금을 얻은 뒤 만료를 다시 확인한다. 그 사이에 갱신됐거나 놓였을 수 있다.
	var expired bool
	if err := tx.QueryRow(ctx, `
		SELECT turn_holder IS NOT NULL AND turn_expires_at < now() FROM apps WHERE id = $1`,
		appID).Scan(&expired); err != nil {
		return false, err
	}
	if !expired {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments
		SET status = 'verifying', waiting_reason = 'the server that ran this deployment stopped responding'
		WHERE app_id = $1 AND status = 'running'`, appID); err != nil {
		return false, err
	}
	if err := bumpGeneration(ctx, tx, appID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// UpdateWaitingReasons는 대기 중인 기록에 에이전트가 연결되지 않아 기다린다는 사유를 적거나 지운다.
func (q *Queue) UpdateWaitingReasons(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, `
		UPDATE deployments d
		SET waiting_reason = COALESCE(w.agent_reason, w.wait_reason)
		FROM (
			SELECT d2.id,
			       CASE WHEN m.agent_seen_at > now() - make_interval(secs => $1) THEN NULL
			            ELSE 'the agent of machine ' || m.name || ' is not connected' END AS agent_reason,
			       CASE WHEN `+sqlHasOpenRestart+` THEN 'waiting for the container restart result'
			            ELSE a.wait_reason END AS wait_reason
			FROM deployments d2
			JOIN apps a ON a.id = d2.app_id
			JOIN machines m ON m.id = a.machine_id
			WHERE d2.status = 'queued'
		) w
		WHERE d.id = w.id AND d.status = 'queued'
		  AND d.waiting_reason IS DISTINCT FROM COALESCE(w.agent_reason, w.wait_reason)`,
		AgentTimeout.Seconds())
	return err
}

// lockApp은 앱 행을 잠그고 현재 세대를 돌려준다.
func lockApp(ctx context.Context, tx pgx.Tx, appID int64) (generation int64, err error) {
	err = tx.QueryRow(ctx, `SELECT generation FROM apps WHERE id = $1 FOR NO KEY UPDATE`, appID).Scan(&generation)
	return generation, err
}

// StageCompleted는 끝낸 단계와 그때까지 정해진 이미지·컨테이너·커밋을 기록한다.
func (q *Queue) StageCompleted(ctx context.Context, job Job, stage deploy.Stage, res deploy.Result) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tag, err := q.pool.Exec(ctx, `
		UPDATE deployments
		SET completed_stage = $3,
		    image = COALESCE(NULLIF($4, ''), image),
		    container = COALESCE(NULLIF($5, ''), container),
		    commit_sha = COALESCE(NULLIF(commit_sha, ''), $6)
		WHERE id = $1 AND status = 'running' AND generation = $2`,
		job.DeploymentID, job.Generation, string(stage), res.Image, containerColumn(res.Containers), res.CommitSHA)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	return nil
}

// Finish는 흐름의 결과(성공, 실패, 취소)를 기록한다. 성공이면 같은 트랜잭션에서 그 기록을 서비스 중으로 표시한다.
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
		SET status = $3, finished_at = now(), failure_stage = $4, failure_reason = $5,
		    image = COALESCE(NULLIF($6, ''), image),
		    container = COALESCE(NULLIF($7, ''), container),
		    completed_stage = CASE WHEN $3 = 'succeeded' THEN 'switch' ELSE completed_stage END,
		    keep_container = $8,
		    commit_sha = COALESCE(NULLIF(commit_sha, ''), $9)
		WHERE id = $1 AND status = 'running' AND generation = $2`,
		job.DeploymentID, job.Generation, string(status), stage, reason, res.Image, containerColumn(res.Containers), res.KeepContainer, res.CommitSHA)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	if res.Outcome == deploy.Succeeded {
		// 방금 전환했으므로 프록시의 대상은 이 기록의 컨테이너다.
		if _, err := tx.Exec(ctx, `UPDATE apps SET serving_deployment_id = $2, proxy_mismatch = false WHERE id = $1`,
			job.AppID, job.DeploymentID); err != nil {
			return err
		}
		if err := unretireServingImage(ctx, tx, job.AppID, job.DeploymentID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// stripNUL은 실패 이유에서 NUL을 지운다. 빌드 출력에는 NUL이 섞일 수 있는데 PostgreSQL text는 NUL을 거절한다.
func stripNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// 다시 서비스한 이미지는 디스크에 있으므로 롤백 대상으로 삼을 수 있다.
func unretireServingImage(ctx context.Context, tx pgx.Tx, appID, deploymentID int64) error {
	_, err := tx.Exec(ctx, `
		DELETE FROM retired_images r USING deployments d
		WHERE r.app_id = $1 AND d.id = $2 AND d.app_id = r.app_id AND d.image = r.image`, appID, deploymentID)
	return err
}

// MarkVerifying은 결과를 알 수 없게 된 기록을 확인 중으로 바꾼다. 세대를 올려, 그때까지 만든 명령 가운데
// 아직 실행 시작을 허락받지 않은 것을 무효로 한다. 확인 중인 동안 그 앱의 다음 작업은 시작되지 않는다.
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
		UPDATE deployments SET status = 'verifying', waiting_reason = $3
		WHERE id = $1 AND status = 'running' AND generation = $2`,
		job.DeploymentID, job.Generation, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLost
	}
	if err := bumpGeneration(ctx, tx, job.AppID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// bumpGeneration은 앱의 세대를 올리고 작업 차례를 비우며, 이전 세대의 실행 시작 전 명령을 무효로 한다.
// 앱 행을 잠근 뒤에 부른다.
func bumpGeneration(ctx context.Context, tx pgx.Tx, appID int64) error {
	if _, err := tx.Exec(ctx, `
		UPDATE apps SET generation = generation + 1, turn_holder = NULL, turn_expires_at = NULL WHERE id = $1`, appID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE commands SET status = 'void', finished_at = now()
		WHERE app_id = $1 AND status IN ('pending', 'delivered')
		  AND generation < (SELECT generation FROM apps WHERE id = $1)`, appID)
	return err
}

// CommandKind는 에이전트에게 시키는 일의 종류다.
type CommandKind string

const (
	CommandBuild    CommandKind = "build"
	CommandStart    CommandKind = "start"
	CommandSwitch   CommandKind = "switch"
	CommandRemove   CommandKind = "remove"
	CommandObserve  CommandKind = "observe"  // 전환 호출과 프록시 대상의 조회
	CommandRegister CommandKind = "register" // 프록시가 잃은 대상의 재등록
	CommandSweep    CommandKind = "sweep"    // 남은 컨테이너 정리
	CommandAbort    CommandKind = "abort"    // 끝났는지 모르는 전환의 새 컨테이너를 멈춰 결과를 확정
	CommandPrune    CommandKind = "prune"    // 앱의 쓰지 않는 이미지 정리
	CommandRestart  CommandKind = "restart"  // 멈춘 채 남은 서비스 중인 컨테이너를 다시 시작
)

// NeedsGrant는 실행 직전에 서버의 허락을 받아야 하는 명령인지다. 무언가를 바꾸는 명령과, 무효가 된 채 빌드 자리를 잡지 않도록 빌드가 그렇다.
func (k CommandKind) NeedsGrant() bool {
	switch k {
	case CommandBuild, CommandStart, CommandSwitch, CommandRemove, CommandRegister, CommandSweep, CommandAbort, CommandPrune,
		CommandRestart:
		return true
	}
	return false
}

// needsRunningDeployment는 진행 중인 배포 기록이 있어야 만들 수 있는 명령인지다.
func (k CommandKind) needsRunningDeployment() bool {
	return k == CommandBuild || k == CommandStart || k == CommandSwitch
}

// 명령의 상태.
const (
	CommandPending   = "pending"   // 에이전트가 가져가기를 기다린다
	CommandDelivered = "delivered" // 에이전트가 가져갔다
	CommandStarted   = "started"   // 실행 시작을 허락했다
	CommandFinished  = "finished"  // 결과를 받았다
	CommandVoid      = "void"      // 무효. 실행되지 않는다
)

// 명령의 결과.
const (
	OutcomeOK      = "ok"
	OutcomeFailed  = "failed"  // 확실히 실패했고 효력이 남지 않았다
	OutcomeUnknown = "unknown" // 실행됐는지 알 수 없다
)

// Command는 명령 한 건이다.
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

// scanCommand는 commandColumns를 읽는다. extra는 그 뒤에 더 고른 열이다.
func scanCommand(row pgx.Row, extra ...any) (Command, error) {
	var c Command
	dest := append([]any{&c.ID, &c.Kind, &c.Payload, &c.Status, &c.Handle, &c.GrantInfo, &c.GrantedAt,
		&c.Outcome, &c.Reason, &c.Result, &c.FinishedAt, &c.CreatedAt}, extra...)
	err := row.Scan(dest...)
	return c, err
}

// CreateCommand는 job의 머신에 보낼 명령을 만든다. 세대가 바뀌었으면 명령을 만들지 않고 ErrLost를 돌려준다.
// 빌드·컨테이너 실행·전환 명령은 기록이 진행 중일 때만 만든다. 그 밖의 명령(삭제, 조회, 재등록, 정리)은
// 결과를 기록한 뒤의 정리나 기록 없는 점검에도 쓰므로 세대만 확인한다(세대가 같으면 이 실행이 아직 작업 차례를 잡고 있다).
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
		INSERT INTO commands (machine_id, app_id, deployment_id, generation, kind, payload)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id::text`,
		job.MachineID, job.AppID, deploymentID, job.Generation, string(kind), data).Scan(&id); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return id, nil
}

// WaitCommand는 명령이 끝나거나(finished) 무효가 될 때까지 기다렸다가 그 명령을 돌려준다.
// 명령을 가져간 에이전트가 재시작했거나(그 머신에서 다른 인스턴스가 명령을 가져감) CommandSilence 동안
// 그 명령을 실행 중이라고 알리지 않으면 그때까지의 명령과 함께 ErrAgentLost를 돌려준다.
// 아직 가져가지 않은 명령도 그 머신의 에이전트가 CommandSilence 동안 명령을 가져가지 않았으면 같다(연결이 끊긴 것이다).
func (q *Queue) WaitCommand(ctx context.Context, id string) (Command, error) {
	return q.WaitCommandWithin(ctx, id, 0)
}

// ErrNotDelivered는 에이전트가 기한 안에 명령을 가져가지 않아 그 명령을 무효로 바꿨을 때 돌려준다. 명령은 실행되지 않는다.
var ErrNotDelivered = errors.New("queue: the agent did not take the command in time")

// WaitCommandWithin은 WaitCommand와 같지만, deliverWithin이 0보다 크면 명령을 만든 뒤 그 시간 안에 에이전트가
// 가져가지 않은 명령을 무효로 바꾸고 ErrNotDelivered를 돌려준다. 에이전트가 연결돼 있어도 자리가 없어 가져가지 않는
// 동안, 그 명령을 기다리는 차례가 서버의 자리를 오래 쥐지 않게 한다. 이미 가져간 명령에는 이 기한을 쓰지 않는다.
//
// DB 조회가 실패하면 다음 주기에 다시 조회한다. 에이전트는 DB와 상관없이 일하고 있으므로 연결이 잠깐 끊겼다고
// 배포를 포기하지 않는다. 실패가 Lease 넘게 이어지면 그 오류를 돌려준다. DB에 닿지 못하면 임대를 잃은 것도 알 수 없다.
func (q *Queue) WaitCommandWithin(ctx context.Context, id string, deliverWithin time.Duration) (Command, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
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
			// 조회가 잦으므로 첫 실패와 복구만 남긴다.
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
		case <-ticker.C:
		}
	}
}

// readCommand는 명령과 함께, 가져간 에이전트를 잃었는지(agentLost)와 전달 기한이 지났는지(late)를 읽는다.
func (q *Queue) readCommand(ctx context.Context, id string, deliverWithin time.Duration) (cmd Command, agentLost, late bool, err error) {
	cmd, err = scanCommand(q.pool.QueryRow(ctx, `
		SELECT `+commandColumns+`,
		       status IN ('delivered', 'started') AND (
		           agent_instance_id IS DISTINCT FROM
		               (SELECT m.agent_instance_id FROM machines m WHERE m.id = commands.machine_id)
		           OR reported_at < now() - make_interval(secs => $2)
		           OR outcome IS NOT NULL)
		       OR status = 'pending' AND COALESCE(
		           (SELECT m.agent_seen_at FROM machines m WHERE m.id = commands.machine_id)
		               < now() - make_interval(secs => $2), true),
		       status = 'pending' AND $3::float8 > 0 AND created_at < now() - make_interval(secs => $3::float8)
		FROM commands WHERE id = $1`, id, q.CommandSilence.Seconds(), deliverWithin.Seconds()), &agentLost, &late)
	return cmd, agentLost, late, err
}

// voidPending은 에이전트가 아직 가져가지 않은 명령을 무효로 바꾼다. 바꿨으면 true다.
// 폴링이 같은 행을 잠가 전달하는 중이면 그 뒤에 상태를 다시 보므로, 전달된 명령은 무효로 바뀌지 않는다.
func (q *Queue) voidPending(ctx context.Context, id string) (bool, error) {
	tag, err := q.pool.Exec(ctx, `
		UPDATE commands SET status = 'void', finished_at = now() WHERE id = $1 AND status = 'pending'`, id)
	return tag.RowsAffected() == 1, err
}

// MaxPollCommands는 폴링 한 번에 넘기는 명령 수의 상한이다. 남은 자리를 알리지 않는 에이전트에도 이만큼 넘긴다.
const MaxPollCommands = 16

// Capacity는 에이전트가 지금 더 받을 수 있는 명령 수(Commands)와 그 가운데 빌드 수(Builds)다.
type Capacity struct {
	Commands int
	Builds   int
}

// HasFreeCommands는 마지막 폴링에서 전체 자리가 0이라고 알렸는지 본다. 모르는 경우에는 명령을 보낼 수 있다.
func (q *Queue) HasFreeCommands(ctx context.Context, machineID int64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var available bool
	err := q.pool.QueryRow(ctx, `SELECT free_commands IS DISTINCT FROM 0 FROM machines WHERE id = $1`, machineID).Scan(&available)
	return available, err
}

// Poll은 에이전트가 부른다. 에이전트의 인스턴스 ID와 실행 중이라고 알린 명령을 먼저 기록하고,
// 그 머신의 대기 중인 명령을 오래된 순으로 가져가 전달됨으로 바꾼다. capacity가 nil이면(남은 자리를 알리지 않는
// 옛 에이전트) MaxPollCommands개까지 넘긴다. 있으면 전체는 Commands까지, 빌드는 Builds까지만 넘기며,
// 빌드 자리가 없어도 빌드가 아닌 명령은 넘긴다. 자리가 0이어도 보고는 기록한다.
// 앞선 폴링의 응답이 유실돼 에이전트가 모르는 명령은 같은 자리 안에서 먼저 다시 넘긴다.
// 알린 자리에서 넘긴 수를 빼 machines의 전체·빌드 자리에 적어, 받을 수 없는 일이 서버의 자리를 잡지 않게 한다.
func (q *Queue) Poll(ctx context.Context, machineID int64, instanceID string, running []string, capacity *Capacity) ([]Command, error) {
	limit, builds := MaxPollCommands, MaxPollCommands
	if capacity != nil {
		limit = min(max(capacity.Commands, 0), MaxPollCommands)
		builds = min(max(capacity.Builds, 0), limit)
	}
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE machines SET agent_instance_id = $2, agent_seen_at = now() WHERE id = $1`,
		machineID, instanceID); err != nil {
		return nil, err
	}
	if len(running) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE commands SET reported_at = now()
			WHERE id = ANY($1::uuid[]) AND machine_id = $2 AND agent_instance_id = $3
			  AND status IN ('delivered', 'started')`,
			running, machineID, instanceID); err != nil {
			return nil, err
		}
	}
	// recordFree는 넘긴 뒤의 남은 자리를 적는다. 남은 자리를 알리지 않는 옛 에이전트면 모른다(NULL).
	// 빌드 자리에서는 시작했지만 빌드 명령을 아직 넘기지 않은 배포(StartNext가 예약한 자리)도 뺀다. 에이전트가 알린
	// 값에는 아직 없으므로, 빼지 않으면 그 예약이 사라져 자리보다 많은 빌드가 시작된다. 배포가 끝나거나 빌드 명령을
	// 넘기면 빠진다. 외부에서 빌드하는 배포는 빼지 않는다. 폴링을 받는 서버와 배포를 시작한 서버가 다를 수 있으므로
	// 기록의 agent_build로만 가린다. 이 트랜잭션은 처음에 machines 행을 잠그므로, StartNext의 예약과 이 계산은 한쪽이 끝난 뒤에 돈다.
	recordFree := func(delivered int, deliveredBuilds int) error {
		var free, freeBuilds *int
		if capacity != nil {
			// 알린 값이 커도 실제 남은 자리를 적되, integer 열의 범위는 넘기지 않는다.
			n := min(max(max(capacity.Commands, 0)-delivered, 0), math.MaxInt32)
			b := min(max(max(capacity.Builds, 0)-deliveredBuilds, 0), math.MaxInt32)
			free = &n
			freeBuilds = &b
		}
		_, err := tx.Exec(ctx, `
			UPDATE machines SET free_commands = $2,
			    free_builds = CASE WHEN $3::integer IS NULL THEN NULL ELSE GREATEST($3::integer - (
			        SELECT count(*) FROM deployments d JOIN apps a ON a.id = d.app_id
			        WHERE a.machine_id = $1 AND d.status = 'running'
			          AND d.agent_build AND `+sqlNeedsBuild+`
			          AND NOT EXISTS (SELECT 1 FROM commands c
			                          WHERE c.deployment_id = d.id AND c.kind = 'build' AND c.status <> 'pending')
			    ), 0) END
			WHERE id = $1`, machineID, free, freeBuilds)
		return err
	}
	if limit == 0 {
		if err := recordFree(0, 0); err != nil {
			return nil, err
		}
		return []Command{}, tx.Commit(ctx)
	}
	commands, err := q.lostCommands(ctx, tx, machineID, instanceID, limit, builds)
	if err != nil {
		return nil, err
	}
	limit -= len(commands)
	builds = min(builds-countBuilds(commands), limit)
	// 빌드와 빌드가 아닌 명령을 각 자리만큼 오래된 순으로 잠가 뽑고, 합친 것에서 오래된 순으로 전체 자리만큼 넘긴다.
	// 따로 뽑으므로 빌드가 많이 쌓여 있어도 빌드 자리가 없을 때 그 뒤의 다른 명령이 넘어간다.
	// 뽑았지만 넘기지 않은 행의 잠금은 이 트랜잭션이 끝나면 풀린다.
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
			UPDATE commands SET status = 'delivered', agent_instance_id = $2, delivered_at = now(), reported_at = now()
			WHERE id IN (SELECT id FROM picked)
			RETURNING *
		)
		SELECT `+commandColumns+` FROM delivered ORDER BY delivered.created_at, delivered.id`,
		machineID, instanceID, limit, builds)
	if err != nil {
		return nil, err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Command, error) { return scanCommand(row) })
	if err != nil {
		return nil, err
	}
	commands = append(commands, pending...)
	if err := recordFree(len(commands), countBuilds(commands)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return commands, nil
}

// lostCommands는 이 에이전트 인스턴스에 넘겼지만 폴링 응답이 유실된 것으로 보이는 명령을 오래된 순으로 limit개까지
// 돌려준다(빌드는 builds개까지). 에이전트는 받은 명령을 다음 폴링부터 실행 중이라고 알리므로, 전달한 뒤 한 번도
// 알리지 않은 명령(reported_at = delivered_at)이 그것이다. Poll이 이번 보고를 적은 뒤에 부르므로 이번에 알린 것도 빠진다.
// 한 번이라도 알린 명령은 다시 넘기지 않는다. 결과를 보내지 못한 명령을 끝없이 다시 실행하지 않기 위해서다.
// reported_at은 갱신하지 않는다. 응답이 계속 유실되면 WaitCommand가 CommandSilence 뒤에 에이전트 유실로 끝낸다.
func (q *Queue) lostCommands(ctx context.Context, tx pgx.Tx, machineID int64, instanceID string, limit, builds int) ([]Command, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+commandColumns+` FROM commands
		WHERE machine_id = $1 AND agent_instance_id = $2 AND status = 'delivered' AND granted_at IS NULL
		  AND reported_at = delivered_at AND reported_at >= now() - make_interval(secs => $3)
		ORDER BY created_at, id`,
		machineID, instanceID, q.CommandSilence.Seconds())
	if err != nil {
		return nil, err
	}
	lost, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Command, error) { return scanCommand(row) })
	if err != nil {
		return nil, err
	}
	picked := make([]Command, 0, min(len(lost), limit))
	for _, cmd := range lost {
		if len(picked) == limit {
			break
		}
		if cmd.Kind == CommandBuild {
			if builds == 0 {
				continue
			}
			builds--
		}
		picked = append(picked, cmd)
	}
	return picked, nil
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

// Grant는 에이전트가 컨테이너 실행·전환·삭제를 시작해도 되는지 정한다.
// 명령을 가져간 그 에이전트 인스턴스이고, 명령의 세대가 앱의 현재 세대와 같고, 그 세대의 작업 차례가 아직
// 잡혀 있을(임대가 유효할) 때만 허락한다. 작업 차례를 가진 서버가 보낸 명령만 실행된다.
// 허락하지 않는 명령은 무효로 바꾼다. 허락 응답이 유실됐을 때를 위해, 같은 인스턴스가 GrantTimeout 안에
// 다시 물으면 같은 답을 준다.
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
	// 명령을 보낸 실행이 아직 작업 차례를 쥐고 있을 때만 허락한다: 세대가 같고, 차례가 놓이지 않았고, 임대가 살아 있다.
	// 세대만 보면 차례를 놓은 뒤나, 임대가 만료됐는데 아직 아무도 넘겨받지 않은 동안의 명령도 허락된다.
	// 만료는 Renew처럼 두 잠금을 모두 얻은 뒤 새 문장의 시각으로 본다. 잠그는 문장 안에서 계산하면 잠금을 기다리기
	// 전의 값으로 판정할 수 있다(그 사이 임대가 만료될 수 있다).
	var current bool
	var grantTime time.Time
	if err := tx.QueryRow(ctx, `
		SELECT generation = $2 AND turn_holder IS NOT NULL AND turn_expires_at >= statement_timestamp(),
		       statement_timestamp()
		FROM apps WHERE id = $1`, appID, generation).Scan(&current, &grantTime); err != nil {
		return false, err
	}
	sameAgent := agent != nil && *agent == instanceID

	// 다시 시작의 간격은 실제로 실행을 허락한 때로 잰다. 명령을 만든 뒤 서버가 멈추거나 전달이 늦어도 간격이
	// 어긋나지 않는다. 그 사이 대기 중인 기록이 생겼으면 배포가 먼저다. 앱 행을 잠근 채 확인하고 적으므로 서버가 여러 대여도
	// 같다. 때가 아니면 무효로 한다.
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
		if _, err := tx.Exec(ctx, `UPDATE commands SET status = 'void', finished_at = now() WHERE id = $1`, commandID); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	default:
		return false, nil
	}
}

// markRestart는 잠근 앱에 대기 중인 기록이 없고 마지막 restart 허락에서 RestartRetry가 지났으면(허락한 적이 없어도)
// 지금(허락 시각과 같은 DB 시각)을 적고 true를 돌려준다.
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

// FinishCommand는 에이전트가 보낸 결과를 기록한다. 같은 결과를 다시 보내도 한 번만 반영된다.
// 무효가 된 명령이거나 다른 에이전트 인스턴스가 가져간 명령이면 false를 돌려준다.
func (q *Queue) FinishCommand(ctx context.Context, machineID int64, commandID, instanceID, outcome, reason string, result json.RawMessage) (bool, error) {
	reason = stripNUL(reason)
	if outcome == OutcomeUnknown {
		// 허락받은 프록시 호출이나 Docker 재시작을 에이전트가 끝까지 지켜보지 못했다. 외부 호출이
		// 계속될 수 있으므로 끝난 것으로 적지 않는다.
		tag, err := q.pool.Exec(ctx, `
			UPDATE commands SET outcome = 'unknown', reason = NULLIF($4, '')
			WHERE id = $1 AND machine_id = $2 AND agent_instance_id = $3
			  AND status = 'started' AND kind IN ('switch', 'register', 'restart')`,
			commandID, machineID, instanceID, reason)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() == 1 {
			return true, nil
		}
	}
	tag, err := q.pool.Exec(ctx, `
		UPDATE commands
		SET status = 'finished', outcome = $4, reason = NULLIF($5, ''), result = $6, finished_at = now()
		WHERE id = $1 AND machine_id = $2 AND agent_instance_id = $3 AND status IN ('delivered', 'started')`,
		commandID, machineID, instanceID, outcome, reason, result)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var already bool
	err = q.pool.QueryRow(ctx, `
		SELECT status = 'finished' AND agent_instance_id = $3
		FROM commands WHERE id = $1 AND machine_id = $2`, commandID, machineID, instanceID).Scan(&already)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return already, err
}
