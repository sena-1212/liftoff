package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
)

// HashToken은 토큰과 세션 값의 저장용 해시다.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// IssueMachineToken은 머신의 새 토큰을 돌려준다. 머신이 없으면 만들고, 있으면 예전 토큰을 못 쓰게 한다.
// DB에는 해시만 남는다. 새 에이전트가 붙기 전에는 연결된 것으로 보지 않게 연결 기록도 지운다.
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

// MachineByToken은 토큰에 맞는 머신의 ID다. 없으면 ErrNotFound다.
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
