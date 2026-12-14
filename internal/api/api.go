// Package api는 Liftoff 서버의 HTTP API다.
package api

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// Server는 HTTP 요청을 처리한다. 상태는 모두 DB에 있어 여러 인스턴스를 함께 띄울 수 있다.
type Server struct {
	store         *store.Store
	queue         *queue.Queue
	webhookSecret []byte
	// operatorTokenHash는 관리 경로가 받는 운영자 토큰의 SHA-256 값이다. 토큰 값 자체는 두지 않는다.
	operatorTokenHash []byte
	log               *slog.Logger
	// ClientIPHeader는 요청 로그의 client_ip를 읽을 헤더 이름이다. 서버 앞의 프록시가 실제 클라이언트 IP를 넣어 주고
	// 그 프록시를 거치지 않은 요청은 서버에 닿지 않을 때만 설정한다. 비어 있으면 연결한 쪽의 IP를 쓴다.
	ClientIPHeader string
	// AppDomain은 앱 호스트의 도메인이다. 비어 있으면 localhost를 쓴다.
	AppDomain string
	// DeployLatestEnabled는 서버와 에이전트 업그레이드가 끝난 뒤 최신 배포 접수를 연다.
	DeployLatestEnabled bool
}

// New는 Server를 만든다. webhookSecret과 operatorToken은 비어 있으면 안 된다.
// operatorToken이 비어 있으면 관리 경로는 모든 요청을 거부한다.
func New(st *store.Store, webhookSecret []byte, operatorToken string, logger *slog.Logger) *Server {
	return &Server{
		store:             st,
		queue:             queue.New(st.Pool(), "api"),
		webhookSecret:     webhookSecret,
		operatorTokenHash: hashOperatorToken(operatorToken),
		log:               logger,
	}
}

// Handler는 API의 경로를 묶은 핸들러를 돌려준다. 요청마다 로그 한 줄을 남긴다(logRequests).
// 관리 경로는 운영자 토큰(requireOperator)으로, 웹훅은 서명으로, 에이전트 API는 에이전트 토큰으로 검사한다.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /apps", s.requireOperator(s.handleCreateApp))
	mux.HandleFunc("GET /apps/{name}", s.requireOperator(s.handleGetApp))
	mux.HandleFunc("PATCH /apps/{name}", s.requireOperator(s.handleUpdateApp))
	mux.HandleFunc("GET /apps/{name}/deployments", s.requireOperator(s.handleListDeployments))
	mux.HandleFunc("POST /apps/{name}/deployments", s.requireOperator(s.handleDeployLatest))
	mux.HandleFunc("POST /apps/{name}/rollbacks", s.requireOperator(s.handleRollback))
	mux.HandleFunc("POST /apps/{name}/auto-deploy/resume", s.requireOperator(s.handleResumeAutoDeploy))
	mux.HandleFunc("POST /apps/{name}/deployments/{id}/redeploy", s.requireOperator(s.handleRedeploy))
	mux.HandleFunc("POST /webhooks/github", s.handleGitHubWebhook)
	mux.HandleFunc("POST /agent/v1/poll", s.handleAgentPoll)
	mux.HandleFunc("POST /agent/v1/commands/{id}/grant", s.handleAgentGrant)
	mux.HandleFunc("POST /agent/v1/commands/{id}/result", s.handleAgentResult)
	return s.logRequests(mux)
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
