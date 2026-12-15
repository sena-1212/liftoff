-- +goose Up

-- 에이전트가 빌드하는 기록인지. 서버가 외부 빌드로 시작한 기록만 false이고, 머신의 빌드 자리에서 빼지 않는다.
-- 이 열을 모르는 옛 서버가 시작한 기록은 기본값대로 센다.
ALTER TABLE deployments ADD COLUMN agent_build boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE deployments DROP COLUMN agent_build;
