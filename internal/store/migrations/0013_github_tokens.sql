-- +goose Up
CREATE TABLE github_tokens (
    user_id          bigint PRIMARY KEY REFERENCES users (id),
    access_token     bytea NOT NULL,          -- 암호문. 저장할 때마다 달라서 토큰이 바뀌었는지도 이 값으로 안다
    refresh_token    bytea,                   -- 암호문. 만료되지 않는 토큰이면 비어 있다
    expires_at       timestamptz,             -- access token의 만료 시각. 만료되지 않으면 비어 있다
    refreshing_until timestamptz              -- 토큰을 갱신하는 서버의 임대가 끝나는 시각. 갱신 중이 아니면 비어 있다
);

-- +goose Down
DROP TABLE github_tokens;
