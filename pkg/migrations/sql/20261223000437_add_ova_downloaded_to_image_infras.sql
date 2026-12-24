-- +goose Up
ALTER TABLE image_infras ADD COLUMN ova_downloaded BOOLEAN NOT NULL DEFAULT FALSE;

-- Legacy version stamps include update downloads and the v0.5.0 baseline backfill.
UPDATE image_infras
SET ova_downloaded = TRUE
WHERE NULLIF(BTRIM(agent_version), '') IS NOT NULL;

-- +goose Down
ALTER TABLE image_infras DROP COLUMN ova_downloaded;
