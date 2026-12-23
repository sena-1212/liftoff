package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type LimitDefaults struct {
	AppLimit            int
	BuildConcurrency    int
	MonthlyBuildMinutes int
}

// LimitsFor는 사용자별로 지정하지 않은 항목에만 서버 기본값을 쓴다.
func LimitsFor(ctx context.Context, tx pgx.Tx, userID int64, defaults LimitDefaults) (LimitDefaults, error) {
	var limits LimitDefaults
	err := tx.QueryRow(ctx, `
		SELECT coalesce(app_limit, $2), coalesce(build_concurrency, $3), coalesce(monthly_build_minutes, $4)
		FROM users WHERE id = $1`, userID, defaults.AppLimit, defaults.BuildConcurrency, defaults.MonthlyBuildMinutes).
		Scan(&limits.AppLimit, &limits.BuildConcurrency, &limits.MonthlyBuildMinutes)
	return limits, err
}

type Usage struct {
	Now         time.Time
	UsedMinutes int
	ResetAt     time.Time
}

// usageSQL은 사용자($1)의 지금($2, 없으면 DB 시각) 주기에 끝난 빌드의 분 합계, 다음 주기의 시작, 지금을 읽는다.
// 31일에 가입하면 짧은 달은 마지막 날에 시작하고 다음 달에 31일로 돌아오도록, 늘 가입한 날에서 달 수를 더한다.
const usageSQL = `
		WITH signup AS (
			SELECT date_trunc('day', created_at AT TIME ZONE 'Asia/Seoul') AS day,
			       coalesce($2::timestamptz, statement_timestamp()) AS now
			FROM users WHERE id = $1
		), elapsed AS (
			SELECT day, now, now AT TIME ZONE 'Asia/Seoul' AS local,
			       ((extract(year FROM now AT TIME ZONE 'Asia/Seoul') - extract(year FROM day)) * 12
			        + extract(month FROM now AT TIME ZONE 'Asia/Seoul') - extract(month FROM day))::int AS months
			FROM signup
		), period AS (
			SELECT day, now, months - (day + make_interval(months => months) > local)::int AS months FROM elapsed
		)
		SELECT (SELECT coalesce(sum(d.build_minutes), 0)
			FROM apps a JOIN deployments d ON d.app_id = a.id
			WHERE a.owner_id = $1 AND d.build_charge = 'charged'
			  AND d.build_charged_at >= (day + make_interval(months => months)) AT TIME ZONE 'Asia/Seoul'
			  AND d.build_charged_at < (day + make_interval(months => months + 1)) AT TIME ZONE 'Asia/Seoul') AS used_minutes,
			(day + make_interval(months => months + 1)) AT TIME ZONE 'Asia/Seoul', now
		FROM period`

// BuildUsage는 사용자의 지금 주기 사용량을 읽는다. 주기는 가입한 날(한국 시간) 0시부터 한 달씩이고, 지운 앱의 빌드도 센다.
func BuildUsage(ctx context.Context, tx pgx.Tx, userID int64, now *time.Time) (Usage, error) {
	var usage Usage
	err := tx.QueryRow(ctx, usageSQL, userID, now).Scan(&usage.UsedMinutes, &usage.ResetAt, &usage.Now)
	return usage, err
}

// ErrBuildMinutesExhausted에는 다음 주기의 시작 시각과 판정에 쓴 DB 시각을 담는다.
type ErrBuildMinutesExhausted struct{ ResetAt, Now time.Time }

func (*ErrBuildMinutesExhausted) Error() string { return "monthly build minutes exhausted" }

func (s *Store) CheckBuildBudget(ctx context.Context, tx pgx.Tx, owner int64, defaults LimitDefaults) (LimitDefaults, error) {
	if _, err := tx.Exec(ctx, "SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE", owner); err != nil {
		return LimitDefaults{}, err
	}
	return s.readBuildBudget(ctx, tx, owner, defaults)
}

// AvailableBuildBudget은 외부 조회 전에 소진을 알린다. 접수할 때는 잠금 안에서 다시 확인한다.
func (s *Store) AvailableBuildBudget(ctx context.Context, owner int64, defaults LimitDefaults) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = s.readBuildBudget(ctx, tx, owner, defaults)
	return err
}

func (s *Store) readBuildBudget(ctx context.Context, tx pgx.Tx, owner int64, defaults LimitDefaults) (LimitDefaults, error) {
	limits, err := LimitsFor(ctx, tx, owner, defaults)
	if err != nil {
		return limits, err
	}
	usage, err := BuildUsage(ctx, tx, owner, s.Now())
	if err != nil {
		return limits, err
	}
	if usage.UsedMinutes >= limits.MonthlyBuildMinutes {
		return limits, &ErrBuildMinutesExhausted{ResetAt: usage.ResetAt, Now: usage.Now}
	}
	return limits, nil
}

func DefaultLimits() LimitDefaults {
	return LimitDefaults{AppLimit: 3, BuildConcurrency: 1, MonthlyBuildMinutes: 200}
}

// BuildCandidateSQL은 사용자 한도 때문에 대기하는 기록을 다시 확인할 조건이다.
// ahead는 큐가 만든 SQL 식이고, 실제 시작 여부는 사용자 행 잠금 뒤 LimitsFor로 정한다.
func (l LimitDefaults) BuildCandidateSQL(ahead string) string {
	return `EXISTS (SELECT FROM users u WHERE u.id=a.owner_id AND (
 ` + ahead + ` < coalesce(u.build_concurrency,` + strconv.Itoa(l.BuildConcurrency) + `)
 OR (SELECT used_minutes FROM (` + strings.NewReplacer("$1", "u.id", "$2", "$3").Replace(usageSQL) + `) usage)
 >= coalesce(u.monthly_build_minutes,` + strconv.Itoa(l.MonthlyBuildMinutes) + `)))`
}
