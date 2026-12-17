package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
)

// HashToken은 에이전트 토큰과 세션 값의 저장용 해시를 만든다.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newToken은 추측할 수 없는 토큰을 만든다.
func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// IssueMachineToken은 name이라는 머신이 없으면 만들고, 새 에이전트 토큰을 발급해 돌려준다.
// 이미 있는 머신이면 토큰을 바꾼다(예전 토큰은 못 쓰게 된다). 예전 토큰으로 남긴 연결 기록도 지워, 새 토큰의
// 에이전트가 붙기 전에는 연결된 것으로 보지 않는다. DB에는 해시만 남으므로 토큰은 이때만 볼 수 있다.
func (s *Store) IssueMachineToken(ctx context.Context, name string) (string, error) {
	token, err := newToken()
	if err != nil {
		return "", err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO machines (name, token_hash) VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE
		SET token_hash = EXCLUDED.token_hash, agent_instance_id = NULL, agent_seen_at = NULL`,
		name, HashToken(token))
	if err != nil {
		return "", err
	}
	return token, nil
}

// MachineByToken은 토큰에 맞는 머신의 ID를 돌려준다. 없으면 ErrNotFound다.
func (s *Store) MachineByToken(ctx context.Context, token string) (int64, error) {
	if token == "" {
		return 0, ErrNotFound
	}
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT id FROM machines WHERE token_hash = $1`, HashToken(token)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}
