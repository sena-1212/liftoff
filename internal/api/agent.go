package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// 에이전트용 API. 에이전트가 서버로 연결해 명령을 가져가고 결과를 보낸다.

// AgentCommands는 머신 인증 뒤 에이전트가 쓰는 명령 API다.
type AgentCommands interface {
	CanceledBuilds(context.Context, int64, string, []string) ([]string, error)
	Poll(ctx context.Context, machineID int64, instanceID string, running []string, capacity *protocol.Capacity) ([]queue.Command, error)
	Grant(ctx context.Context, machineID int64, commandID, instanceID, handle string, info json.RawMessage) (bool, error)
	FinishCommand(ctx context.Context, machineID int64, commandID, instanceID, outcome, reason string, result json.RawMessage) (bool, error)
}

// machineID는 요청의 토큰으로 에이전트의 머신을 찾는다. 토큰이 없거나 틀리면 401을 쓴다.
// 에이전트는 자기 머신의 명령만 받는다.
func (s *Server) machineID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		token = ""
	}
	id, err := s.store.MachineByToken(r.Context(), token)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "invalid_agent_token", "agent token is missing or invalid")
		return 0, false
	}
	if err != nil {
		s.internalError(w, r, err)
		return 0, false
	}
	return id, true
}

func decodeAgentRequest(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(limitBody(w, r, maxRequestBody)).Decode(v); err != nil {
		if writeIfTooLarge(w, err, "request body is too large") {
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body is not valid JSON")
		return false
	}
	return true
}

func (s *Server) handleAgentPoll(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.machineID(w, r)
	if !ok {
		return
	}
	var req protocol.PollRequest
	if !decodeAgentRequest(w, r, &req) {
		return
	}
	if req.InstanceID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "instance_id is required")
		return
	}
	// 남은 자리를 알리지 않는 옛 에이전트에는 지금처럼 넘긴다(nil).
	commands, err := s.commands.Poll(r.Context(), machine, req.InstanceID, req.Running, req.Capacity)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := protocol.PollResponse{Commands: make([]protocol.CommandMessage, 0, len(commands))}
	if len(req.Running) > 0 {
		// Poll이 이미 명령을 delivered로 바꿨으므로 실패해도 받은 명령은 돌려준다. 취소는 다음 폴링에서 다시 알린다.
		if resp.Cancel, err = s.commands.CanceledBuilds(r.Context(), machine, req.InstanceID, req.Running); err != nil {
			s.log.WarnContext(r.Context(), "canceled builds lookup failed", "machine", machine, "error", err)
		}
	}
	for _, c := range commands {
		resp.Commands = append(resp.Commands, protocol.CommandMessage{ID: c.ID, Kind: string(c.Kind), Payload: c.Payload})
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAgentGrant(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.machineID(w, r)
	if !ok {
		return
	}
	var req protocol.GrantRequest
	if !decodeAgentRequest(w, r, &req) {
		return
	}
	commandID, ok := commandIDFromPath(w, r)
	if !ok {
		return
	}
	granted, err := s.commands.Grant(r.Context(), machine, commandID, req.InstanceID, req.Handle, req.Info)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.GrantResponse{Granted: granted})
}

func (s *Server) handleAgentResult(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.machineID(w, r)
	if !ok {
		return
	}
	var req protocol.ResultRequest
	if !decodeAgentRequest(w, r, &req) {
		return
	}
	switch req.Outcome {
	case protocol.OutcomeOK, protocol.OutcomeFailed, protocol.OutcomeUnknown:
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "outcome must be ok, failed or unknown")
		return
	}
	commandID, ok := commandIDFromPath(w, r)
	if !ok {
		return
	}
	accepted, err := s.commands.FinishCommand(r.Context(), machine, commandID, req.InstanceID, req.Outcome, req.Reason, req.Result)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// 무효가 된 명령의 결과는 반영하지 않지만, 에이전트가 다시 보낼 이유는 없으므로 성공으로 답한다.
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": accepted})
}

// commandIDFromPath는 경로의 명령 ID가 UUID 형식인지 본다.
func commandIDFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if len(id) != 36 {
		writeError(w, http.StatusNotFound, "command_not_found", "no such command")
		return "", false
	}
	for i, c := range id {
		isHyphen := i == 8 || i == 13 || i == 18 || i == 23
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if isHyphen != (c == '-') || (!isHyphen && !isHex) {
			writeError(w, http.StatusNotFound, "command_not_found", "no such command")
			return "", false
		}
	}
	return id, true
}
