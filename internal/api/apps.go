package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

const (
	defaultHealthPath = "/up"
	defaultPort       = 80
	// 앱 이름은 컨테이너 이름(liftoff-<이름>-<기록 ID>)에도 쓴다. DNS 라벨 한도 63자를 넘으면 프록시가 찾지 못한다.
	MaxAppNameLen  = 32
	maxRequestBody = protocol.MaxRequestBody
	// repo_key와 branch의 합이 PostgreSQL B-tree 항목의 한도(약 2700바이트)에 들어야 한다.
	maxRepoURLLen = 2048
	// git은 ref를 파일로 저장한다(NAME_MAX 255바이트).
	maxBranchLen = 255
	// AWS ELB의 HealthCheckPath 한도와 같다.
	maxHealthPathLen = 1024
)

var appNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// validBranch는 name을 저장하고 git 명령의 인자로 넘길 수 있는지 본다. git의 브랜치 이름 규칙은 확인하지 않는다.
func validBranch(name string) bool {
	return name != "" && len(name) <= maxBranchLen && !strings.HasPrefix(name, "-") && webhook.Plain(name)
}

type createAppRequest struct {
	Name       string `json:"name"`
	RepoURL    string `json:"repo_url"`
	Branch     string `json:"branch"`
	HealthPath string `json:"health_path"`
	Port       int    `json:"port"`
	// 헬스체크를 기다리는 시간과 종료 신호 뒤 강제로 끝내기까지의 시간(초). 0이거나 없으면 기본값이다.
	DeployTimeoutSeconds int `json:"deploy_timeout_seconds"`
	StopTimeoutSeconds   int `json:"stop_timeout_seconds"`
}

// updateAppRequest의 없는 필드는 바꾸지 않고, 0은 기본값으로 되돌린다.
type updateAppRequest struct {
	DeployTimeoutSeconds *int `json:"deploy_timeout_seconds"`
	StopTimeoutSeconds   *int `json:"stop_timeout_seconds"`
}

type appResponse struct {
	ID               int64  `json:"id"`
	Name             string `json:"name"`
	RepoURL          string `json:"repo_url"`
	Branch           string `json:"branch"`
	HealthPath       string `json:"health_path"`
	Port             int    `json:"port"`
	Host             string `json:"host"`
	AutoDeployPaused bool   `json:"auto_deploy_paused"`
	// 정하지 않은 앱에서는 기본값(30, 10)을 보인다. 에이전트에 따로 정한 값이 있으면 그 값이 쓰인다.
	DeployTimeoutSeconds int       `json:"deploy_timeout_seconds"`
	StopTimeoutSeconds   int       `json:"stop_timeout_seconds"`
	CreatedAt            time.Time `json:"created_at"`
	// Container는 점검이나 보고가 마지막으로 본 컨테이너다. 본 적이 없으면 없다.
	Container *containerResponse `json:"container,omitempty"`
}

type containerResponse struct {
	// Name은 상태를 본 컨테이너다. 배포 직후에는 이전 버전일 수 있다.
	Name string `json:"name"`
	// State는 running, stopped, missing, paused, restarting, dead, removing 가운데 하나다.
	State string `json:"state"`
	// CheckedAt은 이 상태를 점검이나 에이전트의 보고로 마지막으로 확인한 시각이다.
	CheckedAt time.Time `json:"checked_at"`
	// RestartAttemptedAt은 다시 시작을 마지막으로 허락한 시각이다.
	RestartAttemptedAt *time.Time `json:"restart_attempted_at,omitempty"`
}

func (s *Server) toAppResponse(a store.App) appResponse {
	var container *containerResponse
	if c := a.Container; c != nil {
		container = &containerResponse{Name: c.Name, State: c.State, CheckedAt: c.CheckedAt, RestartAttemptedAt: c.RestartAt}
	}
	return appResponse{
		ID:               a.ID,
		Name:             a.Name,
		RepoURL:          a.RepoURL,
		Branch:           a.Branch,
		HealthPath:       a.HealthPath,
		Port:             a.Port,
		Host:             deploy.AppHost(a.Name, s.AppDomain),
		AutoDeployPaused: a.AutoDeployPaused,
		CreatedAt:        a.CreatedAt,
		Container:        container,

		DeployTimeoutSeconds: cmp.Or(a.DeployTimeoutSeconds, int(deploy.DefaultDeployTimeout.Seconds())),
		StopTimeoutSeconds:   cmp.Or(a.StopTimeoutSeconds, int(deploy.DefaultStopTimeout.Seconds())),
	}
}

// validTimeoutSeconds는 v가 0(기본값)이거나 limit 이하인지 본다.
func validTimeoutSeconds(v int, limit time.Duration) bool {
	// 나노초로 바꿔 곱하면 큰 값이 넘쳐 검사를 지난다.
	return v >= 0 && v <= int(limit/time.Second)
}

func timeoutRangeMessage(field string, limit time.Duration) string {
	return fmt.Sprintf("%s must be between 1 and %d seconds, or 0 for the default", field, int(limit.Seconds()))
}

// validate는 요청을 검증하고 기본값을 채운 등록 값을 돌려준다.
func (r createAppRequest) validate() (store.NewApp, error) {
	name := r.Name
	if len(name) == 0 || len(name) > MaxAppNameLen || !appNamePattern.MatchString(name) {
		return store.NewApp{}, fmt.Errorf("name must be 1-%d characters of a-z, 0-9 and '-', and must not start or end with '-'", MaxAppNameLen)
	}
	repo, err := webhook.ParseRepo(r.RepoURL)
	if err != nil {
		return store.NewApp{}, fmt.Errorf("repo_url %w", err)
	}
	// 키는 주소보다 길지 않다.
	if len(repo.URL) > maxRepoURLLen {
		return store.NewApp{}, fmt.Errorf("repo_url must be at most %d bytes", maxRepoURLLen)
	}
	if !validBranch(r.Branch) {
		return store.NewApp{}, fmt.Errorf("branch must be a branch name such as main or release/1.0, at most %d bytes, without whitespace, control characters or U+FFFD", maxBranchLen)
	}
	healthPath := r.HealthPath
	if healthPath == "" {
		healthPath = defaultHealthPath
	}
	if !strings.HasPrefix(healthPath, "/") || len(healthPath) > maxHealthPathLen || !webhook.Plain(healthPath) {
		return store.NewApp{}, fmt.Errorf("health_path must start with '/' and be at most %d bytes, without whitespace, control characters or U+FFFD", maxHealthPathLen)
	}
	port := r.Port
	if port == 0 {
		port = defaultPort
	}
	if port < 1 || port > 65535 {
		return store.NewApp{}, errors.New("port must be between 1 and 65535")
	}
	if !validTimeoutSeconds(r.DeployTimeoutSeconds, deploy.MaxDeployTimeout) {
		return store.NewApp{}, errors.New(timeoutRangeMessage("deploy_timeout_seconds", deploy.MaxDeployTimeout))
	}
	if !validTimeoutSeconds(r.StopTimeoutSeconds, deploy.MaxStopTimeout) {
		return store.NewApp{}, errors.New(timeoutRangeMessage("stop_timeout_seconds", deploy.MaxStopTimeout))
	}
	return store.NewApp{
		Name:                 name,
		RepoURL:              repo.URL,
		RepoKey:              repo.Key,
		Branch:               r.Branch,
		HealthPath:           healthPath,
		Port:                 port,
		DeployTimeoutSeconds: r.DeployTimeoutSeconds,
		StopTimeoutSeconds:   r.StopTimeoutSeconds,
	}, nil
}

func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request) {
	var req createAppRequest
	dec := json.NewDecoder(limitBody(w, r, maxRequestBody))
	dec.DisallowUnknownFields()
	// 객체 하나만 받는다. 뒤에 다른 값이 이어지면 저장하지 않는다.
	err := dec.Decode(&req)
	if err == nil {
		switch err = dec.Decode(&struct{}{}); err {
		case io.EOF:
			err = nil
		case nil:
			err = errors.New("trailing value")
		}
	}
	if writeIfTooLarge(w, err, "request body is too large") {
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be a single JSON object with name, repo_url, branch, health_path, port, deploy_timeout_seconds and stop_timeout_seconds")
		return
	}
	in, err := req.validate()
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	app, err := s.store.CreateApp(r.Context(), in)
	if errors.Is(err, store.ErrAppNameTaken) {
		writeError(w, http.StatusConflict, "app_name_taken", fmt.Sprintf("an app named %q already exists", in.Name))
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.toAppResponse(app))
}

func (s *Server) handleGetApp(w http.ResponseWriter, r *http.Request) {
	app, ok := s.loadApp(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.toAppResponse(app))
}

func (r updateAppRequest) validate() (store.AppUpdate, error) {
	if r.DeployTimeoutSeconds == nil && r.StopTimeoutSeconds == nil {
		return store.AppUpdate{}, errors.New("request body must be a JSON object with deploy_timeout_seconds or stop_timeout_seconds")
	}
	if r.DeployTimeoutSeconds != nil && !validTimeoutSeconds(*r.DeployTimeoutSeconds, deploy.MaxDeployTimeout) {
		return store.AppUpdate{}, errors.New(timeoutRangeMessage("deploy_timeout_seconds", deploy.MaxDeployTimeout))
	}
	if r.StopTimeoutSeconds != nil && !validTimeoutSeconds(*r.StopTimeoutSeconds, deploy.MaxStopTimeout) {
		return store.AppUpdate{}, errors.New(timeoutRangeMessage("stop_timeout_seconds", deploy.MaxStopTimeout))
	}
	return store.AppUpdate{DeployTimeoutSeconds: r.DeployTimeoutSeconds, StopTimeoutSeconds: r.StopTimeoutSeconds}, nil
}

// handleUpdateApp은 앱의 설정을 바꾼다. 바뀐 값은 그 뒤에 시작하는 배포부터 쓴다.
func (s *Server) handleUpdateApp(w http.ResponseWriter, r *http.Request) {
	var req updateAppRequest
	if !decodeOptionalBody(w, r, &req) {
		return
	}
	in, err := req.validate()
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	expected, ok := tokenAppID(w, r)
	if !ok {
		return
	}
	in.ExpectedID = expected
	app, err := s.store.UpdateApp(r.Context(), r.PathValue("name"), in)
	if expected == nil && errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "app_not_found", fmt.Sprintf("no app named %q", r.PathValue("name")))
		return
	}
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.toAppResponse(app))
}

// tokenAppID는 쿼리의 id다. 없으면 nil이고, 해석할 수 없는 값은 없는 것으로 보지 않고 거절한다.
func tokenAppID(w http.ResponseWriter, r *http.Request) (*int64, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err == nil && !query.Has("id") {
		return nil, true
	}
	id, parseErr := strconv.ParseInt(query.Get("id"), 10, 64)
	if err != nil || len(query["id"]) != 1 || parseErr != nil || id <= 0 {
		writeError(w, 404, "app_not_found", "no such app")
		return nil, false
	}
	return &id, true
}

// actionApp은 요청이 가리키는 앱의 ID와 이름이다. 둘이 맞는지는 큐가 앱 행을 잠그고 확인한다.
func (s *Server) actionApp(w http.ResponseWriter, r *http.Request) (store.App, bool) {
	id, ok := tokenAppID(w, r)
	if !ok {
		return store.App{}, false
	}
	if id == nil {
		return s.loadApp(w, r)
	}
	return store.App{ID: *id, Name: r.PathValue("name")}, true
}

// loadApp은 경로의 이름으로 앱을 찾는다. 없으면 404를 쓰고 false다.
func (s *Server) loadApp(w http.ResponseWriter, r *http.Request) (store.App, bool) {
	name := r.PathValue("name")
	app, err := s.store.AppByName(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "app_not_found", fmt.Sprintf("no app named %q", name))
		return store.App{}, false
	}
	if err != nil {
		s.internalError(w, r, err)
		return store.App{}, false
	}
	return app, true
}
