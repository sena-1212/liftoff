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
	// 토큰을 갱신하고 저장하는 시간. 앞의 4/5는 GitHub를 기다리고 나머지는 저장에 쓴다.
	tokenRefreshTimeout = 10 * time.Second
	// 다른 요청이 갱신한 토큰을 기다리며 DB를 다시 읽는 간격.
	tokenPollInterval = 200 * time.Millisecond
)

var (
	// errGitHubReconnect는 사용자가 GitHub에 다시 로그인해야 한다는 뜻이다.
	errGitHubReconnect = errors.New("api: github must be reconnected")
	// errGitHubUnavailable은 다시 시도하면 되는 GitHub의 일시적인 오류다.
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

// withGitHubToken은 사용자의 GitHub 토큰으로 call을 부른다. 만료됐으면 먼저 갱신하고, 그사이 바뀌었으면 한 번 더 부른다.
// 오류는 errGitHubReconnect, github.ErrNotFound, *github.RateLimitError이고 call의 나머지 오류는 errGitHubUnavailable이다. DB 오류는 그대로다.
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

// githubToken은 지금 쓸 수 있는 토큰을 돌려준다. 만료됐으면 갱신하거나 다른 요청의 갱신을 ctx까지 기다린다.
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
		// 기다리던 갱신이 실패했다. 요청마다 GitHub를 다시 부르지 않는다.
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

// readGitHubToken은 저장된 토큰을 풀어 돌려준다. 만료됐는지는 보지 않는다.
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
		// 암호화 키를 되돌리면 다시 쓸 수 있으므로 지우지 않는다.
		s.log.WarnContext(ctx, "stored github token cannot be opened", "user", userID)
		return stored, "", errGitHubReconnect
	}
	return stored, token, nil
}

// refreshGitHubToken은 갱신할 차례를 잡으면 토큰을 갱신해 저장한다. 결과는 부르는 쪽이 다시 읽는다.
// refresh token은 한 번만 쓸 수 있어 브라우저가 요청을 끊어도 끝까지 한다.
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
