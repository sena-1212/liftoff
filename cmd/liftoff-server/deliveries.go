package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

// deliveryPruneInterval은 오래된 웹훅 전달 ID를 지우는 간격이다.
const deliveryPruneInterval = 24 * time.Hour

// pruneDeliveries는 시작할 때 한 번, 그 뒤 deliveryPruneInterval마다 오래된 전달 ID를 지운다. ctx가 끝나면 돌아온다.
// 실패하면 로그만 남기고 다음 차례에 다시 한다. 서버마다 따로 돌아 하루에 여러 번 지워도 결과는 같다.
func pruneDeliveries(ctx context.Context, log *slog.Logger,
	prune func(ctx context.Context, olderThan time.Duration) (deleted int64, ran bool, err error)) {
	ticker := time.NewTicker(deliveryPruneInterval)
	defer ticker.Stop()
	for {
		deleted, ran, err := prune(ctx, store.DeliveryRetention)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("pruning webhook deliveries failed", "error", err)
		case ran:
			log.Info("webhook deliveries pruned", "deleted", deleted)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
