// Package github는 GitHub App의 사용자 로그인과, 로그인한 사용자가 볼 수 있는 저장소의 조회를 처리한다.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"golang.org/x/oauth2"
)

const (
	defaultWebURL  = "https://github.com"
	defaultAPIURL  = "https://api.github.com"
	defaultTimeout = 10 * time.Second
)

var (
	// ErrUnauthorized는 GitHub가 access token을 더는 받지 않을 때 돌려준다.
	ErrUnauthorized = errors.New("github: access token was rejected")
	// ErrRefreshRejected는 GitHub가 refresh token을 더는 받지 않을 때 돌려준다. 사용자가 다시 로그인해야 한다.
	ErrRefreshRejected = errors.New("github: refresh token was rejected")
)

// Login은 사용자가 로그인하고 저장소를 열어 주는 GitHub App 하나의 설정이다.
type Login struct {
	ClientID     string
	ClientSecret string
	// AppSlug는 GitHub App 주소(github.com/apps/<이름>)의 이름이다.
	AppSlug string

	// WebURL과 APIURL은 GitHub의 주소이고, Timeout은 로그인 하나에서 GitHub를 기다리는 시간이다.
	// 비어 있으면 기본값을 쓴다. 시험이 가짜 GitHub로 바꾼다.
	WebURL  string
	APIURL  string
	Timeout time.Duration
}

// User는 로그인한 GitHub 사용자다.
type User struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

// Token은 사용자의 GitHub 토큰이다.
type Token struct {
	AccessToken string
	// RefreshToken과 ExpiresIn은 App의 토큰 만료 설정이 꺼져 있으면 비어 있다. ExpiresIn은 받은 때부터 만료까지의 시간이다.
	RefreshToken string
	ExpiresIn    time.Duration
}

// AuthCodeURL은 사용자를 보낼 GitHub 로그인 주소다. GitHub는 로그인이 끝나면 redirectURL로 돌려보낸다.
// 권한(scope)은 요청하지 않는다.
func (l Login) AuthCodeURL(redirectURL, state, verifier string) string {
	return l.config(redirectURL).AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
}

// SignIn은 로그인 코드를 토큰으로 바꾸고 그 토큰의 사용자를 조회한다.
// 오류에는 GitHub의 응답 본문, 로그인 코드, 토큰, 클라이언트 비밀값이 들어 있지 않다.
func (l Login) SignIn(ctx context.Context, redirectURL, code, verifier string) (User, Token, error) {
	timeout := l.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	token, err := l.config(redirectURL).Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return User{}, Token{}, tokenError(ctx, "exchange code", err)
	}
	user, err := l.user(ctx, token.AccessToken)
	if err != nil {
		return User{}, Token{}, err
	}
	return user, newToken(token), nil
}

// Refresh는 refresh token을 새 토큰으로 바꾼다. refresh token은 한 번만 쓸 수 있으므로 받은 토큰을 반드시 저장해야 한다.
// GitHub가 refresh token을 거절하면 ErrRefreshRejected다. 기다리는 시간은 ctx로 정하고, 오류에는 SignIn처럼 비밀값이 없다.
func (l Login) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	token, err := l.config("").TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	var retrieve *oauth2.RetrieveError
	// 오류 이름으로만 판단한다. GitHub는 오류를 200으로도 답한다.
	if errors.As(err, &retrieve) && retrieve.ErrorCode == "bad_refresh_token" {
		return Token{}, ErrRefreshRejected
	}
	if err != nil {
		return Token{}, tokenError(ctx, "refresh token", err)
	}
	return newToken(token), nil
}

// newToken은 만료 시각을 남은 시간으로 바꾼다. oauth2는 응답의 형식에 따라 ExpiresIn을 비워 두고, Expiry는 이 서버의 시계다.
func newToken(t *oauth2.Token) Token {
	token := Token{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken}
	if !t.Expiry.IsZero() {
		token.ExpiresIn = time.Until(t.Expiry)
	}
	return token
}

func (l Login) config(redirectURL string) *oauth2.Config {
	base := l.webURL()
	return &oauth2.Config{
		ClientID:     l.ClientID,
		ClientSecret: l.ClientSecret,
		RedirectURL:  redirectURL,
		Endpoint: oauth2.Endpoint{
			AuthURL:  base + "/login/oauth/authorize",
			TokenURL: base + "/login/oauth/access_token",
			// 정하지 않으면 실패한 교환을 다른 방식으로 한 번 더 보낸다. 로그인 코드는 한 번만 쓸 수 있다.
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}
}

func (l Login) webURL() string {
	if l.WebURL == "" {
		return defaultWebURL
	}
	return l.WebURL
}

func (l Login) user(ctx context.Context, token string) (User, error) {
	var u User
	if _, err := l.get(ctx, token, "get user", "/user", &u); err != nil {
		return User{}, err
	}
	if u.ID <= 0 || u.Login == "" {
		return User{}, errors.New("github: get user: response has no id or login")
	}
	return u, nil
}

// tokenError는 oauth2의 오류에서 로그에 남겨도 되는 것만 옮긴다. oauth2.RetrieveError의 문구에는 응답 본문이 들어 있다.
func tokenError(ctx context.Context, action string, err error) error {
	var retrieve *oauth2.RetrieveError
	var transport *url.Error
	switch {
	case errors.As(err, &retrieve):
		return fmt.Errorf("github: %s: status %d, %s", action, retrieve.Response.StatusCode, knownErrorCode(retrieve.ErrorCode))
	case errors.As(err, &transport):
		return fmt.Errorf("github: %s: %w", action, transport)
	case ctx.Err() != nil:
		return fmt.Errorf("github: %s: %w", action, ctx.Err())
	default:
		return fmt.Errorf("github: %s: unexpected response body", action)
	}
}

// knownErrorCode는 GitHub 문서에 있는 오류 코드만 그대로 돌려준다. 설정이 틀렸는지 로그로 알 수 있게 한다.
func knownErrorCode(code string) string {
	switch code {
	case "bad_verification_code", "incorrect_client_credentials", "redirect_uri_mismatch", "unverified_user_email":
		return code
	}
	return "unknown error"
}
