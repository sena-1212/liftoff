-- +goose Up

-- 롤백을 접수하면 그 앱의 자동 배포를 멈춘다. 사용자가 재개할 때까지 멈춰 있다.
ALTER TABLE apps ADD COLUMN auto_deploy_paused boolean NOT NULL DEFAULT false;

ALTER TABLE deployments
    ADD COLUMN source_deployment_id bigint REFERENCES deployments (id),  -- 롤백의 대상 기록, 다시 배포한 원래 기록, 재개 때 고른 기록
    ADD COLUMN canceled_by_id       bigint REFERENCES deployments (id),  -- 이 기록을 취소한 롤백. 그 롤백이 끝날 때 이 기록의 컨테이너를 지운다
    ADD COLUMN held_by_pause        boolean NOT NULL DEFAULT false;      -- 자동 배포가 멈춰서 건너뛰거나 취소한 자동 배포. 재개 때 고를 후보

-- 한 앱에 끝나지 않은 롤백은 하나뿐이다.
CREATE UNIQUE INDEX deployments_one_unfinished_rollback_per_app ON deployments (app_id)
    WHERE kind = 'rollback' AND status IN ('queued', 'running', 'verifying');

-- 아직 시작하지 않은 자동 배포는 앱마다 마지막 하나만 대기한다. 0003도 같은 정리를 하지만, 그 뒤 앞 단계의 코드로
-- 되돌린 동안 다시 여러 건이 쌓였을 수 있어 인덱스를 만들기 직전에 한 번 더 마지막 것만 남기고 건너뜀으로 바꾼다.
UPDATE deployments d SET status = 'skipped', finished_at = now(), waiting_reason = NULL
WHERE d.kind = 'auto' AND d.status = 'queued'
  AND EXISTS (SELECT 1 FROM deployments n
              WHERE n.app_id = d.app_id AND n.kind = 'auto' AND n.status = 'queued' AND n.id > d.id);
CREATE UNIQUE INDEX deployments_one_queued_auto_per_app ON deployments (app_id)
    WHERE kind = 'auto' AND status = 'queued';

-- +goose Down
DROP INDEX deployments_one_queued_auto_per_app;
DROP INDEX deployments_one_unfinished_rollback_per_app;
ALTER TABLE deployments
    DROP COLUMN held_by_pause, DROP COLUMN canceled_by_id, DROP COLUMN source_deployment_id;
ALTER TABLE apps DROP COLUMN auto_deploy_paused;
