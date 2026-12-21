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

const usageSQL = `
		WITH month AS (
			SELECT date_trunc('month', coalesce($2::timestamptz, statement_timestamp()) AT TIME ZONE 'Asia/Seoul') AS first_day
		)
		SELECT (SELECT coalesce(sum(d.build_minutes), 0)
			FROM apps a JOIN deployments d ON d.app_id = a.id
			WHERE a.owner_id = $1 AND d.build_charge = 'charged'
			  AND d.build_charged_at >= first_day AT TIME ZONE 'Asia/Seoul'
			  AND d.build_charged_at < (first_day + interval '1 month') AT TIME ZONE 'Asia/Seoul') AS used_minutes,
			(first_day + interval '1 month') AT TIME ZONE 'Asia/Seoul', coalesce($2::timestamptz,statement_timestamp())
		FROM month`

// BuildUsage는 지운 앱도 포함해 한국 시간으로 이번 달에 끝난 빌드의 사용량을 읽는다.
func BuildUsage(ctx context.Context, tx pgx.Tx, userID int64, now *time.Time) (Usage, error) {
	var usage Usage
	err := tx.QueryRow(ctx, usageSQL, userID, now).Scan(&usage.UsedMinutes, &usage.ResetAt, &usage.Now)
	return usage, err
}

// ErrBuildMinutesExhausted에는 다음 달 시작 시각과 판정에 쓴 DB 시각을 담는다.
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
