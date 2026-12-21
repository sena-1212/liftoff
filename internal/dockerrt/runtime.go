// Package dockerrt는 Docker Engine으로 이미지를 만들고 컨테이너를 띄운다.
package dockerrt

import (
	"context"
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
	// LabelAppID와 LabelDeploymentID로 Liftoff가 만든 컨테이너를 찾는다.
	// 이름으로 찾지 않는 것은 Docker의 이름 필터가 부분 일치이기 때문이다.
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
	// AllowPrivilegeEscalation은 운영팀이 머신의 앱 컨테이너에서 no-new-privileges를 끌 때만 켠다.
	AllowPrivilegeEscalation bool
}

// Limits는 개별 앱 컨테이너에 적용할 자원 한도다.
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
		return deploy.Failf("prepare app network for %s: %v", spec.AppName, err)
	}
	// 옛 서버는 포트를 보내지 않는다. 이때는 이미지의 기본값을 유지한다.
	var env []string
	if spec.Port > 0 {
		env = []string{"PORT=" + strconv.Itoa(spec.Port)}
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

// appNetworks는 앱 ID와 앱 이름 라벨이 둘 다 맞는 네트워크다. 필터가 무시되는 경우에 대비해 라벨을 다시 확인한다.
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

// AppNetworks는 그 앱의 네트워크 이름을 돌려준다.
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

// RemoveAppNetworks는 그 앱의 네트워크를 지운다. Docker는 컨테이너가 연결된 네트워크를 지우지 않으므로 프록시를 그
// 네트워크에서만 먼저 뗀다. 프록시의 다른 앱 네트워크 연결은 건드리지 않는다. 앱의 컨테이너가 아직 연결돼 있으면
// Docker가 거절하고, 호출한 쪽이 컨테이너를 지운 뒤 다시 부른다. 네트워크가 이미 없으면 성공이다.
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
				// 다른 명령이 먼저 뗐으면 Docker의 오류 문구 대신 실제 연결 상태로 판단한다.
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
		// 동시에 만든 네트워크라도 라벨이 맞을 때만 사용한다.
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

// EnsureProxyAttached는 프록시가 대상 컨테이너의 앱 네트워크에 닿게 한다.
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
		// 다른 명령이 먼저 붙였으면 Docker의 오류 문구 대신 실제 연결 상태로 판단한다.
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

// appImages는 앱 ID와 앱 이름 라벨이 둘 다 맞는 이미지다. 필터가 무시되는 경우에 대비해 라벨을 다시 확인한다.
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

// PlanImagePrune은 허락을 받기 전에 삭제 후보의 ID를 정한다.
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

// AppImages는 앱 라벨이 맞으면 외부 태그나 사용 중인 컨테이너 때문에 지우지 못한 이미지도 알린다.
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

// RemoveAppImages는 그 앱의 이미지를 모두 지운다. 정리(prune)에서 남길 이미지가 없는 경우와 같다: 컨테이너가 쓰는 이미지와
// Liftoff가 붙이지 않은 태그가 있는 이미지는 지우지 않는다. 지우지 못한 것은 AppImages로 다시 읽으면 남아 있다.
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

// hasForeignTag는 운영팀이 붙인 것처럼 Liftoff가 만들지 않은 태그가 있는지다. 그런 이미지는 지우지 않는다.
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

// removeImage는 여러 참조가 붙은 이미지도 지울 수 있게 Liftoff 태그와 다이제스트를 먼저 뗀다.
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
		// 마지막 참조를 떼는 요청에서 Docker가 이미지 자체를 지울 수도 있다.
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
// 일시 정지된 컨테이너는 종료 신호 없이 바로 지운다. 멈추려고 하면 Docker가 신호를 전하려고 정지를 풀어,
// 끝나기 전에 헬스체크에 응답할 수 있다(끝났는지 모르는 전환을 막으려고 정지해 둔 컨테이너다).
// 종료 대기는 WithStopTimeout이 정한 시간이고, 정하지 않았으면 deploy.DefaultStopTimeout이다.
func (r *Runtime) Remove(ctx context.Context, name string, opts ...deploy.RemoveOption) error {
	info, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", name, err)
	}
	if info.Container.State == nil || !info.Container.State.Paused {
		stop := deploy.ResolveRemoveOptions(opts).StopTimeout
		if stop <= 0 {
			stop = deploy.DefaultStopTimeout
		}
		timeout := int((stop + time.Second - 1) / time.Second) // 초 단위로 올린다. 0초는 바로 강제 종료다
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

// State는 컨테이너의 상태를 Liftoff의 상태 값으로 돌려준다. 컨테이너가 없으면 protocol.ContainerMissing이다.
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

// containerState는 Docker의 컨테이너 상태를 Liftoff의 상태 값으로 바꾼다. 다시 시작할 수 있는 만들기만 한 것(created)과
// 끝난 것(exited)만 멈춤이다. 지우다 실패한 것(dead)은 지우는 것만 되고, 지우는 중인 것(removing)도 시작할 수 없다.
// Docker가 새로 더한 상태는 그대로 돌려준다(서버는 아무것도 하지 않는다).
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

// StartStopped는 멈춘 컨테이너를 만들 때의 설정(재시작 정책, 자원 한도, 네트워크) 그대로 시작한다.
// 시작 요청은 Docker 안에서 동기로 끝나므로, 데몬이 500으로 답했으면(포트 충돌, OCI 런타임 오류) 시작은 실패로 끝났다.
// 결과를 모른다고 알리면 서버가 그 앱의 배포를 계속 막으므로 확실한 실패로 알린다.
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

// List는 Liftoff가 만든 그 앱의 컨테이너 이름을 돌려준다(멈춘 것 포함).
// 앱 ID와 앱 이름 라벨이 둘 다 맞는 것만 고른다. 한 Docker 엔진을 다른 Liftoff DB와 함께 쓰면 앱 ID가 겹칠 수 있어서다.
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
		// 필터가 무시되는 경우에 대비해 라벨을 다시 확인한다. 다른 컨테이너를 지우는 것보다 남기는 쪽이 안전하다.
		if c.Labels[LabelAppID] != id || c.Labels[LabelApp] != appName || len(c.Names) == 0 {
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
