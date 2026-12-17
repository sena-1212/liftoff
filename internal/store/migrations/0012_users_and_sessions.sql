-- +goose Up
CREATE TABLE users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    github_id     bigint NOT NULL UNIQUE,     -- 사용자를 구분하는 값. GitHub 사용자 이름은 바뀌거나 다른 계정이 가져갈 수 있다
    github_login  text NOT NULL,              -- 화면에 보여 주는 값. 로그인할 때마다 갱신한다
    avatar_url    text NOT NULL,
    status        text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'revoked')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_status_changes (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES users (id),
    status     text NOT NULL CHECK (status IN ('approved', 'revoked')),
    changed_by bigint NOT NULL REFERENCES users (id),   -- 처리한 관리자
    changed_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    token_hash   text PRIMARY KEY,            -- 세션 값의 SHA-256. 세션 값 자체는 쿠키에만 있다
    user_id      bigint NOT NULL REFERENCES users (id),
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE sessions;
DROP TABLE user_status_changes;
DROP TABLE users;
