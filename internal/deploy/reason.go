package deploy

import (
	"slices"
	"strings"
	"time"
)

type ReasonCode string

const (
	DockerfileMissing     ReasonCode = "dockerfile_missing"
	BuildMethodMissing    ReasonCode = "build_method_missing"  // 자동 빌드가 언어를 찾지 못했다.
	StartCommandMissing   ReasonCode = "start_command_missing" // 자동 빌드가 시작 명령을 찾지 못했다.
	BuildFailed           ReasonCode = "build_failed"
	BuildTimeout          ReasonCode = "build_timeout"
	StartFailed           ReasonCode = "start_failed"
	HealthFailed          ReasonCode = "health_failed"
	BranchMissing         ReasonCode = "branch_missing"
	OwnerNotApproved      ReasonCode = "owner_not_approved"
	AccessLost            ReasonCode = "access_lost"
	OwnerAccessLost       ReasonCode = "owner_access_lost"
	RepoPrivate           ReasonCode = "repo_private" // 비공개 저장소를 지원하기 전의 기록에만 있다.
	GitHubUnavailable     ReasonCode = "github_unavailable"
	BuildMinutesExhausted ReasonCode = "build_minutes_exhausted"
	TakenDown             ReasonCode = "taken_down"
	Deleting              ReasonCode = "deleting"
	Superseded            ReasonCode = "superseded"
	AlreadyServing        ReasonCode = "already_serving"
	AutoDeployPaused      ReasonCode = "auto_deploy_paused"
	RollbackSuperseded    ReasonCode = "rollback_superseded"
	WaitGitHub            ReasonCode = "wait_github"
	WaitBuildSlot         ReasonCode = "wait_build_slot"
	WaitLiftoff           ReasonCode = "wait_liftoff"
	Liftoff               ReasonCode = "liftoff"
)

type ReasonDetail struct {
	Output         string     `json:"output,omitempty"`
	TimeoutSeconds int        `json:"timeout_seconds,omitempty"`
	Port           int        `json:"port,omitempty"`
	Path           string     `json:"path,omitempty"`
	ResetAt        *time.Time `json:"reset_at,omitempty"`
}

func (r Result) FailureCode() ReasonCode {
	if r.Outcome == Failed && r.Code == "" {
		return Liftoff
	}
	return r.Code
}

// WaivesBuild는 Liftoff나 GitHub의 문제라 빌드 시간에 세지 않는 사유인지다.
func (c ReasonCode) WaivesBuild() bool {
	return c == "" || c == Liftoff || c == GitHubUnavailable
}

func (f *Failure) WithCode(code ReasonCode) *Failure {
	f.Code = code
	return f
}

// Docker 자체·빌드 머신·레지스트리 연결 실패의 문구.
var liftoffProblems = []string{"cannot connect to the docker daemon", "error during connect", "no space left on device", "failed to authorize", "failed to fetch oauth", "toomanyrequests", "tls handshake timeout", "connection refused", "failed to dial"}

// Dockerfile 단계가 0이 아닌 종료 코드로 끝났을 때의 문구(BuildKit, 옛 빌더).
var userStepFailed = []string{"did not complete successfully: exit code", "returned a non-zero code"}

// BuildError는 빌드 출력을 사용자 코드의 실패와 Liftoff의 문제로 나눈다.
// Dockerfile 단계가 실패했다는 표시가 있으면 그 단계의 출력과 상관없이 사용자 코드 실패다.
func BuildError(output string) *Failure {
	return Secrets{}.BuildError(output)
}

func (s Secrets) BuildError(output string) *Failure {
	lower := strings.ToLower(output)
	platform := !slices.ContainsFunc(userStepFailed, func(mark string) bool { return strings.Contains(lower, mark) }) &&
		slices.ContainsFunc(liftoffProblems, func(problem string) bool { return strings.Contains(lower, problem) })
	tail := s.Redact(output)
	f := Failf("docker build failed: %s", tail)
	if platform {
		return f
	}
	f.Code, f.Detail = BuildFailed, &ReasonDetail{Output: tail}
	return f
}
