// Package api는 Liftoff 서버의 HTTP API다.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
)

// webRequestTimeout은 화면의 요청 하나를 처리하는 시간 상한이다. DB가 응답 없이 멈춰도 오류로 답한다.
// GitHub 로그인의 10초보다 길고, 화면이 기다리는 시간과 서버가 종료할 때 기다리는 시간(각각 15초)을 넘지 않는다.
const webRequestTimeout = 15 * time.Second

// Server는 HTTP 요청을 처리한다. 상태는 모두 DB에 있어 여러 인스턴스를 함께 띄울 수 있다.
type Server struct {
	store *store.Store
	// logins는 로그인 콜백이 사용자·토큰·세션을 저장하는 곳이다. 운영에서는 store다.
	// 시험이 단계별 저장 실패를 내려고 다른 구현을 넣는다.
	logins                                          loginStore
	requests                                        DeploymentRequests
	commands                                        AgentCommands
	webhookSecret                                   []byte
	AppWebhookSecret                                []byte
	PreviousWebhookSecret, PreviousAppWebhookSecret []byte
	// operatorTokenHash는 토큰 API 경로가 받는 운영 토큰의 SHA-256 값이다. 토큰 값 자체는 두지 않는다.
	operatorTokenHash []byte
	log               *slog.Logger
	// ClientIPHeader는 요청 로그의 client_ip를 읽을 헤더 이름이다. 서버 앞의 프록시가 실제 클라이언트 IP를 넣어 주고
	// 그 프록시를 거치지 않은 요청은 서버에 닿지 않을 때만 설정한다. 비어 있으면 연결한 쪽의 IP를 쓴다.
	ClientIPHeader string
	// AppDomain은 앱 호스트의 도메인이다. 비어 있으면 localhost를 쓴다.
	AppDomain string
	// DeployLatestEnabled는 서버와 에이전트 업그레이드가 끝난 뒤 최신 배포 접수를 연다.
	DeployLatestEnabled bool
	AppRemovalEnabled   bool

	// WebURL은 화면의 주소(스킴과 호스트, 경로 없음)다. 로그인은 이 주소로만 돌아가고, 화면의 요청은 이 주소에서 온 것만 받는다.
	// WebURL, GitHubLogin, Secrets 중 하나라도 비어 있으면 로그인을, AdminGitHubIDs가 비어 있으면 관리자 권한을 모두 거절한다.
	WebURL      string
	GitHubLogin github.Login
	// Secrets는 사용자의 GitHub 토큰을 암호화한다. 모든 인스턴스에 같은 키를 넣는다.
	Secrets *secretbox.Box
	// AdminGitHubIDs는 관리자의 GitHub 숫자 ID다. 모든 인스턴스에 같은 값을 넣는다.
	AdminGitHubIDs []int64
	GitHubApp      github.App
	Limits         store.LimitDefaults
	// Builds는 외부 빌드의 신원 증명을 확인한다. nil이면(에이전트가 빌드하는 서버) 외부 빌드의 자격 증명 요청을 모두 거절한다.
	Builds deploy.BuildVerifier

	// webTimeout은 webRequestTimeout이다. 시험에서만 줄인다.
	webTimeout time.Duration
	// githubTimeout과 refreshTimeout은 githubReadTimeout과 tokenRefreshTimeout이다. 시험에서만 줄인다.
	githubTimeout  time.Duration
	refreshTimeout time.Duration
	// refreshWaitStarted는 요청이 다른 요청의 토큰 갱신을 기다리기 시작할 때 한 번 불린다. 시험에서만 넣는다.
	refreshWaitStarted func()
}

// New는 Server를 만든다. webhookSecret과 operatorToken은 비어 있으면 안 된다.
// operatorToken이 비어 있으면 토큰 API 경로는 모든 요청을 거부한다.
func New(st *store.Store, q interface {
	DeploymentRequests
	AgentCommands
}, webhookSecret []byte, operatorToken string, logger *slog.Logger) *Server {
	return &Server{
		store:             st,
		logins:            st,
		requests:          q,
		commands:          q,
		webhookSecret:     webhookSecret,
		operatorTokenHash: hashOperatorToken(operatorToken),
		log:               logger,
		webTimeout:        webRequestTimeout,
		Limits:            store.DefaultLimits(),
		githubTimeout:     githubReadTimeout,
		refreshTimeout:    tokenRefreshTimeout,
	}
}

// Handler는 API의 경로를 묶은 핸들러를 돌려준다. 요청마다 로그 한 줄을 남긴다(logRequests).
// 토큰 API 경로는 운영 토큰(requireAPIToken)으로, 웹훅은 서명으로, 에이전트 API는 에이전트 토큰으로, 화면의 API는 세션 쿠키로 검사한다.
// 외부 빌더의 로그 API는 빌드 시도마다 만든 토큰으로, 자격 증명 API는 빌드의 신원 증명(Builds)으로 검사한다.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /apps", s.requireAPIToken(s.handleCreateApp))
	mux.HandleFunc("GET /apps/{name}", s.requireAPIToken(s.handleGetApp))
	mux.HandleFunc("PATCH /apps/{name}", s.requireAPIToken(s.handleUpdateApp))
	mux.HandleFunc("GET /apps/{name}/deployments", s.requireAPIToken(s.handleListDeployments))
	mux.HandleFunc("POST /apps/{name}/deployments", s.requireAPIToken(s.handleDeployLatest))
	mux.HandleFunc("POST /apps/{name}/rollbacks", s.requireAPIToken(s.handleRollback))
	mux.HandleFunc("POST /apps/{name}/auto-deploy/resume", s.requireAPIToken(s.handleResumeAutoDeploy))
	mux.HandleFunc("POST /apps/{name}/deployments/{id}/redeploy", s.requireAPIToken(s.handleRedeploy))
	mux.HandleFunc("POST /webhooks/github", s.handleGitHubWebhook)
	mux.HandleFunc("POST /webhooks/github-app", s.handleAppWebhook)
	mux.HandleFunc("POST /agent/v1/poll", s.handleAgentPoll)
	mux.HandleFunc("POST /agent/v1/commands/{id}/grant", s.handleAgentGrant)
	mux.HandleFunc("POST /agent/v1/commands/{id}/result", s.handleAgentResult)
	mux.HandleFunc("POST /agent/v1/commands/{id}/logs", s.handleAgentBuildLog)
	mux.HandleFunc("POST /agent/v1/commands/{id}/source-credential", s.handleAgentSourceCredential)
	mux.HandleFunc("POST /build/v1/logs", s.handleExternalBuildLog)
	mux.HandleFunc("POST /build/v1/log-token", s.handleExternalLogToken)
	mux.HandleFunc("POST /build/v1/source-credential", s.handleExternalSourceCredential)
	mux.Handle("/api/", s.webAPI())
	// 에이전트의 폴링 제한(10초)과 웹훅 본문 읽기 제한(20초)보다 길게 둔다.
	return s.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
}

// webAPI는 화면이 부르는 /api/ 경로다. 쿠키로 인증하므로, 다른 출처의 화면이 사용자 몰래 보낸 변경 요청을 거절한다.
func (s *Server) webAPI() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/auth/github/login", s.requireLoginConfig(s.handleLogin))
	mux.HandleFunc("GET "+loginCallbackPath, s.requireLoginConfig(s.handleLoginCallback))
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/me", s.requireUser(s.handleMe))
	mux.HandleFunc("GET /api/deployments", s.requireOwner(s.listUserDeployments))
	mux.HandleFunc("GET /api/deployments/{id}", s.requireOwner(s.getUserDeployment))
	mux.HandleFunc("GET /api/deployments/{id}/logs", s.requireOwner(s.getUserDeploymentLogs))
	mux.HandleFunc("GET /api/apps", s.requireOwner(s.listUserApps))
	mux.HandleFunc("GET /api/apps/{name}", s.requireOwner(s.getUserApp))
	mux.HandleFunc("POST /api/apps/{name}/deployments", s.requireApproved(s.userDeploy))
	mux.HandleFunc("POST /api/apps/{name}/deployments/{id}/redeploy", s.requireApproved(s.userDeploy))
	mux.HandleFunc("POST /api/apps", s.requireApproved(s.createUserApp))
	mux.HandleFunc("GET /api/github/installations", s.requireLoginConfig(s.requireApproved(s.handleListInstallations)))
	mux.HandleFunc("GET /api/github/installations/{id}/repositories", s.requireLoginConfig(s.requireApproved(s.handleListRepositories)))
	mux.HandleFunc("GET /api/github/repositories/{owner}/{repo}/branches", s.requireLoginConfig(s.requireApproved(s.handleListBranches)))
	mux.HandleFunc("GET /api/admin/apps", s.requireAdmin(s.listAdminApps))
	mux.HandleFunc("POST /api/admin/apps/{id}/takedown", s.removalEnabled(s.requireAdmin(s.takeDownApp)))
	mux.HandleFunc("POST /api/admin/apps/{id}/restore", s.removalEnabled(s.requireAdmin(s.restoreApp)))
	mux.HandleFunc("DELETE /api/apps/{name}", s.removalEnabled(s.requireOwner(s.deleteUserApp)))
	mux.HandleFunc("GET /api/admin/users", s.requireAdmin(s.handleListUsers))
	mux.HandleFunc("POST /api/admin/users/{id}/approve", s.requireAdmin(s.handleApproveUser))
	mux.HandleFunc("POST /api/admin/users/{id}/revoke", s.requireAdmin(s.handleRevokeUser))

	protection := http.NewCrossOriginProtection()
	if s.WebURL != "" {
		// 앞단의 프록시가 Host를 바꿔도 화면의 요청은 통과하게 한다.
		if err := protection.AddTrustedOrigin(s.WebURL); err != nil {
			panic(fmt.Sprintf("api: WebURL: %v", err))
		}
	}
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusForbidden, "cross_origin_request", "the request did not come from the web app")
	}))
	protected := protection.Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), s.webTimeout)
		defer cancel()
		protected.ServeHTTP(w, r.WithContext(ctx))
	})
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// 상태 줄을 이미 보냈으므로 인코딩 실패(연결 끊김 등)는 응답으로 알릴 방법이 없다.
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: errorDetail{Code: code, Message: message}})
}

// internalError는 원인을 로그에만 남기고 요청한 쪽에는 일반 문구를 준다.
func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "internal", "internal server error")
}
