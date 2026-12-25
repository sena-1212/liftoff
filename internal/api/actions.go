package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// DeploymentRequests는 사용자가 접수할 수 있는 배포 요청이다.
type DeploymentRequests interface {
	TakeDown(ctx context.Context, appID int64, reason string, by, version int64) error
	Restore(ctx context.Context, appID, version int64) (*int64, error)
	Delete(ctx context.Context, appID, ownerID int64) error
	RequestRollback(ctx context.Context, appID, targetID int64, conditions ...queue.AppCondition) (int64, error)
	ResumeAutoDeploy(ctx context.Context, appID int64, deployLatest bool, conditions ...queue.AppCondition) (*int64, error)
	RequestDeployLatest(ctx context.Context, appID int64, conditions ...queue.AppCondition) (int64, bool, error)
	RequestRedeploy(ctx context.Context, appID, sourceID int64, conditions ...queue.AppCondition) (int64, bool, error)
	RequestEnvDeploy(ctx context.Context, appID int64, rebuild *bool, conditions ...queue.AppCondition) (int64, bool, error)
}

type rollbackRequest struct {
	DeploymentID int64 `json:"deployment_id"`
}

type resumeRequest struct {
	// DeployLatest면 멈춘 동안 받은 마지막 커밋을 함께 배포한다.
	DeployLatest bool `json:"deploy_latest"`
}

type actionResponse struct {
	// DeploymentID는 이 요청으로 만든 기록이다. 만들지 않았으면 없다.
	DeploymentID     *int64 `json:"deployment_id,omitempty"`
	AutoDeployPaused bool   `json:"auto_deploy_paused"`
}

// decodeOptionalBody는 본문이 있으면 JSON으로 읽는다. 없으면 v를 그대로 둔다.
func decodeOptionalBody(w http.ResponseWriter, r *http.Request, v any) bool {
	err := readJSON(w, r, v)
	return errors.Is(err, io.EOF) || acceptBody(w, err, "request body is not valid JSON for this request")
}

// decodeBody는 본문을 JSON으로 읽는다. 읽을 수 없거나 본문이 없으면 invalid로 답하고 false를 돌려준다.
func decodeBody(w http.ResponseWriter, r *http.Request, v any, invalid string) bool {
	return acceptBody(w, readJSON(w, r, v), invalid)
}

// readJSON은 본문의 JSON 값 하나를 읽는다. v에 없는 필드나 뒤에 이어지는 값은 오류고, 본문이 없으면 io.EOF다.
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(limitBody(w, r, maxRequestBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	switch err := dec.Decode(&struct{}{}); {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return err
	}
	return errors.New("trailing value")
}

// acceptBody는 본문을 읽은 오류가 있으면 답하고 false를 돌려준다.
func acceptBody(w http.ResponseWriter, err error, invalid string) bool {
	if err == nil {
		return true
	}
	if !writeIfTooLarge(w, err, "request body is too large") {
		writeError(w, http.StatusBadRequest, "invalid_request", invalid)
	}
	return false
}

// writeActionError는 요청을 거절한 까닭을 오류 응답으로 쓴다.
func (s *Server) writeActionError(w http.ResponseWriter, r *http.Request, err error) {
	var exhausted *store.ErrBuildMinutesExhausted
	var variable *appenv.Error
	switch {
	case errors.As(err, &variable):
		writeEnvError(w, variable)
	case errors.As(err, &exhausted):
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(exhausted.ResetAt.Sub(exhausted.Now).Seconds()))))
		writeError(w, 429, "build_minutes_exhausted", "monthly build minutes exhausted")
	case errors.Is(err, queue.ErrLatestDisabled):
		writeError(w, 503, "deploy_latest_disabled", "latest deployments are disabled")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 404, "app_not_found", "no such app")
	case errors.Is(err, queue.ErrTakenDown):
		writeError(w, 409, "app_taken_down", "an administrator took the app down")
	case errors.Is(err, queue.ErrDeleting), errors.Is(err, store.ErrAppDeleting):
		writeError(w, 409, "app_deleting", "the app is being deleted")
	case errors.Is(err, queue.ErrStale):
		writeError(w, 409, "app_changed", "the app has changed")
	case errors.Is(err, queue.ErrDeploymentNotFound):
		writeError(w, http.StatusNotFound, "deployment_not_found", "the app has no such deployment")
	case errors.Is(err, queue.ErrNeverServed):
		writeError(w, http.StatusConflict, "never_served", "the deployment has never served traffic, so there is nothing to roll back to")
	case errors.Is(err, queue.ErrAlreadyServing):
		writeError(w, http.StatusConflict, "already_serving", "the image of this deployment is serving now")
	case errors.Is(err, queue.ErrImageNotRetained):
		writeError(w, http.StatusConflict, "image_not_retained", "the image of this deployment is no longer kept for rollbacks")
	case errors.Is(err, queue.ErrRollbackUnfinished):
		writeError(w, http.StatusConflict, "rollback_unfinished", "the app has a rollback that has not finished")
	case errors.Is(err, queue.ErrSwitchSent):
		writeError(w, http.StatusConflict, "switch_in_progress", "the running deployment is already switching traffic; try again when it has finished")
	case errors.Is(err, queue.ErrVerifying):
		writeError(w, http.StatusConflict, "verifying", "the outcome of a deployment is being verified; try again when it is settled")
	case errors.Is(err, queue.ErrSourceUnfinished):
		writeError(w, http.StatusConflict, "not_redeployable", "this deployment has not finished yet; redeploy it after it has finished")
	case errors.Is(err, queue.ErrCommitUnresolved):
		writeError(w, http.StatusConflict, "not_redeployable", "the commit of this deployment was never resolved, so there is nothing to redeploy")
	default:
		s.internalError(w, r, err)
	}
}

// handleRollback은 고른 기록의 이미지로 되돌리는 롤백을 접수한다. 자동 배포는 재개할 때까지 멈춘다.
func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	var req rollbackRequest
	if !decodeOptionalBody(w, r, &req) {
		return
	}
	if req.DeploymentID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "deployment_id is required")
		return
	}
	app, ok := s.actionApp(w, r)
	if !ok {
		return
	}
	id, err := s.requests.RequestRollback(r.Context(), app.ID, req.DeploymentID, queue.AppCondition{Name: app.Name})
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "rollback accepted", "app", app.Name, "target", req.DeploymentID, "deployment", id)
	writeJSON(w, http.StatusAccepted, actionResponse{DeploymentID: &id, AutoDeployPaused: true})
}

func (s *Server) handleResumeAutoDeploy(w http.ResponseWriter, r *http.Request) {
	var req resumeRequest
	if !decodeOptionalBody(w, r, &req) {
		return
	}
	app, ok := s.actionApp(w, r)
	if !ok {
		return
	}
	id, err := s.requests.ResumeAutoDeploy(r.Context(), app.ID, req.DeployLatest, queue.AppCondition{Name: app.Name})
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "auto deploy resumed", "app", app.Name, "deploy_latest", req.DeployLatest, "deployment", id)
	writeJSON(w, http.StatusOK, actionResponse{DeploymentID: id, AutoDeployPaused: false})
}

func (s *Server) handleDeployLatest(w http.ResponseWriter, r *http.Request) {
	if !s.DeployLatestEnabled {
		writeError(w, http.StatusServiceUnavailable, "deploy_latest_disabled", "latest deployments are disabled")
		return
	}
	if !decodeOptionalBody(w, r, &struct{}{}) {
		return
	}
	app, ok := s.actionApp(w, r)
	if !ok {
		return
	}
	id, paused, err := s.requests.RequestDeployLatest(r.Context(), app.ID, queue.AppCondition{Name: app.Name})
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "deploy latest accepted", "app", app.Name, "deployment", id)
	writeJSON(w, http.StatusAccepted, actionResponse{DeploymentID: &id, AutoDeployPaused: paused})
}

// handleRedeploy는 끝난 기록의 커밋을 다시 배포하도록 접수한다.
func (s *Server) handleRedeploy(w http.ResponseWriter, r *http.Request) {
	sourceID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || sourceID <= 0 {
		writeError(w, http.StatusNotFound, "deployment_not_found", "the app has no such deployment")
		return
	}
	app, ok := s.actionApp(w, r)
	if !ok {
		return
	}
	id, paused, err := s.requests.RequestRedeploy(r.Context(), app.ID, sourceID, queue.AppCondition{Name: app.Name})
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "redeploy accepted", "app", app.Name, "source", sourceID, "deployment", id)
	writeJSON(w, http.StatusAccepted, actionResponse{DeploymentID: &id, AutoDeployPaused: paused})
}
