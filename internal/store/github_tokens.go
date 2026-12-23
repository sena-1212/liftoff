package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// 만료되기 이만큼 전부터 갱신한다.
	githubTokenRefreshBefore = time.Minute
	// 갱신하던 서버가 죽으면 이 시간 뒤에 다른 서버가 이어받는다. 갱신 제한 시간(10초)보다 길어야 한다.
	githubTokenRefreshLease = 20 * time.Second
)

// SealedGitHubToken은 부르는 쪽이 암호화한 토큰이다. 암호화할 때마다 값이 달라야 한다.
type SealedGitHubToken struct {
	AccessToken []byte
	// RefreshToken이 nil이고 ExpiresIn이 0이면 만료되지 않는 토큰이다.
	RefreshToken []byte
	ExpiresIn    time.Duration
}

func (t SealedGitHubToken) expiresInSeconds() *float64 {
	if t.ExpiresIn == 0 {
		return nil
	}
	seconds := t.ExpiresIn.Seconds()
	return &seconds
}

// StoredGitHubToken은 저장된 토큰과 상태다. 상태는 DB 시각으로 정한다.
type StoredGitHubToken struct {
	AccessToken  []byte
	RefreshToken []byte
	NeedsRefresh bool
	Refreshing   bool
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

// SaveGitHubToken은 로그인해서 받은 토큰을 저장한다. 갱신 중이어도 바꾼다.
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

// 아래의 access는 부르는 쪽이 읽었던 토큰이다. 그사이 바뀌었으면 아무것도 하지 않고 false를 돌려준다.

// ClaimGitHubTokenRefresh는 토큰을 갱신할 차례를 잡는다. 다른 서버가 갱신하고 있으면 false다.
func (s *Store) ClaimGitHubTokenRefresh(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `
		UPDATE github_tokens SET refreshing_until = coalesce($4::timestamptz, now()) + make_interval(secs => $3)
		WHERE user_id = $1 AND access_token = $2 AND COALESCE(refreshing_until <= coalesce($4::timestamptz, now()), true)`,
		userID, access, githubTokenRefreshLease.Seconds(), s.Now())
}

// ReleaseGitHubTokenRefresh는 갱신하지 못한 차례를 놓는다.
func (s *Store) ReleaseGitHubTokenRefresh(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `
		UPDATE github_tokens SET refreshing_until = NULL WHERE user_id = $1 AND access_token = $2`, userID, access)
}

func (s *Store) ReplaceGitHubToken(ctx context.Context, userID int64, access []byte, t SealedGitHubToken) (bool, error) {
	return s.changeGitHubToken(ctx, `
		UPDATE github_tokens
		SET access_token = $3, refresh_token = $4, expires_at = coalesce($6::timestamptz, now()) + make_interval(secs => $5), refreshing_until = NULL
		WHERE user_id = $1 AND access_token = $2`,
		userID, access, t.AccessToken, t.RefreshToken, t.expiresInSeconds(), s.Now())
}

// DeleteUnrefreshableGitHubToken은 GitHub가 갱신을 거절한 토큰을 지운다. 차례를 잡은 서버가 부른다.
func (s *Store) DeleteUnrefreshableGitHubToken(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `DELETE FROM github_tokens WHERE user_id = $1 AND access_token = $2`, userID, access)
}

// DeleteGitHubToken은 GitHub가 거절한 토큰을 지운다.
// 갱신 중에 지우면 곧 저장할 새 토큰을 잃으므로 그때는 지우지 않는다.
func (s *Store) DeleteGitHubToken(ctx context.Context, userID int64, access []byte) (bool, error) {
	return s.changeGitHubToken(ctx, `
		DELETE FROM github_tokens
		WHERE user_id = $1 AND access_token = $2 AND COALESCE(refreshing_until <= coalesce($3::timestamptz, now()), true)`, userID, access, s.Now())
}

func (s *Store) changeGitHubToken(ctx context.Context, sql string, args ...any) (bool, error) {
	tag, err := s.pool.Exec(ctx, sql, args...)
	return tag.RowsAffected() == 1, err
}
