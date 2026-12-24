-- +goose NO TRANSACTION
-- +goose Up
-- 끝난 명령은 수천만 건까지 쌓이지만 안 끝난 명령은 늘 적다. 안 끝난 명령은 종류로 나누지 않고 앱과 머신으로만 찾는다.
-- 끝난 명령은 배포의 것과 점검의 것(배포 없음) 가운데 한 색인에만 든다. 쓰기를 막지 않고, 중단된 시도가 남긴 무효 인덱스도 제거한다.
DROP INDEX CONCURRENTLY IF EXISTS commands_open_app_idx;
CREATE INDEX CONCURRENTLY commands_open_app_idx
    ON commands (app_id) WHERE status IN ('pending', 'delivered', 'started');
DROP INDEX CONCURRENTLY IF EXISTS commands_open_machine_idx;
CREATE INDEX CONCURRENTLY commands_open_machine_idx
    ON commands (machine_id, created_at, id) WHERE status IN ('pending', 'delivered');
DROP INDEX CONCURRENTLY IF EXISTS commands_of_deployment_idx;
CREATE INDEX CONCURRENTLY commands_of_deployment_idx
    ON commands (deployment_id) WHERE deployment_id IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS commands_open_calls_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_open_restart_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_started_app_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_unstarted_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_pending_build_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_pending_other_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_unacked_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_deployment_idx;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS commands_deployment_idx;
CREATE INDEX CONCURRENTLY commands_deployment_idx ON commands (deployment_id);
DROP INDEX CONCURRENTLY IF EXISTS commands_unacked_idx;
CREATE INDEX CONCURRENTLY commands_unacked_idx
    ON commands (machine_id, agent_instance_id, ack_deadline)
    WHERE status = 'delivered' AND granted_at IS NULL AND acknowledged IS NOT TRUE;
DROP INDEX CONCURRENTLY IF EXISTS commands_pending_other_idx;
CREATE INDEX CONCURRENTLY commands_pending_other_idx ON commands (machine_id, created_at, id)
    WHERE status = 'pending' AND kind <> 'build';
DROP INDEX CONCURRENTLY IF EXISTS commands_pending_build_idx;
CREATE INDEX CONCURRENTLY commands_pending_build_idx ON commands (machine_id, created_at, id)
    WHERE status = 'pending' AND kind = 'build';
DROP INDEX CONCURRENTLY IF EXISTS commands_unstarted_idx;
CREATE INDEX CONCURRENTLY commands_unstarted_idx ON commands (app_id)
    WHERE status IN ('pending', 'delivered');
DROP INDEX CONCURRENTLY IF EXISTS commands_started_app_idx;
CREATE INDEX CONCURRENTLY commands_started_app_idx ON commands (app_id) WHERE status = 'started';
DROP INDEX CONCURRENTLY IF EXISTS commands_open_restart_idx;
CREATE INDEX CONCURRENTLY commands_open_restart_idx ON commands (app_id)
    WHERE kind = 'restart' AND status = 'started';
DROP INDEX CONCURRENTLY IF EXISTS commands_open_calls_idx;
CREATE INDEX CONCURRENTLY commands_open_calls_idx ON commands (app_id)
    WHERE kind IN ('switch', 'register') AND status = 'started';
DROP INDEX CONCURRENTLY IF EXISTS commands_of_deployment_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_open_machine_idx;
DROP INDEX CONCURRENTLY IF EXISTS commands_open_app_idx;
