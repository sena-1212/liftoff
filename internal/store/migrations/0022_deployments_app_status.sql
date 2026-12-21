-- +goose Up
CREATE INDEX deployments_app_status_id_idx ON deployments (app_id, status, id DESC);

-- +goose Down
DROP INDEX deployments_app_status_id_idx;
