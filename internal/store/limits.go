package store

import (
	"context"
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
	UsedMinutes int
	ResetAt     time.Time
}

// BuildUsage는 지운 앱도 포함해 한국 시간으로 이번 달에 끝난 빌드의 사용량을 읽는다.
func BuildUsage(ctx context.Context, tx pgx.Tx, userID int64, now *time.Time) (Usage, error) {
	var usage Usage
	err := tx.QueryRow(ctx, `
		WITH month AS (
			SELECT date_trunc('month', coalesce($2::timestamptz, statement_timestamp()) AT TIME ZONE 'Asia/Seoul') AS first_day
		)
		SELECT (SELECT coalesce(sum(d.build_minutes), 0)
			FROM apps a JOIN deployments d ON d.app_id = a.id
			WHERE a.owner_id = $1 AND d.build_charge = 'charged'
			  AND d.build_charged_at >= first_day AT TIME ZONE 'Asia/Seoul'
			  AND d.build_charged_at < (first_day + interval '1 month') AT TIME ZONE 'Asia/Seoul'),
			(first_day + interval '1 month') AT TIME ZONE 'Asia/Seoul'
		FROM month`, userID, now).Scan(&usage.UsedMinutes, &usage.ResetAt)
	return usage, err
}
