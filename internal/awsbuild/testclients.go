//go:build liftoff_test

package awsbuild

import (
	"log/slog"
	"time"
)

// NewWithClients는 시험 빌드에만 있다. 다른 패키지의 시험이 CodeBuild·ECR SDK 가짜를 연결한 실제 Builder로
// 배포 흐름을 끝까지 돌릴 때 쓴다. 설정 확인은 New와 같다.
func NewWithClients(builds buildAPI, images imageAPI, region, project, appRegistry string, timeout time.Duration, log *slog.Logger, opts ...Option) (*Builder, error) {
	reg, err := parseRegistry(appRegistry, region)
	if err != nil {
		return nil, err
	}
	b := &Builder{builds: builds, images: images, log: log, project: project, registry: reg, timeout: timeout}
	for _, opt := range opts {
		if err := opt(b); err != nil {
			return nil, err
		}
	}
	return b, nil
}
