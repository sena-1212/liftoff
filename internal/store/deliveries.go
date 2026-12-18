package store

import (
	"context"
	"time"
)

// DeliveryRetention은 받은 웹훅의 전달 ID를 보관하는 기간이다. GitHub는 최근 3일 안의 전달만 다시 보낼 수 있으므로
// 그보다 길게 잡아, 지운 전달이 다시 와서 배포를 한 번 더 만드는 일이 없게 한다.
const DeliveryRetention = 7 * 24 * time.Hour

// PruneDeliveries는 받은 지 olderThan이 지난 전달 ID를 지우고 지운 수를 돌려준다.
// 서버 여러 대가 동시에 불러도 잠금을 잡은 한 대만 지운다. 잠금을 못 잡으면 기다리지 않고 ran=false를 돌려준다.
// 잠금은 트랜잭션이 끝나면 풀리므로, 지우던 서버가 죽어도 남지 않는다.
func (s *Store) PruneDeliveries(ctx context.Context, olderThan time.Duration) (deleted int64, ran bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)

	// 잠금 키는 테이블의 OID다. 같은 DB의 다른 스키마(시험)와 겹치지 않는다.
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
