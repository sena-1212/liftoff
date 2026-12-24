-- +goose Up
-- 중단된 빌드를 이어받거나 새로 할 때 쓴다. 이전 서버는 이 열을 모르므로 모두 NULL을 허용한다.
ALTER TABLE deployments
    ADD COLUMN build_generation bigint,   -- 지금 빌드 시도를 시작한 세대. NULL이면 generation이다
    ADD COLUMN retries integer,           -- 중단 때문에 새로 빌드한 횟수
    ADD COLUMN retry_at timestamptz;      -- 다음 빌드를 시작할 때. 값이 있으면 앞 빌드는 버렸다

-- +goose Down
ALTER TABLE deployments DROP COLUMN build_generation, DROP COLUMN retries, DROP COLUMN retry_at;
