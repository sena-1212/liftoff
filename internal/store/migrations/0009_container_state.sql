-- +goose Up

-- restart: 멈춘 채 남은 서비스 중인 컨테이너를 다시 시작한다.
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort', 'prune', 'restart'));

CREATE INDEX commands_open_restart_idx ON commands (app_id)
    WHERE kind = 'restart' AND status = 'started';

-- 주기 점검이 마지막으로 본 서비스 중인 컨테이너의 상태. 옛 에이전트는 상태를 알리지 않으므로 비어 있을 수 있다.
ALTER TABLE apps
    ADD COLUMN container_name       text,         -- 상태를 본 컨테이너. 그 뒤 서비스 중인 버전이 바뀌었으면 지금 것과 다르다
    ADD COLUMN container_state      text,         -- running, stopped, missing, paused, restarting, dead, removing
    ADD COLUMN container_checked_at timestamptz,  -- 상태를 본 시각(DB 시각)
    ADD COLUMN container_restart_at timestamptz;  -- 마지막으로 restart 명령의 실행을 허락한 시각. 재시도 간격을 여러 서버가 함께 지키는 데 쓴다

-- +goose Down
DROP INDEX commands_open_restart_idx;
ALTER TABLE apps DROP COLUMN container_restart_at, DROP COLUMN container_checked_at,
    DROP COLUMN container_state, DROP COLUMN container_name;
DELETE FROM commands WHERE kind = 'restart';
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort', 'prune'));
