package api

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/sena-1212/liftoff/internal/store"
)

const (
	defaultUsersLimit = 10
	maxUsersLimit     = 200
)

type meResponse struct {
	Login     string           `json:"login"`
	AvatarURL string           `json:"avatar_url"`
	Status    store.UserStatus `json:"status"`
	Admin     bool             `json:"admin"`
}

type userResponse struct {
	ID        int64            `json:"id"`
	Login     string           `json:"login"`
	AvatarURL string           `json:"avatar_url"`
	Status    store.UserStatus `json:"status"`
	Admin     bool             `json:"admin"`
	CreatedAt time.Time        `json:"created_at"`
}

type usersResponse struct {
	Users []userResponse `json:"users"`
	Total int            `json:"total"`
}

func (s *Server) toUserResponse(u store.User) userResponse {
	return userResponse{
		ID:        u.ID,
		Login:     u.GitHubLogin,
		AvatarURL: u.AvatarURL,
		Status:    s.userStatus(u),
		Admin:     s.isAdmin(u),
		CreatedAt: u.CreatedAt,
	}
}

// userStatus는 화면에 보여 줄 상태다. 관리자는 승인 없이 쓸 수 있으므로 저장된 상태와 상관없이 승인이다.
func (s *Server) userStatus(u store.User) store.UserStatus {
	if s.isAdmin(u) {
		return store.UserApproved
	}
	return u.Status
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, user store.User) {
	writeJSON(w, http.StatusOK, meResponse{
		Login:     user.GitHubLogin,
		AvatarURL: user.AvatarURL,
		Status:    s.userStatus(user),
		Admin:     s.isAdmin(user),
	})
}

// handleListUsers는 사용자를 최근에 가입한 순서로, 조건에 맞는 전체 인원과 함께 돌려준다.
// status로 고르고 page(1부터)와 limit(기본 10, 최대 200)으로 나눠 읽는다. 마지막보다 큰 page는 빈 목록이다.
func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request, _ store.User) {
	status := store.UserStatus(r.URL.Query().Get("status"))
	switch status {
	case "", store.UserPending, store.UserApproved, store.UserRevoked:
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "status must be pending, approved or revoked")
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
	users, total, err := s.store.ListUsers(r.Context(), store.UserFilter{
		Status: status, AdminGitHubIDs: s.AdminGitHubIDs, Offset: int64(page-1) * int64(limit), Limit: limit,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := usersResponse{Users: make([]userResponse, 0, len(users)), Total: total}
	for _, u := range users {
		resp.Users = append(resp.Users, s.toUserResponse(u))
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleApproveUser(w http.ResponseWriter, r *http.Request, admin store.User) {
	target, ok := s.loadUser(w, r)
	if !ok {
		return
	}
	if s.isAdmin(target) { // 이미 승인된 것과 같다. 저장된 상태는 바꾸지 않는다
		writeJSON(w, http.StatusOK, s.toUserResponse(target))
		return
	}
	updated, err := s.store.ApproveUser(r.Context(), target.ID, admin.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.writeChangedUser(w, r, updated, admin)
}

func (s *Server) handleRevokeUser(w http.ResponseWriter, r *http.Request, admin store.User) {
	target, ok := s.loadUser(w, r)
	if !ok {
		return
	}
	if s.isAdmin(target) {
		writeError(w, http.StatusConflict, "user_is_admin", "the approval of an administrator cannot be revoked")
		return
	}
	updated, err := s.store.RevokeUser(r.Context(), target.ID, admin.ID)
	if errors.Is(err, store.ErrUserNotApproved) {
		writeError(w, http.StatusConflict, "user_not_approved", "the user has not been approved")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.writeChangedUser(w, r, updated, admin)
}

func (s *Server) writeChangedUser(w http.ResponseWriter, r *http.Request, user, admin store.User) {
	s.log.InfoContext(r.Context(), "user status set", "user", user.ID, "status", user.Status, "admin", admin.ID)
	writeJSON(w, http.StatusOK, s.toUserResponse(user))
}

// loadUser는 경로의 ID로 사용자를 찾는다. 없으면 404를 쓰고 false를 돌려준다.
func (s *Server) loadUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "user_not_found", "no such user")
		return store.User{}, false
	}
	user, err := s.store.UserByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "user_not_found", "no such user")
		return store.User{}, false
	}
	if err != nil {
		s.internalError(w, r, err)
		return store.User{}, false
	}
	return user, true
}
