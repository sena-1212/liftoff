-- +goose Up
CREATE TABLE apps (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name        text NOT NULL UNIQUE,
    repo_url    text NOT NULL,              -- 등록한 그대로. 저장소를 받을 때 쓴다
    repo_key    text NOT NULL,              -- 웹훅의 저장소와 맞춰 볼 때 쓰는 정규화한 주소
    branch      text NOT NULL,
    health_path text NOT NULL,
    port        integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX apps_repo_key_branch_idx ON apps (repo_key, branch);

CREATE TABLE deployments (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    app_id         bigint NOT NULL REFERENCES apps (id),
    commit_sha     text NOT NULL,
    kind           text NOT NULL CHECK (kind IN ('auto', 'rollback', 'redeploy')),
    status         text NOT NULL CHECK (status IN
                       ('queued', 'running', 'verifying', 'succeeded', 'failed', 'skipped', 'canceled')),
    delivery_id    text,                    -- 자동 배포를 만든 웹훅의 전달 ID
    failure_stage  text,
    failure_reason text,
    waiting_reason text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    started_at     timestamptz,
    finished_at    timestamptz
);
CREATE INDEX deployments_app_id_idx ON deployments (app_id, id DESC);
CREATE UNIQUE INDEX deployments_app_delivery_key ON deployments (app_id, delivery_id)
    WHERE delivery_id IS NOT NULL;

-- 서비스 중인 기록은 마지막으로 전환에 성공한 기록 하나다.
ALTER TABLE apps ADD COLUMN serving_deployment_id bigint REFERENCES deployments (id);
ALTER TABLE apps ADD COLUMN proxy_mismatch boolean NOT NULL DEFAULT false;

-- 같은 전달 ID의 웹훅을 여러 서버가 받아도 한 번만 처리하게 한다.
CREATE TABLE webhook_deliveries (
    delivery_id text PRIMARY KEY,
    received_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE webhook_deliveries;
ALTER TABLE apps DROP COLUMN proxy_mismatch;
ALTER TABLE apps DROP COLUMN serving_deployment_id;
DROP TABLE deployments;
DROP TABLE apps;
