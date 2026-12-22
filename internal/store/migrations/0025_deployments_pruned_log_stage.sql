-- +goose Up
-- 보관 기간이 지나 빌드 로그를 지울 때 진행 단계를 정하는 값만 배포에 옮겨 둔다. 로그 행이 있었는지와 빌드 단계의 경계다.
ALTER TABLE deployments ADD COLUMN pruned_log boolean NOT NULL DEFAULT false,
    ADD COLUMN pruned_build_stage_at timestamptz;

-- +goose Down
ALTER TABLE deployments DROP COLUMN pruned_build_stage_at, DROP COLUMN pruned_log;
