// Package dockerrt는 Docker Engine으로 이미지를 만들고 컨테이너를 띄운다.
package dockerrt

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/deploy"
)

const (
	// LabelAppID와 LabelDeploymentID로 Liftoff가 만든 컨테이너를 찾는다.
	// 이름으로 찾지 않는 것은 Docker의 이름 필터가 부분 일치이기 때문이다.
	LabelAppID        = "dev.liftoff.app-id"
	LabelApp          = "dev.liftoff.app"
	LabelDeploymentID = "dev.liftoff.deployment-id"

	stopTimeoutSeconds = 10
)

// Runtime은 Docker 컨테이너를 띄우고 지운다. deploy.Runtime을 구현한다.
type Runtime struct {
	cli     *client.Client
	network string
}

// NewRuntime은 컨테이너를 network에 붙여 띄우는 Runtime을 만든다.
// 프록시가 컨테이너 이름으로 대상을 찾으려면 프록시와 같은 네트워크여야 한다.
func NewRuntime(cli *client.Client, network string) *Runtime {
	return &Runtime{cli: cli, network: network}
}

var _ deploy.Runtime = (*Runtime)(nil)

// Start는 컨테이너를 만들어 띄운다. 프로세스가 비정상 종료되면 Docker가 다시 시작한다.
func (r *Runtime) Start(ctx context.Context, spec deploy.ContainerSpec) error {
	_, err := r.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: spec.Name,
		Config: &container.Config{
			Image: spec.Image,
			Labels: map[string]string{
				LabelAppID:        strconv.FormatInt(spec.AppID, 10),
				LabelApp:          spec.AppName,
				LabelDeploymentID: strconv.FormatInt(spec.DeploymentID, 10),
			},
		},
		HostConfig: &container.HostConfig{
			NetworkMode:   container.NetworkMode(r.network),
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		},
	})
	if err != nil {
		return definite(err, "create container %s", spec.Name)
	}
	if _, err := r.cli.ContainerStart(ctx, spec.Name, client.ContainerStartOptions{}); err != nil {
		return definite(err, "start container %s", spec.Name)
	}
	return nil
}

// Remove는 컨테이너를 멈추고 지운다. 이미 없으면 성공이다.
// 일시 정지된 컨테이너는 종료 신호 없이 바로 지운다. 멈추려고 하면 Docker가 신호를 전하려고 정지를 풀어,
// 끝나기 전에 헬스체크에 응답할 수 있다(끝났는지 모르는 전환을 막으려고 정지해 둔 컨테이너다).
func (r *Runtime) Remove(ctx context.Context, name string) error {
	info, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", name, err)
	}
	if info.Container.State == nil || !info.Container.State.Paused {
		timeout := stopTimeoutSeconds
		if _, err := r.cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &timeout}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("stop container %s: %w", name, err)
		}
	}
	if _, err := r.cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove container %s: %w", name, err)
	}
	return nil
}

// Pause는 컨테이너의 프로세스를 일시 정지한다. 이미 정지돼 있거나 컨테이너가 없으면 성공이다(어느 쪽이든 응답하지 못한다).
// 멈춰 있는 컨테이너는 오류다. 재시작 정책으로 다시 뜰 수 있어서다.
func (r *Runtime) Pause(ctx context.Context, name string) error {
	_, err := r.cli.ContainerPause(ctx, name, client.ContainerPauseOptions{})
	if err == nil || errdefs.IsNotFound(err) || r.paused(ctx, name) == pausedYes {
		return nil
	}
	return fmt.Errorf("pause container %s: %w", name, err)
}

// Unpause는 일시 정지를 푼다. 정지돼 있지 않으면 성공이다. 컨테이너가 없으면 오류다.
func (r *Runtime) Unpause(ctx context.Context, name string) error {
	_, err := r.cli.ContainerUnpause(ctx, name, client.ContainerUnpauseOptions{})
	if err == nil || r.paused(ctx, name) == pausedNo {
		return nil
	}
	return fmt.Errorf("unpause container %s: %w", name, err)
}

type pausedState int

const (
	pausedUnknown pausedState = iota
	pausedYes
	pausedNo
)

// paused는 Docker가 정지·해제를 오류로 답했을 때, 오류 문구 대신 컨테이너의 현재 상태로 성공 여부를 판단하려고 읽는다.
// 컨테이너가 없거나 읽지 못하면 알 수 없다.
func (r *Runtime) paused(ctx context.Context, name string) pausedState {
	info, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil || info.Container.State == nil {
		return pausedUnknown
	}
	if info.Container.State.Paused {
		return pausedYes
	}
	return pausedNo
}

// List는 Liftoff가 만든 그 앱의 컨테이너 이름을 돌려준다(멈춘 것 포함).
// 앱 ID와 앱 이름 라벨이 둘 다 맞는 것만 고른다. 한 Docker 엔진을 다른 Liftoff DB와 함께 쓰면 앱 ID가 겹칠 수 있어서다.
func (r *Runtime) List(ctx context.Context, appID int64, appName string) ([]string, error) {
	res, err := r.cli.ContainerList(ctx, client.ContainerListOptions{
		All: true,
		Filters: make(client.Filters).Add("label",
			LabelAppID+"="+strconv.FormatInt(appID, 10),
			LabelApp+"="+appName),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers of %s: %w", appName, err)
	}
	names := make([]string, 0, len(res.Items))
	for _, c := range res.Items {
		// 필터가 무시되는 경우에 대비해 라벨을 다시 확인한다. 다른 컨테이너를 지우는 것보다 남기는 쪽이 안전하다.
		if c.Labels[LabelAppID] != strconv.FormatInt(appID, 10) || c.Labels[LabelApp] != appName || len(c.Names) == 0 {
			continue
		}
		names = append(names, strings.TrimPrefix(c.Names[0], "/"))
	}
	return names, nil
}

// definite는 Docker가 요청을 거절한 오류(이미지 없음, 이름 충돌, 잘못된 설정)를 확실한 실패로 바꾼다.
// 연결 오류처럼 요청이 처리됐는지 알 수 없는 오류는 그대로 돌려준다.
func definite(err error, format string, args ...any) error {
	what := fmt.Sprintf(format, args...)
	if errdefs.IsNotFound(err) || errdefs.IsConflict(err) || errdefs.IsInvalidArgument(err) {
		return deploy.Failf("%s: %v", what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}
