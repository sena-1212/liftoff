-- +goose Up
-- 에이전트의 상태 보고. 이전 서버는 이 열을 모르고, 이전 에이전트의 머신에서는 비어 있다.
ALTER TABLE machines
    ADD COLUMN report_instance_id text,              -- 마지막으로 받은 보고를 보낸 에이전트
    ADD COLUMN report_seq         bigint,            -- 그 보고의 번호
    ADD COLUMN reported_at        timestamptz,       -- 그 보고를 받은 시각
    ADD COLUMN report_window      double precision,  -- 다음 보고가 없어도 최근에 보고한 것으로 보는 시간(초)
    ADD COLUMN reports_until      timestamptz;       -- 최근에 보고한 것으로 보는 때의 끝
-- 다음 점검 때 볼 앱.
ALTER TABLE apps ADD COLUMN check_wanted boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE apps DROP COLUMN check_wanted;
ALTER TABLE machines
    DROP COLUMN reports_until,
    DROP COLUMN report_window,
    DROP COLUMN reported_at,
    DROP COLUMN report_seq,
    DROP COLUMN report_instance_id;
