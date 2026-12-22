package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

// pruneInterval은 오래된 웹훅 전달 ID와 끝난 세션을 지우는 간격이다.
const pruneInterval = 24 * time.Hour

type pruner interface {
	PruneDeliveries(ctx context.Context, olderThan time.Duration) (deleted int64, ran bool, err error)
	PruneSessions(ctx context.Context) (deleted int64, err error)
}

// pruneDaily는 시작할 때 한 번, 그 뒤 pruneInterval마다 오래된 전달 ID와 끝난 세션을 지운다. ctx가 끝나면 돌아온다.
// 실패하면 로그만 남기고 다음 차례에 다시 한다. 서버마다 따로 돌아 하루에 여러 번 지워도 결과는 같다.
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
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// logPruneInterval은 보관 기간이 지난 빌드 로그를 지우는 간격이다. 보관 기간이 지난 뒤 24시간 안에 지운다.
const logPruneInterval = time.Hour

type logPruner interface {
	PruneBuildLogs(ctx context.Context) (pruned int64, ran bool, err error)
}

// pruneLogsHourly는 시작할 때 한 번, 그 뒤 logPruneInterval마다 보관 기간이 지난 빌드 로그와 출력 끝부분을 지운다.
// 실패하면 로그만 남기고 다음 차례에 다시 한다. 서버마다 따로 돌아도 한 번에 한 대만 지운다.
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
