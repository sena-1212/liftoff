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

const buildIdentityTimeout = 10 * time.Second

// 저장소 자격 증명은 요청마다 저장소 하나를 읽는 토큰을 새로 만든다. 서버는 저장하거나 로그에 남기지 않는다.

// handleAgentSourceCredential은 머신이 실행 중인 빌드 명령에 자격 증명을 준다.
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

// verifyBuild는 외부 빌드의 신원 증명을 확인하고 빌드 ID를 돌려준다. 확인하지 못했으면 응답을 쓰고 false다.
func (s *Server) verifyBuild(w http.ResponseWriter, r *http.Request) (string, bool) {
	proof, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || proof == "" || s.Builds == nil {
		writeError(w, http.StatusUnauthorized, "invalid_build_identity", "build identity is missing or invalid")
		return "", false
	}
	verify, cancel := context.WithTimeout(r.Context(), buildIdentityTimeout)
	defer cancel()
	id, err := s.Builds.VerifyBuild(verify, proof)
	if errors.Is(err, deploy.ErrBuildIdentity) {
		s.log.WarnContext(r.Context(), "refused the build identity", "error", err)
		writeError(w, http.StatusUnauthorized, "invalid_build_identity", "build identity is missing or invalid")
		return "", false
	}
	if err != nil {
		s.log.WarnContext(r.Context(), "could not verify the build identity", "error", err)
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "could not verify the build identity")
		return "", false
	}
	return id, true
}

// writeBuildError는 자격 증명이나 토큰을 받을 빌드를 찾지 못한 까닭을 답한다. 빌드가 없으면 notFound와 code다.
func (s *Server) writeBuildError(w http.ResponseWriter, r *http.Request, err error, notFound int, code string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, notFound, code, "no such build")
	case errors.Is(err, store.ErrBuildNotRunning):
		writeError(w, http.StatusConflict, protocol.CodeBuildNotRunning, "the build is not running")
	default:
		s.internalError(w, r, err)
	}
}

// 외부 빌드는 시작 응답보다 먼저 요청할 수 있다. 503으로 답해 다시 묻게 한다.
const (
	unrecordedStatus = http.StatusServiceUnavailable
	unrecordedCode   = "build_not_recorded"
)

// handleExternalSourceCredential은 신원을 증명한 외부 빌드에 자격 증명을 준다.
func (s *Server) handleExternalSourceCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := s.verifyBuild(w, r)
	if !ok {
		return
	}
	s.writeSourceCredential(w, r, unrecordedStatus, unrecordedCode, func(ctx context.Context) (store.AccessCheck, error) {
		return s.store.ExternalSourceBuild(ctx, id)
	})
}

// handleExternalLogToken은 신원을 증명한 외부 빌드에 로그 토큰을 준다.
func (s *Server) handleExternalLogToken(w http.ResponseWriter, r *http.Request) {
	id, ok := s.verifyBuild(w, r)
	if !ok {
		return
	}
	token, err := s.store.ExternalLogToken(r.Context(), id)
	if err != nil {
		s.writeBuildError(w, r, err, unrecordedStatus, unrecordedCode)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, protocol.LogTokenResponse{Token: token})
}

// writeSourceCredential은 build가 찾은 저장소의 토큰을 만들어 답한다.
// GitHub를 기다리는 동안 빌드가 끝났을 수 있어 토큰을 받은 뒤 한 번 더 찾는다.
func (s *Server) writeSourceCredential(w http.ResponseWriter, r *http.Request, notFound int, code string,
	build func(context.Context) (store.AccessCheck, error)) {
	running := func() (store.AccessCheck, bool) {
		check, err := build(r.Context())
		if err != nil {
			s.writeBuildError(w, r, err, notFound, code)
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
