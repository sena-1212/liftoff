package api

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/store"
)

// 빌드 로그. 빌더가 조각을 밀어 넣고(에이전트는 명령으로, 외부 빌더는 시도마다 받은 토큰으로), 화면은 커서로 이어 읽는다.

// readLogChunk는 조각의 쿼리(stage, seq, end)와 텍스트 본문을 읽는다. 잘못된 요청이면 응답을 쓰고 false다.
func readLogChunk(w http.ResponseWriter, r *http.Request) (store.LogAppend, bool) {
	q := r.URL.Query()
	chunk := store.LogAppend{Stage: deploy.LogStage(q.Get("stage"))}
	seq, err := strconv.ParseInt(q.Get("seq"), 10, 64)
	end, endErr := strconv.ParseBool(cmp.Or(q.Get("end"), "false"))
	if !chunk.Stage.Valid() || err != nil || seq < 1 || endErr != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "stage must be source or build, seq a positive integer and end a boolean")
		return chunk, false
	}
	chunk.Seq, chunk.End = seq, end
	chunk.Body, err = io.ReadAll(limitBody(w, r, protocol.MaxLogChunkBody))
	if err != nil {
		if !writeIfTooLarge(w, err, "log chunk is too large") {
			writeError(w, http.StatusBadRequest, "invalid_request", "could not read the log chunk")
		}
		return chunk, false
	}
	return chunk, true
}

// handleAgentBuildLog는 인증한 머신의 빌드 명령이 보낸 조각을 받는다. 무효가 되었거나 늦은 조각은 결과 처리기처럼
// 200과 accepted:false로 답한다. 그 머신의 빌드 명령이 아니면 404다.
func (s *Server) handleAgentBuildLog(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.machineID(w, r)
	if !ok {
		return
	}
	commandID, ok := commandIDFromPath(w, r)
	if !ok {
		return
	}
	chunk, ok := readLogChunk(w, r)
	if !ok {
		return
	}
	ref, void, err := s.store.AgentBuildLog(r.Context(), machine, commandID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "command_not_found", "no such build command")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	accepted := false
	if !void {
		if accepted, err = s.store.AppendBuildLog(r.Context(), ref, chunk); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, protocol.LogResponse{Accepted: accepted})
}

// handleExternalBuildLog는 외부 빌더(CodeBuild)가 시도마다 받은 토큰으로 보낸 조각을 받는다. 토큰은 그 시도의 로그에
// 덧붙이기만 할 수 있고, 모르거나 만료된 토큰이면 accepted:false다.
func (s *Server) handleExternalBuildLog(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		writeError(w, http.StatusUnauthorized, "invalid_log_token", "log token is missing")
		return
	}
	chunk, ok := readLogChunk(w, r)
	if !ok {
		return
	}
	accepted, err := s.store.AppendBuildLogByToken(r.Context(), token, chunk)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.LogResponse{Accepted: accepted})
}

// handleBuildLogHelper는 외부 빌더가 빌드를 시작할 때 받는 로그 처리기를 내준다. 토큰은 POST /build/v1/logs와 같고, 아직
// 로그를 덧붙일 수 있는 시도의 토큰일 때만 내준다. 빌더는 받은 파일을 서버가 넘긴 SHA-256으로 확인한다.
func (s *Server) handleBuildLogHelper(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		writeError(w, http.StatusUnauthorized, "invalid_log_token", "log token is missing")
		return
	}
	valid := false
	if len(s.BuildLogHelper) > 0 {
		var err error
		if valid, err = s.store.BuildLogTokenValid(r.Context(), token); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	if !valid {
		writeError(w, http.StatusNotFound, "not_found", "no build log helper for this token")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "liftoff-buildlog", time.Time{}, bytes.NewReader(s.BuildLogHelper))
}

type logChunkResponse struct {
	Seq       int64  `json:"seq"`
	Stage     string `json:"stage"`
	FirstLine int64  `json:"first_line"`
	Text      string `json:"text"`
}

type logPageResponse struct {
	Generation int64              `json:"generation"`
	Chunks     []logChunkResponse `json:"chunks"`
	Next       *int64             `json:"next"`
	Complete   bool               `json:"complete"`
}

// getUserDeploymentLogs는 after 뒤의 조각을 돌려준다. 접근 규칙과 404는 배포 상세와 같다.
func (s *Server) getUserDeploymentLogs(w http.ResponseWriter, r *http.Request, u store.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, 404, "deployment_not_found", "no such deployment")
		return
	}
	var after int64
	if raw := r.URL.Query().Get("after"); raw != "" {
		if after, err = strconv.ParseInt(raw, 10, 64); err != nil || after < 0 {
			writeError(w, 400, "invalid_request", "after must be a non-negative integer")
			return
		}
	}
	page, err := s.store.ReadBuildLog(r.Context(), u.ID, id, after)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, "deployment_not_found", "no such deployment")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := logPageResponse{Generation: page.Generation, Chunks: make([]logChunkResponse, len(page.Chunks)), Next: page.Next, Complete: page.Complete}
	for i, c := range page.Chunks {
		resp.Chunks[i] = logChunkResponse{Seq: c.Seq, Stage: string(c.Stage), FirstLine: c.FirstLine, Text: c.Text}
	}
	writeJSON(w, 200, resp)
}

// 진행 단계의 이름과 상태다.
const (
	stageSource = "source"
	stageBuild  = "build"
	stageDeploy = "deploy"

	stageWaiting   = "waiting"
	stageRunning   = "running"
	stageVerifying = "verifying"
	stageSucceeded = "succeeded"
	stageFailed    = "failed"
	stageCanceled  = "canceled"
	stageSkipped   = "skipped"
)

type stageResponse struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// deploymentStages는 배포의 진행 단계(소스 가져오기, 빌드, 배포)와 상태·시각을 정한다. 단계 규칙은 이곳 한 곳에 둔다.
//   - 대기 중인 배포는 모두 대기다. 시작하지 않고 끝났거나 빌드 전 검사에서 실패했으면 모두 건너뜀이다(이유는 배포의 사유).
//   - 빌드하지 않은 배포(재개·롤백)는 소스 가져오기와 빌드가 건너뜀이다.
//   - 배포가 머문 단계는 빌드 뒤 단계를 시작했으면 배포다. 아니면 실패 코드가 빌드(빌드 실패·시간 초과·Dockerfile 없음)나
//     소스(브랜치 없음)를 가리키면 그 단계, 그 밖은 로그의 빌드 단계 시각이 있으면 빌드, 없으면 로그가 있을 때 소스, 그 밖은 빌드다.
//   - 머문 단계는 배포 상태(진행 중·확인 중·실패·취소)를 따르고, 앞 단계는 성공, 뒤 단계는 끝나지 않은 배포면 대기, 끝났으면 건너뜀이다.
//   - 시각은 기록된 값(빌드 시작·빌드 단계 시작·빌드 끝·배포 끝)으로만 내고, 실행하지 않은 단계에는 없다.
func deploymentStages(d store.UserDeploymentDetail) []stageResponse {
	stages := []stageResponse{{Name: stageSource}, {Name: stageBuild}, {Name: stageDeploy}}
	set := func(status string) []stageResponse {
		for i := range stages {
			stages[i].Status = status
		}
		return stages
	}
	switch {
	case d.Status == store.StatusQueued:
		return set(stageWaiting)
	case d.StartedAt == nil || (d.FailureStage != nil && *d.FailureStage == "check"):
		return set(stageSkipped)
	}
	finished := d.Status != store.StatusRunning && d.Status != store.StatusVerifying
	var boundary *time.Time
	if d.Log != nil {
		boundary = d.Log.BuildStageAt
	}
	// 경계는 조각이 도착한 시각이라 늦게 온 조각이면 빌드가 끝난 뒤일 수 있다. 빌드 끝 시각 없이 끝났으면(취소 등) 배포 끝까지로 맞춘다.
	for _, end := range []*time.Time{d.BuildFinishedAt, d.FinishedAt} {
		if boundary != nil && end != nil && boundary.After(*end) {
			boundary = end
		}
	}
	built := d.BuildStartedAt != nil
	current := 2
	switch {
	case !built || d.Status == store.StatusSucceeded || d.CompletedStage != nil ||
		(d.FailureStage != nil && (*d.FailureStage == string(deploy.StageStart) || *d.FailureStage == string(deploy.StageSwitch))):
	case d.ReasonCode == deploy.BuildFailed || d.ReasonCode == deploy.BuildTimeout || d.ReasonCode == deploy.DockerfileMissing:
		current = 1
	case d.ReasonCode == deploy.BranchMissing:
		current = 0
	case boundary != nil:
		current = 1
	case d.Log != nil:
		current = 0
	default:
		current = 1
	}
	here := map[store.Status]string{
		store.StatusRunning: stageRunning, store.StatusVerifying: stageVerifying, store.StatusSucceeded: stageSucceeded,
		store.StatusFailed: stageFailed, store.StatusCanceled: stageCanceled, store.StatusSkipped: stageSkipped,
	}[d.Status]
	after := stageWaiting
	if finished {
		after = stageSkipped
	}
	for i := range stages {
		switch {
		case i < current:
			stages[i].Status = stageSucceeded
		case i == current:
			stages[i].Status = here
		default:
			stages[i].Status = after
		}
	}
	if !built {
		stages[0].Status, stages[1].Status = stageSkipped, stageSkipped
	}
	ended := func(i int) bool { return i < current || (i == current && finished) }
	// 끝난 시각이 따로 없으면 배포가 끝난 시각이다.
	endOf := func(at *time.Time) *time.Time {
		if at != nil {
			return at
		}
		return d.FinishedAt
	}
	if built {
		stages[0].StartedAt = d.BuildStartedAt
		switch {
		case boundary != nil:
			stages[0].FinishedAt = boundary
		case current == 0 && finished:
			stages[0].FinishedAt = endOf(d.BuildFinishedAt)
		}
		if current >= 1 {
			stages[1].StartedAt = boundary
			if ended(1) {
				stages[1].FinishedAt = endOf(d.BuildFinishedAt)
			}
		}
	}
	if current == 2 {
		stages[2].StartedAt = d.StartedAt
		if built {
			stages[2].StartedAt = d.BuildFinishedAt
		}
		if finished {
			stages[2].FinishedAt = d.FinishedAt
		}
	}
	for i := range stages {
		if stages[i].Status == stageWaiting || stages[i].Status == stageSkipped {
			stages[i].StartedAt, stages[i].FinishedAt = nil, nil
		}
	}
	return stages
}

type logsResponse struct {
	// State는 expired(보관 기간 지남), stored(저장한 로그), legacy(이 기능 전의 출력 끝부분), none이다.
	State   string `json:"state"`
	Missing bool   `json:"missing"`
	// TrimmedBeforeLine은 크기 상한으로 앞부분을 지웠을 때 남은 첫 줄 번호다.
	TrimmedBeforeLine *int64 `json:"trimmed_before_line"`
}

func deploymentLogs(d store.UserDeploymentDetail) logsResponse {
	switch {
	case d.LogsExpired:
		return logsResponse{State: "expired"}
	case d.Log != nil:
		resp := logsResponse{State: "stored", Missing: d.Log.Missing}
		if d.Log.TrimmedBeforeLine > 0 {
			resp.TrimmedBeforeLine = &d.Log.TrimmedBeforeLine
		}
		return resp
	case d.ReasonDetail != nil && d.ReasonDetail.Output != "":
		return logsResponse{State: "legacy"}
	}
	return logsResponse{State: "none"}
}
