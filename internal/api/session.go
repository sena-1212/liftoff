package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/sena-1212/liftoff/internal/store"
)

const (
	sessionCookie = "liftoff_session"
	loginCookie   = "liftoff_login"
)

// cookieName은 브라우저에 주는 쿠키 이름이다. __Host-가 붙은 쿠키는 다른 하위 도메인이 덮어쓸 수 없다.
// 이 접두어를 HTTP에서 거절하는 브라우저가 있어, 화면이 http://localhost인 로컬 개발에서는 붙이지 않는다.
func (s *Server) cookieName(name string) string {
	if strings.HasPrefix(s.WebURL, "http://") {
		return name
	}
	return "__Host-" + name
}

// setCookie는 쿠키를 maxAge초 동안 둔다. 음수면 지운다.
func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(name),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// userHandler는 로그인한 사용자의 요청을 처리한다.
type userHandler func(w http.ResponseWriter, r *http.Request, user store.User)

// requireUser는 세션 쿠키가 맞을 때만 h를 부른다. 로그아웃과 승인 상태가 모든 인스턴스에 바로 적용되도록 요청마다 DB에서 읽는다.
func (s *Server) requireUser(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(s.cookieName(sessionCookie))
		if err != nil {
			rejectSession(w)
			return
		}
		user, err := s.store.UserBySession(r.Context(), cookie.Value)
		if errors.Is(err, store.ErrNotFound) {
			rejectSession(w)
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		h(w, r, user)
	}
}

func rejectSession(w http.ResponseWriter) {
	writeError(w, http.StatusUnauthorized, "not_logged_in", "login is required")
}

// requireAdmin은 관리자의 세션일 때만 h를 부른다.
func (s *Server) requireAdmin(h userHandler) http.HandlerFunc {
	return s.requireUser(func(w http.ResponseWriter, r *http.Request, user store.User) {
		if !s.isAdmin(user) {
			writeError(w, http.StatusForbidden, "admin_required", "only an administrator can do this")
			return
		}
		h(w, r, user)
	})
}

// requireApproved는 승인된 사용자나 관리자의 세션일 때만 h를 부른다.
func (s *Server) requireApproved(h userHandler) http.HandlerFunc {
	return s.requireUser(func(w http.ResponseWriter, r *http.Request, user store.User) {
		if user.EffectiveStatus(s.AdminGitHubIDs) != store.UserApproved {
			writeError(w, http.StatusForbidden, "approval_required", "the user has not been approved")
			return
		}
		h(w, r, user)
	})
}

func (s *Server) isAdmin(user store.User) bool {
	return slices.Contains(s.AdminGitHubIDs, user.GitHubID)
}

// handleLogout은 세션을 지운다. 이미 로그아웃했어도 204다.
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(s.cookieName(sessionCookie)); err == nil {
		if err := s.store.DeleteSession(r.Context(), cookie.Value); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	s.setCookie(w, sessionCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// requireOwner는 승인이 취소돼도 자기 앱의 조회와 삭제를 허용한다.
func (s *Server) requireOwner(h userHandler) http.HandlerFunc {
	return s.requireUser(func(w http.ResponseWriter, r *http.Request, u store.User) {
		switch u.EffectiveStatus(s.AdminGitHubIDs) {
		case store.UserApproved, store.UserRevoked:
			h(w, r, u)
		default:
			writeError(w, 403, "approval_required", "the user has not been approved")
		}
	})
}
