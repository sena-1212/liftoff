-- +goose Up

-- 내림과 삭제는 앱의 바라는 상태로 적고, 그 앱의 작업 차례를 잡은 서버가 실제 상태를 맞춘다.
ALTER TABLE apps
    ADD COLUMN taken_down_at         timestamptz,                       -- 관리자가 내린 시각. 풀면 비운다
    ADD COLUMN takedown_reason       text,
    ADD COLUMN taken_down_by         bigint REFERENCES users (id),
    ADD COLUMN removal_version       bigint NOT NULL DEFAULT 0,         -- 내리기·풀기마다 1 오른다. 요청이 본 값과 다르면 거절한다
    ADD COLUMN deleted_at            timestamptz,                       -- 주인이 삭제를 요청한 시각
    ADD COLUMN deleted_by            bigint REFERENCES users (id),
    ADD COLUMN offline_at            timestamptz,                       -- 프록시 경로와 컨테이너를 지운 것을 확인한 시각
    ADD COLUMN restore_deployment_id bigint REFERENCES deployments (id), -- 풀 때 다시 띄울, 내리기 전에 서비스하던 기록
    ADD COLUMN restore_wanted        boolean NOT NULL DEFAULT false,    -- 풀었는데 아직 복원이 성공하지 않았다
    ADD COLUMN delete_finished_at    timestamptz;                       -- 삭제의 정리가 모두 끝난 시각. 행은 지우지 않는다

-- restore: 내린 앱을 풀 때 내리기 전에 서비스하던 이미지로 빌드 없이 다시 띄운다.
ALTER TABLE deployments DROP CONSTRAINT deployments_kind_check;
ALTER TABLE deployments ADD CONSTRAINT deployments_kind_check
    CHECK (kind IN ('auto', 'rollback', 'redeploy', 'deploy_latest', 'restore'));
-- 서버가 외부 빌드 서비스에서 시작한 빌드의 ID. 내리기·삭제 때 다른 서버도 이 값으로 빌드를 멈춘다.
ALTER TABLE deployments ADD COLUMN external_build_id text;

-- retire: 앱의 프록시 경로와 컨테이너를 지운다. 삭제면 이미지와 앱 네트워크도 지운다.
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort', 'prune', 'restart', 'retire'));

-- 삭제가 끝난 앱의 행이 남으므로 이름은 삭제가 끝나지 않은 앱 사이에서만 하나다. 이름 중복 판정(ErrAppNameTaken)이
-- 이 이름을 보므로 인덱스 이름을 제약 이름과 같게 둔다. 이 마이그레이션을 모르는 서버도 같은 판정을 한다.
ALTER TABLE apps DROP CONSTRAINT apps_name_key;
CREATE UNIQUE INDEX apps_name_key ON apps (name) WHERE delete_finished_at IS NULL;
-- 앱을 만들 때마다 같은 이름의 삭제가 끝난 앱(이름 예약)을 찾는다.
CREATE INDEX apps_deleted_name_idx ON apps (name) WHERE delete_finished_at IS NOT NULL;

-- +goose Down
-- 삭제한 이름을 다시 쓴 뒤에는 같은 이름의 행이 둘 이상이라 아래 UNIQUE 제약에서 실패한다. 그때는 되돌리지 않고 앞으로 고친다.
DROP INDEX apps_deleted_name_idx;
DROP INDEX apps_name_key;
ALTER TABLE apps ADD CONSTRAINT apps_name_key UNIQUE (name);

DELETE FROM commands WHERE kind = 'retire';
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort', 'prune', 'restart'));

ALTER TABLE deployments DROP COLUMN external_build_id;
-- 아직 시작하지 않은 복원은 건너뜀으로 바꾼다. 이전 코드는 이 기록을 빌드하려 한다.
UPDATE deployments SET status = 'skipped', finished_at = now(), waiting_reason = NULL
    WHERE kind = 'restore' AND status = 'queued';
UPDATE deployments SET kind = 'redeploy' WHERE kind = 'restore';
ALTER TABLE deployments DROP CONSTRAINT deployments_kind_check;
ALTER TABLE deployments ADD CONSTRAINT deployments_kind_check
    CHECK (kind IN ('auto', 'rollback', 'redeploy', 'deploy_latest'));

ALTER TABLE apps
    DROP COLUMN delete_finished_at, DROP COLUMN restore_wanted, DROP COLUMN restore_deployment_id,
    DROP COLUMN offline_at, DROP COLUMN deleted_by, DROP COLUMN deleted_at, DROP COLUMN removal_version,
    DROP COLUMN taken_down_by, DROP COLUMN takedown_reason, DROP COLUMN taken_down_at;
