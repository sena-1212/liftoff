//go:build liftoff_test

package awsbuild

import (
	"log/slog"
	"time"
)

// NewWithClients는 가짜 CodeBuild·ECR을 연결한 Builder다. 시험 빌드에만 있다.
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
