package dockerrt

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/autobuild"
	"github.com/sena-1212/liftoff/internal/deploy"
)

// autoRunner는 자동 빌드의 docker 명령을 에이전트에서 실행한다.
type autoRunner struct {
	b       *Builder
	log     deploy.BuildLog
	secrets []string
}

func (r *autoRunner) Docker(ctx context.Context, logged bool, timeout time.Duration, args ...string) (autobuild.Result, error) {
	c := command{secrets: r.secrets}
	if logged {
		c.log = r.log
	}
	result, err := r.b.exec(ctx, c, timeout, "", "docker", args...)
	if ctx.Err() != nil {
		return result, fmt.Errorf("automatic build interrupted: %w", ctx.Err())
	}
	return result, err
}

func (r *autoRunner) Log(text string) string {
	if r.log != nil {
		_, _ = r.log.Write([]byte(text + "\n"))
	}
	secrets := r.b.Secrets()
	for _, value := range r.secrets {
		secrets.Add(value)
	}
	summary := deploy.NewLogStream(secrets, nil)
	_, _ = summary.Write([]byte(text))
	return summary.Summary()
}

// cacheKey는 앱의 캐시 폴더 이름이다. Dockerfile은 아무 이름의 캐시 폴더나 읽을 수 있으므로 앱 ID에서 짐작할 수 없게 만든다.
func (b *Builder) cacheKey(appID int64) string {
	mac := hmac.New(sha256.New, []byte(b.SecretEnv["LIFTOFF_AGENT_TOKEN"]))
	_, _ = mac.Write([]byte("autobuild-cache:" + strconv.FormatInt(appID, 10)))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

const intermediateRepository = "liftoff-auto-build"

func (b *Builder) intermediatePrefix() string {
	sum := sha256.Sum256([]byte(b.Scope))
	return intermediateRepository + ":" + hex.EncodeToString(sum[:6]) + "-"
}

func (b *Builder) intermediateImage(deploymentID int64, suffix string) string {
	return fmt.Sprintf("%s%d-%s", b.intermediatePrefix(), deploymentID, suffix)
}

// RemoveIntermediateImages는 앞서 죽은 에이전트가 남긴 자동 빌드의 중간 이미지를 지운다. 빌드를 받기 전에 부른다.
func (b *Builder) RemoveIntermediateImages(ctx context.Context) error {
	out, err := b.query(ctx, "docker", "image", "ls", "--format", "{{.Repository}}:{{.Tag}}", intermediateRepository)
	if err != nil {
		return fmt.Errorf("list intermediate images: %w", err)
	}
	var failed []error
	for _, image := range strings.Fields(string(out)) {
		if !strings.HasPrefix(image, b.intermediatePrefix()) {
			continue
		}
		if _, err := b.query(ctx, "docker", "image", "rm", "--force", image); err != nil {
			failed = append(failed, fmt.Errorf("remove an intermediate image: %w", err))
		}
	}
	return errors.Join(failed...)
}
