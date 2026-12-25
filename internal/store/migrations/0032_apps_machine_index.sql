-- +goose NO TRANSACTION
-- +goose Up
-- 보고마다 그 머신의 앱만 읽는다. 쓰기를 막지 않고, 중단된 시도가 남긴 무효 인덱스도 제거한다.
DROP INDEX CONCURRENTLY IF EXISTS apps_machine_idx;
CREATE INDEX CONCURRENTLY apps_machine_idx ON apps (machine_id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS apps_machine_idx;
