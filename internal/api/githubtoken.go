package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/store"
)

const (
	// tokenRefreshTimeout은 토큰 하나를 갱신하고 저장하는 시간이다. 앞의 4/5 동안 GitHub를 기다리고 나머지는 저장에 쓴다.
	tokenRefreshTimeout = 10 * time.Second
	// tokenPollInterval은 다른 요청이 갱신한 토큰을 기다리며 DB를 다시 읽는 간격이다.
	tokenPollInterval = 200 * time.Millisecond
)

var (
	// errGitHubReconnect는 쓸 수 있는 토큰이 없어 사용자가 GitHub에 다시 로그인해야 한다는 뜻이다.
	errGitHubReconnect = errors.New("api: github must be reconnected")
	// errGitHubUnavailable은 GitHub의 일시적인 오류라 다시 시도하면 된다는 뜻이다.
	errGitHubUnavailable = errors.New("api: github is unavailable")
)

func accessTokenPurpose(userID int64) string {
	return fmt.Sprintf("github_tokens.access_token/%d", userID)
}

func refreshTokenPurpose(userID int64) string {
	return fmt.Sprintf("github_tokens.refresh_token/%d", userID)
}

func (s *Server) sealGitHubToken(userID int64, t github.Token) store.SealedGitHubToken {
	sealed := store.SealedGitHubToken{AccessToken: s.Secrets.Seal(t.AccessToken, accessTokenPurpose(userID)), ExpiresIn: t.ExpiresIn}
	if t.RefreshToken != "" {
		sealed.RefreshToken = s.Secrets.Seal(t.RefreshToken, refreshTokenPurpose(userID))
	}
	return sealed
}

// withGitHubToken은 사용자의 GitHub 토큰으로 call을 부른다. 토큰이 만료됐으면 먼저 갱신한다.
// GitHub가 토큰을 거절하면 지우고 errGitHubReconnect를, 그사이 토큰이 바뀌었으면 새 토큰으로 한 번 더 부른 결과를 돌려준다.
// call의 다른 오류 중 github.ErrNotFound와 *github.RateLimitError는 그대로, 나머지는 errGitHubUnavailable로 돌려준다.
func (s *Server) withGitHubToken(ctx context.Context, userID int64, call func(ctx context.Context, token string) error) error {
	for range 2 {
		stored, token, err := s.githubToken(ctx, userID)
		if err != nil {
			return err
		}
		err = call(ctx, token)
		var limited *github.RateLimitError
		switch {
		case err == nil, errors.Is(err, github.ErrNotFound), errors.As(err, &limited):
			return err
		case !errors.Is(err, github.ErrUnauthorized):
			return fmt.Errorf("%w: %w", errGitHubUnavailable, err)
		}
		deleted, err := s.store.DeleteGitHubToken(ctx, userID, stored.AccessToken)
		if err != nil {
			return err
		}
		if deleted {
			return errGitHubReconnect
		}
	}
	return fmt.Errorf("%w: the token was rejected while it was being replaced", errGitHubUnavailable)
}

// githubToken은 지금 쓸 수 있는 토큰을 돌려준다. 만료됐으면 갱신하거나, 다른 요청이 갱신하고 있으면 끝나기를 ctx까지 기다린다.
func (s *Server) githubToken(ctx context.Context, userID int64) (store.StoredGitHubToken, string, error) {
	stored, token, err := s.readGitHubToken(ctx, userID)
	if err != nil || !stored.NeedsRefresh {
		return stored, token, err
	}
	refreshToken, err := s.Secrets.Open(stored.RefreshToken, refreshTokenPurpose(userID))
	if err != nil {
		s.log.WarnContext(ctx, "stored github token cannot be opened", "user", userID)
		return stored, "", errGitHubReconnect
	}
	if err := s.refreshGitHubToken(ctx, userID, stored, refreshToken); err != nil {
		return stored, "", err
	}
	for waiting := false; ; waiting = true {
		stored, token, err = s.readGitHubToken(ctx, userID)
		if err != nil && ctx.Err() != nil {
			return stored, "", fmt.Errorf("%w: waiting for the refreshed token: %w", errGitHubUnavailable, ctx.Err())
		}
		if err != nil || !stored.NeedsRefresh {
			return stored, token, err
		}
		// 기다리던 갱신이 실패했다. 요청마다 GitHub를 다시 부르지 않고 사용자가 다시 시도하게 한다.
		if !stored.Refreshing {
			return stored, "", fmt.Errorf("%w: the token was not refreshed", errGitHubUnavailable)
		}
		if !waiting && s.refreshWaitStarted != nil {
			s.refreshWaitStarted()
		}
		select {
		case <-ctx.Done():
			return stored, "", fmt.Errorf("%w: waiting for the refreshed token: %w", errGitHubUnavailable, ctx.Err())
		case <-time.After(tokenPollInterval):
		}
	}
}

// readGitHubToken은 저장된 토큰을 읽어 access token을 푼다. 만료됐는지는 부르는 쪽이 본다.
func (s *Server) readGitHubToken(ctx context.Context, userID int64) (store.StoredGitHubToken, string, error) {
	stored, err := s.store.GitHubToken(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return stored, "", errGitHubReconnect
	}
	if err != nil {
		return stored, "", err
	}
	token, err := s.Secrets.Open(stored.AccessToken, accessTokenPurpose(userID))
	if err != nil {
		// 서버의 암호화 키가 바뀌었거나 서버마다 다르다. 키를 되돌리면 다시 쓸 수 있으므로 지우지 않는다.
		s.log.WarnContext(ctx, "stored github token cannot be opened", "user", userID)
		return stored, "", errGitHubReconnect
	}
	return stored, token, nil
}

// refreshGitHubToken은 갱신할 차례를 잡으면 토큰을 갱신해 저장한다. 다른 요청이 차례를 잡았으면 아무것도 하지 않는다.
// refresh token은 한 번만 쓸 수 있어, 브라우저가 요청을 끊어도 끝까지 한다. GitHub를 기다리는 동안 DB 연결을 잡지 않는다.
// 바뀐 결과는 부르는 쪽이 다시 읽는다. GitHub가 거절했으면 토큰이 지워져 있고, 그사이 새로 로그인했으면 새 토큰이 있다.
func (s *Server) refreshGitHubToken(ctx context.Context, userID int64, stored store.StoredGitHubToken, refreshToken string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.refreshTimeout)
	defer cancel()
	claimed, err := s.store.ClaimGitHubTokenRefresh(ctx, userID, stored.AccessToken)
	if err != nil || !claimed {
		return err
	}

	githubCtx, cancelGitHub := context.WithTimeout(ctx, s.refreshTimeout*4/5)
	defer cancelGitHub()
	token, err := s.GitHubLogin.Refresh(githubCtx, refreshToken)
	if errors.Is(err, github.ErrRefreshRejected) {
		_, err := s.store.DeleteUnrefreshableGitHubToken(ctx, userID, stored.AccessToken)
		return err
	}
	if err != nil {
		if _, err := s.store.ReleaseGitHubTokenRefresh(ctx, userID, stored.AccessToken); err != nil {
			s.log.WarnContext(ctx, "github token refresh was not released", "user", userID, "error", err)
		}
		return fmt.Errorf("%w: %w", errGitHubUnavailable, err)
	}
	_, err = s.store.ReplaceGitHubToken(ctx, userID, stored.AccessToken, s.sealGitHubToken(userID, token))
	return err
}
