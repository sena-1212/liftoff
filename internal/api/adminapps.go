package api

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sena-1212/liftoff/internal/store"
)

// Discord의 관리 작업 사유와 같은 길이다. https://docs.discord.com/developers/resources/audit-log
const maxTakedownReason = 512

type adminAppResponse struct {
	userAppResponse
	Owner struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"owner"`
	Version int64 `json:"version"`
}

func (s *Server) adminApp(a store.AdminApp) adminAppResponse {
	out := adminAppResponse{userAppResponse: s.userApp(a.UserApp), Version: a.Version}
	out.Owner.ID, out.Owner.Login = a.OwnerID, a.OwnerLogin
	if a.Last != nil && a.Last.HasEnv && out.Last.Reason != nil {
		// 빌드 출력과 포트에 환경 변수의 이름이나 값이 들어 있을 수 있다.
		out.Last.Reason.Detail = nil
	}
	if out.Takedown != nil {
		out.Takedown.ByLogin = a.Takedown.ByLogin
	}
	return out
}

func (s *Server) removalEnabled(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.AppRemovalEnabled {
			writeError(w, 404, "app_not_found", "no such app")
			return
		}
		h(w, r)
	}
}

func (s *Server) listAdminApps(w http.ResponseWriter, r *http.Request, _ store.User) {
	filter := r.URL.Query().Get("filter")
	switch filter {
	case "", "all", "taken_down":
	default:
		writeError(w, 400, "invalid_request", "filter must be all or taken_down")
		return
	}
	limit, ok := intQuery(w, r, "limit", defaultUsersLimit, 1, maxUsersLimit)
	if !ok {
		return
	}
	page, ok := intQuery(w, r, "page", 1, 1, math.MaxInt32)
	if !ok {
		return
	}
	apps, total, err := s.store.ListAllUserApps(r.Context(), store.AdminAppFilter{TakenDown: filter == "taken_down", Offset: int64(page-1) * int64(limit), Limit: limit})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]adminAppResponse, len(apps))
	for i, a := range apps {
		out[i] = s.adminApp(a)
	}
	writeJSON(w, 200, map[string]any{"apps": out, "total": total})
}

func (s *Server) takeDownApp(w http.ResponseWriter, r *http.Request, u store.User) {
	var in struct {
		Reason  string
		Version *int64
	}
	if !decodeOptionalBody(w, r, &in) {
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > maxTakedownReason {
		writeError(w, 400, "invalid_reason", "a reason of 1 to 512 characters is required")
		return
	}
	s.changeApp(w, r, "takedown", u.ID, in.Version, func(id, version int64) error { return s.requests.TakeDown(r.Context(), id, reason, u.ID, version) })
}

func (s *Server) restoreApp(w http.ResponseWriter, r *http.Request, u store.User) {
	var in struct{ Version *int64 }
	if !decodeOptionalBody(w, r, &in) {
		return
	}
	s.changeApp(w, r, "restore", u.ID, in.Version, func(id, version int64) error { _, err := s.requests.Restore(r.Context(), id, version); return err })
}

func (s *Server) changeApp(w http.ResponseWriter, r *http.Request, action string, actor int64, version *int64, change func(int64, int64) error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeActionError(w, r, store.ErrNotFound)
		return
	}
	if version == nil {
		writeError(w, 400, "invalid_request", "version is required")
		return
	}
	if err := change(id, *version); err != nil {
		s.writeActionError(w, r, err)
		return
	}
	s.log.InfoContext(r.Context(), "app change accepted", "action", action, "actor", actor, "app", id, "version", *version)
	a, err := s.store.AdminAppByID(r.Context(), id)
	if err != nil {
		s.writeActionError(w, r, err)
		return
	}
	writeJSON(w, 200, s.adminApp(a))
}
