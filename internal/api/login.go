package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sena-1212/liftoff/internal/store"
)

const (
	loginCallbackPath = "/api/auth/github/callback"
	// GitHub에서 로그인을 마치고 돌아올 때까지 기다리는 시간.
	loginTimeout = 10 * time.Minute
)

// loginStore는 로그인 콜백이 쓰는 저장 메서드다.
type loginStore interface {
	SignInUser(ctx context.Context, githubID int64, login, avatarURL string) (store.User, error)
	SaveGitHubToken(ctx context.Context, userID int64, t store.SealedGitHubToken) error
	CreateSession(ctx context.Context, userID int64) (string, error)
}

// 화면의 login_error에 주는 이유.
const (
	loginCancelled = "cancelled" // 사용자가 GitHub에서 취소했다
	loginExpired   = "expired"   // 이 브라우저에서 시작한 로그인이 아니거나, 오래됐거나, 이미 썼다
	loginFailed    = "github"    // GitHub가 오류로 답했거나 응답하지 않았다
	loginServer    = "server"    // 사용자나 토큰, 세션을 저장하지 못했다
)

const (
	// loginToNewApp이면 로그인 뒤 저장소 고르기 화면으로 돌아간다.
	loginToNewApp = "new-app"
	// maxReturnPath는 돌아갈 주소의 최대 길이다. 로그인 쿠키가 브라우저의 한도(4096바이트)를 넘지 않게 한다.
	maxReturnPath = 2048
)

// loginReturnPath는 로그인 뒤에 돌아갈 화면의 주소다. 검색 조건은 남기고, 다른 사이트나 API의 주소, 형식이 틀린 주소면 "/"다.
// 결과는 쿠키에 그대로 넣을 수 있는 글자로만 되어 있다.
func loginReturnPath(to string) string {
	if to == loginToNewApp {
		return "/apps/new"
	}
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
		return "/"
	}
	// 브라우저가 "..", "//", "\"를 풀어 다른 곳으로 가지 않게, 이미 정리된 경로만 받는다. ";"와 ","는 쿠키에 넣을 수 없다.
	clean := path.Clean(u.Path)
	if (u.Path != clean && u.Path != clean+"/") || strings.ContainsAny(clean, `\;,`) ||
		clean == "/api" || strings.HasPrefix(clean, "/api/") {
		return "/"
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "/"
	}
	screen := (&url.URL{Path: clean, RawQuery: query.Encode()}).String()
	if len(screen) > maxReturnPath {
		return "/"
	}
	return screen
}

func (s *Server) requireLoginConfig(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.WebURL == "" || s.GitHubLogin.ClientID == "" || s.Secrets == nil {
			writeError(w, http.StatusServiceUnavailable, "login_disabled", "login is not configured")
			return
		}
		h(w, r)
	}
}

// handleLogin은 브라우저를 GitHub 로그인으로 보낸다. state, PKCE 값, 돌아갈 화면은 쿠키에 둬 어느 인스턴스에서나 확인한다.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	login := state + "." + verifier
	to := r.URL.Query().Get("to")
	// 이전 버전의 서버가 로그인을 끝내도 알아보게 loginToNewApp은 그대로 둔다.
	if to != loginToNewApp {
		to = loginReturnPath(to)
	}
	if to != "/" {
		login += "." + to
	}
	s.setCookie(w, loginCookie, login, int(loginTimeout.Seconds()))
	http.Redirect(w, r, s.GitHubLogin.AuthCodeURL(s.WebURL+loginCallbackPath, state, verifier), http.StatusSeeOther)
}

// handleLoginCallback은 GitHub에서 돌아온 로그인을 끝내고 화면으로 보낸다.
func (s *Server) handleLoginCallback(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	verifier, returnPath := s.startedLogin(r, query.Get("state"))
	s.setCookie(w, loginCookie, "", -1) // 결과와 상관없이 한 번만 쓴다
	if verifier == "" {
		s.redirectLoginError(w, r, returnPath, loginExpired)
		return
	}
	switch query.Get("error") {
	case "":
	case "access_denied":
		s.redirectLoginError(w, r, returnPath, loginCancelled)
		return
	default:
		s.log.WarnContext(r.Context(), "github login failed", "error", "github returned an error instead of a code")
		s.redirectLoginError(w, r, returnPath, loginFailed)
		return
	}

	account, token, err := s.GitHubLogin.SignIn(r.Context(), s.WebURL+loginCallbackPath, query.Get("code"), verifier)
	if err != nil {
		s.log.WarnContext(r.Context(), "github login failed", "error", err)
		s.redirectLoginError(w, r, returnPath, loginFailed)
		return
	}
	user, err := s.logins.SignInUser(r.Context(), account.ID, account.Login, account.AvatarURL)
	if err != nil {
		s.loginServerError(w, r, returnPath, err)
		return
	}
	if err := s.logins.SaveGitHubToken(r.Context(), user.ID, s.sealGitHubToken(user.ID, token)); err != nil {
		s.loginServerError(w, r, returnPath, err)
		return
	}
	session, err := s.logins.CreateSession(r.Context(), user.ID)
	if err != nil {
		s.loginServerError(w, r, returnPath, err)
		return
	}
	s.log.InfoContext(r.Context(), "user logged in", "user", user.ID)
	s.setCookie(w, sessionCookie, session, int(store.SessionLifetime.Seconds()))
	http.Redirect(w, r, s.WebURL+returnPath, http.StatusSeeOther)
}

// startedLogin은 이 브라우저가 시작한 로그인의 PKCE 값과 돌아갈 화면이다. state가 쿠키와 다르면 verifier가 비어 있다.
func (s *Server) startedLogin(r *http.Request, state string) (verifier, returnPath string) {
	cookie, err := r.Cookie(s.cookieName(loginCookie))
	if err != nil {
		return "", loginReturnPath("")
	}
	want, rest, _ := strings.Cut(cookie.Value, ".")
	verifier, to, _ := strings.Cut(rest, ".")
	returnPath = loginReturnPath(to)
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(want)) != 1 {
		return "", returnPath
	}
	return verifier, returnPath
}

// loginServerError는 원인을 로그에만 남기고 화면으로 보낸다.
func (s *Server) loginServerError(w http.ResponseWriter, r *http.Request, returnPath string, err error) {
	s.log.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	s.redirectLoginError(w, r, returnPath, loginServer)
}

func (s *Server) redirectLoginError(w http.ResponseWriter, r *http.Request, returnPath, reason string) {
	separator := "?"
	if strings.Contains(returnPath, "?") {
		separator = "&"
	}
	http.Redirect(w, r, s.WebURL+returnPath+separator+"login_error="+reason, http.StatusSeeOther)
}
