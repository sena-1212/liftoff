-- +goose Up
-- 읽기와 쓰기를 막지 않고 0036의 제약을 있는 행에서 확인한다.
ALTER TABLE deployments VALIDATE CONSTRAINT deployments_kind_check;

-- +goose Down
-- 되돌릴 것이 없다. 0036을 되돌리면 제약을 다시 만든다.
SELECT 1;
