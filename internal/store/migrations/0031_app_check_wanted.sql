-- +goose Up
-- 다음 점검 때 볼 앱. machines와 한 트랜잭션에서 바꾸면 이전 서버의 조회와 교착할 수 있어 파일을 나눈다.
ALTER TABLE apps ADD COLUMN check_wanted boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE apps DROP COLUMN check_wanted;
