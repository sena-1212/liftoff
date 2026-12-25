package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

const pruneInterval = 24 * time.Hour

type pruner interface {
	PruneDeliveries(ctx context.Context, olderThan time.Duration) (deleted int64, ran bool, err error)
	PruneSessions(ctx context.Context) (deleted int64, err error)
	PruneDeletedEnv(ctx context.Context) (cleared int64, err error)
}

// pruneDaily는 오래된 웹훅 전달 ID와 끝난 세션, 삭제한 앱의 환경 변수를 하루마다 지운다. 실패하면 다음 차례에 다시 한다.
func pruneDaily(ctx context.Context, log *slog.Logger, st pruner) {
	ticker := time.NewTicker(pruneInterval)
	defer ticker.Stop()
	for {
		deliveries, ran, err := st.PruneDeliveries(ctx, store.DeliveryRetention)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("pruning webhook deliveries failed", "error", err)
		case ran:
			log.Info("webhook deliveries pruned", "deleted", deliveries)
		}
		sessions, err := st.PruneSessions(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("pruning sessions failed", "error", err)
		default:
			log.Info("sessions pruned", "deleted", sessions)
		}
		cleared, err := st.PruneDeletedEnv(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("clearing variables of deleted apps failed", "error", err)
		case cleared > 0:
			log.Info("variables of deleted apps cleared", "versions", cleared)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

const logPruneInterval = time.Hour

type logPruner interface {
	PruneBuildLogs(ctx context.Context) (pruned int64, ran bool, err error)
}

// pruneLogsHourly는 보관 기간이 지난 빌드 로그와 출력을 한 시간마다 지운다. 실패하면 다음 차례에 다시 한다.
func pruneLogsHourly(ctx context.Context, log *slog.Logger, st logPruner) {
	ticker := time.NewTicker(logPruneInterval)
	defer ticker.Stop()
	for {
		pruned, ran, err := st.PruneBuildLogs(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Warn("pruning build logs failed", "error", err)
		case ran && pruned > 0:
			log.Info("build logs pruned", "deployments", pruned)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
