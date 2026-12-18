package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// githubTokenRefreshBefore는 토큰이 만료되기 얼마 전부터 갱신할지다.
	githubTokenRefreshBefore = time.Minute
	// githubTokenRefreshLease는 갱신하던 서버가 죽었을 때 다른 서버가 이어받기까지의 시간이다. 갱신의 제한 시간(10초)보다 길어야 한다.
	githubTokenRefreshLease = 20 * time.Second
)

// SealedGitHubToken은 저장할 사용자의 GitHub 토큰이다. 토큰은 부르는 쪽이 암호화한 값이고, 암호화할 때마다 달라야 한다.
type SealedGitHubToken struct {
	AccessToken []byte
	// RefreshToken이 nil이고 ExpiresIn이 0이면 만료되지 않는 토큰이다.
	RefreshToken []byte
	ExpiresIn    time.Duration
}

// expiresInSeconds는 만료되지 않는 토큰이면 nil이다.
func (t SealedGitHubToken) expiresInSeconds() *float64 {
	if t.ExpiresIn == 0 {
		return nil
	}
	seconds := t.ExpiresIn.Seconds()
	return &seconds
}

// StoredGitHubToken은 저장된 GitHub 토큰과 그 상태다. 서버마다 시계가 달라도 같게 판단하도록 상태는 DB 시각으로 정한다.
type StoredGitHubToken struct {
	AccessToken  []byte
	RefreshToken []byte
	// NeedsRefresh는 갱신할 수 있는 토큰이 만료됐거나 곧 만료된다는 뜻이다.
	NeedsRefresh bool
	// Refreshing은 어느 서버가 지금 갱신하고 있다는 뜻이다.
	Refreshing bool
}

// GitHubToken은 사용자의 저장된 토큰을 돌려준다. 없으면 ErrNotFound다.
func (s *Store) GitHubToken(ctx context.Context, userID int64) (StoredGitHubToken, error) {
	var t StoredGitHubToken
	err := s.pool.QueryRow(ctx, `
		SELECT access_token, refresh_token,
		       refresh_token IS NOT NULL AND COALESCE(expires_at <= coalesce($3::timestamptz, now()) + make_interval(secs => $2), false),
		       COALESCE(refreshing_until > coalesce($3::timestamptz, now()), false)
		FROM github_tokens WHERE user_id = $1`, userID, githubTokenRefreshBefore.Seconds(), s.Now()).
		Scan(&t.AccessToken, &t.RefreshToken, &t.NeedsRefresh, &t.Refreshing)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredGitHubToken{}, ErrNotFound
	}
	return t, err
}

// SaveGitHubToken은 로그인해서 받은 토큰을 저장한다. 있던 토큰은 갱신 중이어도 바꾼다.
func (s *Store) SaveGitHubToken(ctx context.Context, userID int64, t SealedGitHubToken) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO github_tokens (user_id, access_token, refresh_token, expires_at)
		VALUES ($1, $2, $3, coalesce($5::timestamptz, now()) + make_interval(secs => $4))
		ON CONFLICT (user_id) DO UPDATE
		SET access_token = EXCLUDED.access_token, refresh_token = EXCLUDED.refresh_token,
		    expires_at = EXCLUDED.expires_at, refreshing_until = NULL`,
		userID, t.AccessToken, t.RefreshToken, t.expiresInSeconds(), s.Now())
	return err
}

// 아래의 access는 부르는 쪽이 읽었던 StoredGitHubToken.AccessToken이다. 그사이 토큰이 바뀌었으면 아무것도 하지 않고 false를 돌려준다.

// ClaimGitHubTokenRefresh는 토큰을 갱신할 차례를 잡는다. 다른 서버가 갱신하고 있어도 false다.
func (s *Store) ClaimGitHubTokenRefresh(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `
		UPDATE github_tokens SET refreshing_until = coalesce($4::timestamptz, now()) + make_interval(secs => $3)
		WHERE user_id = $1 AND access_token = $2 AND COALESCE(refreshing_until <= coalesce($4::timestamptz, now()), true)`,
		userID, access, githubTokenRefreshLease.Seconds(), s.Now())
}

// ReleaseGitHubTokenRefresh는 갱신하지 못한 차례를 놓아, 다음 요청이 임대가 끝나기를 기다리지 않고 다시 갱신하게 한다.
func (s *Store) ReleaseGitHubTokenRefresh(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `
		UPDATE github_tokens SET refreshing_until = NULL WHERE user_id = $1 AND access_token = $2`, userID, access)
}

// ReplaceGitHubToken은 갱신한 토큰으로 바꾸고 차례를 놓는다.
func (s *Store) ReplaceGitHubToken(ctx context.Context, userID int64, access []byte, t SealedGitHubToken) (bool, error) {
	return s.changeGitHubToken(ctx, `
		UPDATE github_tokens
		SET access_token = $3, refresh_token = $4, expires_at = coalesce($6::timestamptz, now()) + make_interval(secs => $5), refreshing_until = NULL
		WHERE user_id = $1 AND access_token = $2`,
		userID, access, t.AccessToken, t.RefreshToken, t.expiresInSeconds(), s.Now())
}

// DeleteUnrefreshableGitHubToken은 GitHub가 갱신을 거절한 토큰을 지운다. 갱신할 차례를 잡은 서버가 부른다.
func (s *Store) DeleteUnrefreshableGitHubToken(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `DELETE FROM github_tokens WHERE user_id = $1 AND access_token = $2`, userID, access)
}

// DeleteGitHubToken은 GitHub가 더는 받지 않는 토큰을 지운다. 어느 서버가 갱신하고 있으면 지우지 않는다.
// 갱신이 끝나면 GitHub가 옛 토큰을 거절하는데, 이때 지우면 곧 저장할 새 토큰을 잃는다.
func (s *Store) DeleteGitHubToken(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `
		DELETE FROM github_tokens
		WHERE user_id = $1 AND access_token = $2 AND COALESCE(refreshing_until <= coalesce($3::timestamptz, now()), true)`, userID, access, s.Now())
}

func (s *Store) changeGitHubToken(ctx context.Context, sql string, args ...any) (bool, error) {
	tag, err := s.pool.Exec(ctx, sql, args...)
	return tag.RowsAffected() == 1, err
}
