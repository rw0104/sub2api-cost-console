-- Import previews store only file/option digests and safe presentation data.
-- Credentials remain in the submitted file until an explicit confirmation.
CREATE TABLE IF NOT EXISTS antigravity_manager_import_batches (
    id UUID PRIMARY KEY,
    actor_scope VARCHAR(256) NOT NULL,
    source_sha256 CHAR(64) NOT NULL,
    options_sha256 CHAR(64) NOT NULL,
    preview_json JSONB NOT NULL,
    confirmation_sha256 CHAR(64),
    result_json JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT antigravity_import_batch_lifetime CHECK (expires_at > created_at),
    CONSTRAINT antigravity_import_batch_confirmation CHECK (
        (confirmation_sha256 IS NULL AND result_json IS NULL)
        OR (confirmation_sha256 IS NOT NULL AND result_json IS NOT NULL)
    )
);

CREATE INDEX IF NOT EXISTS antigravity_import_batches_actor_expiry
    ON antigravity_manager_import_batches (actor_scope, expires_at);

COMMENT ON TABLE antigravity_manager_import_batches IS
    'Bounded Antigravity Manager migration previews and idempotent results; never store source files or credentials';
