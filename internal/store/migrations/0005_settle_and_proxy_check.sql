-- +goose Up

-- observe: 전환 호출과 프록시의 현재 대상을 조회한다. register: 프록시가 잃은 대상을 다시 등록한다.
-- sweep: 끝난 기록의 남은 컨테이너 가운데 서버가 정해 보낸 것만 지운다. abort: 끝났는지 모르는 전환의 새 컨테이너를 일시 정지해 결과를 확정한다.
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove', 'observe', 'register', 'sweep', 'abort'));

-- 허락받고 결과가 아직 없는 프록시 호출. 작업 차례가 비었는데 이런 호출이 남아 있으면
-- 끝났는지 확인하기 전에는 그 앱의 다음 작업과 점검을 시작하지 않는다.
CREATE INDEX commands_open_calls_idx ON commands (app_id)
    WHERE kind IN ('switch', 'register') AND status = 'started';

-- 끝났다는 근거 없이 시간 경과로 실패를 정한 전환의 새 컨테이너는 프록시가 재시작할 때까지 지우지 않는다.
ALTER TABLE deployments ADD COLUMN keep_container boolean NOT NULL DEFAULT false;

-- 정리가 이 기록의 컨테이너가 없음을 확인했다(지웠거나 이미 없었다). 다음부터 정리 후보로 보내지 않는다.
ALTER TABLE deployments ADD COLUMN container_removed boolean NOT NULL DEFAULT false;

ALTER TABLE apps
    ADD COLUMN next_check_at timestamptz,   -- 다음 프록시 점검 시각. 비어 있으면 바로 점검한다
    ADD COLUMN retry_after   timestamptz,   -- 이 시각 전에는 작업 차례를 다시 잡지 않는다. 확정이나 점검을 아직 끝낼 수 없었을 때 적는다
    ADD COLUMN wait_reason   text,          -- 대기 중인 작업을 시작하지 못하는 까닭. 이력의 대기 사유로 보여 준다
    ADD COLUMN sweep_after   timestamptz;   -- 이 시각 전에는 이 앱의 남은 컨테이너를 정리하지 않는다. 전환으로 밀려난 대상이 드레인 중일 수 있는데 끝났다는 근거가 없을 때 적는다

-- +goose Down
ALTER TABLE apps DROP COLUMN sweep_after, DROP COLUMN wait_reason, DROP COLUMN retry_after, DROP COLUMN next_check_at;
ALTER TABLE deployments DROP COLUMN container_removed, DROP COLUMN keep_container;
DROP INDEX commands_open_calls_idx;
DELETE FROM commands WHERE kind IN ('observe', 'register', 'sweep', 'abort');
ALTER TABLE commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE commands ADD CONSTRAINT commands_kind_check
    CHECK (kind IN ('build', 'start', 'switch', 'remove'));
