package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/appaccess"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/store"
)

// buildIdentityTimeout은 외부 빌드의 신원을 빌드 서비스에 확인하는 시간 상한이다.
const buildIdentityTimeout = 10 * time.Second

// 저장소 자격 증명. 빌더가 소스를 받기 직전에 요청하면 그 앱의 저장소 하나를 읽는 설치 토큰을 새로 만들어 준다.
// 서버는 토큰을 저장하거나 로그에 남기지 않는다.

// handleAgentSourceCredential은 인증한 머신이 실행 중인 빌드 명령에 자격 증명을 준다.
func (s *Server) handleAgentSourceCredential(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.machineID(w, r)
	if !ok {
		return
	}
	var req protocol.SourceCredentialRequest
	if !decodeAgentRequest(w, r, &req) {
		return
	}
	commandID, ok := commandIDFromPath(w, r)
	if !ok {
		return
	}
	s.writeSourceCredential(w, r, http.StatusNotFound, "command_not_found", func(ctx context.Context) (store.AccessCheck, error) {
		return s.store.AgentSourceBuild(ctx, machine, commandID, req.InstanceID)
	})
}

// handleExternalSourceCredential은 외부 빌더(CodeBuild)의 빌드가 자기 신원을 증명하면 자격 증명을 준다. 빌드에 미리 넘긴 토큰이
// 없으므로 빌드 서비스의 콘솔에 보일 비밀값도 없다.
func (s *Server) handleExternalSourceCredential(w http.ResponseWriter, r *http.Request) {
	proof, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || proof == "" || s.Builds == nil {
		writeError(w, http.StatusUnauthorized, "invalid_build_identity", "build identity is missing or invalid")
		return
	}
	verify, cancel := context.WithTimeout(r.Context(), buildIdentityTimeout)
	defer cancel()
	id, err := s.Builds.VerifyBuild(verify, proof)
	if errors.Is(err, deploy.ErrBuildIdentity) {
		s.log.WarnContext(r.Context(), "refused the build identity", "error", err)
		writeError(w, http.StatusUnauthorized, "invalid_build_identity", "build identity is missing or invalid")
		return
	}
	if err != nil {
		s.log.WarnContext(r.Context(), "could not verify the build identity", "error", err)
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "could not verify the build identity")
		return
	}
	// 빌드가 시작 응답보다 먼저 요청할 수 있다. 503으로 답해 빌드가 다시 묻게 한다.
	s.writeSourceCredential(w, r, http.StatusServiceUnavailable, "build_not_recorded", func(ctx context.Context) (store.AccessCheck, error) {
		return s.store.ExternalSourceBuild(ctx, id)
	})
}

// writeSourceCredential은 build가 찾은 빌드의 저장소 토큰을 만들어 답한다. GitHub를 기다리는 동안 빌드가 끝나거나 취소될 수
// 있으므로 토큰을 받은 뒤 한 번 더 찾는다. build가 빌드를 찾지 못하면 notFound와 code로 답한다.
func (s *Server) writeSourceCredential(w http.ResponseWriter, r *http.Request, notFound int, code string,
	build func(context.Context) (store.AccessCheck, error)) {
	running := func() (store.AccessCheck, bool) {
		check, err := build(r.Context())
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, notFound, code, "no such build")
		case errors.Is(err, store.ErrBuildNotRunning):
			writeError(w, http.StatusConflict, protocol.CodeBuildNotRunning, "the build is not running")
		case err != nil:
			s.internalError(w, r, err)
		}
		return check, err == nil
	}
	check, ok := running()
	if !ok {
		return
	}
	read, cancel := context.WithTimeout(r.Context(), s.githubTimeout)
	defer cancel()
	token, err := appaccess.Worker{Log: s.log, Store: s.store, App: s.GitHubApp}.SourceToken(r.Context(), read, check)
	if errors.Is(err, appaccess.ErrAccessLost) {
		writeError(w, http.StatusConflict, protocol.CodeAccessLost, "repository access lost")
		return
	}
	if err != nil {
		s.log.WarnContext(r.Context(), "could not create a source credential", "app_id", check.AppID, "error", err)
		var limited *github.RateLimitError
		if errors.As(err, &limited) {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.RetryAfter.Seconds()))))
		}
		writeError(w, http.StatusServiceUnavailable, protocol.CodeGitHubUnavailable, "could not reach GitHub")
		return
	}
	if _, ok := running(); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, protocol.SourceCredentialResponse{Token: token})
}
