-- +goose Up
-- 앱의 환경 변수. 저장할 때마다 변수 전체를 새 행으로 둔다. 이전 서버는 이 표를 모른다.
CREATE TABLE app_env_versions (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    app_id            bigint NOT NULL REFERENCES apps(id),
    vars              jsonb NOT NULL,  -- 이름, 종류, 암호문, 비교값의 목록
    fingerprint       text NOT NULL,   -- 변수 전체의 지문. 변수가 없으면 빈 문자열이다
    build_fingerprint text NOT NULL,   -- 일반 변수만의 지문
    port              integer,         -- PORT 변수의 번호
    created_at        timestamptz NOT NULL DEFAULT now(),
    cleared_at        timestamptz      -- 값이 있으면 vars를 비웠다. 변수가 없던 버전과 구별한다
);
CREATE INDEX app_env_versions_app_idx ON app_env_versions (app_id);

-- +goose Down
DROP TABLE app_env_versions;
