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

-- +goose Down
ALTER TABLE apps DROP COLUMN pruned_at;
DROP TABLE retired_images;
DELETE FROM commands WHERE kind = 'prune';
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort'));
