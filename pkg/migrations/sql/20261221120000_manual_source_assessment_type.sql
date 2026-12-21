-- +goose Up
-- OMA-3356: classify existing assessments linked to manual uploads as inventory.
-- Historical upload modes are not recorded; use the linked source's current mode
-- for this one-time backfill. Keep source_id and all inventory data unchanged.
UPDATE assessments AS assessment
SET source_type = 'inventory'
FROM sources AS source
WHERE assessment.source_id = source.id
  AND assessment.source_type = 'agent'
  AND source.update_type = 'manual';

-- +goose Down
-- No-op: this repairs classifications in place. Reversing every linked inventory
-- assessment would also relabel assessments created correctly after this upgrade.
