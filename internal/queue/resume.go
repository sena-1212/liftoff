package queue

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/store"
)

// 중단된 배포는 Temporal 같은 작업 도구 없이, 만료된 차례와 배포 기록에 남은 빌드 ID·명령으로 이어간다.
// 그런 도구를 따로 이중화해 운영하지 않기 위해서다(docs/design.md).

// MaxRetries는 중단 때문에 한 배포를 새로 빌드하거나 다시 띄우는 횟수의 상한이다. 둘을 합쳐 센다.
const MaxRetries = 5

// 마감을 모르는 에이전트 빌드를 이어받는 한도.
const agentBuildWithin = time.Hour

// Resume은 이어받은 배포와 이어갈 일이다. From, BuildID, CommandID, Lost가 모두 비면 새로 빌드한다.
type Resume struct {
	Job       Job
	From      deploy.Stage // 빌드가 끝난 배포면 이어갈 단계(실행 또는 전환)
	BuildID   string       // 이어서 기다릴 외부 빌드
	CommandID string       // 이어서 기다리거나 결과를 읽을 에이전트의 빌드 명령
	Lost      bool         // 빌드를 시작했는지 모르거나 결과가 오지 않는다
}

// resumeReady는 앱 a의 배포 d를 지금 이어갈 수 있는지 묻는 조건이다. m은 앱의 머신이고 $3은 시험 시각이다.
// 새로 빌드할 배포의 동시 빌드 자리는 resumeCandidate가 본다.
func (q *Queue) resumeReady() string {
	return `(` + store.SQLResumable + `
 AND (a.turn_holder IS NULL OR a.turn_expires_at < coalesce($3::timestamptz,now()))
 AND m.agent_seen_at > coalesce($3::timestamptz,now()) - interval '` + strconv.FormatInt(q.CommandSilence.Milliseconds(), 10) + ` milliseconds'
 AND (d.retry_at IS NULL OR (d.retry_at <= coalesce($3::timestamptz,now()) AND coalesce(m.free_commands,1)>0
      AND (` + strconv.FormatBool(q.externalBuilds) + ` OR coalesce(m.free_builds,1)>0))))`
}

// continueReady는 앱 a의 되돌린 배포 d를 지금 이어갈 수 있는지 묻는 조건이다. 빌드하지 않으므로 빌드 자리는 보지 않는다.
func (q *Queue) continueReady() string {
	return `(` + store.SQLContinuable + `
 AND (a.turn_holder IS NULL OR a.turn_expires_at < coalesce($3::timestamptz,now()))
 AND m.agent_seen_at > coalesce($3::timestamptz,now()) - interval '` + strconv.FormatInt(q.CommandSilence.Milliseconds(), 10) + ` milliseconds'
 AND d.retry_at <= coalesce($3::timestamptz,now()) AND coalesce(m.free_commands,1)>0)`
}

// waitingRetries는 앱 a의 주인이 새로 빌드하려고 자리를 기다리는 배포 수다. 기록 d는 빼고, filter로 더 거른다.
func (q *Queue) waitingRetries(filter string) string {
	return `(SELECT count(*) FROM (SELECT a.owner_id, d.id, d.started_at
  FROM deployments d JOIN apps a ON a.id=d.app_id JOIN machines m ON m.id=a.machine_id
  WHERE d.retry_at IS NOT NULL AND d.origin <> 'token' AND ` + q.resumeReady() + `) w
  WHERE w.owner_id=a.owner_id AND w.id<>d.id ` + filter + `)`
}

// resumeCandidate는 지금 이어받을 배포의 조건이다. 새로 빌드할 배포는 동시 빌드 자리도 보고, 먼저 시작한 배포가 자리를 먼저 쓴다.
func (q *Queue) resumeCandidate() string {
	return `(` + q.continueReady() + ` OR ` + q.resumeReady() + ` AND (d.retry_at IS NULL OR a.owner_id IS NULL OR d.origin IS NULL OR d.origin='token'
 OR ` + sqlBuilding + ` + ` + q.waitingRetries(`AND (w.started_at,w.id)<(d.started_at,d.id)`) + `
    < (SELECT coalesce(u.build_concurrency,` + strconv.Itoa(q.Limits.BuildConcurrency) + `) FROM users u WHERE u.id=a.owner_id)))`
}

const sqlResumeFrom = ` FROM deployments d JOIN apps a ON a.id=d.app_id JOIN machines m ON m.id=a.machine_id WHERE `

// resumeWaiting은 지금 이어갈 수 있는 배포가 있는지다.
func (q *Queue) resumeWaiting(ctx context.Context, tx pgx.Tx) (bool, error) {
	var waiting bool
	err := tx.QueryRow(ctx, strings.ReplaceAll(`SELECT EXISTS (SELECT 1`+sqlResumeFrom+q.resumeCandidate()+`)`, "$3", "$1"),
		q.st.Now()).Scan(&waiting)
	return waiting, err
}

// claimResume은 중단된 배포 가운데 먼저 시작한 것의 차례를 잡고 이어갈 일을 정한 뒤 커밋한다. 없으면 nil이다.
// clean은 아무것도 잠그지 않아 tx를 이어 써도 되는지다.
func (q *Queue) claimResume(ctx context.Context, tx pgx.Tx) (_ *Turn, clean bool, err error) {
	candidate := strings.ReplaceAll(q.resumeCandidate(), "$3", "$1")
	var (
		appID, id int64
		owner     *int64
	)
	err = tx.QueryRow(ctx, `SELECT a.id, d.id, a.owner_id`+sqlResumeFrom+candidate+`
 ORDER BY d.started_at, d.id LIMIT 1 FOR NO KEY UPDATE OF a SKIP LOCKED`, q.st.Now()).Scan(&appID, &id, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	// 앱과 주인을 잠근 뒤 다시 본다. 그사이 다른 배포가 자리를 썼을 수 있다.
	if owner != nil {
		if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, *owner); err != nil {
			return nil, false, err
		}
	}
	var ready bool
	if err := tx.QueryRow(ctx, `SELECT `+candidate+sqlResumeFrom+`d.id=$2`, q.st.Now(), id).Scan(&ready); err != nil || !ready {
		return nil, false, err
	}
	turn, err := q.takeTurn(ctx, tx, appID)
	if err != nil {
		return nil, false, err
	}
	turn.Purpose = PurposeResume
	resume := &Resume{Job: turn.Job()}
	turn.Resume = resume
	job := &resume.Job
	job.DeploymentID, job.Containers = id, containersOf(turn.AppName, id)
	var (
		retry, built               bool
		completed                  deploy.Stage
		deploySeconds, stopSeconds int
	)
	if err := tx.QueryRow(ctx, `SELECT d.retry_at IS NOT NULL, `+store.SQLContinuable+`, coalesce(d.completed_stage,''),
 CASE WHEN `+store.SQLContinuable+` THEN coalesce(d.image,'') ELSE '' END,
 coalesce(CASE WHEN `+store.SQLContinuable+` THEN d.build_generation ELSE `+store.SQLBuildAttempt+` END,$2), coalesce(d.external_build_id,''),
 d.commit_sha, d.kind, a.repo_url, a.branch, coalesce(d.deploy_timeout_seconds,0), coalesce(d.stop_timeout_seconds,0),
 d.env_version_id IS NOT NULL, coalesce(d.port,a.port)
 FROM deployments d JOIN apps a ON a.id=d.app_id WHERE d.id=$1`, id, turn.Generation).Scan(&retry, &built, &completed, &job.Image, &job.BuildGeneration, &resume.BuildID,
		&job.CommitSHA, &job.Kind, &job.RepoURL, &job.Branch, &deploySeconds, &stopSeconds, &job.HasEnv, &job.Port); err != nil {
		return nil, false, err
	}
	job.DeployTimeout = time.Duration(deploySeconds) * time.Second
	job.StopTimeout = time.Duration(stopSeconds) * time.Second
	if built {
		resume.From = deploy.StageStart
		if completed == deploy.StageStart {
			resume.From = deploy.StageSwitch
		}
		if _, err := tx.Exec(ctx, `UPDATE deployments SET generation=$2, retry_at=NULL WHERE id=$1`, id, turn.Generation); err != nil {
			return nil, false, err
		}
		return &turn, false, tx.Commit(ctx)
	}
	if job.PreviousPackages, err = lastPackages(ctx, tx, appID); err != nil {
		return nil, false, err
	}
	if retry {
		if err := q.startRetry(ctx, tx, *job); err != nil {
			return nil, false, err
		}
		return &turn, false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE deployments SET status='running', reason_code=NULL, waiting_reason=NULL,
 generation=$2, build_generation=$3 WHERE id=$1`, id, turn.Generation, job.BuildGeneration); err != nil {
		return nil, false, err
	}
	if resume.BuildID == "" {
		if resume.CommandID, err = q.liveBuildCommand(ctx, tx, *job); err != nil {
			return nil, false, err
		}
		resume.Lost = resume.CommandID == ""
	}
	return &turn, false, tx.Commit(ctx)
}

// startRetry는 버린 빌드 대신 새 빌드를 시작한다고 적고 동시 빌드 자리를 잡는다. 앱과 주인을 잠근 뒤 부른다.
func (q *Queue) startRetry(ctx context.Context, tx pgx.Tx, job Job) error {
	if _, err := tx.Exec(ctx, `UPDATE deployments SET generation=$2, build_generation=$2, retry_at=NULL, agent_build=$3,
 build_started_at=coalesce($4::timestamptz,statement_timestamp()), build_finished_at=NULL,
 build_charge=NULL, build_minutes=NULL, build_charged_at=NULL WHERE id=$1`,
		job.DeploymentID, job.Generation, !q.externalBuilds, q.st.Now()); err != nil {
		return err
	}
	if q.externalBuilds {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE machines SET free_builds=free_builds-1 WHERE id=$1 AND free_builds>0`, job.MachineID)
	return err
}

// liveBuildCommand는 이 시도의 빌드 명령 가운데 결과가 있거나 같은 에이전트가 아직 하고 있는 것의 ID다. 없으면 빈 값이다.
// WaitCommand와 같은 조건으로 봐야 한다. 다르면 이어받기와 넘김이 되풀이된다.
func (q *Queue) liveBuildCommand(ctx context.Context, tx pgx.Tx, job Job) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM commands
 WHERE deployment_id=$1 AND kind='build' AND generation=$3
   AND (status='finished' OR (status='started' AND NOT `+sqlCommandLost+`))
 ORDER BY created_at DESC, id DESC LIMIT 1`, job.DeploymentID, q.CommandSilence.Seconds(), job.BuildGeneration, q.st.Now()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// expireTurn은 다른 서버가 바로 이어받게 차례를 만료시킨다. 차례를 비우면 이전 버전의 서버가 진행 중인 기록을 정리하지 못한다.
var expireTurn = notifyChanged(`UPDATE apps SET turn_expires_at=coalesce($4::timestamptz,clock_timestamp())-interval '1 second'
 WHERE id=$1 AND generation=$2 AND turn_holder=$3`)

// HandOffBuild는 빌드를 기다리던 배포를 넘긴다. 빌드는 그대로 둔다.
func (q *Queue) HandOffBuild(ctx context.Context, job Job) error {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	_, err := q.pool.Exec(ctx, expireTurn, job.AppID, job.Generation, q.owner, q.st.Now())
	return err
}

// BuildOverdue는 이 빌드가 끝났어야 할 때가 지났는지다.
func (q *Queue) BuildOverdue(ctx context.Context, job Job) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	var overdue bool
	err := q.pool.QueryRow(ctx, `SELECT coalesce(coalesce(external_build_until, build_started_at+make_interval(secs=>$2)) < coalesce($3::timestamptz,now()), false)
 FROM deployments WHERE id=$1`, job.DeploymentID, agentBuildWithin.Seconds(), q.st.Now()).Scan(&overdue)
	return overdue, err
}

// retryDelay는 n번째 다시 시도를 시작하기까지의 간격이다. 첫 번째는 바로 한다.
func retryDelay(n int) time.Duration {
	if n <= 1 {
		return 0
	}
	return min(10*time.Second<<min(n-2, 5), 5*time.Minute)
}

// RetryBuild는 결과를 받을 수 없는 빌드를 버리고 새로 빌드할 때를 정한 뒤 차례를 넘긴다. 버린 빌드의 시간은 세지 않는다.
// 이미 MaxRetries번 했으면 버리기만 하고 false다. 그때는 차례를 쥔 채이므로 부른 쪽이 실패로 끝낸다.
// buildID는 잃었다고 본 외부 빌드다. 그사이 다른 ID가 기록됐으면 버리지 않고 넘겨 그 빌드를 이어받게 한다.
func (q *Queue) RetryBuild(ctx context.Context, job Job, buildID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	generation, err := lockApp(ctx, tx, job.AppID)
	if err != nil {
		return false, err
	}
	if generation != job.Generation {
		return false, ErrLost
	}
	var (
		retries  int
		recorded string
	)
	// RecordBuild는 앱을 잠그지 않으므로 배포 행을 잠가, 그사이 적힌 ID를 지우지 않게 한다.
	err = tx.QueryRow(ctx, `SELECT coalesce(retries,0), coalesce(external_build_id,'') FROM deployments
 WHERE id=$1 AND status='running' AND generation=$2 AND completed_stage IS NULL FOR UPDATE`, job.DeploymentID, job.Generation).Scan(&retries, &recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrLost
	}
	if err != nil {
		return false, err
	}
	again := retries < MaxRetries
	if recorded == "" || recorded == buildID {
		if _, err := tx.Exec(ctx, `UPDATE deployments SET external_build_id=NULL, external_build_until=NULL,
 build_finished_at=coalesce(build_finished_at,$2::timestamptz,now()), build_charge='waived', build_minutes=NULL, build_charged_at=NULL,
 retries=CASE WHEN $3 THEN $4::integer ELSE retries END,
 retry_at=CASE WHEN $3 THEN coalesce($2::timestamptz,now())+make_interval(secs=>$5) END WHERE id=$1`,
			job.DeploymentID, q.st.Now(), again, retries+1, retryDelay(retries+1).Seconds()); err != nil {
			return false, err
		}
		// 버린 빌드를 하던 에이전트는 멈추고, 그 자리를 기다리던 배포는 시작할 수 있다.
		if err := store.Notify(ctx, tx, store.SignalWork, store.SignalMachine(job.MachineID)); err != nil {
			return false, err
		}
		if !again {
			return false, tx.Commit(ctx)
		}
	}
	if _, err := tx.Exec(ctx, expireTurn, job.AppID, job.Generation, q.owner, q.st.Now()); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// Continue는 전환되지 않은 확인 중인 배포를 진행 중으로 되돌리고, from부터 이어가게 차례를 만료시킨다.
// lost면 다시 시도로 세고 컨테이너를 새로 띄운다. 그사이 일시 중지·삭제한 앱이면 바꾸지 않고 false다.
func (q *Queue) Continue(ctx context.Context, turn Turn, id int64, from deploy.Stage, lost bool) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	completed := deploy.StageBuild
	if from == deploy.StageSwitch {
		completed = deploy.StageStart
	}
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := q.lockTurn(ctx, tx, turn); err != nil {
		return false, err
	}
	var retries int
	err = tx.QueryRow(ctx, `SELECT coalesce(d.retries,0) FROM deployments d JOIN apps a ON a.id=d.app_id
 WHERE d.id=$1 AND a.id=$2 AND d.status='verifying' AND `+store.SQLAppDeployable, id, turn.AppID).Scan(&retries)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var delay time.Duration
	if lost {
		retries++
		delay = retryDelay(retries)
	}
	// 빌드 세대를 고정해, 끝난 빌드가 에이전트의 빌드 자리를 다시 쓰는 것으로 세지 않게 한다.
	if _, err := tx.Exec(ctx, `UPDATE deployments SET status='running', reason_code=NULL, waiting_reason=NULL, completed_stage=$3,
 build_generation=coalesce(build_generation,generation), generation=$2, retries=nullif($4::integer,0),
 retry_at=coalesce($5::timestamptz,now())+make_interval(secs=>$6),
 launch_generation=CASE WHEN $7 THEN $2::bigint ELSE launch_generation END WHERE id=$1`,
		id, turn.Generation, string(completed), retries, q.st.Now(), delay.Seconds(), lost); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, expireTurn, turn.AppID, turn.Generation, q.owner, q.st.Now()); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
