package deploy

import (
	"slices"
	"strings"
	"time"
)

type ReasonCode string

const (
	DockerfileMissing     ReasonCode = "dockerfile_missing"
	BuildFailed           ReasonCode = "build_failed"
	BuildTimeout          ReasonCode = "build_timeout"
	StartFailed           ReasonCode = "start_failed"
	HealthFailed          ReasonCode = "health_failed"
	BranchMissing         ReasonCode = "branch_missing"
	OwnerNotApproved      ReasonCode = "owner_not_approved"
	AccessLost            ReasonCode = "access_lost"
	RepoPrivate           ReasonCode = "repo_private"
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

func (f *Failure) WithCode(code ReasonCode) *Failure {
	f.Code = code
	return f
}

// liftoffProblems는 Docker 자체·빌드 머신·레지스트리 연결 실패의 문구다. 두 빌더가 이미 가린 출력을 넘기므로,
// 찾는 문구는 가린 뒤에도 남는 부분만 쓴다("token: "은 가려진다).
var liftoffProblems = []string{"cannot connect to the docker daemon", "error during connect", "failed to authorize", "failed to fetch oauth", "toomanyrequests", "tls handshake timeout", "connection refused", "failed to dial"}

// userStepFailed는 Docker가 Dockerfile 단계(RUN 등)가 0이 아닌 종료 코드로 끝났을 때 붙이는 표시다(BuildKit, 옛 빌더).
var userStepFailed = []string{"did not complete successfully: exit code", "returned a non-zero code"}

// BuildError는 Docker 자체와 레지스트리 연결 실패를 사용자 코드 실패에서 제외한다. Dockerfile 단계가 실패했다는
// 표시가 있으면 그 단계가 낸 출력(예: 빌드 중 DB 연결 거부)과 상관없이 사용자 코드 실패다. 디스크 부족은 빌드 머신
// 문제라 단계 안에서 났어도 Liftoff 쪽이다.
func BuildError(output string) *Failure {
	tail := Redact(output)
	f := Failf("docker build failed: %s", tail)
	lower := strings.ToLower(tail)
	if strings.Contains(lower, "no space left on device") {
		return f
	}
	if !slices.ContainsFunc(userStepFailed, func(mark string) bool { return strings.Contains(lower, mark) }) &&
		slices.ContainsFunc(liftoffProblems, func(problem string) bool { return strings.Contains(lower, problem) }) {
		return f
	}
	f.Code, f.Detail = BuildFailed, &ReasonDetail{Output: tail}
	return f
}
