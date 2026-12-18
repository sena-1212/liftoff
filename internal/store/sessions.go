package store

import (
	"context"
	"time"
)

const (
	// SessionLifetime은 로그인한 뒤 세션이 끝나는 시간이다. 계속 써도 늘어나지 않는다.
	SessionLifetime = 30 * 24 * time.Hour
	// sessionIdleTimeout은 쓰지 않은 세션이 끝나는 시간이다.
	sessionIdleTimeout = 7 * 24 * time.Hour
	// sessionTouchInterval은 마지막 사용 시각을 갱신하는 간격이다. 요청마다 DB에 쓰지 않게 한다.
	sessionTouchInterval = time.Hour
)

// CreateSession은 사용자의 새 세션을 만들고 세션 값을 돌려준다. DB에는 해시만 남으므로 값은 이때만 볼 수 있다.
func (s *Store) CreateSession(ctx context.Context, userID int64) (string, error) {
	token, err := newToken()
	if err != nil {
		return "", err
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, created_at, last_used_at) VALUES ($1, $2, coalesce($3::timestamptz, now()), coalesce($3::timestamptz, now()))`,
		HashToken(token), userID, s.Now()); err != nil {
		return "", err
	}
	return token, nil
}

// UserBySession은 세션 값에 맞는 사용자를 돌려준다. 세션이 없거나 끝났으면 ErrNotFound다.
// 서버마다 시계가 달라도 같게 판단하도록 만료는 DB 시각으로 검사한다.
func (s *Store) UserBySession(ctx context.Context, token string) (User, error) {
	hash := HashToken(token)
	var touch bool
	u, err := scanUser(s.pool.QueryRow(ctx, `
		SELECT `+userColumns+`, sessions.last_used_at < coalesce($5::timestamptz, now()) - make_interval(secs => $4)
		FROM sessions JOIN users ON users.id = sessions.user_id
		WHERE sessions.token_hash = $1
		  AND sessions.created_at > coalesce($5::timestamptz, now()) - make_interval(secs => $2)
		  AND sessions.last_used_at > coalesce($5::timestamptz, now()) - make_interval(secs => $3)`,
		hash, SessionLifetime.Seconds(), sessionIdleTimeout.Seconds(), sessionTouchInterval.Seconds(), s.Now()), &touch)
	if err != nil {
		return User{}, err
	}
	if touch {
		// 동시에 온 요청 가운데 하나만 쓴다.
		if _, err := s.pool.Exec(ctx, `
			UPDATE sessions SET last_used_at = coalesce($3::timestamptz, now())
			WHERE token_hash = $1 AND last_used_at < coalesce($3::timestamptz, now()) - make_interval(secs => $2)`,
			hash, sessionTouchInterval.Seconds(), s.Now()); err != nil {
			return User{}, err
		}
	}
	return u, nil
}

// DeleteSession은 세션을 지운다. 이미 없어도 오류가 아니다.
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, HashToken(token))
	return err
}

// PruneSessions는 끝난 세션을 지우고 지운 수를 돌려준다. 서버 여러 대가 동시에 불러도 된다.
func (s *Store) PruneSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM sessions
		WHERE created_at <= coalesce($3::timestamptz, now()) - make_interval(secs => $1) OR last_used_at <= coalesce($3::timestamptz, now()) - make_interval(secs => $2)`,
		SessionLifetime.Seconds(), sessionIdleTimeout.Seconds(), s.Now())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
