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
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

const (
	defaultHealthPath = "/up"
	defaultPort       = 80
	// MaxAppNameLen은 앱 이름의 길이 상한이다. 앱 이름은 호스트 이름(<이름>.<앱 도메인>,
	// 기본 <이름>.localhost)과 컨테이너 이름(liftoff-<이름>-<기록 ID>)에 쓴다.
	// 컨테이너 이름이 DNS 라벨 한도 63자를 넘으면 프록시가 찾지 못하므로 이름 길이를 제한한다.
	MaxAppNameLen  = 32
	maxRequestBody = 1 << 20
	// 저장할 수 있는 길이다(바이트). apps의 (repo_key, branch) 인덱스 항목 하나는 PostgreSQL B-tree의 한도
	// (약 2700바이트)를 넘을 수 없으므로 둘의 합이 그 안에 들게 한다.
	// 주소 2048: URL 길이로 널리 쓰는 값(사이트맵 프로토콜의 <loc> 한도). 인덱스 한도 때문에 RFC 9110이 권하는 8000은 쓸 수 없다.
	maxRepoURLLen = 2048
	// 브랜치 255: 파일 이름 한도(NAME_MAX 255바이트). git은 ref를 파일로 저장한다.
	maxBranchLen = 255
	// health_path 1024: AWS ELB의 HealthCheckPath 한도(CreateTargetGroup API, 1~1024).
	maxHealthPathLen = 1024
)

var appNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// validBranch는 name을 브랜치 이름으로 저장하고 git 명령의 인자로 넘길 수 있는지 본다: 비어 있지 않고,
// 저장할 수 있는 길이이고, 공백과 제어 문자, U+FFFD가 없고, 옵션처럼 '-'로 시작하지 않는다.
//
// git의 브랜치 이름 규칙(git check-ref-format)을 여기서 다시 구현하지 않는다. git이 받지 않는 이름이나 저장소에 없는
// 이름은 어떤 push와도 맞지 않아 배포가 시작되지 않는다. 등록 때는 저장소를 읽지 않으므로 둘을 구별할 수 없다.
func validBranch(name string) bool {
	return name != "" && len(name) <= maxBranchLen && !strings.HasPrefix(name, "-") && webhook.Plain(name)
}

type createAppRequest struct {
	Name       string `json:"name"`
	RepoURL    string `json:"repo_url"`
	Branch     string `json:"branch"`
	HealthPath string `json:"health_path"`
	Port       int    `json:"port"`
	// DeployTimeoutSeconds는 새 버전이 헬스체크를 통과하기를 기다리는 시간(초), StopTimeoutSeconds는 이전 버전에 종료
	// 신호를 보낸 뒤 강제로 끝내기까지 기다리는 시간(초)이다. 0이거나 없으면 기본값이다(port와 같다).
	DeployTimeoutSeconds int `json:"deploy_timeout_seconds"`
	StopTimeoutSeconds   int `json:"stop_timeout_seconds"`
}

// updateAppRequest는 앱 수정 요청이다. 없는 필드는 바꾸지 않고, 0은 기본값으로 되돌린다.
type updateAppRequest struct {
	DeployTimeoutSeconds *int `json:"deploy_timeout_seconds"`
	StopTimeoutSeconds   *int `json:"stop_timeout_seconds"`
}

type appResponse struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	RepoURL    string `json:"repo_url"`
	Branch     string `json:"branch"`
	HealthPath string `json:"health_path"`
	Port       int    `json:"port"`
	Host       string `json:"host"`
	// AutoDeployPaused는 롤백 요청으로 자동 배포가 멈춰 있는지다. 재개 요청으로 푼다.
	AutoDeployPaused bool `json:"auto_deploy_paused"`
	// DeployTimeoutSeconds와 StopTimeoutSeconds는 정하지 않은 앱에서는 기본값(30, 10)이다. 에이전트에 따로 정한 값이
	// 있으면 그 값이 쓰인다(docs/operations.md).
	DeployTimeoutSeconds int       `json:"deploy_timeout_seconds"`
	StopTimeoutSeconds   int       `json:"stop_timeout_seconds"`
	CreatedAt            time.Time `json:"created_at"`
	// Container는 주기 점검이 마지막으로 본 서비스 중인 컨테이너다. 아직 본 적이 없으면(옛 에이전트 포함) 없다.
	Container *containerResponse `json:"container,omitempty"`
}

// containerResponse는 서비스 중인 컨테이너의 마지막 점검 결과다.
type containerResponse struct {
	// Name은 상태를 본 컨테이너다. 그 뒤 서비스 중인 버전이 바뀌었으면 다음 점검 전까지 이전 컨테이너다.
	Name string `json:"name"`
	// State는 running, stopped, missing, paused, restarting, dead, removing 가운데 하나다.
	State     string    `json:"state"`
	CheckedAt time.Time `json:"checked_at"`
	// RestartAttemptedAt은 Liftoff가 멈춘 컨테이너의 다시 시작을 마지막으로 허락한 시각이다(에이전트가 실행을 시작한 때).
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

// validTimeoutSeconds는 초 단위 값이 0(기본값)이거나 1초 이상 limit 이하인지 본다.
func validTimeoutSeconds(v int, limit time.Duration) bool {
	// 초 단위로 비교한다. 나노초로 바꿔 곱하면 큰 값이 넘쳐 음수가 되어 검사를 지난다.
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
	// 인덱스에 들어가는 것은 키지만, 키는 주소에 ASCII 소문자 변환과 떼어 내기만 해서 만드므로 주소보다 길지 않다.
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
	// 객체 하나만 받는다. 뒤에 다른 값이 이어지면 앞의 객체도 저장하지 않는다.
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

// validate는 요청을 검증하고 저장할 값을 돌려준다.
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

// handleUpdateApp은 앱의 설정을 바꾼다. 배포는 시작하는 순간 읽은 값을 기록에 고정하므로, 바뀐 값은 그 뒤에 시작하는 배포(와 그 배포가 만든 컨테이너를 멈출 때)부터 쓴다.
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
	expected, ok := operatorAppID(w, r)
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

// operatorAppID는 id가 생략됐을 때만 이름으로 변경하도록 한다.
// 잘못된 이스케이프가 있는 id도 생략으로 처리하지 않도록 쿼리 파싱 오류를 확인한다.
func operatorAppID(w http.ResponseWriter, r *http.Request) (*int64, bool) {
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

// actionApp은 요청이 가리키는 ID와 이름을 접수에 넘긴다. 둘의 일치 여부는 앱 행을 잠근 큐에서 확인한다.
func (s *Server) actionApp(w http.ResponseWriter, r *http.Request) (store.App, bool) {
	id, ok := operatorAppID(w, r)
	if !ok {
		return store.App{}, false
	}
	if id == nil {
		return s.loadApp(w, r)
	}
	return store.App{ID: *id, Name: r.PathValue("name")}, true
}

// loadApp은 경로의 이름으로 앱을 찾는다. 없으면 404를 쓰고 false를 돌려준다.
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
