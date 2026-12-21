-- +goose NO TRANSACTION
-- +goose Up
-- 중단된 시도가 남긴 무효 인덱스도 제거한다. 배포를 기록하는 동안에도 쓰기를 막지 않는다.
DROP INDEX CONCURRENTLY IF EXISTS deployments_app_status_id_idx;
CREATE INDEX CONCURRENTLY deployments_app_status_id_idx
    ON deployments (app_id, status, id DESC);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS deployments_app_status_id_idx;
