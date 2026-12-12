-- Store one durable result per explicitly selected preview row. The preview
-- owns actor and document bindings. Neither table stores the uploaded file.
CREATE TABLE IF NOT EXISTS antigravity_manager_replacements (
    operation_id UUID PRIMARY KEY,
    batch_id UUID NOT NULL REFERENCES antigravity_manager_import_batches(id) ON DELETE CASCADE,
    source_index INTEGER NOT NULL CHECK (source_index >= 0 AND source_index < 1000),
    account_id BIGINT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('running','failed','replaced')),
    reason TEXT NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (batch_id, source_index)
);

CREATE UNIQUE INDEX IF NOT EXISTS antigravity_manager_replacement_running_target
    ON antigravity_manager_replacements (account_id) WHERE state = 'running';
