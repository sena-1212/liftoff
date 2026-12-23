package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/store"
)

// githubReadTimeout은 요청 하나에서 GitHub에 쓰는 시간이다. 토큰의 갱신을 기다린 시간도 들어간다.
// 이유를 담은 오류를 webRequestTimeout(15초) 안에 답할 수 있게 그보다 짧다.
const githubReadTimeout = 12 * time.Second

// GitHub의 계정과 저장소 이름에 쓰는 문자다. 저장소 이름 "."과 ".."은 따로 거른다.
var (
	ownerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	repoName  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type installationsResponse struct {
	Installations []installationResponse `json:"installations"`
	InstallURL    string                 `json:"install_url"`
}

type installationResponse struct {
	ID      int64           `json:"id"`
	Account accountResponse `json:"account"`
}

type accountResponse struct {
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

type repositoriesResponse struct {
	Repositories []repositoryResponse `json:"repositories"`
	Truncated    bool                 `json:"truncated"`
}

type repositoryResponse struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
}

func newRepositoryResponse(r github.Repository) repositoryResponse {
	return repositoryResponse{ID: r.ID, Name: r.Name, FullName: r.FullName, Private: r.Private, DefaultBranch: r.DefaultBranch}
}

// 쪽을 나눠 부른 목록의 응답이다. LastPage는 지금 아는 마지막 쪽 번호다.
type installationsPageResponse struct {
	installationsResponse
	LastPage int `json:"last_page"`
}

type repositoriesPageResponse struct {
	Repositories []pagedRepositoryResponse `json:"repositories"`
	TotalCount   int                       `json:"total_count"`
	LastPage     int                       `json:"last_page"`
}

type pagedRepositoryResponse struct {
	repositoryResponse
	PushedAt *time.Time `json:"pushed_at"`
}

type branchesPageResponse struct {
	Branches []string `json:"branches"`
	LastPage int      `json:"last_page"`
}

type branchesResponse struct {
	Branches  []string `json:"branches"`
	Truncated bool     `json:"truncated"`
}

// pageQuery는 요청의 page다. 쪽을 나누지 않고 부르는 옛 화면이면 0이다.
func pageQuery(w http.ResponseWriter, r *http.Request) (int, bool) {
	return intQuery(w, r, "page", 0, 1, math.MaxInt32)
}

// handleListInstallations는 사용자가 저장소를 열어 준 계정과 조직을 돌려준다.
func (s *Server) handleListInstallations(w http.ResponseWriter, r *http.Request, user store.User) {
	number, ok := pageQuery(w, r)
	if !ok {
		return
	}
	var page github.Page[github.Installation]
	err := s.readGitHub(r, user, func(ctx context.Context, token string) (err error) {
		if number == 0 {
			page.Items, err = s.GitHubLogin.Installations(ctx, token)
		} else {
			page, err = s.GitHubLogin.InstallationsPage(ctx, token, number)
		}
		return err
	})
	if err != nil {
		s.githubError(w, r, err)
		return
	}
	resp := installationsResponse{Installations: make([]installationResponse, 0, len(page.Items)), InstallURL: s.GitHubLogin.InstallURL()}
	for _, i := range page.Items {
		resp.Installations = append(resp.Installations, installationResponse{ID: i.ID, Account: accountResponse(i.Account)})
	}
	if number == 0 {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, installationsPageResponse{installationsResponse: resp, LastPage: page.Last})
}

// checkUserInstallation은 사용자가 쓸 수 있는 설치인지 확인한다. 일시 중지된 설치는 목록에서 빠진다.
func (s *Server) checkUserInstallation(ctx context.Context, token string, installationID int64) error {
	installations, err := s.GitHubLogin.Installations(ctx, token)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(installations, func(i github.Installation) bool { return i.ID == installationID }) {
		return github.ErrNotFound
	}
	return nil
}

// handleListRepositories는 설치 하나에 열어 준 저장소를 돌려준다. page가 있으면 그 쪽만 GitHub의 순서로, 없으면 이름순이다.
func (s *Server) handleListRepositories(w http.ResponseWriter, r *http.Request, user store.User) {
	notFound := func() {
		writeError(w, http.StatusNotFound, "installation_not_found", "no such installation")
	}
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 63)
	if err != nil || id == 0 {
		notFound()
		return
	}
	number, ok := pageQuery(w, r)
	if !ok {
		return
	}
	installationID := int64(id)
	var page github.Page[github.Repository]
	var truncated bool
	err = s.readGitHub(r, user, func(ctx context.Context, token string) error {
		// GitHub는 일시 중지된 설치의 저장소도 돌려주므로, 쓸 수 있는 설치인지 먼저 본다.
		if err := s.checkUserInstallation(ctx, token, installationID); err != nil {
			return err
		}
		var err error
		if number == 0 {
			page.Items, truncated, err = s.GitHubLogin.Repositories(ctx, token, installationID)
		} else {
			page, err = s.GitHubLogin.RepositoriesPage(ctx, token, installationID, number)
		}
		return err
	})
	if errors.Is(err, github.ErrNotFound) {
		notFound()
		return
	}
	if err != nil {
		s.githubError(w, r, err)
		return
	}
	if number == 0 {
		resp := repositoriesResponse{Repositories: make([]repositoryResponse, 0, len(page.Items)), Truncated: truncated}
		for _, repo := range page.Items {
			resp.Repositories = append(resp.Repositories, newRepositoryResponse(repo))
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	resp := repositoriesPageResponse{Repositories: make([]pagedRepositoryResponse, 0, len(page.Items)), TotalCount: page.Total, LastPage: page.Last}
	for _, repo := range page.Items {
		item := pagedRepositoryResponse{repositoryResponse: newRepositoryResponse(repo)}
		if !repo.PushedAt.IsZero() {
			item.PushedAt = &repo.PushedAt
		}
		resp.Repositories = append(resp.Repositories, item)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleListBranches는 저장소의 브랜치 이름을 돌려준다. page가 있으면 그 쪽만이다.
func (s *Server) handleListBranches(w http.ResponseWriter, r *http.Request, user store.User) {
	notFound := func() {
		writeError(w, http.StatusNotFound, "repository_not_found", "no such repository")
	}
	owner, repo := r.PathValue("owner"), r.PathValue("repo")
	if !ownerName.MatchString(owner) || !repoName.MatchString(repo) || repo == "." || repo == ".." {
		notFound()
		return
	}
	number, ok := pageQuery(w, r)
	if !ok {
		return
	}
	var page github.Page[string]
	var truncated bool
	err := s.readGitHub(r, user, func(ctx context.Context, token string) (err error) {
		if number == 0 {
			page.Items, truncated, err = s.GitHubLogin.Branches(ctx, token, owner, repo)
		} else {
			page, err = s.GitHubLogin.BranchesPage(ctx, token, owner, repo, number)
		}
		return err
	})
	if errors.Is(err, github.ErrNotFound) {
		notFound()
		return
	}
	if err != nil {
		s.githubError(w, r, err)
		return
	}
	branches := append([]string{}, page.Items...)
	if number == 0 {
		writeJSON(w, http.StatusOK, branchesResponse{Branches: branches, Truncated: truncated})
		return
	}
	writeJSON(w, http.StatusOK, branchesPageResponse{Branches: branches, LastPage: page.Last})
}

// readGitHub는 정한 시간 안에서 사용자의 GitHub 토큰으로 read를 부른다.
func (s *Server) readGitHub(r *http.Request, user store.User, read func(ctx context.Context, token string) error) error {
	ctx, cancel := context.WithTimeout(r.Context(), s.githubTimeout)
	defer cancel()
	return s.withGitHubToken(ctx, user.ID, read)
}

// githubError는 GitHub에서 읽지 못한 이유를 화면이 구분할 수 있게 답한다.
// GitHub의 오류를 502나 504로 답하면 Cloudflare가 자기 오류 화면으로 바꿀 수 있어 503으로 답한다.
func (s *Server) githubError(w http.ResponseWriter, r *http.Request, err error) {
	var limited *github.RateLimitError
	switch {
	case errors.Is(err, errGitHubReconnect):
		writeError(w, http.StatusConflict, "github_reconnect_required", "github must be connected again")
	case errors.As(err, &limited):
		s.log.WarnContext(r.Context(), "github request failed", "path", r.URL.Path, "error", err)
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.RetryAfter.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "github_rate_limited", "the github rate limit was exceeded")
	case errors.Is(err, errGitHubUnavailable), errors.Is(err, github.ErrNotFound):
		s.log.WarnContext(r.Context(), "github request failed", "path", r.URL.Path, "error", err)
		writeError(w, http.StatusServiceUnavailable, "github_unavailable", "github could not be read")
	default:
		s.internalError(w, r, err)
	}
}
