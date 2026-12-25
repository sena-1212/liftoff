-- +goose Up
-- env_change: 서비스 중인 커밋을 지금 저장된 환경 변수로 배포한다. 있는 행은 0037에서 확인한다(쌓인 표를 오래 잠그지 않는다).
ALTER TABLE deployments DROP CONSTRAINT deployments_kind_check;
ALTER TABLE deployments ADD CONSTRAINT deployments_kind_check
    CHECK (kind IN ('auto', 'rollback', 'redeploy', 'deploy_latest', 'restore', 'env_change')) NOT VALID;

-- +goose Down
-- 커밋을 아직 정하지 않은 대기 기록은 이전 코드가 다시 배포로 빌드할 수 없어 건너뜀으로 바꾼다.
UPDATE deployments SET status = 'skipped', finished_at = now(), waiting_reason = NULL
    WHERE kind = 'env_change' AND status = 'queued' AND commit_sha = '';
UPDATE deployments SET kind = 'redeploy' WHERE kind = 'env_change';
ALTER TABLE deployments DROP CONSTRAINT deployments_kind_check;
ALTER TABLE deployments ADD CONSTRAINT deployments_kind_check
    CHECK (kind IN ('auto', 'rollback', 'redeploy', 'deploy_latest', 'restore'));
