-- +goose Up
ALTER TABLE deployments DROP CONSTRAINT deployments_kind_check;
ALTER TABLE deployments ADD CONSTRAINT deployments_kind_check
    CHECK (kind IN ('auto', 'rollback', 'redeploy', 'deploy_latest'));

-- 아직 시작하지 않은 자동 배포와 최신 배포는 앱마다 마지막 하나만 대기한다.
DROP INDEX deployments_one_queued_auto_per_app;
CREATE UNIQUE INDEX deployments_one_queued_branch_per_app ON deployments (app_id)
    WHERE kind IN ('auto', 'deploy_latest') AND status = 'queued';

-- +goose Down
DROP INDEX deployments_one_queued_branch_per_app;
CREATE UNIQUE INDEX deployments_one_queued_auto_per_app ON deployments (app_id)
    WHERE kind = 'auto' AND status = 'queued';

UPDATE deployments SET status = 'skipped', finished_at = now(), waiting_reason = NULL
    WHERE kind = 'deploy_latest' AND status = 'queued' AND commit_sha = '';
UPDATE deployments SET kind = 'redeploy' WHERE kind = 'deploy_latest';
ALTER TABLE deployments DROP CONSTRAINT deployments_kind_check;
ALTER TABLE deployments ADD CONSTRAINT deployments_kind_check
    CHECK (kind IN ('auto', 'rollback', 'redeploy'));
