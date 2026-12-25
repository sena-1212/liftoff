-- +goose Up
-- rebuild: 환경 변수 변경을 배포할 때 메뉴에서 고른 방법. NULL이면 고르지 않았다.
-- build_packages: 자동 빌드가 쓴 언어 버전({"node": "24.1.0"}). NULL이면 자동 빌드가 아니다.
ALTER TABLE deployments
    ADD COLUMN rebuild boolean,
    ADD COLUMN build_packages jsonb;

-- +goose Down
ALTER TABLE deployments DROP COLUMN build_packages, DROP COLUMN rebuild;
