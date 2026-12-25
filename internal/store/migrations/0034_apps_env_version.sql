-- +goose Up
-- 저장된 환경 변수의 버전. NULL이면 변수가 없다. deployments와 한 트랜잭션에서 바꾸면 이전 서버의 조회와 교착할 수 있어 파일을 나눈다.
ALTER TABLE apps ADD COLUMN env_version_id bigint REFERENCES app_env_versions(id);

-- +goose Down
ALTER TABLE apps DROP COLUMN env_version_id;
