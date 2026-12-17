// Package github는 GitHub App의 사용자 로그인을 처리한다.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/oauth2"
)

const (
	defaultWebURL  = "https://github.com"
	defaultAPIURL  = "https://api.github.com"
	defaultTimeout = 10 * time.Second

	maxUserBody = 1 << 20
)

// Login은 GitHub App 하나의 사용자 로그인 설정이다.
type Login struct {
	ClientID     string
	ClientSecret string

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

// AuthCodeURL은 사용자를 보낼 GitHub 로그인 주소다. GitHub는 로그인이 끝나면 redirectURL로 돌려보낸다.
// 권한(scope)은 요청하지 않는다.
func (l Login) AuthCodeURL(redirectURL, state, verifier string) string {
	return l.config(redirectURL).AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
}

// FetchUser는 로그인 코드를 토큰으로 바꿔 사용자를 조회한다. 토큰은 이 조회에만 쓰고 버린다.
// 오류에는 GitHub의 응답 본문, 로그인 코드, 토큰, 클라이언트 비밀값이 들어 있지 않다.
func (l Login) FetchUser(ctx context.Context, redirectURL, code, verifier string) (User, error) {
	timeout := l.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	token, err := l.config(redirectURL).Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return User{}, exchangeError(ctx, err)
	}
	return l.user(ctx, token.AccessToken)
}

func (l Login) config(redirectURL string) *oauth2.Config {
	base := l.WebURL
	if base == "" {
		base = defaultWebURL
	}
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

func (l Login) user(ctx context.Context, token string) (User, error) {
	base := l.APIURL
	if base == "" {
		base = defaultAPIURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/user", nil)
	if err != nil {
		return User{}, fmt.Errorf("github: get user: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return User{}, fmt.Errorf("github: get user: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return User{}, fmt.Errorf("github: get user: status %d", resp.StatusCode)
	}
	var u User
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxUserBody)).Decode(&u); err != nil {
		if ctx.Err() != nil {
			return User{}, fmt.Errorf("github: get user: %w", ctx.Err())
		}
		return User{}, errors.New("github: get user: unexpected response body")
	}
	if u.ID <= 0 || u.Login == "" {
		return User{}, errors.New("github: get user: response has no id or login")
	}
	return u, nil
}

// exchangeError는 oauth2의 오류에서 로그에 남겨도 되는 것만 옮긴다. oauth2.RetrieveError의 문구에는 응답 본문이 들어 있다.
func exchangeError(ctx context.Context, err error) error {
	var retrieve *oauth2.RetrieveError
	var transport *url.Error
	switch {
	case errors.As(err, &retrieve):
		return fmt.Errorf("github: exchange code: status %d, %s", retrieve.Response.StatusCode, knownErrorCode(retrieve.ErrorCode))
	case errors.As(err, &transport):
		return fmt.Errorf("github: exchange code: %w", transport)
	case ctx.Err() != nil:
		return fmt.Errorf("github: exchange code: %w", ctx.Err())
	default:
		return errors.New("github: exchange code: unexpected response body")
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
