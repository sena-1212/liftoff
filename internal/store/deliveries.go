package store

import (
	"context"
	"time"
)

// DeliveryRetention은 웹훅 전달 ID의 보관 기간이다. GitHub는 최근 3일의 전달만 다시 보낼 수 있다.
const DeliveryRetention = 7 * 24 * time.Hour

// PruneDeliveries는 오래된 전달 ID를 지우고 지운 수를 돌려준다. 다른 서버가 지우고 있으면 기다리지 않고 ran=false다.
func (s *Store) PruneDeliveries(ctx context.Context, olderThan time.Duration) (deleted int64, ran bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)

	// 테이블의 OID를 잠금 키로 써, 같은 DB의 다른 스키마와 겹치지 않는다.
	if err := tx.QueryRow(ctx,
		`SELECT pg_try_advisory_xact_lock('webhook_deliveries'::regclass::oid::bigint)`).Scan(&ran); err != nil {
		return 0, false, err
	}
	if !ran {
		return 0, false, nil
	}
	tag, err := tx.Exec(ctx, `
		DELETE FROM webhook_deliveries
		WHERE received_at < coalesce($2::timestamptz, now()) - make_interval(secs => $1)`, olderThan.Seconds(), s.Now())
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), true, nil
}
