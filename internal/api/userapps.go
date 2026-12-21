package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

type takedownResponse struct {
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
	ByLogin string    `json:"by_login,omitempty"`
}

type userAppResponse struct {
	ID         int64             `json:"id"`
	State      store.AppState    `json:"state"`
	Takedown   *takedownResponse `json:"takedown"`
	Name       string            `json:"name"`
	URL        string            `json:"url"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
	Branch         string          `json:"branch"`
	Port           int             `json:"port"`
	HealthPath     string          `json:"health_path"`
	ServiceState   string          `json:"service_state"`
	ServingVersion *servingVersion `json:"serving_version"`
	Serving        bool            `json:"serving"`
	Last           *lastDeployment `json:"last_deployment"`
	Access         struct {
		Lost         bool   `json:"lost"`
		Reason       string `json:"reason,omitempty"`
		ReconnectURL string `json:"reconnect_url,omitempty"`
	} `json:"access"`
}

type lastDeployment struct {
	ID            int64             `json:"id"`
	Trigger       string            `json:"trigger"`
	CommitMessage string            `json:"commit_message,omitempty"`
	StartedAt     *time.Time        `json:"started_at"`
	FinishedAt    *time.Time        `json:"finished_at"`
	Reason        *deploymentReason `json:"reason,omitempty"`
	Redeployable  bool              `json:"redeployable"`
	Status        store.Status      `json:"status"`
	CommitSHA     string            `json:"commit_sha"`
	CreatedAt     time.Time         `json:"created_at"`
}

func (s *Server) userApp(a store.UserApp) userAppResponse {
	out := userAppResponse{ID: a.ID, State: a.State, Name: a.Name, URL: "https://" + deploy.AppHost(a.Name, s.AppDomain), Branch: a.Branch, Port: a.Port, HealthPath: a.HealthPath, Serving: a.Serving}
	if a.Takedown != nil {
		out.Takedown = &takedownResponse{Reason: a.Takedown.Reason, At: a.Takedown.At}
	}
	out.Repository.FullName, out.Repository.HTMLURL = a.FullName, a.RepoURL
	if d := a.Last; d != nil {
		out.Last = userDeploymentResponse(d)
	}
	out.ServiceState = "none"
	if v := a.ServingVersion; v != nil {
		out.ServiceState = "checking"
		if a.Serving {
			out.ServiceState = "serving"
		}
		out.ServingVersion = &servingVersion{CommitSHA: v.CommitSHA, CommitMessage: v.CommitMessage, StartedAt: v.FinishedAt}
	}
	if a.AccessLostReason != "" {
		out.Access.Lost = true
		out.Access.Reason = a.AccessLostReason
		out.Access.ReconnectURL = s.GitHubLogin.InstallURL()
	}
	return out
}

func (s *Server) listUserApps(w http.ResponseWriter, r *http.Request, u store.User) {
	apps, limits, usage, err := s.store.AppOverview(r.Context(), u.ID, "", s.Limits)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]userAppResponse, len(apps))
	count := 0
	for i, a := range apps {
		out[i] = s.userApp(a)
		if a.CountsTowardLimit {
			count++
		}
	}
	writeJSON(w, 200, map[string]any{"apps": out, "count": count, "limit": limits.AppLimit, "usage": usage, "deploy_latest_enabled": s.DeployLatestEnabled})
}

func (s *Server) getUserApp(w http.ResponseWriter, r *http.Request, u store.User) {
	apps, _, usage, err := s.store.AppOverview(r.Context(), u.ID, r.PathValue("name"), s.Limits)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, "app_not_found", "no such app")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, 200, struct {
		userAppResponse
		Usage   store.AppUsage `json:"usage"`
		Enabled bool           `json:"deploy_latest_enabled"`
	}{s.userApp(apps[0]), usage, s.DeployLatestEnabled})
}

type userAppRequest struct {
	Name, Owner, Repo, Branch string
	Port                      int
	HealthPath                string `json:"health_path"`
}

func validHealthPath(path string) bool {
	u, err := url.ParseRequestURI(path)
	return err == nil && len(path) <= maxHealthPathLen && webhook.Plain(path) && strings.HasPrefix(path, "/") &&
		!strings.HasPrefix(u.Path, "//") && !strings.Contains(u.Path, "\\") && !strings.Contains(path, "#")
}

func (s *Server) createUserApp(w http.ResponseWriter, r *http.Request, u store.User) {
	in := userAppRequest{Port: 8080, HealthPath: "/"}
	dec := json.NewDecoder(limitBody(w, r, maxRequestBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
		writeError(w, 400, "invalid_request", "invalid app request")
		return
	}
	switch {
	case len(in.Name) > MaxAppNameLen || !appNamePattern.MatchString(in.Name):
		writeError(w, 400, "invalid_name", "invalid app name")
		return
	case in.Port < 1 || in.Port > 65535:
		writeError(w, 400, "invalid_port", "port must be between 1 and 65535")
		return
	case !validHealthPath(in.HealthPath):
		writeError(w, 400, "invalid_health_path", "expected an absolute path within the app")
		return
	case !ownerName.MatchString(in.Owner) || !repoName.MatchString(in.Repo) || in.Repo == "." || in.Repo == "..":
		writeError(w, 404, "repository_not_found", "no such repository")
		return
	case !validBranch(in.Branch):
		writeError(w, 404, "branch_not_found", "no such branch")
		return
	}
	if err := s.store.AvailableBuildBudget(r.Context(), u.ID, s.Limits); err != nil {
		s.writeActionError(w, r, err)
		return
	}
	var repo github.Repository
	var sha, message string
	var installation int64
	missing := "repository_not_found"
	err := s.readGitHub(r, u, func(ctx context.Context, token string) error {
		var err error
		missing = "repository_not_found"
		repo, err = s.GitHubLogin.Repository(ctx, token, in.Owner, in.Repo)
		if err != nil || repo.Private {
			return err
		}
		missing = "branch_not_found"
		sha, message, err = s.GitHubLogin.BranchHead(ctx, token, repo.FullName, in.Branch)
		if err != nil {
			return err
		}
		missing = "dockerfile_missing"
		if err = s.GitHubLogin.Dockerfile(ctx, token, repo.FullName, sha); err != nil {
			return err
		}
		missing = "repository_not_found"
		installation, err = s.GitHubApp.InstallationID(ctx, repo.FullName)
		if err != nil {
			return err
		}
		// App JWT로는 다른 사용자의 설치도 찾을 수 있다.
		return s.checkUserInstallation(ctx, token, installation)
	})
	if errors.Is(err, github.ErrNotFound) {
		if missing == "dockerfile_missing" {
			writeError(w, 400, missing, "Dockerfile is required at repository root")
		} else {
			writeError(w, 404, missing, "repository or branch not found")
		}
		return
	}
	if err != nil {
		s.githubError(w, r, err)
		return
	}
	if repo.Private {
		writeError(w, 400, "private_repository", "private repositories are not supported")
		return
	}
	addr := "https://github.com/" + repo.FullName
	a, err := s.store.CreateUserAppWithLimits(r.Context(), store.UserApp{
		NewApp:  store.NewApp{Name: in.Name, RepoURL: addr, RepoKey: webhook.RepoKey(addr), Branch: in.Branch, HealthPath: in.HealthPath, Port: in.Port},
		OwnerID: u.ID, RepoID: repo.ID, FullName: repo.FullName, InstallationID: installation,
	}, sha, message, s.Limits)
	switch {
	case errors.Is(err, store.ErrAppNameTaken):
		writeError(w, 409, "name_taken", "app name is already in use")
	case errors.Is(err, store.ErrAppLimit):
		writeError(w, 409, "app_limit_reached", "app limit reached")
	case err != nil:
		s.writeActionError(w, r, err)
	default:
		writeJSON(w, 201, s.userApp(a))
	}
}

func (s *Server) deleteUserApp(w http.ResponseWriter, r *http.Request, u store.User) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeActionError(w, r, store.ErrNotFound)
		return
	}
	a, err := s.store.UserAppByName(r.Context(), u.ID, r.PathValue("name"))
	if err == nil && a.ID != id {
		err = store.ErrNotFound
	}
	if err == nil {
		err = s.requests.Delete(r.Context(), id, u.ID)
	}
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "app change accepted", "action", "delete", "actor", u.ID, "app", id)
	// 접수 뒤 이미 삭제가 끝나고 이름을 다시 썼을 수도 있어 원래 ID로 읽는다.
	updated, err := s.store.AdminAppByID(r.Context(), id)
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s.userApp(updated.UserApp))
}
