-- +goose NO TRANSACTION
-- +goose Up
-- 보관 기간이 지난 배포를 찾는다. 중단된 시도가 남긴 무효 인덱스도 제거하고, 배포를 기록하는 동안에도 쓰기를 막지 않는다.
DROP INDEX CONCURRENTLY IF EXISTS deployments_logs_unpruned_idx;
CREATE INDEX CONCURRENTLY deployments_logs_unpruned_idx
    ON deployments (finished_at) WHERE logs_pruned_at IS NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS deployments_logs_unpruned_idx;
