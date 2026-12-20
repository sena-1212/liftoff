-- +goose Up
-- 복원 재시도가 다음 push를 막지 않게 배포별로 미룬다.
ALTER TABLE deployments ADD COLUMN restore_after timestamptz;
-- 시작 요청을 보내고 ID를 받기 전에 서버가 멈춰도 빌드가 남을 수 있는 동안 삭제하지 않는다.
ALTER TABLE deployments ADD COLUMN external_build_until timestamptz;
CREATE INDEX deployments_external_build_idx ON deployments (app_id)
    WHERE external_build_id IS NOT NULL OR external_build_until IS NOT NULL;

-- +goose Down
ALTER TABLE deployments DROP COLUMN restore_after;
DROP INDEX deployments_external_build_idx;
ALTER TABLE deployments DROP COLUMN external_build_until;
