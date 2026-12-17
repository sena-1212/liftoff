package api

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

const (
	defaultHistoryLimit = 50
	maxHistoryLimit     = 200
)

type historyResponse struct {
	App string `json:"app"`
	// ProxyMismatch는 프록시의 대상이 기록상 서비스 중인 버전과 다를 때 true다.
	ProxyMismatch bool                 `json:"proxy_mismatch"`
	Deployments   []deploymentResponse `json:"deployments"`
}

type deploymentResponse struct {
	ID            int64        `json:"id"`
	CommitSHA     string       `json:"commit_sha"`
	Kind          store.Kind   `json:"kind"`
	Status        store.Status `json:"status"`
	Serving       bool         `json:"serving"`
	WaitingReason *string      `json:"waiting_reason,omitempty"`
	// SourceDeploymentID는 롤백의 대상 기록, 다시 배포한 원래 기록, 재개 때 고른 기록이다.
	SourceDeploymentID *int64           `json:"source_deployment_id,omitempty"`
	Failure            *failureResponse `json:"failure,omitempty"`
	CreatedAt          time.Time        `json:"created_at"`
	StartedAt          *time.Time       `json:"started_at"`
	FinishedAt         *time.Time       `json:"finished_at"`
}

type failureResponse struct {
	Stage  string `json:"stage"`
	Reason string `json:"reason"`
}

func toDeploymentResponse(d store.Deployment, servingID *int64) deploymentResponse {
	resp := deploymentResponse{
		ID:                 d.ID,
		CommitSHA:          d.CommitSHA,
		Kind:               d.Kind,
		Status:             d.Status,
		Serving:            servingID != nil && *servingID == d.ID,
		WaitingReason:      d.WaitingReason,
		SourceDeploymentID: d.SourceDeploymentID,
		CreatedAt:          d.CreatedAt,
		StartedAt:          d.StartedAt,
		FinishedAt:         d.FinishedAt,
	}
	if d.FailureStage != nil || d.FailureReason != nil {
		resp.Failure = &failureResponse{}
		if d.FailureStage != nil {
			resp.Failure.Stage = *d.FailureStage
		}
		if d.FailureReason != nil {
			resp.Failure.Reason = *d.FailureReason
		}
	}
	return resp
}

// handleListDeployments는 앱의 배포 이력을 최신순으로 돌려준다.
// limit(기본 50, 최대 200)과 before(이 ID보다 오래된 기록)로 나눠 읽는다.
func (s *Server) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	limit, ok := intQuery(w, r, "limit", defaultHistoryLimit, 1, maxHistoryLimit)
	if !ok {
		return
	}
	before, ok := beforeQuery(w, r)
	if !ok {
		return
	}
	app, ok := s.loadApp(w, r)
	if !ok {
		return
	}
	// 기록의 상태와 서비스 중 표시를 같은 시점의 것으로 읽는다.
	history, err := s.store.History(r.Context(), app.ID, before, limit)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := historyResponse{
		App:           app.Name,
		ProxyMismatch: history.ProxyMismatch,
		Deployments:   make([]deploymentResponse, 0, len(history.Deployments)),
	}
	for _, d := range history.Deployments {
		resp.Deployments = append(resp.Deployments, toDeploymentResponse(d, history.ServingID))
	}
	writeJSON(w, http.StatusOK, resp)
}

// beforeQuery는 목록을 나눠 읽는 커서 before를 읽는다. 없으면 0을 돌려주고, ID가 될 수 없으면 400을 쓴다.
func beforeQuery(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.URL.Query().Get("before")
	if raw == "" {
		return 0, true
	}
	// 32비트 플랫폼에서도 int64로 읽는다.
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 1 {
		writeError(w, http.StatusBadRequest, "invalid_request",
			"before must be an integer between 1 and "+strconv.FormatInt(math.MaxInt64, 10))
		return 0, false
	}
	return v, true
}

// intQuery는 정수 쿼리 값을 읽는다. 없으면 def를 돌려주고, 범위를 벗어나면 400을 쓴다.
func intQuery(w http.ResponseWriter, r *http.Request, key string, def, min, max int) (int, bool) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return def, true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < min || v > max {
		writeError(w, http.StatusBadRequest, "invalid_request",
			key+" must be an integer between "+strconv.Itoa(min)+" and "+strconv.Itoa(max))
		return 0, false
	}
	return v, true
}
