-- +goose NO TRANSACTION
-- +goose Up
-- 중단된 시도가 남긴 무효 인덱스도 제거한다. 명령을 기록하는 동안에도 쓰기를 막지 않는다.
DROP INDEX CONCURRENTLY IF EXISTS commands_started_app_idx;
CREATE INDEX CONCURRENTLY commands_started_app_idx
    ON commands (app_id) WHERE status = 'started';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS commands_started_app_idx;
