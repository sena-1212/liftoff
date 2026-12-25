-- +goose Up
-- 배포가 시작할 때 고정한 환경 변수의 버전과 포트. 이전 서버가 시작한 배포에서는 NULL이다.
-- 버전이 NULL이면 변수가 없고, 포트가 NULL이면 apps.port를 쓴다.
ALTER TABLE deployments
    ADD COLUMN env_version_id bigint REFERENCES app_env_versions(id),
    ADD COLUMN port integer;

-- +goose Down
ALTER TABLE deployments DROP COLUMN port, DROP COLUMN env_version_id;
