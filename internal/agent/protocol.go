// Package agent는 머신에서 도는 Liftoff 에이전트다. 서버로 나가는 연결만 써서 명령을 가져가고,
// Docker와 프록시로 실행한 뒤 결과를 보낸다.
package agent

import (
	"encoding/json"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 아래는 서버와 에이전트가 주고받는 메시지다. 서버의 API 핸들러도 이 타입을 쓴다.

// PollRequest는 명령을 가져가는 요청이다.
type PollRequest struct {
	InstanceID string   `json:"instance_id"` // 에이전트 프로세스마다 새로 만드는 값
	Running    []string `json:"running"`     // 지금 실행 중인 명령 ID
	// Capacity는 에이전트가 지금 더 받을 수 있는 명령 수다. 비어 있으면(옛 에이전트) 서버가 한도를 모른다.
	Capacity *Capacity `json:"capacity,omitempty"`
}

// Capacity는 에이전트의 남은 자리다.
type Capacity struct {
	Commands int `json:"commands"` // 더 받을 수 있는 명령 수
	Builds   int `json:"builds"`   // 더 받을 수 있는 빌드 수
}

// PollResponse는 새로 전달하는 명령이다.
type PollResponse struct {
	Commands []CommandMessage `json:"commands"`
}

// CommandMessage는 명령 한 건이다.
type CommandMessage struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

// GrantRequest는 컨테이너 실행·전환·삭제를 시작해도 되는지 묻는 요청이다.
type GrantRequest struct {
	InstanceID string          `json:"instance_id"`
	Handle     string          `json:"handle,omitempty"`
	Info       json.RawMessage `json:"info,omitempty"`
}

// GrantResponse는 실행 시작을 허락했는지다.
type GrantResponse struct {
	Granted bool `json:"granted"`
}

// ResultRequest는 명령의 결과다.
type ResultRequest struct {
	InstanceID string          `json:"instance_id"`
	Outcome    string          `json:"outcome"` // ok, failed, unknown
	Reason     string          `json:"reason,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
}

// 명령 종류. queue 패키지의 값과 같다.
const (
	KindBuild  = "build"
	KindStart  = "start"
	KindSwitch = "switch"
	KindRemove = "remove"
	// KindObserve는 전환 호출과 프록시의 현재 대상을 조회한다. 아무것도 바꾸지 않는다.
	KindObserve = "observe"
	// KindRegister는 프록시가 잃은 앱의 대상을 다시 등록한다. 전환과 같은 순서(준비, 허락, 시작, 조회)를 밟는다.
	KindRegister = "register"
	// KindSweep은 서버가 정해 보낸 앱의 남은 컨테이너를 지운다.
	KindSweep = "sweep"
	// KindAbort는 끝났는지 모르는 전환의 새 컨테이너를 일시 정지하고 프록시의 대상을 다시 읽어 결과를 확정한다.
	KindAbort = "abort"
	// KindPrune은 앱의 이미지 가운데 Keep에 없는 것을 지운다. sweep처럼 허락이 필요하다.
	KindPrune = "prune"
	// KindRestart는 멈춘 채 남은 서비스 중인 컨테이너를 다시 시작한다. 허락이 필요하다.
	KindRestart = "restart"
)

// 컨테이너 상태. 주기 점검이 서비스 중인 컨테이너를 읽은 값이고, DB와 운영자 API에 그대로 남는다.
const (
	ContainerRunning = "running"
	// ContainerStopped는 프로세스가 끝났는데 Docker가 다시 시작하지 않는 상태다(Docker의 exited, created. 데몬 비정상
	// 종료 뒤, 수동 정지 등). 다시 시작할 수 있는 것은 이 상태뿐이다.
	ContainerStopped = "stopped"
	// ContainerDead는 Docker가 지우다 실패한 상태다. Docker는 이 컨테이너를 지우는 것만 받는다.
	ContainerDead = "dead"
	// ContainerRemoving은 Docker가 지우는 중인 상태다.
	ContainerRemoving = "removing"
	// ContainerMissing은 컨테이너가 없는 상태다. 서버는 자동으로 다시 만들지 않는다.
	ContainerMissing = "missing"
	// ContainerPaused는 일시 정지 상태다. 끝났는지 모르는 전환을 막으려고 abort가 건 것일 수 있어 건드리지 않는다.
	ContainerPaused = "paused"
	// ContainerRestarting은 Docker가 재시작 정책으로 다시 시작하는 중인 상태다.
	ContainerRestarting = "restarting"
)

// 결과 종류. queue 패키지의 값과 같다.
const (
	OutcomeOK      = "ok"
	OutcomeFailed  = "failed"
	OutcomeUnknown = "unknown"
)

// RemovePayload는 remove 명령의 내용이다.
type RemovePayload struct {
	Container string `json:"container"`
	AppName   string `json:"app_name"`
	// StopTimeout은 종료 신호를 보낸 뒤 강제로 끝내기까지 기다리는 시간이다. 0이면 에이전트의 기본값을 쓴다.
	// 이 필드를 모르는 옛 에이전트는 무시하고 기본값(10초)을 쓴다.
	StopTimeout time.Duration `json:"stop_timeout,omitempty"`
}

// ObservePayload는 observe 명령의 내용이다. CallID가 비어 있으면 프록시의 현재 대상만 조회한다.
type ObservePayload struct {
	AppName string `json:"app_name"`
	CallID  string `json:"call_id,omitempty"`
	Handle  string `json:"handle,omitempty"`
	// EnsureNetworkFor가 있으면 프록시가 그 컨테이너의 앱 네트워크에 닿는지 확인하고 닿게 한다. 주기 점검만 채우고 확정은 비운다.
	EnsureNetworkFor string `json:"ensure_network_for,omitempty"`
	// InspectContainer가 있으면 그 컨테이너의 상태도 읽어 ObserveResult.Container로 알린다. 주기 점검과 restart 확정이 채운다.
	// 옛 에이전트는 이 값을 모르고 상태를 알리지 않는다.
	InspectContainer string `json:"inspect_container,omitempty"`
}

// ObserveResult는 observe 명령의 결과다. 조회 결과에 컨테이너 상태를 덧붙인다(JSON에서는 같은 단계에 놓인다).
type ObserveResult struct {
	deploy.SwitchObservation
	// Container는 InspectContainer의 상태다. 요청하지 않았거나 읽지 못했거나 옛 에이전트면 비어 있다.
	Container *ContainerStatus `json:"container,omitempty"`
}

// ContainerStatus는 컨테이너 하나의 상태다. State는 Container* 값 가운데 하나다.
type ContainerStatus struct {
	State string `json:"state"`
}

// RestartPayload는 restart 명령의 내용이다. 에이전트는 허락받은 뒤 컨테이너가 멈춰 있을 때만 시작한다.
type RestartPayload struct {
	Container string `json:"container"`
	AppName   string `json:"app_name"`
}

// RestartResult는 restart 명령의 결과다. 한 일(Started)과 마지막으로 읽은 상태(State)를 나눠 알린다.
type RestartResult struct {
	// Started는 Docker가 시작 요청을 받아들였는지다. 허락 뒤 다시 읽은 상태가 멈춤이 아니면 false다.
	Started bool `json:"started"`
	// State는 이 명령이 마지막으로 읽은 상태다. 시작한 뒤 다시 읽지 못했으면 비어 있다(서버는 새로 적지 않는다).
	State string `json:"state,omitempty"`
}

// SweepPayload는 sweep 명령의 내용이다. 서버가 끝난 것을 기록으로 확인한 컨테이너만 적어 보내고,
// 에이전트는 여기 없는 컨테이너를 지우지 않는다. 프록시의 현재 대상은 여기 있어도 지우지 않는다.
type SweepPayload struct {
	AppID   int64  `json:"app_id"`
	AppName string `json:"app_name"`
	// Remove는 지울 컨테이너다.
	Remove []string `json:"remove"`
	// RemoveUnlessProxy는 프록시 프로세스가 그 값이 아닐 때만 지울 컨테이너다(컨테이너 → 프록시 인스턴스).
	// 끝났는지 확인하지 못한 전환이 그 프록시가 살아 있는 동안 그 컨테이너로 늦게 넘어갈 수 있어서다.
	RemoveUnlessProxy map[string]string `json:"remove_unless_proxy,omitempty"`
	// StopTimeouts는 지울 컨테이너마다의 종료 대기다(RemovePayload.StopTimeout과 같다). 없는 컨테이너는 에이전트의 기본값을 쓴다.
	// 이 필드를 모르는 옛 에이전트는 무시하고 기본값(10초)을 쓴다.
	StopTimeouts map[string]time.Duration `json:"stop_timeouts,omitempty"`
}

// SweepResult는 sweep 명령의 결과다. 처리하지 못한 후보(대상이었거나, 지우지 못했거나, 중간에 멈춰 보지 못한 것)는
// 어느 쪽에도 없다.
type SweepResult struct {
	// Removed는 지운 컨테이너다.
	Removed []string `json:"removed"`
	// Absent는 후보였지만 이미 없던 컨테이너다.
	Absent []string `json:"absent"`
}

// PrunePayload는 prune 명령의 내용이다. 에이전트는 Keep에 없는 이 앱의 이미지만 지운다.
type PrunePayload struct {
	AppID   int64    `json:"app_id"`
	AppName string   `json:"app_name"`
	Keep    []string `json:"keep"`
}

// PruneResult는 prune 명령의 결과다.
type PruneResult struct {
	// Removed는 지운 이미지다.
	Removed []string `json:"removed"`
	// InUse는 컨테이너가 쓰는 이미지와 Docker가 충돌로 거절해 지우지 못한 이미지다.
	InUse []string `json:"in_use"`
}

// AbortPayload는 abort 명령의 내용이다. Container는 전환하려던 새 컨테이너다.
type AbortPayload struct {
	Container string `json:"container"`
	AppName   string `json:"app_name"`
}

// AbortResult는 abort 명령의 결과다. Switched가 true면 그 컨테이너가 프록시의 대상이라 그대로 두었고,
// false면 대상이 아니며 일시 정지해 두었다(더는 대상이 될 수 없다).
type AbortResult struct {
	Switched bool `json:"switched"`
}

// BuildResult는 build 명령의 결과다.
type BuildResult = deploy.BuildResult

// SwitchGrantInfo는 전환을 허락받을 때 에이전트가 알려 주는 값이다. 서버가 전환 결과를 판정할 때 쓴다.
type SwitchGrantInfo struct {
	ProxyInstance string        `json:"proxy_instance"`
	DeployTimeout time.Duration `json:"deploy_timeout"`
	DrainTimeout  time.Duration `json:"drain_timeout"`
}

// build, start, switch, register 명령의 내용은 각각 deploy.BuildRequest, deploy.ContainerSpec,
// deploy.SwitchRequest, deploy.SwitchRequest다. switch, register 명령의 결과는 deploy.SwitchObservation이고,
// observe 명령의 결과는 그것을 담은 ObserveResult다.
var (
	_ = deploy.BuildRequest{}
	_ = deploy.SwitchObservation{}
)
