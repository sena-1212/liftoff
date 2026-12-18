-- +goose Up
ALTER TABLE apps
    ADD COLUMN owner_id bigint REFERENCES users(id),
    ADD COLUMN github_repo_id bigint,
    ADD COLUMN github_installation_id bigint,
    ADD COLUMN repo_full_name text,
    ADD COLUMN access_lost_reason text,
    ADD COLUMN access_checked_at timestamptz,
    ADD COLUMN access_check_requested_at timestamptz,
    ADD COLUMN access_check_after timestamptz,
    ADD COLUMN access_check_lease_until timestamptz,
    ADD COLUMN access_check_attempts integer NOT NULL DEFAULT 0;

CREATE INDEX apps_github_repo_branch_idx ON apps (github_repo_id, branch);
CREATE INDEX apps_owner_idx ON apps (owner_id);
ALTER TABLE deployments ADD COLUMN check_attempts integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE deployments DROP COLUMN check_attempts;
ALTER TABLE apps DROP COLUMN owner_id, DROP COLUMN github_repo_id, DROP COLUMN github_installation_id,
    DROP COLUMN repo_full_name, DROP COLUMN access_lost_reason, DROP COLUMN access_checked_at,
    DROP COLUMN access_check_requested_at, DROP COLUMN access_check_after,
    DROP COLUMN access_check_lease_until, DROP COLUMN access_check_attempts;
