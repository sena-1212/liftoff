package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrUserNotApproved = errors.New("store: user has not been approved")

type UserStatus string

const (
	UserPending  UserStatus = "pending"
	UserApproved UserStatus = "approved"
	UserRevoked  UserStatus = "revoked"
)

// User는 GitHub 계정으로 가입한 사용자다. 관리자인지는 서버 설정으로만 정한다.
type User struct {
	ID          int64
	GitHubID    int64
	GitHubLogin string
	AvatarURL   string
	Status      UserStatus
	CreatedAt   time.Time
}

// userColumns는 scanUser가 읽는 순서다.
const userColumns = `users.id, users.github_id, users.github_login, users.avatar_url, users.status, users.created_at`

// scanUser는 userColumns와 그 뒤에 더 고른 열(extra)을 읽는다.
func scanUser(row pgx.Row, extra ...any) (User, error) {
	var u User
	err := row.Scan(append([]any{&u.ID, &u.GitHubID, &u.GitHubLogin, &u.AvatarURL, &u.Status, &u.CreatedAt}, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// SignInUser는 GitHub 계정의 사용자를 돌려준다. 처음이면 대기 상태로 만들고, 있으면 이름과 사진을 갱신한다.
func (s *Store) SignInUser(ctx context.Context, githubID int64, login, avatarURL string) (User, error) {
	return scanUser(s.pool.QueryRow(ctx, `
		INSERT INTO users (github_id, github_login, avatar_url, created_at, last_login_at)
		VALUES ($1, $2, $3, coalesce($4::timestamptz, now()), coalesce($4::timestamptz, now()))
		ON CONFLICT (github_id) DO UPDATE
		SET github_login = EXCLUDED.github_login, avatar_url = EXCLUDED.avatar_url, last_login_at = EXCLUDED.last_login_at
		RETURNING `+userColumns, githubID, login, avatarURL, s.Now()))
}

// UserByID는 사용자를 찾는다. 없으면 ErrNotFound다.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1`, id))
}

type UserFilter struct {
	Status UserStatus
	// AdminGitHubIDs의 사용자는 저장된 상태와 상관없이 승인된 것으로 본다.
	AdminGitHubIDs []int64
	Offset         int64
	Limit          int
}

// ListUsers는 최근에 가입한 순서로 한 쪽과 전체 인원을 돌려준다. 둘을 같은 스냅숏에서 읽는다.
func (s *Store) ListUsers(ctx context.Context, f UserFilter) ([]User, int, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)

	const matching = ` FROM users
		WHERE ($1::text = '' OR $1::text = CASE WHEN github_id = ANY($2::bigint[]) THEN 'approved' ELSE status END)`
	var total int
	if err := tx.QueryRow(ctx, `SELECT count(*)`+matching, f.Status, f.AdminGitHubIDs).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, `SELECT `+userColumns+matching+` ORDER BY id DESC OFFSET $3 LIMIT $4`,
		f.Status, f.AdminGitHubIDs, f.Offset, f.Limit)
	if err != nil {
		return nil, 0, err
	}
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (User, error) { return scanUser(row) })
	return users, total, err
}

// ApproveUser는 사용자를 승인하고 처리한 관리자를 남긴다. 이미 승인됐으면 그대로다. 없으면 ErrNotFound다.
func (s *Store) ApproveUser(ctx context.Context, id, adminID int64) (User, error) {
	return s.setUserStatus(ctx, id, UserApproved, adminID)
}

// RevokeUser는 승인을 취소하고 처리한 관리자를 남긴다. 이미 취소됐으면 그대로다.
// 승인된 적이 없으면 ErrUserNotApproved, 없는 사용자면 ErrNotFound다.
func (s *Store) RevokeUser(ctx context.Context, id, adminID int64) (User, error) {
	return s.setUserStatus(ctx, id, UserRevoked, adminID)
}

func (s *Store) setUserStatus(ctx context.Context, id int64, status UserStatus, adminID int64) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	// 여러 관리자가 동시에 바꿔도 실제로 바뀐 것만 이력에 남긴다.
	u, err := scanUser(tx.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1 FOR NO KEY UPDATE`, id))
	if err != nil || u.Status == status {
		return u, err
	}
	if status == UserRevoked && u.Status == UserPending {
		return User{}, ErrUserNotApproved
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET status = $2 WHERE id = $1`, id, status); err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO user_status_changes (user_id, status, changed_by) VALUES ($1, $2, $3)`,
		id, status, adminID); err != nil {
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	u.Status = status
	return u, nil
}

func (u User) EffectiveStatus(adminIDs []int64) UserStatus {
	if slices.Contains(adminIDs, u.GitHubID) {
		return UserApproved
	}
	return u.Status
}
