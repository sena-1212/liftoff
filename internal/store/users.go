package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrUserNotApproved는 승인된 적이 없는 사용자의 승인을 취소하려 할 때 돌려준다.
var ErrUserNotApproved = errors.New("store: user has not been approved")

// UserStatus는 사용자의 승인 상태다.
type UserStatus string

const (
	UserPending  UserStatus = "pending"
	UserApproved UserStatus = "approved"
	UserRevoked  UserStatus = "revoked"
)

// User는 GitHub 계정으로 가입한 사용자다. 관리자인지는 저장하지 않는다(서버 설정으로만 정한다).
type User struct {
	ID          int64
	GitHubID    int64
	GitHubLogin string
	AvatarURL   string
	Status      UserStatus
	CreatedAt   time.Time
}

// userColumns는 scanUser가 읽는 순서다. 세션 조회의 조인에서도 쓰므로 테이블 이름을 붙인다.
const userColumns = `users.id, users.github_id, users.github_login, users.avatar_url, users.status, users.created_at`

// scanUser는 userColumns를 읽는다. 뒤에 더 고른 열은 extra에 담는다.
func scanUser(row pgx.Row, extra ...any) (User, error) {
	var u User
	err := row.Scan(append([]any{&u.ID, &u.GitHubID, &u.GitHubLogin, &u.AvatarURL, &u.Status, &u.CreatedAt}, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// SignInUser는 GitHub 계정의 사용자를 돌려준다. 처음이면 대기 상태로 만들고, 있으면 이름과 사진만 갱신한다.
func (s *Store) SignInUser(ctx context.Context, githubID int64, login, avatarURL string) (User, error) {
	return scanUser(s.pool.QueryRow(ctx, `
		INSERT INTO users (github_id, github_login, avatar_url) VALUES ($1, $2, $3)
		ON CONFLICT (github_id) DO UPDATE
		SET github_login = EXCLUDED.github_login, avatar_url = EXCLUDED.avatar_url, last_login_at = now()
		RETURNING `+userColumns, githubID, login, avatarURL))
}

// UserByID는 사용자를 찾는다. 없으면 ErrNotFound를 돌려준다.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1`, id))
}

// UserFilter는 사용자 목록의 조건이다.
type UserFilter struct {
	// Status가 비어 있으면 모든 상태다.
	Status UserStatus
	// AdminGitHubIDs의 사용자는 저장된 상태와 상관없이 승인된 것으로 보고 고른다.
	AdminGitHubIDs []int64
	// BeforeID가 0보다 크면 그보다 먼저 가입한 사용자만 고른다.
	BeforeID int64
	Limit    int
}

// ListUsers는 사용자를 최근에 가입한 순서로 돌려준다.
func (s *Store) ListUsers(ctx context.Context, f UserFilter) ([]User, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+userColumns+` FROM users
		WHERE ($1::text = '' OR $1::text = CASE WHEN github_id = ANY($2::bigint[]) THEN 'approved' ELSE status END)
		  AND ($3::bigint <= 0 OR id < $3::bigint)
		ORDER BY id DESC
		LIMIT $4`, f.Status, f.AdminGitHubIDs, f.BeforeID, f.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (User, error) { return scanUser(row) })
}

// ApproveUser는 사용자를 승인하고 처리한 관리자 adminID를 남긴다. 이미 승인됐으면 그대로 돌려준다.
// 없는 사용자면 ErrNotFound다.
func (s *Store) ApproveUser(ctx context.Context, id, adminID int64) (User, error) {
	return s.setUserStatus(ctx, id, UserApproved, adminID)
}

// RevokeUser는 사용자의 승인을 취소하고 처리한 관리자 adminID를 남긴다. 이미 취소됐으면 그대로 돌려준다.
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

	// 행을 잠가, 여러 관리자가 동시에 바꿔도 실제로 바뀐 것만 이력에 남긴다.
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
