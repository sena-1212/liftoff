-- +goose Up
-- 기존 전달 건은 시각만으로 수신 여부를 복원할 수 없다. 기한이 없는 건은 교체 중 종전 방식으로 처리한다.
ALTER TABLE commands
    ADD COLUMN acknowledged boolean,
    ADD COLUMN ack_deadline timestamptz;

-- +goose Down
ALTER TABLE commands DROP COLUMN ack_deadline, DROP COLUMN acknowledged;
