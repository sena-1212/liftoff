// Package dockerrt는 Docker Engine으로 이미지를 만들고 컨테이너를 띄운다.
package dockerrt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/agent"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

const (
	// Liftoff가 만든 컨테이너를 찾는 라벨. Docker의 이름 필터는 부분 일치라 쓰지 않는다.
	LabelAppID        = "dev.liftoff.app-id"
	LabelApp          = "dev.liftoff.app"
	LabelDeploymentID = "dev.liftoff.deployment-id"
)

// Runtime은 Docker 컨테이너를 띄우고 지운다. deploy.Runtime을 구현한다.
type Runtime struct {
	cli            *client.Client
	proxyContainer string
	limits         Limits
	log            *slog.Logger
	RegistryConfig string
	// 켜면 앱 컨테이너에서 no-new-privileges를 끈다.
	AllowPrivilegeEscalation bool
}

// Limits는 앱 컨테이너 하나의 자원 한도다.
type Limits struct {
	Memory   int64
	NanoCPUs int64
	Pids     int64
}

func NewRuntime(cli *client.Client, proxyContainer string, limits Limits, log *slog.Logger) *Runtime {
	return &Runtime{cli: cli, proxyContainer: proxyContainer, limits: limits, log: log}
}

var _ deploy.Runtime = (*Runtime)(nil)

// Start는 컨테이너를 만들어 띄운다. 프로세스가 비정상 종료되면 Docker가 다시 시작한다.
func (r *Runtime) Start(ctx context.Context, spec deploy.ContainerSpec) error {
	appID := strconv.FormatInt(spec.AppID, 10)
	networkID, err := r.appNetwork(ctx, appID, spec.AppName)
	if err != nil {
		failure := deploy.Failf("prepare app network for %s: %v", spec.AppName, err)
		failure.Interrupted = errors.Is(ctx.Err(), context.Canceled)
		return failure
	}
	// 옛 서버는 포트를 보내지 않는다. 이때는 이미지의 기본값을 쓴다.
	var env []string
	if spec.Port > 0 {
		env = []string{"PORT=" + strconv.Itoa(spec.Port)}
	}
	for _, v := range spec.Env {
		// PORT는 배포가 고정한 포트로 한 번만 준다.
		if v.Name != "PORT" || spec.Port <= 0 {
			env = append(env, v.Name+"="+v.Value)
		}
	}
	var securityOpt []string
	if !r.AllowPrivilegeEscalation {
		securityOpt = []string{"no-new-privileges"}
	}
	created, err := r.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: spec.Name,
		Config: &container.Config{
			Image: spec.Image,
			Env:   env,
			Labels: resourceLabels(map[string]string{
				LabelAppID:        appID,
				LabelApp:          spec.AppName,
				LabelDeploymentID: strconv.FormatInt(spec.DeploymentID, 10),
			}),
		},
		HostConfig: &container.HostConfig{
			SecurityOpt:   securityOpt,
			NetworkMode:   container.NetworkMode(networkID),
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			Resources: container.Resources{
				Memory: r.limits.Memory, MemorySwap: r.limits.Memory,
				NanoCPUs: r.limits.NanoCPUs, PidsLimit: &r.limits.Pids,
			},
		},
	})
	if err != nil {
		// 네트워크가 사라져도 404가 온다. 로컬 이미지까지 없을 때만 복원을 끝낸다.
		if errdefs.IsNotFound(err) && !strings.Contains(spec.Image, "@sha256:") {
			if _, inspectErr := r.cli.ImageInspect(ctx, spec.Image); errdefs.IsNotFound(inspectErr) {
				return &deploy.Failure{Reason: agent.ErrImageMissing.Error(), Permanent: true}
			}
		}
		if strings.Contains(err.Error(), "no command specified") {
			return deploy.Failf("no start command specified").WithCode(deploy.StartFailed)
		}
		if errdefs.IsConflict(err) {
			// 앞 시도가 남긴 컨테이너와 이름이 겹친다. 지우고 다시 띄우면 된다.
			failure := deploy.Failf("create container %s: %v", spec.Name, err)
			failure.Interrupted = true
			return failure
		}
		return definite(err, "create container %s", spec.Name)
	}
	for _, warning := range created.Warnings {
		r.log.Warn("docker container create warning", "container", spec.Name, "warning", warning)
	}
	if _, err := r.cli.ContainerStart(ctx, spec.Name, client.ContainerStartOptions{}); err != nil {
		if strings.Contains(err.Error(), "unable to start container process") || strings.Contains(err.Error(), "exec format error") {
			return deploy.Failf("could not execute image command").WithCode(deploy.StartFailed)
		}
		return definite(err, "start container %s", spec.Name)
	}
	return nil
}

func appLabelFilters(appID, appName string) client.Filters {
	return make(client.Filters).Add("label", LabelAppID+"="+appID, LabelApp+"="+appName)
}

// appNetworks는 앱 ID와 이름 라벨이 모두 맞는 네트워크다. 필터가 무시되는 경우에 대비해 다시 확인한다.
func (r *Runtime) appNetworks(ctx context.Context, appID, appName string) ([]network.Summary, error) {
	networks, err := r.cli.NetworkList(ctx, client.NetworkListOptions{Filters: appLabelFilters(appID, appName)})
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	var matched []network.Summary
	for _, net := range networks.Items {
		if net.Labels[LabelAppID] == appID && net.Labels[LabelApp] == appName {
			matched = append(matched, net)
		}
	}
	return matched, nil
}

func (r *Runtime) findAppNetwork(ctx context.Context, appID, appName string) (string, error) {
	networks, err := r.appNetworks(ctx, appID, appName)
	if err != nil || len(networks) == 0 {
		return "", err
	}
	return networks[0].ID, nil
}

var _ agent.AppResources = (*Runtime)(nil)

// AppNetworks는 앱의 네트워크 이름을 돌려준다.
func (r *Runtime) AppNetworks(ctx context.Context, appID int64, appName string) ([]string, error) {
	networks, err := r.appNetworks(ctx, strconv.FormatInt(appID, 10), appName)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(networks))
	for _, net := range networks {
		names = append(names, net.Name)
	}
	return names, nil
}

// RemoveAppNetworks는 앱의 네트워크에서 프록시를 떼고 지운다. 이미 없으면 성공이다.
// 앱의 컨테이너가 아직 연결돼 있으면 Docker가 거절한다.
func (r *Runtime) RemoveAppNetworks(ctx context.Context, appID int64, appName string) error {
	networks, err := r.appNetworks(ctx, strconv.FormatInt(appID, 10), appName)
	if err != nil {
		return err
	}
	for _, net := range networks {
		proxy, err := r.cli.ContainerInspect(ctx, r.proxyContainer, client.ContainerInspectOptions{})
		switch {
		case errdefs.IsNotFound(err): // 프록시가 없으면 뗄 것도 없다
		case err != nil:
			return fmt.Errorf("inspect proxy %s: %w", r.proxyContainer, err)
		case attachedTo(proxy, net.ID, net.Name):
			if _, err := r.cli.NetworkDisconnect(ctx, net.ID, client.NetworkDisconnectOptions{Container: proxy.Container.ID}); err != nil {
				// 다른 명령이 먼저 뗐을 수 있어 실제 연결 상태로 판단한다.
				current, inspectErr := r.cli.ContainerInspect(ctx, r.proxyContainer, client.ContainerInspectOptions{})
				if inspectErr != nil || attachedTo(current, net.ID, net.Name) {
					return fmt.Errorf("detach proxy %s from network %s: %w", r.proxyContainer, net.Name, err)
				}
			}
		}
		if _, err := r.cli.NetworkRemove(ctx, net.ID, client.NetworkRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("remove network %s: %w", net.Name, err)
		}
	}
	return nil
}

func (r *Runtime) appNetwork(ctx context.Context, appID, appName string) (string, error) {
	id, err := r.findAppNetwork(ctx, appID, appName)
	if err != nil || id != "" {
		return id, err
	}
	name := fmt.Sprintf("liftoff-app-%s-%s", appID, appName)
	created, err := r.cli.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Driver: "bridge",
		Labels: resourceLabels(map[string]string{LabelAppID: appID, LabelApp: appName}),
	})
	if errdefs.IsConflict(err) {
		// 동시에 만든 네트워크라도 라벨이 맞을 때만 쓴다.
		id, lookupErr := r.findAppNetwork(ctx, appID, appName)
		if lookupErr != nil || id != "" {
			return id, lookupErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("create network %s: %w", name, err)
	}
	if created.ID == "" {
		return "", fmt.Errorf("network %s was created without an ID", name)
	}
	return created.ID, nil
}

// EnsureProxyAttached는 프록시를 대상 컨테이너의 앱 네트워크에 붙인다.
func (r *Runtime) EnsureProxyAttached(ctx context.Context, name string) error {
	target, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", name, err)
	}
	if target.Container.NetworkSettings == nil {
		return nil
	}
	for networkName, endpoint := range target.Container.NetworkSettings.Networks {
		ref := networkName
		if endpoint != nil && endpoint.NetworkID != "" {
			ref = endpoint.NetworkID
		}
		net, err := r.cli.NetworkInspect(ctx, ref, client.NetworkInspectOptions{})
		if err != nil {
			return fmt.Errorf("inspect network %s: %w", ref, err)
		}
		if net.Network.Labels[LabelAppID] == "" || net.Network.Labels[LabelApp] == "" {
			continue
		}
		if err := r.attachProxy(ctx, net.Network.ID, networkName); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) attachProxy(ctx context.Context, networkID, networkName string) error {
	proxy, err := r.cli.ContainerInspect(ctx, r.proxyContainer, client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect proxy %s: %w", r.proxyContainer, err)
	}
	if attachedTo(proxy, networkID, networkName) {
		return nil
	}
	if _, err := r.cli.NetworkConnect(ctx, networkID, client.NetworkConnectOptions{Container: proxy.Container.ID}); err != nil {
		// 다른 명령이 먼저 붙였을 수 있어 실제 연결 상태로 판단한다.
		current, inspectErr := r.cli.ContainerInspect(ctx, r.proxyContainer, client.ContainerInspectOptions{})
		if inspectErr != nil || !attachedTo(current, networkID, networkName) {
			return fmt.Errorf("attach proxy %s to network %s: %w", r.proxyContainer, networkID, err)
		}
	}
	return nil
}

func attachedTo(info client.ContainerInspectResult, networkID, networkName string) bool {
	if info.Container.NetworkSettings != nil {
		for name, endpoint := range info.Container.NetworkSettings.Networks {
			if endpoint != nil && (endpoint.NetworkID == networkID ||
				(endpoint.NetworkID == "" && name == networkName)) {
				return true
			}
		}
	}
	return false
}

// appImages는 앱 ID와 이름 라벨이 모두 맞는 이미지다. 필터가 무시되는 경우에 대비해 다시 확인한다.
func (r *Runtime) appImages(ctx context.Context, appID int64, appName string) ([]image.Summary, error) {
	id := strconv.FormatInt(appID, 10)
	images, err := r.cli.ImageList(ctx, client.ImageListOptions{All: true, Filters: appLabelFilters(id, appName)})
	if err != nil {
		return nil, err
	}
	var matched []image.Summary
	for _, img := range images.Items {
		if img.Labels[LabelAppID] == id && img.Labels[LabelApp] == appName {
			matched = append(matched, img)
		}
	}
	return matched, nil
}

// PlanImagePrune은 허락을 받기 전에 지울 이미지의 ID를 정한다.
func (r *Runtime) PlanImagePrune(ctx context.Context, appID int64, appName string, keep []string) (func(context.Context) (protocol.PruneResult, error), error) {
	images, err := r.appImages(ctx, appID, appName)
	if err != nil {
		return nil, deploy.Failf("cannot list images of %s: %v", appName, err)
	}
	var candidates []image.Summary
	for _, img := range images {
		kept := slices.Contains(keep, img.ID) || slices.ContainsFunc(img.RepoDigests, func(ref string) bool {
			return slices.Contains(keep, ref)
		})
		if !kept {
			candidates = append(candidates, img)
		}
	}
	return func(ctx context.Context) (protocol.PruneResult, error) {
		return r.pruneImages(ctx, appName, candidates)
	}, nil
}

// AppImages는 앱의 이미지를 돌려준다. 외부 태그나 컨테이너 때문에 지우지 못한 것도 들어 있다.
func (r *Runtime) AppImages(ctx context.Context, appID int64, appName string) ([]string, error) {
	images, err := r.appImages(ctx, appID, appName)
	if err != nil {
		return nil, fmt.Errorf("list images of %s: %w", appName, err)
	}
	ids := make([]string, 0, len(images))
	for _, img := range images {
		ids = append(ids, img.ID)
	}
	return ids, nil
}

// RemoveAppImages는 앱의 이미지를 지운다. 컨테이너가 쓰거나 Liftoff가 붙이지 않은 태그가 있는 이미지는 남긴다.
func (r *Runtime) RemoveAppImages(ctx context.Context, appID int64, appName string) error {
	images, err := r.appImages(ctx, appID, appName)
	if err != nil {
		return fmt.Errorf("list images of %s: %w", appName, err)
	}
	_, err = r.pruneImages(ctx, appName, images)
	return err
}

func (r *Runtime) pruneImages(ctx context.Context, appName string, candidates []image.Summary) (protocol.PruneResult, error) {
	res := protocol.PruneResult{Removed: []string{}, InUse: []string{}}
	containers, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return res, deploy.Failf("cannot list containers for image pruning: %v", err)
	}
	inUse := make(map[string]bool, len(containers.Items))
	for _, c := range containers.Items {
		inUse[c.ImageID] = true
	}
	for _, img := range candidates {
		if inUse[img.ID] || hasForeignTag(appName, img) {
			res.InUse = append(res.InUse, img.ID)
			continue
		}
		removed, err := r.removeImage(ctx, appName, img)
		switch {
		case removed:
			res.Removed = append(res.Removed, img.ID)
		case errdefs.IsConflict(err):
			res.InUse = append(res.InUse, img.ID)
			r.log.Warn("docker refused image deletion due to a conflict", "image", img.ID, "error", err)
		case err != nil:
			r.log.Warn("could not remove docker image", "image", img.ID, "error", err)
			if pruneExpired(ctx) {
				return res, nil
			}
		}
	}
	return res, nil
}

// isLiftoffTag는 이 앱의 Liftoff 저장소(liftoff-<앱>) 태그인지다.
func isLiftoffTag(appName, ref string) bool {
	i := strings.LastIndex(ref, ":")
	return i >= 0 && ref[:i] == "liftoff-"+appName
}

// hasForeignTag는 Liftoff가 만들지 않은 태그가 있는지다. 그런 이미지는 지우지 않는다.
func hasForeignTag(appName string, img image.Summary) bool {
	for _, ref := range img.RepoTags {
		// containerd 이미지 저장소는 다이제스트 참조도 RepoTags에 넣는다.
		if slices.Contains(img.RepoDigests, ref) {
			continue
		}
		if ref != "<none>:<none>" && !isLiftoffTag(appName, ref) {
			return true
		}
	}
	return false
}

// removeImage는 Liftoff 태그와 다이제스트를 먼저 떼고 이미지를 지운다.
func (r *Runtime) removeImage(ctx context.Context, appName string, img image.Summary) (bool, error) {
	var refs []string
	for _, tag := range img.RepoTags {
		if isLiftoffTag(appName, tag) {
			refs = append(refs, tag)
		}
	}
	refs = append(refs, img.RepoDigests...)
	for _, ref := range append(refs, img.ID) {
		if pruneExpired(ctx) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			return false, context.DeadlineExceeded
		}
		deleted, err := r.cli.ImageRemove(ctx, ref, client.ImageRemoveOptions{})
		if errdefs.IsNotFound(err) {
			if ref == img.ID {
				r.log.Debug("docker image already absent", "image", img.ID)
				return false, nil
			}
			continue
		}
		if err != nil {
			return false, err
		}
		// 마지막 참조를 떼면 Docker가 이미지까지 지울 수 있다.
		for _, item := range deleted.Items {
			if item.Deleted == img.ID {
				return true, nil
			}
		}
	}
	return false, fmt.Errorf("docker did not confirm image deletion")
}

func pruneExpired(ctx context.Context) bool {
	deadline, hasDeadline := ctx.Deadline()
	// 절전 중에 단조 시계가 멈춰도 허락 시간이 지난 뒤에는 지우지 않는다.
	return ctx.Err() != nil || (hasDeadline && !time.Now().Round(0).Before(deadline.Round(0)))
}

// Remove는 컨테이너를 멈추고 지운다. 이미 없으면 성공이다.
// 일시 정지된 컨테이너는 바로 지운다. 멈추려고 하면 정지가 풀려 헬스체크에 응답할 수 있다.
// 그사이 같은 이름으로 새로 띄운 컨테이너를 지우지 않게, 처음 조회한 ID로 멈추고 지운다.
func (r *Runtime) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	info, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", name, err)
	}
	id := info.Container.ID
	if info.Container.State == nil || !info.Container.State.Paused {
		stop := deploy.ResolveRemoveOptions(opts).StopTimeout
		if stop <= 0 {
			stop = deploy.DefaultStopTimeout
		}
		timeout := int((stop + time.Second - 1) / time.Second) // 초 단위로 올린다. 0초는 바로 강제 종료다
		if _, err := r.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("stop container %s: %w", name, err)
		}
	}
	if _, err := r.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove container %s: %w", name, err)
	}
	return nil
}

// Pause는 컨테이너를 일시 정지한다. 이미 정지했거나 없으면 성공이다.
// 멈춰 있으면 재시작 정책으로 다시 뜰 수 있어 오류다.
func (r *Runtime) Pause(ctx context.Context, name string) error {
	_, err := r.cli.ContainerPause(ctx, name, client.ContainerPauseOptions{})
	if err == nil || errdefs.IsNotFound(err) || r.paused(ctx, name) == pausedYes {
		return nil
	}
	return fmt.Errorf("pause container %s: %w", name, err)
}

// Unpause는 일시 정지를 푼다. 정지돼 있지 않으면 성공이고, 컨테이너가 없으면 오류다.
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

// paused는 Docker가 정지·해제를 오류로 답했을 때 실제 상태를 읽는다. 없거나 읽지 못하면 알 수 없음이다.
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

// State는 컨테이너의 상태를 Liftoff의 값으로 돌려준다. 없으면 protocol.ContainerMissing이다.
func (r *Runtime) State(ctx context.Context, name string) (string, error) {
	info, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return protocol.ContainerMissing, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect container %s: %w", name, err)
	}
	if info.Container.State == nil {
		return "", fmt.Errorf("inspect container %s: no state", name)
	}
	return containerState(info.Container.State.Status), nil
}

// containerState는 Docker의 상태를 Liftoff의 값으로 바꾼다. 다시 시작할 수 있는 created와 exited만 멈춤이다.
// Docker가 새로 더한 상태는 그대로 돌려준다.
func containerState(status container.ContainerState) string {
	switch status {
	case container.StateRunning:
		return protocol.ContainerRunning
	case container.StatePaused:
		return protocol.ContainerPaused
	case container.StateRestarting:
		return protocol.ContainerRestarting
	case container.StateCreated, container.StateExited:
		return protocol.ContainerStopped
	case container.StateDead:
		return protocol.ContainerDead
	case container.StateRemoving:
		return protocol.ContainerRemoving
	default:
		return string(status)
	}
}

// StartStopped는 멈춘 컨테이너를 만들 때의 설정 그대로 시작한다.
// 시작 요청은 Docker 안에서 동기로 끝나므로 500도 확실한 실패다. 결과를 모른다고 하면 배포가 계속 막힌다.
func (r *Runtime) StartStopped(ctx context.Context, name string) error {
	if _, err := r.cli.ContainerStart(ctx, name, client.ContainerStartOptions{}); err != nil {
		if errdefs.IsInternal(err) {
			return deploy.Failf("start container %s: %v", name, err)
		}
		return definite(err, "start container %s", name)
	}
	return nil
}

var _ agent.ContainerStates = (*Runtime)(nil)

// List는 앱의 컨테이너 이름을 돌려준다(멈춘 것 포함).
// 한 Docker를 다른 Liftoff DB와 함께 쓰면 앱 ID가 겹칠 수 있어 이름 라벨도 본다.
func (r *Runtime) List(ctx context.Context, appID int64, appName string) ([]string, error) {
	id := strconv.FormatInt(appID, 10)
	res, err := r.cli.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: appLabelFilters(id, appName),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers of %s: %w", appName, err)
	}
	names := make([]string, 0, len(res.Items))
	for _, c := range res.Items {
		// 필터가 무시되는 경우에 대비해 라벨을 다시 확인한다.
		if c.Labels[LabelAppID] != id || c.Labels[LabelApp] != appName || len(c.Names) == 0 {
			continue
		}
		names = append(names, strings.TrimPrefix(c.Names[0], "/"))
	}
	return names, nil
}

var _ agent.AppLister = (*Runtime)(nil)

// ListApps는 머신에 컨테이너가 있는 Liftoff 앱 전체와 컨테이너의 상태를 돌려준다. 앱 수와 상관없이 세 번 조회한다.
func (r *Runtime) ListApps(ctx context.Context) ([]protocol.AppState, error) {
	labeled := make(client.Filters).Add("label", LabelAppID, LabelApp)
	containers, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: labeled})
	if err != nil {
		return nil, fmt.Errorf("list app containers: %w", err)
	}
	networks, err := r.cli.NetworkList(ctx, client.NetworkListOptions{Filters: labeled})
	if err != nil {
		return nil, fmt.Errorf("list app networks: %w", err)
	}
	proxy, err := r.cli.ContainerInspect(ctx, r.proxyContainer, client.ContainerInspectOptions{})
	if err != nil {
		return nil, fmt.Errorf("inspect proxy %s: %w", r.proxyContainer, err)
	}
	detached := map[string]bool{} // 프록시가 붙지 않은 앱 네트워크
	for _, net := range networks.Items {
		if net.Labels[LabelAppID] != "" && net.Labels[LabelApp] != "" && !attachedTo(proxy, net.ID, net.Name) {
			detached[net.ID] = true
		}
	}
	apps := []protocol.AppState{}
	index := map[string]int{}
	for _, c := range containers.Items {
		id, err := strconv.ParseInt(c.Labels[LabelAppID], 10, 64)
		name := c.Labels[LabelApp]
		if err != nil || name == "" || len(c.Names) == 0 {
			continue
		}
		key := c.Labels[LabelAppID] + "/" + name
		i, ok := index[key]
		if !ok {
			i = len(apps)
			index[key] = i
			apps = append(apps, protocol.AppState{ID: id, Name: name})
		}
		app := &apps[i]
		app.Containers = append(app.Containers, protocol.ContainerState{Name: strings.TrimPrefix(c.Names[0], "/"), State: containerState(c.State)})
		if c.NetworkSettings != nil {
			for _, endpoint := range c.NetworkSettings.Networks {
				app.ProxyDetached = app.ProxyDetached || endpoint != nil && detached[endpoint.NetworkID]
			}
		}
	}
	return apps, nil
}

// definite는 Docker가 거절한 오류를 확실한 실패로 바꾼다. 처리됐는지 모르는 오류는 그대로 돌려준다.
func definite(err error, format string, args ...any) error {
	what := fmt.Sprintf(format, args...)
	if errdefs.IsNotFound(err) || errdefs.IsConflict(err) || errdefs.IsInvalidArgument(err) {
		return deploy.Failf("%s: %v", what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}
