// Package protocol은 서버와 에이전트가 주고받는 메시지와 명령을 정의한다.
package protocol

import (
	"encoding/json"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// PollRequest는 명령을 가져가는 요청이다.
type PollRequest struct {
	InstanceID string   `json:"instance_id"` // 에이전트 프로세스마다 새로 만드는 값
	Running    []string `json:"running"`     // 지금 실행 중인 명령 ID
	// 비어 있으면(옛 에이전트) 서버가 한도를 모른다.
	Capacity *Capacity `json:"capacity,omitempty"`
	// 줄 명령이나 취소가 없을 때 서버가 답을 미뤄도 되는 시간. 0이면(옛 에이전트) 바로 답한다.
	Wait time.Duration `json:"wait,omitempty"`
}

// Capacity는 에이전트의 남은 자리다.
type Capacity struct {
	Commands int `json:"commands"` // 더 받을 수 있는 명령 수
	Builds   int `json:"builds"`   // 더 받을 수 있는 빌드 수
}

// PollResponse는 새로 전달하는 명령이다.
type PollResponse struct {
	// 자리가 없어도 실행 중인 명령을 중지할 수 있게 매 폴링마다 알린다.
	Cancel   []string         `json:"cancel,omitempty"`
	Commands []CommandMessage `json:"commands"`
	// 이 폴링을 받은 DB 시각. 에이전트가 다음 상태 보고에 싣는다. 이전 서버는 알리지 않는다.
	DBTime time.Time `json:"db_time,omitzero"`
}

// MaxRequestBody는 서버가 받는 요청 본문의 상한이다.
const MaxRequestBody = 1 << 20

// StateReport는 머신에 있는 Liftoff 앱 전체의 상태다. 특정 실행 환경에만 있는 값은 넣지 않는다.
type StateReport struct {
	InstanceID string `json:"instance_id"`
	// 상태를 읽기 전에 1부터 매긴 번호.
	Seq int64 `json:"seq"`
	// 읽기 전에 마지막으로 받은 PollResponse.DBTime. 없으면 서버가 쓰지 않는다.
	Since time.Time `json:"since,omitzero"`
	// 보고하는 간격.
	Interval      time.Duration `json:"interval"`
	ProxyInstance string        `json:"proxy_instance"`
	Apps          []AppState    `json:"apps"`
}

// AppState는 머신에 컨테이너나 프록시의 대상이 있는 앱 하나다.
type AppState struct {
	// 프록시에만 남은 앱이면 0이다.
	ID         int64            `json:"id,omitempty"`
	Name       string           `json:"name"`
	Containers []ContainerState `json:"containers,omitempty"`
	// 프록시가 지금 보내는 컨테이너.
	Targets []string `json:"targets,omitempty"`
	// 프록시가 이 앱의 네트워크에 붙어 있지 않다.
	ProxyDetached bool `json:"proxy_detached,omitempty"`
}

// ContainerState는 컨테이너 하나의 상태다. State는 Container* 값 가운데 하나다.
type ContainerState struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// CommandMessage는 명령 하나다.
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

// LogChunk는 에이전트가 가린 빌드 로그 조각이다. Body는 본문으로, 나머지는 쿼리로 보낸다.
// 번호는 빌드마다 1부터 매기고 버린 조각의 번호는 건너뛴다. End는 마지막 조각이다.
type LogChunk struct {
	Stage deploy.LogStage
	Seq   int64
	End   bool
	Body  []byte
}

// MaxLogChunkBody는 서버가 받는 로그 조각 본문의 상한이다.
const MaxLogChunkBody = 512 << 10

// LogResponse는 로그 조각을 받았는지다. false면 더 보낼 필요가 없다.
type LogResponse struct {
	Accepted bool `json:"accepted"`
}

// SourceCredentialRequest는 빌드의 소스를 받을 저장소 자격 증명을 요청한다.
type SourceCredentialRequest struct {
	InstanceID string `json:"instance_id"`
}

// SourceCredentialResponse는 앱의 저장소 하나를 읽는 GitHub 설치 토큰이다(사용자 이름은 deploy.SourceUser).
// 어디에도 저장하거나 남기지 않는다.
type SourceCredentialResponse struct {
	Token string `json:"token"`
}

// LogTokenResponse는 외부 빌드가 자기 로그에 덧붙이는 데만 쓰는 토큰이다.
type LogTokenResponse struct {
	Token string `json:"token"`
}

// EnvRequest는 명령의 배포가 고정한 환경 변수를 요청한다.
type EnvRequest struct {
	InstanceID string `json:"instance_id"`
}

// EnvResponse는 배포가 고정한 환경 변수 전체다. 에이전트와 빌더는 쓰는 동안만 갖는다.
type EnvResponse struct {
	Vars []deploy.EnvVar `json:"vars"`
}

// 저장소 자격 증명이나 환경 변수의 요청을 거절한 까닭(응답의 error.code).
const (
	CodeBuildNotRunning   = "build_not_running"
	CodeCommandNotRunning = "command_not_running"
	CodeEnvUnreadable     = "env_unreadable" // 서버가 값을 풀 수 없다. 다시 시도해도 같다.
	CodeAccessLost        = string(deploy.AccessLost)
	CodeGitHubUnavailable = string(deploy.GitHubUnavailable) // 다시 시도할 수 있다.
)

// 명령 종류. build, start 명령의 내용은 각각 deploy.BuildRequest, deploy.ContainerSpec이고, 나머지는 아래의 <종류>Payload다.
const (
	KindBuild  = "build"
	KindStart  = "start"
	KindSwitch = "switch"
	KindRemove = "remove"
	// 전환 호출과 프록시의 현재 대상을 조회한다.
	KindObserve = "observe"
	// 프록시가 잃은 앱의 대상을 다시 등록한다. 순서는 전환과 같다.
	KindRegister = "register"
	// 서버가 정한 앱의 남은 컨테이너를 지운다.
	KindSweep = "sweep"
	// 끝났는지 모르는 전환의 새 컨테이너를 일시 정지해 결과를 확정한다.
	KindAbort = "abort"
	// 앱의 이미지 가운데 Keep에 없는 것을 지운다. 허락이 필요하다.
	KindPrune = "prune"
	// 멈춘 서비스 중인 컨테이너를 다시 시작한다. 허락이 필요하다.
	KindRestart = "restart"
	// 일시 중지하거나 삭제하는 앱을 머신에서 치운다. 허락이 필요하다.
	KindRetire = "retire"
)

// 환경 변수가 있는 build, start 명령을 에이전트에 넘길 때만 쓰는 이름이다. 이 이름을 모르는 옛 에이전트는 변수 없이 실행하지 않고 실패로 답한다.
const (
	kindBuildEnv = "build_env"
	kindStartEnv = "start_env"
)

// NewCommandMessage는 에이전트에 넘길 명령을 만든다. 환경 변수가 있는 명령이면 종류 이름을 바꾼다.
func NewCommandMessage(id, kind string, payload json.RawMessage) CommandMessage {
	m := CommandMessage{ID: id, Kind: kind, Payload: payload}
	if kind != KindBuild && kind != KindStart {
		return m
	}
	var env struct{ HasEnv bool }
	if json.Unmarshal(payload, &env) == nil && env.HasEnv {
		m.Kind = map[string]string{KindBuild: kindBuildEnv, KindStart: kindStartEnv}[kind]
	}
	return m
}

// Received는 받은 명령의 종류를 원래 이름으로 되돌린다.
func (m CommandMessage) Received() CommandMessage {
	switch m.Kind {
	case kindBuildEnv:
		m.Kind = KindBuild
	case kindStartEnv:
		m.Kind = KindStart
	}
	return m
}

// 컨테이너 상태. DB와 토큰 API에 그대로 남는다.
const (
	ContainerRunning = "running"
	// 끝났는데 Docker가 다시 시작하지 않는다(exited, created). 이 상태만 다시 시작할 수 있다.
	ContainerStopped = "stopped"
	// Docker가 지우다 실패했다. 지우는 것만 된다.
	ContainerDead     = "dead"
	ContainerRemoving = "removing"
	// 서버가 자동으로 다시 만들지 않는다.
	ContainerMissing = "missing"
	// abort가 건 것일 수 있어 건드리지 않는다.
	ContainerPaused = "paused"
	// Docker가 재시작 정책으로 다시 시작하는 중이다.
	ContainerRestarting = "restarting"
)

// 결과 종류.
const (
	OutcomeOK      = "ok"
	OutcomeFailed  = "failed"
	OutcomeUnknown = "unknown"
)

// RemovePayload는 remove 명령의 내용이다.
type RemovePayload struct {
	Container string `json:"container"`
	AppName   string `json:"app_name"`
	// 종료 신호 뒤 강제로 끝내기까지의 시간. 0이면 에이전트의 기본값이다.
	StopTimeout time.Duration `json:"stop_timeout,omitempty"`
}

// ObservePayload는 observe 명령의 내용이다. CallID가 비어 있으면 프록시의 현재 대상만 조회한다.
type ObservePayload struct {
	AppName string `json:"app_name"`
	CallID  string `json:"call_id,omitempty"`
	Handle  string `json:"handle,omitempty"`
	// 있으면 프록시를 그 컨테이너의 앱 네트워크에 붙인다. 주기 점검만 채운다.
	EnsureNetworkFor string `json:"ensure_network_for,omitempty"`
	// 있으면 그 컨테이너의 상태도 읽는다. 옛 에이전트는 알리지 않는다.
	InspectContainer string `json:"inspect_container,omitempty"`
}

// SwitchPayload는 switch, register 명령의 내용이다. 컨테이너는 하나만 보낼 수 있다.
// JSON 이름은 옛 서버·에이전트와 DB에 남은 형식이라 바꾸지 않는다.
type SwitchPayload struct {
	DeploymentID  int64         `json:"DeploymentID"`
	AppName       string        `json:"AppName"`
	Host          string        `json:"Host"`
	Container     string        `json:"Container"`
	Port          int           `json:"Port"`
	HealthPath    string        `json:"HealthPath"`
	DeployTimeout time.Duration `json:"DeployTimeout"`
}

// NewSwitchPayload는 전환 요청을 보낼 형식으로 바꾼다. 컨테이너가 하나가 아니면 *deploy.Failure다.
func NewSwitchPayload(req deploy.SwitchRequest) (SwitchPayload, error) {
	if len(req.Containers) != 1 {
		return SwitchPayload{}, deploy.Failf("cannot switch to %d containers: the agent protocol carries exactly one", len(req.Containers))
	}
	return SwitchPayload{
		DeploymentID: req.DeploymentID, AppName: req.AppName, Host: req.Host, Container: req.Containers[0],
		Port: req.Port, HealthPath: req.HealthPath, DeployTimeout: req.DeployTimeout,
	}, nil
}

// Request는 받은 내용을 전환 요청으로 바꾼다.
func (p SwitchPayload) Request() deploy.SwitchRequest {
	req := deploy.SwitchRequest{
		DeploymentID: p.DeploymentID, AppName: p.AppName, Host: p.Host,
		Port: p.Port, HealthPath: p.HealthPath, DeployTimeout: p.DeployTimeout,
	}
	if p.Container != "" {
		req.Containers, req.Added = []string{p.Container}, []string{p.Container}
	}
	return req
}

// SwitchResult는 switch, register와 전환 호출을 조회한 observe의 결과다. 대상은 하나만 알릴 수 있다.
// JSON 이름은 SwitchPayload처럼 바꾸지 않는다.
type SwitchResult struct {
	Code          deploy.ReasonCode `json:"code,omitempty"`
	Call          deploy.CallState  `json:"Call"`
	Reason        string            `json:"Reason"`
	ProxyInstance string            `json:"ProxyInstance"`
	CallProxy     string            `json:"CallProxy"`
	TargetKnown   bool              `json:"TargetKnown"`
	Target        string            `json:"Target"` // 대상이 없으면 빈 값
}

// NewSwitchResult는 조회 결과를 보낼 형식으로 바꾼다. 대상이 둘 이상이면 읽지 못한 것으로 한다.
func NewSwitchResult(obs deploy.SwitchObservation) SwitchResult {
	res := SwitchResult{Code: obs.Code, Call: obs.Call, Reason: obs.Reason, ProxyInstance: obs.ProxyInstance, CallProxy: obs.CallProxy}
	if obs.TargetKnown && len(obs.Targets) <= 1 {
		res.TargetKnown = true
		if len(obs.Targets) == 1 {
			res.Target = obs.Targets[0]
		}
	}
	return res
}

// Observation은 받은 결과를 조회 결과로 바꾼다.
func (r SwitchResult) Observation() deploy.SwitchObservation {
	obs := deploy.SwitchObservation{
		Code: r.Code, Call: r.Call, Reason: r.Reason, ProxyInstance: r.ProxyInstance, CallProxy: r.CallProxy, TargetKnown: r.TargetKnown,
	}
	if r.Target != "" {
		obs.Targets = []string{r.Target}
	}
	return obs
}

// ObserveResult는 observe 명령의 결과다. 조회 결과에 컨테이너 상태를 덧붙인다.
type ObserveResult struct {
	SwitchResult
	// 요청하지 않았거나 읽지 못했으면 비어 있다.
	Container *ContainerStatus `json:"container,omitempty"`
}

// ContainerStatus는 컨테이너의 상태다. State는 Container* 값 가운데 하나다.
type ContainerStatus struct {
	State string `json:"state"`
}

// RestartPayload는 restart 명령의 내용이다. 에이전트는 컨테이너가 멈춰 있을 때만 시작한다.
type RestartPayload struct {
	Container string `json:"container"`
	AppName   string `json:"app_name"`
}

// RestartResult는 restart 명령의 결과다.
type RestartResult struct {
	// Docker가 시작 요청을 받아들였는지. 이미 멈춤이 아니었으면 false다.
	Started bool `json:"started"`
	// 마지막으로 읽은 상태. 시작한 뒤 읽지 못했으면 비어 있다.
	State string `json:"state,omitempty"`
}

// SweepPayload는 sweep 명령의 내용이다. 에이전트는 여기 없는 컨테이너와 프록시의 현재 대상을 지우지 않는다.
type SweepPayload struct {
	AppID   int64    `json:"app_id"`
	AppName string   `json:"app_name"`
	Remove  []string `json:"remove"`
	// 프록시 인스턴스가 그 값이 아닐 때만 지울 컨테이너(컨테이너 → 인스턴스).
	// 끝났는지 모르는 전환이 그 프록시에서 늦게 넘어갈 수 있다.
	RemoveUnlessProxy map[string]string `json:"remove_unless_proxy,omitempty"`
	// 컨테이너마다의 종료 대기. 없으면 에이전트의 기본값이다.
	StopTimeouts map[string]time.Duration `json:"stop_timeouts,omitempty"`
}

// SweepResult는 sweep 명령의 결과다. 처리하지 못한 후보는 어느 쪽에도 없다.
type SweepResult struct {
	Removed []string `json:"removed"`
	// 후보였지만 이미 없던 컨테이너.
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
	Removed []string `json:"removed"`
	// 컨테이너가 쓰거나 Docker가 충돌로 거절해 지우지 못한 이미지.
	InUse []string `json:"in_use"`
}

// RetirePayload는 retire 명령의 내용이다. 에이전트는 앱 ID와 이름 라벨이 모두 맞는 것만 지운다.
type RetirePayload struct {
	AppID   int64  `json:"app_id"`
	AppName string `json:"app_name"`
	// 삭제하는 앱이면 true. 이미지와 앱 네트워크도 지운다. 일시 중지한 앱은 재개할 때 쓰므로 남긴다.
	RemoveImages bool `json:"remove_images,omitempty"`
	// 지우지 않고 남은 것만 읽어 알린다.
	DryRun bool `json:"dry_run,omitempty"`
	// 컨테이너마다의 종료 대기. 없으면 에이전트의 기본값이다.
	StopTimeouts map[string]time.Duration `json:"stop_timeouts,omitempty"`
}

// RetireResult는 retire 뒤 머신에 남아 있는 것이다. 서버는 남은 것이 없을 때까지 다시 보낸다.
type RetireResult struct {
	// 프록시에 남은 그 앱의 대상.
	Targets []string `json:"targets"`
	// 멈춘 것도 들어 있다.
	Containers []string `json:"containers"`
	// 일시 중지한 앱에서는 남아 있는 것이 정상이다.
	Images   []string `json:"images"`
	Networks []string `json:"networks"`
}

// Offline은 앱의 주소와 컨테이너가 모두 없어졌는지다.
func (r RetireResult) Offline() bool { return len(r.Targets) == 0 && len(r.Containers) == 0 }

// Clean은 앱이 머신에 남긴 것이 하나도 없는지다.
func (r RetireResult) Clean() bool { return r.Offline() && len(r.Images) == 0 && len(r.Networks) == 0 }

// AbortPayload는 abort 명령의 내용이다. Container는 전환하려던 새 컨테이너다.
type AbortPayload struct {
	Container string `json:"container"`
	AppName   string `json:"app_name"`
}

// AbortResult는 abort 명령의 결과다. Switched가 true면 프록시의 대상이라 그대로 두었고, false면 일시 정지해 두었다.
type AbortResult struct {
	Switched bool `json:"switched"`
}

// Interruption은 실패한 start, switch의 결과에 넣는다. 중단 때문에 하지 못했으면 참이다. 옛 에이전트는 알리지 않는다.
type Interruption struct {
	Interrupted bool `json:"interrupted,omitempty"`
}

// StartResult는 실패한 start의 결과다. ImageMissing이면 같은 이미지로 다시 실행할 수 없다.
type StartResult struct {
	Interruption
	Code         deploy.ReasonCode `json:"code,omitempty"`
	ImageMissing bool              `json:"image_missing,omitempty"`
}

type BuildResult = deploy.BuildResult

// SwitchGrantInfo는 전환을 허락받을 때 에이전트가 알려 주는 값이다. 전환 결과를 판정할 때 쓴다.
type SwitchGrantInfo struct {
	ProxyInstance string        `json:"proxy_instance"`
	DeployTimeout time.Duration `json:"deploy_timeout"`
	DrainTimeout  time.Duration `json:"drain_timeout"`
}
