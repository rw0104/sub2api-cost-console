-- The import batch is an expiring operation receipt, not an identity authority.
-- This table is deliberately separate from user-editable accounts.extra.
CREATE TABLE IF NOT EXISTS antigravity_manager_account_lifecycle (
    account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    source_batch_id UUID,
    source_email VARCHAR(254) NOT NULL DEFAULT '',
    state VARCHAR(48) NOT NULL DEFAULT 'pending_verification',
    auth_epoch BIGINT NOT NULL DEFAULT 1,
    token_generation BIGINT NOT NULL DEFAULT 0,
    control_revision BIGINT NOT NULL DEFAULT 0,
    credentials_fingerprint TEXT NOT NULL,
    proxy_fingerprint TEXT NOT NULL,
    operation_id UUID,
    operation_actor TEXT,
    lease_until TIMESTAMPTZ,
    verification_id UUID,
    verified_by TEXT,
    verified_at TIMESTAMPTZ,
    verified_auth_epoch BIGINT,
    verified_control_revision BIGINT,
    subject TEXT,
    verified_email TEXT,
    project_id TEXT,
    quota_json JSONB,
    quota_observed_at TIMESTAMPTZ,
    reason VARCHAR(96) NOT NULL DEFAULT '',
    activated_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT antigravity_manager_lifecycle_revisions CHECK (
        auth_epoch > 0 AND token_generation >= 0 AND control_revision >= 0
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS antigravity_manager_verified_subject_unique
    ON antigravity_manager_account_lifecycle (subject)
    WHERE subject IS NOT NULL AND subject <> ''
      AND state IN ('verified_ready', 'active_verified');

CREATE OR REPLACE FUNCTION antigravity_manager_credentials_fingerprint(value JSONB)
RETURNS TEXT LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT encode(sha256(convert_to(COALESCE(value, '{}'::jsonb)::text, 'UTF8')), 'hex');
$$;

CREATE OR REPLACE FUNCTION antigravity_manager_proxy_fingerprint(proxy BIGINT)
RETURNS TEXT LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN proxy IS NULL THEN 'direct' ELSE COALESCE((
        SELECT encode(sha256(convert_to(jsonb_build_object(
            'id', p.id, 'protocol', p.protocol, 'host', p.host, 'port', p.port,
            'username', COALESCE(p.username, ''), 'password', COALESCE(p.password, ''),
            'status', p.status, 'expires_at', EXTRACT(EPOCH FROM p.expires_at),
            'deleted_at', EXTRACT(EPOCH FROM p.deleted_at),
            'fallback_mode', p.fallback_mode, 'backup_proxy_id', p.backup_proxy_id
        )::text, 'UTF8')), 'hex')
        FROM proxies p WHERE p.id = proxy
    ), 'missing') END;
$$;

-- Backfill only accounts proven by a retained, committed import receipt.
-- A mutable extra field alone is never sufficient proof of managed origin.
WITH proven AS (
    SELECT DISTINCT ON (a.id)
        a.id AS account_id, b.id AS batch_id,
        LEFT(COALESCE(item->>'email', ''), 254) AS source_email,
        a.credentials, a.proxy_id
    FROM antigravity_manager_import_batches b
    CROSS JOIN LATERAL jsonb_array_elements(
        CASE WHEN jsonb_typeof(b.result_json->'rows') = 'array'
             THEN b.result_json->'rows' ELSE '[]'::jsonb END
    ) item
    JOIN accounts a ON a.id::text = item->>'account_id'
    WHERE item->>'status' = 'created'
      AND b.confirmation_sha256 IS NOT NULL
      AND a.platform = 'antigravity' AND a.type = 'oauth' AND a.deleted_at IS NULL
    ORDER BY a.id, b.created_at, b.id
)
INSERT INTO antigravity_manager_account_lifecycle
    (account_id, source_batch_id, source_email, credentials_fingerprint, proxy_fingerprint)
SELECT account_id, batch_id, source_email,
       antigravity_manager_credentials_fingerprint(credentials),
       antigravity_manager_proxy_fingerprint(proxy_id)
FROM proven
ON CONFLICT (account_id) DO NOTHING;

CREATE OR REPLACE FUNCTION enforce_antigravity_manager_lifecycle()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    lifecycle antigravity_manager_account_lifecycle%ROWTYPE;
    next_credentials TEXT;
    next_proxy TEXT;
    keep_refresh_lease BOOLEAN;
BEGIN
    SELECT * INTO lifecycle FROM antigravity_manager_account_lifecycle
    WHERE account_id = OLD.id FOR UPDATE;
    IF NOT FOUND THEN RETURN NEW; END IF;

    IF NEW.platform IS DISTINCT FROM 'antigravity' OR NEW.type IS DISTINCT FROM 'oauth' THEN
        RAISE EXCEPTION 'Managed Antigravity account platform is immutable'
            USING ERRCODE = '23514', CONSTRAINT = 'antigravity_manager_platform_locked';
    END IF;

    next_credentials := antigravity_manager_credentials_fingerprint(NEW.credentials);
    next_proxy := antigravity_manager_proxy_fingerprint(NEW.proxy_id);
    IF next_credentials IS DISTINCT FROM lifecycle.credentials_fingerprint
       OR next_proxy IS DISTINCT FROM lifecycle.proxy_fingerprint THEN
        -- A trusted writer registers the exact replacement fingerprint first
        -- in the same transaction. Every other credential/proxy write revokes
        -- the old proof, including direct SQL and bulk account updates.
        UPDATE antigravity_manager_account_lifecycle SET
            state = 'pending_verification', auth_epoch = auth_epoch + 1,
            credentials_fingerprint = next_credentials, proxy_fingerprint = next_proxy,
            operation_id = NULL, operation_actor = NULL, lease_until = NULL,
            verification_id = NULL, verified_by = NULL, verified_at = NULL,
            verified_auth_epoch = NULL, verified_control_revision = NULL,
            quota_json = NULL, quota_observed_at = NULL, activated_at = NULL,
            reason = 'credentials_or_proxy_changed', updated_at = NOW()
        WHERE account_id = OLD.id;
        NEW.status := 'inactive';
        NEW.schedulable := FALSE;
        RETURN NEW;
    END IF;

    IF (NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL)
       OR (lifecycle.state = 'active_verified' AND (
           (OLD.status = 'active' AND NEW.status IS DISTINCT FROM 'active')
           OR (OLD.schedulable AND NOT NEW.schedulable)
       )) THEN
        -- A manual stop revokes activation. A refresh that has already reached
        -- Google may still have consumed its old token: preserve only its
        -- unexpired, server-issued lease so the replacement can be saved while
        -- this account remains inactive. Strict verification leases are revoked.
        keep_refresh_lease := NEW.deleted_at IS NULL
            AND lifecycle.operation_actor = 'system:token_refresh'
            AND lifecycle.lease_until > NOW();
        UPDATE antigravity_manager_account_lifecycle SET
            state = 'pending_verification', control_revision = control_revision + 1,
            operation_id = CASE WHEN keep_refresh_lease THEN operation_id ELSE NULL END,
            operation_actor = CASE WHEN keep_refresh_lease THEN operation_actor ELSE NULL END,
            lease_until = CASE WHEN keep_refresh_lease THEN lease_until ELSE NULL END,
            verification_id = NULL, verified_by = NULL, verified_at = NULL,
            verified_auth_epoch = NULL, verified_control_revision = NULL,
            quota_json = NULL, quota_observed_at = NULL, activated_at = NULL,
            reason = 'account_stopped', updated_at = NOW()
        WHERE account_id = OLD.id;
        NEW.status := CASE WHEN NEW.status = 'active' THEN 'inactive' ELSE NEW.status END;
        NEW.schedulable := FALSE;
        RETURN NEW;
    END IF;

    IF (NEW.status = 'active' OR NEW.schedulable)
       AND NOT COALESCE((
           lifecycle.state = 'active_verified'
           AND lifecycle.verification_id IS NOT NULL
           AND lifecycle.verified_at IS NOT NULL
           AND COALESCE(lifecycle.subject, '') <> ''
           AND COALESCE(lifecycle.project_id, '') <> ''
           AND lifecycle.verified_auth_epoch = lifecycle.auth_epoch
           AND lifecycle.verified_control_revision = lifecycle.control_revision
       ), FALSE) THEN
        RAISE EXCEPTION 'Managed Antigravity account requires verification'
            USING ERRCODE = '23514', CONSTRAINT = 'antigravity_manager_verification_required';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS accounts_antigravity_manager_lifecycle ON accounts;
CREATE TRIGGER accounts_antigravity_manager_lifecycle
BEFORE UPDATE ON accounts FOR EACH ROW
EXECUTE FUNCTION enforce_antigravity_manager_lifecycle();

CREATE OR REPLACE FUNCTION invalidate_antigravity_manager_proxy_accounts()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    account_id BIGINT;
BEGIN
    IF ROW(NEW.protocol, NEW.host, NEW.port, NEW.username, NEW.password, NEW.status,
           NEW.expires_at, NEW.deleted_at, NEW.fallback_mode, NEW.backup_proxy_id)
       IS NOT DISTINCT FROM
       ROW(OLD.protocol, OLD.host, OLD.port, OLD.username, OLD.password, OLD.status,
           OLD.expires_at, OLD.deleted_at, OLD.fallback_mode, OLD.backup_proxy_id) THEN
        RETURN NULL;
    END IF;
    -- Proxy updates already hold the proxy row lock. The stable ordering is
    -- proxy -> accounts (ascending ID) -> lifecycle (account trigger above).
    FOR account_id IN
        SELECT a.id FROM accounts a
        JOIN antigravity_manager_account_lifecycle l ON l.account_id = a.id
        WHERE a.proxy_id = NEW.id AND a.deleted_at IS NULL
        ORDER BY a.id FOR UPDATE OF a
    LOOP
        UPDATE accounts SET status = 'inactive', schedulable = FALSE, updated_at = NOW()
        WHERE id = account_id;
        INSERT INTO scheduler_outbox(event_type, account_id)
        VALUES ('account_changed', account_id);
    END LOOP;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS proxies_antigravity_manager_lifecycle ON proxies;
CREATE TRIGGER proxies_antigravity_manager_lifecycle
AFTER UPDATE ON proxies FOR EACH ROW
EXECUTE FUNCTION invalidate_antigravity_manager_proxy_accounts();

WITH stopped AS (
    UPDATE accounts a SET status = 'inactive', schedulable = FALSE, updated_at = NOW()
    FROM antigravity_manager_account_lifecycle l
    WHERE l.account_id = a.id AND l.state = 'pending_verification'
      AND (a.status = 'active' OR a.schedulable)
    RETURNING a.id
)
INSERT INTO scheduler_outbox(event_type, account_id)
SELECT 'account_changed', id FROM stopped;

COMMENT ON TABLE antigravity_manager_account_lifecycle IS
    'Server-owned native import identity/activation authority; no tokens or raw credential documents';
