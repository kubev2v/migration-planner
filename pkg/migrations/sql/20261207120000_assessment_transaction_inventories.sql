-- +goose Up
-- +goose StatementBegin
CREATE TABLE assessment_transaction (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- No foreign key: a create transaction precedes the assessment itself.
    assessment_id VARCHAR(255) NOT NULL,
    assessment_name TEXT NOT NULL,
    org_id TEXT NOT NULL,
    username VARCHAR(255) NOT NULL,
    owner_first_name VARCHAR(100) NOT NULL DEFAULT '',
    owner_last_name VARCHAR(100) NOT NULL DEFAULT '',
    operation TEXT NOT NULL,
    source_type TEXT NOT NULL,
    -- source_id is only set for agent (source) assessments.
    source_id UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT assessment_transaction_assessment_id_key UNIQUE (assessment_id)
);

CREATE UNIQUE INDEX idx_assessment_transaction_create
    ON assessment_transaction (org_id, username, assessment_name)
    WHERE operation = 'create';
CREATE INDEX idx_assessment_transaction_update
    ON assessment_transaction (assessment_id)
    WHERE operation = 'update';
CREATE INDEX idx_assessment_transaction_expiry
    ON assessment_transaction (expires_at);

CREATE TABLE assessment_transaction_inventory (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    transaction_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    name TEXT NOT NULL,
    is_subset BOOLEAN NOT NULL DEFAULT false,
    vcenter_id TEXT NOT NULL,
    vms_count INTEGER NOT NULL,
    hosts_count INTEGER NOT NULL,
    networks_count INTEGER NOT NULL,
    datastores_count INTEGER NOT NULL,
    version SMALLINT NOT NULL DEFAULT 1,
    inventory JSONB NOT NULL,
    CONSTRAINT assessment_transaction_inventory_transaction_vcenter_key
        UNIQUE (transaction_id, vcenter_id),
    CONSTRAINT assessment_transaction_inventory_transaction_fkey
        FOREIGN KEY (transaction_id)
        REFERENCES assessment_transaction (id)
        ON DELETE CASCADE
);

CREATE INDEX idx_assessment_transaction_inventory_transaction_id
    ON assessment_transaction_inventory (transaction_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE assessment_transaction_inventory;
DROP TABLE assessment_transaction;
-- +goose StatementEnd
