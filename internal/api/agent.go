package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/protocol"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// AgentCommands는 에이전트가 쓰는 명령 API다.
type AgentCommands interface {
	CanceledBuilds(context.Context, int64, string, []string) ([]string, error)
	OpenPoll(ctx context.Context, machineID int64, instanceID string, running []string, capacity *protocol.Capacity) ([]queue.Command, *queue.HeldPoll, error)
	TakeHeld(ctx context.Context, p *queue.HeldPoll) (commands []queue.Command, current bool, err error)
	MaxHold() time.Duration
	Subscribe(store.Signal) (<-chan struct{}, func())
	ListenLost() <-chan struct{}
	// Report가 낡은 보고여서 쓰지 않았으면 false다. 잠긴 앱을 건너뛰었으면 queue.ErrAppsBusy다.
	Report(ctx context.Context, machineID int64, report protocol.StateReport) (bool, error)
	Grant(ctx context.Context, machineID int64, commandID, instanceID, handle string, info json.RawMessage) (bool, error)
	FinishCommand(ctx context.Context, machineID int64, commandID, instanceID, outcome, reason string, result json.RawMessage) (bool, error)
}

// machineID는 요청의 토큰으로 머신을 찾는다. 토큰이 없거나 틀리면 401을 쓴다.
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
	r = r.WithContext(store.PollContext(r.Context()))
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
	commands, canceled, seenAt, err := s.poll(r.Context(), machine, req)
	if errors.Is(r.Context().Err(), context.Canceled) {
		return // 에이전트가 요청을 끊어 답을 받을 쪽이 없다. 넘긴 명령은 다시 넘어간다.
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := protocol.PollResponse{Cancel: canceled, Commands: make([]protocol.CommandMessage, 0, len(commands)), DBTime: seenAt}
	for _, c := range commands {
		resp.Commands = append(resp.Commands, protocol.CommandMessage{ID: c.ID, Kind: string(c.Kind), Payload: c.Payload})
	}
	writeJSON(w, http.StatusOK, resp)
}

// poll은 새로 넘길 명령, 취소된 빌드의 ID, 폴링을 받은 DB 시각을 돌려준다. 둘 다 없으면 생길 때까지 req.Wait와 MaxHold 가운데 짧은 쪽만큼 기다린다.
// 종료를 시작했거나, 알림을 받지 못하거나, 같은 머신의 더 새로운 폴링이 오면 기다리지 않는다.
func (s *Server) poll(ctx context.Context, machine int64, req protocol.PollRequest) (commands []queue.Command, canceled []string, seenAt time.Time, err error) {
	hold := time.After(max(0, min(req.Wait, s.commands.MaxHold())))
	lost := s.commands.ListenLost()
	// 읽는 사이에 온 알림도 남도록 먼저 구독한다.
	woken, unsubscribe := s.commands.Subscribe(store.SignalMachine(machine))
	defer unsubscribe()
	commands, held, err := s.commands.OpenPoll(ctx, machine, req.InstanceID, req.Running, req.Capacity)
	for {
		if err != nil {
			return nil, nil, seenAt, err
		}
		seenAt = held.SeenAt()
		if len(req.Running) > 0 {
			if canceled, err = s.commands.CanceledBuilds(ctx, machine, req.InstanceID, req.Running); err != nil {
				// 받은 명령은 이미 delivered라 실패해도 돌려준다. 취소가 늦지 않게 붙잡지 않고, 다음 폴링에서 다시 본다.
				if ctx.Err() == nil { // 에이전트가 끊은 요청은 실패가 아니다
					s.log.WarnContext(ctx, "canceled builds lookup failed", "machine", machine, "error", err)
				}
				return commands, nil, seenAt, nil
			}
		}
		if len(commands)+len(canceled) > 0 {
			return commands, canceled, seenAt, nil
		}
		var redeliver <-chan time.Time
		if held.RedeliverIn > 0 {
			redeliver = time.After(held.RedeliverIn)
		}
		select {
		case <-hold:
			return nil, nil, seenAt, nil
		case <-s.stopping:
			return nil, nil, seenAt, nil
		case <-lost:
			return nil, nil, seenAt, nil
		case <-ctx.Done():
			return nil, nil, seenAt, ctx.Err()
		case <-woken:
		case <-redeliver:
		}
		var current bool
		if commands, current, err = s.commands.TakeHeld(ctx, held); err == nil && !current {
			return nil, nil, seenAt, nil
		}
	}
}

// handleAgentReport는 머신의 앱 전체 상태를 받는다. 낡은 보고도 다시 보내지 않게 성공으로 답하고, 건너뛴 앱이 있으면 곧 다시 보고하게 409로 답한다.
func (s *Server) handleAgentReport(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(store.PollContext(r.Context()))
	machine, ok := s.machineID(w, r)
	if !ok {
		return
	}
	var req protocol.StateReport
	if !decodeAgentRequest(w, r, &req) {
		return
	}
	if req.InstanceID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "instance_id is required")
		return
	}
	accepted, err := s.commands.Report(r.Context(), machine, req)
	if errors.Is(err, queue.ErrAppsBusy) {
		writeError(w, http.StatusConflict, "apps_busy", err.Error())
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": accepted})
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
	// 무효가 된 명령의 결과도 다시 보내지 않게 성공으로 답한다.
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": accepted})
}

// commandIDFromPath는 경로의 명령 ID를 읽는다. UUID가 아니면 404를 쓰고 false다.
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
