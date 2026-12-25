package queue

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/store"
)

// reportWindow는 보고 간격의 몇 배 동안 새 보고가 없어도 최근에 보고한 것으로 보는지다. 한 번 빠져도 끊긴 것으로 보지 않는다.
const reportWindow = 2.5

// ErrAppsBusy는 바꿀 앱을 다른 일이 잠그고 있어 건너뛰었다는 뜻이다. 나머지는 적었고, 곧 다시 보고하면 맞춰진다.
var ErrAppsBusy = errors.New("some apps of the report are busy")

// Report는 머신의 상태를 DB의 기대 상태와 비교해, 서비스 중인 컨테이너의 상태를 적고 점검할 앱을 표시한다.
// 보고는 신호로만 쓴다. 고치는 것은 차례를 잡은 서버가 다시 조회한 뒤에 한다. 낡은 보고면 아무것도 바꾸지 않고 false다.
func (q *Queue) Report(ctx context.Context, machineID int64, r protocol.StateReport) (bool, error) {
	if r.Since.IsZero() {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, q.callTimeout)
	defer cancel()
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	changes, err := q.compareReport(ctx, tx, machineID, r, nil)
	if err != nil {
		return false, err
	}
	var skipped []int64
	busy := false
	if len(changes) > 0 {
		// 배포 시작처럼 앱을 머신보다 먼저 잠근다.
		if skipped, busy, err = q.applyReport(ctx, tx, machineID, r, changes); err != nil {
			return false, err
		}
	}
	window := min(time.Duration(reportWindow*float64(max(r.Interval, 0))), q.CheckInterval)
	tag, err := tx.Exec(ctx, `
		UPDATE machines
		SET report_instance_id = $2, report_seq = $3, report_skipped = $6, reported_at = coalesce($5::timestamptz, now()), report_window = $4::float8,
		    reports_until = coalesce($5::timestamptz, now()) + make_interval(secs => $4::float8)
		WHERE id = $1 AND agent_instance_id = $2 AND (report_instance_id IS DISTINCT FROM $2 OR report_seq < $3)`,
		machineID, r.InstanceID, r.Seq, window.Seconds(), q.st.Now(), skipped)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if busy {
		return true, ErrAppsBusy
	}
	return true, nil
}

// reportChange는 보고에 따라 바꿀 앱 하나다. container가 비어 있으면 상태를 적지 않는다.
type reportChange struct {
	appID            int64
	container, state string
	wanted           bool // 점검할 앱으로 새로 표시한다
}

// applyReport는 바꿀 앱을 잠그고 다시 비교해 적는다. 잠겨 있는 앱과 보고가 낡은 앱은 건너뛴다(skipped).
// busy는 그 가운데 잠긴 앱이 있는지다.
func (q *Queue) applyReport(ctx context.Context, tx pgx.Tx, machineID int64, r protocol.StateReport, changes []reportChange) (skipped []int64, busy bool, err error) {
	ids := make([]int64, len(changes))
	for i, c := range changes {
		ids[i] = c.appID
	}
	rows, err := tx.Query(ctx, sqlCurrentApps+` FOR NO KEY UPDATE OF a SKIP LOCKED`, ids, r.Since)
	if err != nil {
		return nil, false, err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, false, err
	}
	// 잠그기 전에 읽은 것은 옛 모습일 수 있어 새 문장으로 다시 본다. 보고가 낡지 않았는데 잠그지 못한 앱은 다른 일이 잠근 것이다.
	rows, err = tx.Query(ctx, sqlCurrentApps, ids, r.Since)
	if err != nil {
		return nil, false, err
	}
	current, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, false, err
	}
	usable := slices.DeleteFunc(slices.Clone(current), func(id int64) bool { return !slices.Contains(locked, id) })
	busy = len(usable) < len(current)
	skipped = slices.DeleteFunc(ids, func(id int64) bool { return slices.Contains(usable, id) })
	if len(usable) == 0 {
		return skipped, busy, nil
	}
	if changes, err = q.compareReport(ctx, tx, machineID, r, usable); err != nil {
		return nil, false, err
	}
	var (
		appIDs             []int64
		containers, states []string
		wanted             []bool
	)
	for _, c := range changes {
		appIDs, containers, states, wanted = append(appIDs, c.appID), append(containers, c.container), append(states, c.state), append(wanted, c.wanted)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE apps a
		SET container_name = CASE WHEN r.container <> '' THEN r.container ELSE a.container_name END,
		    container_state = CASE WHEN r.container <> '' THEN r.state ELSE a.container_state END,
		    container_checked_at = CASE WHEN r.container <> '' THEN coalesce($5::timestamptz, now()) ELSE a.container_checked_at END,
		    check_wanted = a.check_wanted OR r.wanted
		FROM unnest($1::bigint[], $2::text[], $3::text[], $4::boolean[]) r(id, container, state, wanted)
		WHERE a.id = r.id`, appIDs, containers, states, wanted, q.st.Now()); err != nil {
		return nil, false, err
	}
	if slices.Contains(wanted, true) {
		return skipped, busy, store.Notify(ctx, tx, store.SignalWork)
	}
	return skipped, busy, nil
}

// sqlReportCurrent는 $2 뒤에 읽기 시작한 보고가 앱 a의 지금 상태를 말하는지다. 차례가 잡혀 있거나, 확정할 것이 있거나,
// $2 뒤에 배포·일시 중지가 끝났거나 에이전트가 앱을 바꾸는 명령을 허락받았거나 끝냈으면 아니다.
// logs_pruned_at은 끝난 지 30일이 지나야 채워진다. 최근에 끝난 배포만 색인으로 읽으려고 함께 본다.
const sqlReportCurrent = `(a.turn_holder IS NULL AND NOT ` + sqlHasActive + ` AND NOT ` + sqlUnsettled + `
	AND (a.offline_at IS NULL OR a.offline_at < $2) AND (a.container_restart_at IS NULL OR a.container_restart_at < $2)
	AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.app_id = a.id AND d.finished_at >= $2 AND d.logs_pruned_at IS NULL AND d.status IN ('succeeded', 'failed', 'canceled'))
	AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.app_id = a.id AND c.deployment_id IS NULL AND c.finished_at >= $2 AND c.granted_at IS NOT NULL))`

// sqlCurrentApps는 $1 가운데 $2 뒤에 읽기 시작한 보고를 쓸 수 있는 앱을 고르는 조회문이다.
const sqlCurrentApps = `SELECT a.id FROM apps a WHERE a.id = ANY($1) AND ` + sqlReportCurrent

// expectedApp은 DB에 적힌 앱의 기대 상태다.
type expectedApp struct {
	id         int64
	name       string
	deployable bool
	offline    bool // 일시 중지를 마쳤다
	serving    []string
	mismatch   bool
	wanted     bool
	container  string // 마지막으로 상태를 본 컨테이너
	state      string
}

// sqlExpectedApps는 머신 $1에 배치된 앱의 기대 상태를 읽는 조회문이다. $2가 있으면 그 앱만 읽는다.
const sqlExpectedApps = `
		SELECT a.id, a.name, ` + store.SQLAppDeployable + `, a.taken_down_at IS NOT NULL AND a.deleted_at IS NULL AND a.offline_at IS NOT NULL,
		       d.container, a.proxy_mismatch, a.check_wanted, coalesce(a.container_name, ''), coalesce(a.container_state, '')
		FROM apps a LEFT JOIN deployments d ON d.id = a.serving_deployment_id
		WHERE a.machine_id = $1 AND a.delete_finished_at IS NULL AND ($2::bigint[] IS NULL OR a.id = ANY($2))
		ORDER BY a.id`

// compareReport는 이 머신에 배치된 앱 가운데 보고와 달라 바꿀 앱을 돌려준다. only가 있으면 그 앱만 본다.
func (q *Queue) compareReport(ctx context.Context, tx pgx.Tx, machineID int64, r protocol.StateReport, only []int64) ([]reportChange, error) {
	rows, err := tx.Query(ctx, sqlExpectedApps, machineID, only)
	if err != nil {
		return nil, err
	}
	apps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expectedApp, error) {
		var a expectedApp
		var serving *string
		err := row.Scan(&a.id, &a.name, &a.deployable, &a.offline, &serving, &a.mismatch, &a.wanted, &a.container, &a.state)
		a.serving = containersIn(serving)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	type key struct {
		id   int64
		name string
	}
	reported := make(map[key]protocol.AppState, len(r.Apps))
	for _, app := range r.Apps {
		reported[key{app.ID, app.Name}] = app
	}
	var changes []reportChange
	var leftovers []int64
	for _, a := range apps {
		seen, ok := reported[key{a.id, a.name}]
		if !ok {
			// 컨테이너가 하나도 없으면 에이전트가 앱 ID를 모른다.
			seen = reported[key{0, a.name}]
		}
		c := a.compare(seen, q.RestartEnabled)
		if a.deployable && !a.wanted && !c.wanted {
			leftovers = append(leftovers, otherDeployments(a, seen.Containers)...)
		}
		c.wanted = c.wanted && !a.wanted
		changes = append(changes, c)
	}
	sweepable, err := q.sweepable(ctx, tx, leftovers, r.ProxyInstance)
	if err != nil {
		return nil, err
	}
	for i := range changes {
		changes[i].wanted = changes[i].wanted || slices.Contains(sweepable, changes[i].appID)
	}
	return slices.DeleteFunc(changes, func(c reportChange) bool { return !c.wanted && c.container == "" }), nil
}

// compare는 보고된 상태가 기대와 다른지 본다. 남은 컨테이너는 보지 않는다.
func (a expectedApp) compare(seen protocol.AppState, restartEnabled bool) reportChange {
	c := reportChange{appID: a.id}
	if a.offline {
		c.wanted = len(seen.Containers) > 0 || len(seen.Targets) > 0
		return c
	}
	if !a.deployable || len(a.serving) == 0 {
		return c
	}
	stopped := false
	for _, name := range a.serving {
		state := containerStateIn(seen.Containers, name)
		stopped = stopped || state == protocol.ContainerStopped
		if name != a.container || state != a.state {
			c.container, c.state = name, state
		}
	}
	same := deploy.SameContainers(a.serving, seen.Targets)
	c.wanted = len(seen.Targets) == 0 || seen.ProxyDetached || !same != a.mismatch || same && stopped && restartEnabled
	return c
}

func containerStateIn(containers []protocol.ContainerState, name string) string {
	for _, c := range containers {
		if c.Name == name {
			return stripNUL(c.State)
		}
	}
	return protocol.ContainerMissing
}

// otherDeployments는 서비스 중이 아닌 컨테이너를 띄운 배포 기록의 ID다.
func otherDeployments(a expectedApp, containers []protocol.ContainerState) []int64 {
	var ids []int64
	for _, c := range containers {
		if slices.Contains(a.serving, c.Name) {
			continue
		}
		id, err := strconv.ParseInt(c.Name[strings.LastIndexByte(c.Name, '-')+1:], 10, 64)
		if err == nil && slices.Contains(containersOf(a.name, id), c.Name) {
			ids = append(ids, id)
		}
	}
	return ids
}

// sweepable은 그 기록들 가운데 지금 지울 수 있는 남은 컨테이너(SweepPlan)가 있는 앱의 ID다.
func (q *Queue) sweepable(ctx context.Context, tx pgx.Tx, deployments []int64, proxyInstance string) ([]int64, error) {
	if len(deployments) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT a.id FROM deployments d JOIN apps a ON a.id = d.app_id
		WHERE d.id = ANY($1) AND `+sqlLeftover+` AND (NOT d.keep_container OR `+sqlKeptProxy+` <> $2)
		  AND (a.sweep_after IS NULL OR a.sweep_after <= coalesce($3::timestamptz, now()))`, deployments, proxyInstance, q.st.Now())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
