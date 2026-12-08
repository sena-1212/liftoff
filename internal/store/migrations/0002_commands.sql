-- +goose Up

-- 머신은 앱 컨테이너와 프록시가 도는 곳이다. 머신마다 에이전트 하나가 명령을 가져간다.
CREATE TABLE machines (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name              text NOT NULL UNIQUE,
    agent_instance_id text,                 -- 마지막으로 명령을 가져간 에이전트 프로세스
    agent_seen_at     timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now()
);
INSERT INTO machines (name) VALUES ('default');

ALTER TABLE apps ADD COLUMN machine_id bigint REFERENCES machines (id);
UPDATE apps SET machine_id = (SELECT id FROM machines WHERE name = 'default');
-- NOT NULL은 다음 마이그레이션에서 건다. 이 버전의 코드만 되돌려도 이전 코드가 machine_id 없이 앱을 등록할 수 있게 한다.

-- 세대 번호는 그 앱의 작업을 누가 맡는지가 바뀔 때마다 오른다(가져가기, 넘겨받기, 취소).
-- 명령은 만들어질 때의 세대를 갖고, 세대가 지금과 다르면 실행 시작을 허락받지 못한다.
ALTER TABLE apps ADD COLUMN generation bigint NOT NULL DEFAULT 0;

-- 작업 차례. 한 앱의 작업(배포, 롤백, 프록시 점검)은 차례를 잡은 서버 하나만 한다.
-- 결과를 기록한 뒤의 컨테이너 정리까지 끝나야 차례를 놓으므로, 그동안 다음 작업은 시작되지 않는다.
ALTER TABLE apps ADD COLUMN turn_holder text;

ALTER TABLE deployments
    ADD COLUMN generation      bigint,      -- 이 기록을 실행한 세대
    ADD COLUMN completed_stage text,        -- 끝낸 마지막 단계(build, start, switch)
    ADD COLUMN image           text,        -- 쓴 이미지 ID. 서비스한 기록의 이미지는 롤백에 쓴다
    ADD COLUMN container       text;        -- 새 컨테이너 이름

-- 한 앱에서 진행 중이거나 확인 중인 기록은 하나뿐이다.
CREATE UNIQUE INDEX deployments_one_active_per_app ON deployments (app_id)
    WHERE status IN ('running', 'verifying');
CREATE INDEX deployments_queued_idx ON deployments (app_id, id) WHERE status = 'queued';

-- 서버가 에이전트에게 시키는 일. 에이전트가 가져가서(delivered) 실행하고 결과를 보낸다(finished).
-- 컨테이너 실행·전환·삭제는 실행 직전에 서버의 허락을 받는다(started).
CREATE TABLE commands (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    machine_id        bigint NOT NULL REFERENCES machines (id),
    app_id            bigint NOT NULL REFERENCES apps (id),
    deployment_id     bigint REFERENCES deployments (id),
    generation        bigint NOT NULL,
    kind              text NOT NULL CHECK (kind IN ('build', 'start', 'switch', 'remove')),
    payload           jsonb NOT NULL,
    status            text NOT NULL DEFAULT 'pending'
                          CHECK (status IN ('pending', 'delivered', 'started', 'finished', 'void')),
    agent_instance_id text,
    handle            text,                 -- 전환 호출의 핸들. 프록시 구현만 뜻을 안다
    grant_info        jsonb,                -- 허락할 때 에이전트가 알려 준 값(프록시 인스턴스, 제한 시간)
    granted_at        timestamptz,
    outcome           text CHECK (outcome IN ('ok', 'failed', 'unknown')),
    reason            text,
    result            jsonb,
    created_at        timestamptz NOT NULL DEFAULT now(),
    delivered_at      timestamptz,
    reported_at       timestamptz,          -- 에이전트가 실행 중이라고 마지막으로 알린 시각
    finished_at       timestamptz
);
CREATE INDEX commands_pending_idx ON commands (machine_id, created_at) WHERE status = 'pending';
CREATE INDEX commands_deployment_idx ON commands (deployment_id);

-- +goose Down
DROP TABLE commands;
DROP INDEX deployments_queued_idx;
DROP INDEX deployments_one_active_per_app;
ALTER TABLE deployments
    DROP COLUMN container, DROP COLUMN image, DROP COLUMN completed_stage, DROP COLUMN generation;
ALTER TABLE apps DROP COLUMN turn_holder;
ALTER TABLE apps DROP COLUMN generation;
ALTER TABLE apps DROP COLUMN machine_id;
DROP TABLE machines;
