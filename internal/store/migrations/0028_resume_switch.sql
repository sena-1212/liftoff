-- +goose Up
-- 컨테이너를 마지막으로 다시 띄우기로 한 세대. NULL이면 처음부터다. 이전 서버는 이 열을 모른다.
ALTER TABLE deployments ADD COLUMN launch_generation bigint;

-- +goose Down
ALTER TABLE deployments DROP COLUMN launch_generation;
