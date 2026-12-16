-- +goose Up

-- 배포의 명령은 이력으로 남아 계속 늘어난다. 작업 차례를 잡거나 놓을 때마다 앱의 시작 전 명령을 무효로 하고,
-- 점검 때마다 그 앱의 오래된 점검 명령을 지우므로, 둘 다 전체를 훑지 않게 앱별 부분 인덱스를 둔다.
CREATE INDEX commands_unstarted_idx ON commands (app_id)
    WHERE status IN ('pending', 'delivered');
CREATE INDEX commands_check_finished_idx ON commands (app_id, finished_at)
    WHERE deployment_id IS NULL;

-- +goose Down
DROP INDEX commands_check_finished_idx;
DROP INDEX commands_unstarted_idx;
