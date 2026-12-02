-- +goose Up
-- Apply before filename-preserving uploads are enabled: existing RVTools
-- inventory names are treated as legacy labels, not recorded filenames.
UPDATE assessment_inventories AS inventory
SET name = ''
FROM assessments AS assessment
WHERE inventory.assessment_id = assessment.id
AND assessment.source_type = 'rvtools';

-- +goose Down
-- Original names are not retained and cannot be restored by this migration.
