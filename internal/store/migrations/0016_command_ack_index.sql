-- +goose NO TRANSACTION
-- +goose Up
-- 이전 시도가 남긴 무효 인덱스도 제거한다. 마이그레이션 세션 잠금 아래서 실행한다.
DROP INDEX CONCURRENTLY IF EXISTS commands_unacked_idx;

-- 교체 중에는 기한이 없는 기존 미확인 건도 조회한다.
CREATE INDEX CONCURRENTLY commands_unacked_idx
    ON commands (machine_id, agent_instance_id, ack_deadline)
    WHERE status = 'delivered' AND granted_at IS NULL AND acknowledged IS NOT TRUE;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS commands_unacked_idx;
