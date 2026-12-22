-- +goose Up
-- 빌드 로그는 배포당 한 행과 전송 조각으로 둔다. 다시 빌드하면(세대가 바뀌면) 조각을 지우고 새 시도로 바꾼다.
CREATE TABLE build_logs (
    deployment_id       bigint PRIMARY KEY REFERENCES deployments (id),
    generation          bigint NOT NULL,           -- 로그를 쓰는 시도의 세대. 다른 세대의 조각은 버린다
    token_hash          text NOT NULL UNIQUE,      -- 외부 빌더가 덧붙일 때 쓰는 토큰의 SHA-256. 토큰 자체는 두지 않는다
    build_stage_at      timestamptz,               -- 빌드 단계의 첫 조각을 받은 시각. 소스와 빌드 단계의 경계다
    next_seq            bigint NOT NULL DEFAULT 1, -- 다음에 받을 조각 번호
    next_line           bigint NOT NULL DEFAULT 1, -- 다음 조각의 첫 줄 번호. 배포 전체에 이어 매긴다
    bytes               bigint NOT NULL DEFAULT 0, -- 남은 조각 본문의 합
    trimmed_before_line bigint NOT NULL DEFAULT 0, -- 크기 상한으로 지운 뒤 남은 첫 줄. 지운 것이 없으면 0
    in_key              boolean NOT NULL DEFAULT false, -- 앞 조각이 개인 키 본문 가운데서 끝났다
    ended_seq           bigint,                    -- 끝 표시로 받은 마지막 조각 번호
    gap                 boolean NOT NULL DEFAULT false -- 빠진 조각 번호가 있었다
);

CREATE TABLE build_log_chunks (
    deployment_id bigint NOT NULL REFERENCES build_logs (deployment_id) ON DELETE CASCADE,
    seq           bigint NOT NULL,
    stage         text NOT NULL CHECK (stage IN ('source', 'build')),
    first_line    bigint NOT NULL,
    line_count    integer NOT NULL,
    body          text NOT NULL, -- 가린 줄마다 줄바꿈으로 끝난다
    PRIMARY KEY (deployment_id, seq)
);

-- 보관 기간이 지나 로그와 출력 끝부분을 지운 시각이다.
ALTER TABLE deployments ADD COLUMN logs_pruned_at timestamptz;

-- +goose Down
ALTER TABLE deployments DROP COLUMN logs_pruned_at;
DROP TABLE build_log_chunks;
DROP TABLE build_logs;
