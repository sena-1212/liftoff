-- +goose Up
-- 내림·삭제 정리가 연달아 실패한 횟수다. 재시도 간격을 이 횟수로 늘리고, 성공하거나 새 요청을 받으면 0으로 되돌린다.
ALTER TABLE apps ADD COLUMN removal_attempts integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE apps DROP COLUMN removal_attempts;
