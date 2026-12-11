-- +goose Up

-- 앱마다 정하는 헬스체크 대기 시간과 이전 컨테이너의 종료 대기 시간(초). 비어 있으면 에이전트의 설정을 따른다
-- (헬스체크 30초, 종료 10초). 값을 주지 않은 기존 앱은 동작이 바뀌지 않는다.
ALTER TABLE apps ADD COLUMN deploy_timeout_seconds integer CHECK (deploy_timeout_seconds BETWEEN 1 AND 300);
ALTER TABLE apps ADD COLUMN stop_timeout_seconds integer CHECK (stop_timeout_seconds BETWEEN 1 AND 120);

-- 배포를 시작할 때(대기 중이던 기록이 진행 중으로 바뀔 때) 그 앱의 두 값을 기록에 고정한다. 서버가 넘겨받아 확정하거나
-- 남은 컨테이너를 정리할 때도 앱의 현재 값이 아니라 이 값을 쓴다. 비어 있으면 정하지 않은 것이다.
ALTER TABLE deployments ADD COLUMN deploy_timeout_seconds integer;
ALTER TABLE deployments ADD COLUMN stop_timeout_seconds integer;

-- +goose Down
ALTER TABLE deployments DROP COLUMN stop_timeout_seconds;
ALTER TABLE deployments DROP COLUMN deploy_timeout_seconds;
ALTER TABLE apps DROP COLUMN stop_timeout_seconds;
ALTER TABLE apps DROP COLUMN deploy_timeout_seconds;
