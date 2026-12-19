//go:build liftoff_test

package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/sena-1212/liftoff/internal/agent"
)

func configureHolds(a *agent.Agent, logger *slog.Logger) {
	// 시험 전용: 이 폴더에 중단 지점 이름의 파일이 있는 동안 그 지점에서 멈춘다.
	if dir := os.Getenv("LIFTOFF_TEST_HOLD_DIR"); dir != "" {
		logger.Warn("test hold points are enabled: commands stop while a hold file exists", "dir", dir)
		a.Hold = func(ctx context.Context, point string) {
			for ctx.Err() == nil {
				if _, err := os.Stat(filepath.Join(dir, point)); err != nil {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
	}

}
