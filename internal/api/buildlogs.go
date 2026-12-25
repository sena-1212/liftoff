package api

import (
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

// readLogChunk는 조각의 쿼리(stage, seq, end)와 본문을 읽는다. 잘못된 요청이면 응답을 쓰고 false다.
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

// handleAgentBuildLog는 에이전트의 빌드 로그 조각을 받는다. 무효이거나 늦은 조각은 accepted:false로 답한다.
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

// handleExternalBuildLog는 외부 빌더가 로그 토큰으로 보낸 조각을 받는다. 모르거나 만료된 토큰이면 accepted:false다.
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

// getUserDeploymentLogs는 after 뒤의 조각을 돌려준다.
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

// deploymentStages는 배포의 진행 단계(소스 가져오기, 빌드, 배포)와 상태·시각을 정한다.
// 머문 단계는 배포의 상태를 따르고, 앞은 성공(빌드하지 않은 배포면 건너뜀), 뒤는 대기나 건너뜀이다. 실행하지 않은 단계에는 시각이 없다.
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
	// 늦게 온 조각이면 경계가 빌드 끝보다 뒤일 수 있어 맞춘다.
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
	case d.ReasonCode == deploy.BuildFailed || d.ReasonCode == deploy.BuildTimeout || d.ReasonCode == deploy.DockerfileMissing ||
		d.ReasonCode == deploy.BuildMethodMissing || d.ReasonCode == deploy.StartCommandMissing:
		current = 1
	case d.ReasonCode == deploy.BranchMissing || d.ReasonCode == deploy.AccessLost || d.ReasonCode == deploy.GitHubUnavailable:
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
	// State는 expired(보관 기간 지남), stored(저장한 로그), legacy(예전 출력 끝부분), none이다.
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
