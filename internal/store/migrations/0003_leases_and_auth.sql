-- +goose Up

-- machine_id 열은 앞 마이그레이션에서 추가됐다. 그 사이 코드만 되돌린 동안 등록된 앱의 빈 값을 기본 머신으로 채운 뒤 강제한다.
UPDATE apps SET machine_id = (SELECT id FROM machines WHERE name = 'default') WHERE machine_id IS NULL;
ALTER TABLE apps ALTER COLUMN machine_id SET NOT NULL;

-- 이전 서버는 같은 앱의 대기 중 자동 배포를 여러 건 둘 수 있었으므로 마지막 것만 남기고 건너뜀으로 바꾼다.
-- 유일 인덱스는 다음 마이그레이션에서 건다(이 단계 코드만 되돌려도 앞 단계 코드가 push를 접수할 수 있게).
UPDATE deployments d SET status = 'skipped', finished_at = now()
WHERE d.kind = 'auto' AND d.status = 'queued'
  AND EXISTS (SELECT 1 FROM deployments n
              WHERE n.app_id = d.app_id AND n.kind = 'auto' AND n.status = 'queued' AND n.id > d.id);

-- 작업 차례의 임대. 차례를 잡은 서버가 주기적으로 갱신하고, 만료되면 다른 서버가 넘겨받는다.
ALTER TABLE apps ADD COLUMN turn_expires_at timestamptz;
-- 이전 서버가 잡아 둔 차례에는 임대가 없다. 바로 만료시켜 넘겨받기(세대를 올리고 확인 중으로 바꿈)를 거치게 한다.
UPDATE apps SET turn_expires_at = now() WHERE turn_holder IS NOT NULL;

-- 에이전트 토큰은 해시만 저장한다. 토큰이 없는 머신의 에이전트는 인증할 수 없다.
ALTER TABLE machines ADD COLUMN token_hash text UNIQUE;
-- 이전 서버가 적어 둔 연결 기록은 인증하지 않은 에이전트의 것이다. 지워서, 토큰으로 인증한 에이전트가 올 때까지 연결되지 않은 것으로 본다.
UPDATE machines SET agent_instance_id = NULL, agent_seen_at = NULL;

-- +goose Down
-- 건너뜀으로 바꾼 대기 기록과 지운 에이전트 연결 기록은 되돌리지 않는다(연결 기록은 에이전트가 다음에 가져갈 때 다시 적힌다).
ALTER TABLE machines DROP COLUMN token_hash;
ALTER TABLE apps DROP COLUMN turn_expires_at;
ALTER TABLE apps ALTER COLUMN machine_id DROP NOT NULL;
