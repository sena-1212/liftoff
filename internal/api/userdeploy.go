package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

type servingVersion struct {
	CommitSHA     string     `json:"commit_sha"`
	CommitMessage string     `json:"commit_message,omitempty"`
	StartedAt     *time.Time `json:"started_at"`
}

type deploymentReason struct {
	Code   deploy.ReasonCode    `json:"code"`
	Detail *deploy.ReasonDetail `json:"detail,omitempty"`
}

func userDeploymentResponse(d *store.Deployment) *lastDeployment {
	trigger := string(d.Kind)
	if d.Origin != nil && *d.Origin == "app_create" {
		trigger = "app_create"
	} else if d.Kind == store.KindAuto {
		trigger = "push"
		if d.SourceDeploymentID != nil {
			trigger = "auto_deploy_resume"
		}
	}
	finished := d.Status != store.StatusQueued && d.Status != store.StatusRunning && d.Status != store.StatusVerifying
	return &lastDeployment{
		ID: d.ID, Status: d.Status, Trigger: trigger,
		CommitSHA: d.CommitSHA, CommitMessage: d.CommitMessage,
		CreatedAt: d.CreatedAt, StartedAt: d.StartedAt, FinishedAt: d.FinishedAt,
		Reason: publicReason(d), Redeployable: finished && d.CommitSHA != "",
	}
}

// publicReason은 사용자에게 허용한 코드와 필요한 값만 내보낸다.
func publicReason(d *store.Deployment) *deploymentReason {
	code := d.ReasonCode
	switch d.Status {
	case store.StatusQueued, store.StatusVerifying:
		if code == "" && d.WaitingReason == nil && d.Status == store.StatusQueued {
			return nil
		}
		if code != deploy.WaitGitHub && code != deploy.WaitBuildSlot {
			code = deploy.WaitLiftoff
		}
		return &deploymentReason{Code: code}
	case store.StatusSkipped, store.StatusCanceled:
		switch code {
		case deploy.Superseded, deploy.AlreadyServing, deploy.AutoDeployPaused, deploy.RollbackSuperseded, deploy.TakenDown, deploy.Deleting, deploy.BuildMinutesExhausted:
		default:
			return nil
		}
	case store.StatusFailed:
		switch code {
		case deploy.DockerfileMissing, deploy.BuildMethodMissing, deploy.StartCommandMissing, deploy.BuildFailed, deploy.BuildTimeout, deploy.StartFailed, deploy.HealthFailed, deploy.BranchMissing, deploy.OwnerNotApproved, deploy.AccessLost, deploy.OwnerAccessLost, deploy.RepoPrivate, deploy.GitHubUnavailable:
		default:
			code = deploy.Liftoff
		}
	default:
		return nil
	}
	r := &deploymentReason{Code: code}
	if v := d.ReasonDetail; v != nil {
		switch code {
		case deploy.BuildFailed:
			r.Detail = &deploy.ReasonDetail{Output: deploy.Redact(v.Output)}
		case deploy.BuildTimeout:
			r.Detail = &deploy.ReasonDetail{TimeoutSeconds: v.TimeoutSeconds}
		case deploy.HealthFailed:
			r.Detail = &deploy.ReasonDetail{Port: v.Port, Path: v.Path}
		case deploy.BuildMinutesExhausted:
			r.Detail = &deploy.ReasonDetail{ResetAt: v.ResetAt}
		}
	}
	return r
}

func (s *Server) userDeploy(w http.ResponseWriter, r *http.Request, u store.User) {
	appID, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || appID <= 0 {
		s.writeActionError(w, r, store.ErrNotFound)
		return
	}
	condition := queue.AppCondition{Name: r.PathValue("name"), OwnerID: u.ID}
	log := s.log.With("user", u.ID, "app", appID)
	accepted := "deploy latest accepted"
	var id int64
	var paused bool
	if source := r.PathValue("id"); source != "" {
		sourceID, parseErr := strconv.ParseInt(source, 10, 64)
		if parseErr != nil || sourceID <= 0 {
			s.writeActionError(w, r, store.ErrNotFound)
			return
		}
		log, accepted = log.With("source", sourceID), "redeploy accepted"
		id, paused, err = s.requests.RequestRedeploy(r.Context(), appID, sourceID, condition)
	} else {
		condition.LatestDisabled = !s.DeployLatestEnabled
		if !decodeOptionalBody(w, r, &struct{}{}) {
			return
		}
		id, paused, err = s.requests.RequestDeployLatest(r.Context(), appID, condition)
	}
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	log.InfoContext(r.Context(), accepted, "deployment", id)
	writeJSON(w, http.StatusAccepted, actionResponse{DeploymentID: &id, AutoDeployPaused: paused})
}
