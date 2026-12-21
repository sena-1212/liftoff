-- +goose Up
ALTER TABLE deployments
    ADD COLUMN origin text,
    ADD COLUMN reason_code text,
    ADD COLUMN reason_detail jsonb,
    ADD COLUMN commit_message text,
    ADD COLUMN build_started_at timestamptz,
    ADD COLUMN build_finished_at timestamptz,
    ADD COLUMN build_minutes integer,
    ADD COLUMN build_charge text CHECK (build_charge IN ('charged', 'waived')),
    ADD COLUMN build_charged_at timestamptz;

CREATE INDEX deployments_charged ON deployments (app_id, build_charged_at)
    WHERE build_charge = 'charged';
CREATE INDEX deployments_building ON deployments (app_id)
    WHERE build_started_at IS NOT NULL AND build_finished_at IS NULL;

ALTER TABLE users
    ADD COLUMN app_limit integer CHECK (app_limit > 0),
    ADD COLUMN build_concurrency integer CHECK (build_concurrency > 0),
    ADD COLUMN monthly_build_minutes integer CHECK (monthly_build_minutes > 0);

-- +goose Down
ALTER TABLE users DROP COLUMN app_limit, DROP COLUMN build_concurrency, DROP COLUMN monthly_build_minutes;
ALTER TABLE deployments
    DROP COLUMN origin, DROP COLUMN reason_code, DROP COLUMN reason_detail, DROP COLUMN commit_message,
    DROP COLUMN build_started_at, DROP COLUMN build_finished_at, DROP COLUMN build_minutes,
    DROP COLUMN build_charge, DROP COLUMN build_charged_at;
