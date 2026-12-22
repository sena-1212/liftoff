package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/sena-1212/liftoff/internal/store"
)

type deploymentApp struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Branch        string `json:"branch"`
	RepositoryURL string `json:"repository_url"`
}

type userHistoryItem struct {
	*lastDeployment
	App     deploymentApp `json:"app"`
	Serving bool          `json:"serving"`
}

func historyItem(d store.UserDeployment) userHistoryItem {
	return userHistoryItem{
		lastDeployment: userDeploymentResponse(&d.Deployment),
		App:            deploymentApp{ID: d.AppID, Name: d.AppName, Branch: d.Branch, RepositoryURL: d.RepoURL},
		Serving:        d.Serving,
	}
}

func (s *Server) listUserDeployments(w http.ResponseWriter, r *http.Request, u store.User) {
	limit, ok := intQuery(w, r, "limit", 20, 1, 100)
	if !ok {
		return
	}
	q := r.URL.Query()
	readID := func(key string) (int64, bool) {
		raw := q.Get(key)
		if raw == "" {
			return 0, true
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			writeError(w, 400, "invalid_request", key+" must be a positive integer")
			return 0, false
		}
		return id, true
	}
	app, ok := readID("app")
	if !ok {
		return
	}
	before, ok := readID("before")
	if !ok {
		return
	}
	filter := store.UserDeploymentFilter{AppID: app}
	switch status := q.Get("status"); status {
	case "":
	case "in_progress":
		filter.Statuses = []store.Status{store.StatusQueued, store.StatusRunning, store.StatusVerifying}
	case "succeeded", "failed", "skipped", "canceled":
		filter.Statuses = []store.Status{store.Status(status)}
	default:
		writeError(w, 400, "invalid_request", "invalid deployment status")
		return
	}
	page, next, err := s.store.ListUserDeployments(r.Context(), u.ID, filter, before, limit)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]userHistoryItem, len(page))
	for i, d := range page {
		items[i] = historyItem(d)
	}
	writeJSON(w, 200, struct {
		Deployments []userHistoryItem `json:"deployments"`
		NextBefore  *int64            `json:"next_before"`
	}{items, next})
}

func (s *Server) getUserDeployment(w http.ResponseWriter, r *http.Request, u store.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, 404, "deployment_not_found", "no such deployment")
		return
	}
	d, err := s.store.GetUserDeployment(r.Context(), u.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, "deployment_not_found", "no such deployment")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var version *servingVersion
	if v := d.ServingVersion; v != nil {
		version = &servingVersion{CommitSHA: v.CommitSHA, CommitMessage: v.CommitMessage, StartedAt: v.FinishedAt}
	}
	writeJSON(w, 200, struct {
		userHistoryItem
		Latest         bool            `json:"latest"`
		ServingVersion *servingVersion `json:"serving_version"`
		Stages         []stageResponse `json:"stages"`
		Logs           logsResponse    `json:"logs"`
	}{historyItem(d.UserDeployment), d.Latest, version, deploymentStages(d), deploymentLogs(d)})
}
