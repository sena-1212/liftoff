package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/secretbox"
	"github.com/sena-1212/liftoff/internal/store"
)

// handleAgentEnv는 머신이 받은 빌드·실행 명령에 배포가 고정한 환경 변수를 준다.
func (s *Server) handleAgentEnv(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.machineID(w, r)
	if !ok {
		return
	}
	var req protocol.EnvRequest
	if !decodeAgentRequest(w, r, &req) {
		return
	}
	commandID, ok := commandIDFromPath(w, r)
	if !ok {
		return
	}
	s.writeDeploymentEnv(w, r, http.StatusNotFound, "command_not_found", func(ctx context.Context) (store.DeploymentEnv, error) {
		return s.store.AgentEnv(ctx, machine, commandID, req.InstanceID)
	})
}

// handleExternalEnv는 신원을 증명한 외부 빌드에 배포가 고정한 환경 변수를 준다.
func (s *Server) handleExternalEnv(w http.ResponseWriter, r *http.Request) {
	id, ok := s.verifyBuild(w, r)
	if !ok {
		return
	}
	s.writeDeploymentEnv(w, r, unrecordedStatus, unrecordedCode, func(ctx context.Context) (store.DeploymentEnv, error) {
		return s.store.ExternalBuildEnv(ctx, id)
	})
}

// writeDeploymentEnv는 find가 찾은 환경 변수를 풀어 답한다. 배포를 찾지 못했으면 notFound와 code다.
func (s *Server) writeDeploymentEnv(w http.ResponseWriter, r *http.Request, notFound int, code string,
	find func(context.Context) (store.DeploymentEnv, error)) {
	env, err := find(r.Context())
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, notFound, code, "no such deployment work")
		return
	case errors.Is(err, store.ErrDeploymentNotRunning):
		writeError(w, http.StatusConflict, protocol.CodeCommandNotRunning, "the deployment work is not running")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	// 비운 버전이거나 키가 다르면 다시 시도해도 풀 수 없다.
	vars, err := []deploy.EnvVar(nil), secretbox.ErrCannotOpen
	if s.Secrets != nil && len(env.Vars) > 0 {
		vars, err = appenv.Open(s.Secrets, env.AppID, env.Vars)
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "could not read the environment variables of a deployment",
			"app_id", env.AppID, "deployment_id", env.DeploymentID, "error", err)
		writeError(w, http.StatusConflict, protocol.CodeEnvUnreadable, "the environment variables cannot be read")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, protocol.EnvResponse{Vars: vars})
}
