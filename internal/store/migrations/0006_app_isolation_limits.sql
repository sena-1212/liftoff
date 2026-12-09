-- +goose Up

-- prune: 앱의 쓰지 않는 이미지를 지운다.
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort', 'prune'));

-- 더는 쓰지 않아 정리 대상이 된 앱의 이미지. 앱을 지우면 함께 지운다.
CREATE TABLE retired_images (
    app_id     bigint      NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    image      text        NOT NULL,
    retired_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, image)
);

-- 이미지를 마지막으로 정리한 시각. 비어 있으면 아직 정리한 적이 없다.
ALTER TABLE apps ADD COLUMN pruned_at timestamptz;

-- 폴링은 대기 중인 빌드와 빌드가 아닌 명령을 남은 자리만큼 따로 오래된 순으로 뽑는다. 빌드 자리가 없는데 빌드만
-- 많이 쌓인 머신에서도 빌드가 아닌 명령을 앞에서부터 바로 읽도록 종류별 부분 인덱스를 둔다. 둘이 대기 중인 명령을
-- 모두 덮으므로 예전 인덱스는 지운다.
CREATE INDEX commands_pending_build_idx ON commands (machine_id, created_at, id)
    WHERE status = 'pending' AND kind = 'build';
CREATE INDEX commands_pending_other_idx ON commands (machine_id, created_at, id)
    WHERE status = 'pending' AND kind <> 'build';
DROP INDEX commands_pending_idx;

-- 에이전트가 마지막 폴링에서 알린 남은 명령 자리에서 그때 넘긴 명령 수를 뺀 값. 비어 있으면 남은 자리를 알리지 않는
-- 옛 에이전트라 모른다. 서버는 이 값이 0인 머신의 앱은 차례를 잡지 않는다(명령을 보내도 가져가지 않는다).
ALTER TABLE machines ADD COLUMN free_commands integer;

-- +goose Down
ALTER TABLE machines DROP COLUMN free_commands;
CREATE INDEX commands_pending_idx ON commands (machine_id, created_at) WHERE status = 'pending';
DROP INDEX commands_pending_other_idx;
DROP INDEX commands_pending_build_idx;
ALTER TABLE apps DROP COLUMN pruned_at;
DROP TABLE retired_images;
DELETE FROM commands WHERE kind = 'prune';
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort'));
