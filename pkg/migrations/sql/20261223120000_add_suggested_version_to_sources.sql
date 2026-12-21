-- +goose Up
ALTER TABLE sources ADD COLUMN suggested_version TEXT;
ALTER TABLE sources ADD COLUMN appliance_update_status TEXT NOT NULL DEFAULT ''
    CHECK (appliance_update_status IN ('', 'unknown', 'supported', 'unsupported'));

-- +goose Down
ALTER TABLE sources DROP COLUMN suggested_version;
ALTER TABLE sources DROP COLUMN appliance_update_status;
