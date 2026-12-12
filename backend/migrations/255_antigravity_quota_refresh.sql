-- Durable coordination for quota reads shared by the monitor, administrator
-- refreshes and the periodic worker. No OAuth credentials or upstream bodies.
CREATE TABLE IF NOT EXISTS antigravity_quota_refresh (
    account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    lease_id UUID,
    lease_until TIMESTAMPTZ,
    next_refresh_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    failures INTEGER NOT NULL DEFAULT 0,
    last_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_success_at TIMESTAMPTZ,
    usage_json JSONB,
    CONSTRAINT antigravity_quota_refresh_lease_pair CHECK ((lease_id IS NULL) = (lease_until IS NULL))
);

CREATE INDEX IF NOT EXISTS accounts_antigravity_protection_active_idx
    ON accounts(id)
    WHERE deleted_at IS NULL AND platform = 'antigravity' AND type = 'oauth'
      AND status = 'active' AND schedulable
      AND extra->'antigravity_quota_protection'->>'mode' IN ('observe','enforce');

-- Account edits (including bulk/credential-only paths) must not transfer a
-- cached observation to a different account, project or policy generation.
CREATE OR REPLACE FUNCTION invalidate_antigravity_quota_refresh()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    source_changed BOOLEAN;
BEGIN
    source_changed := OLD.platform IS DISTINCT FROM NEW.platform
        OR OLD.type IS DISTINCT FROM NEW.type
        OR OLD.proxy_id IS DISTINCT FROM NEW.proxy_id
        OR OLD.credentials IS DISTINCT FROM NEW.credentials;
    -- An already accepted, token-only rotation still represents the same
    -- account. A manual replacement has already revoked the activation proof
    -- in accounts_antigravity_manager_lifecycle (the preceding row trigger).
    IF source_changed AND OLD.platform = NEW.platform AND OLD.type = NEW.type
        AND OLD.proxy_id IS NOT DISTINCT FROM NEW.proxy_id
        AND OLD.credentials - ARRAY['access_token','refresh_token','expires_at','expires_in','_token_version']
            = NEW.credentials - ARRAY['access_token','refresh_token','expires_at','expires_in','_token_version']
        AND EXISTS (
            SELECT 1 FROM antigravity_manager_account_lifecycle l
            WHERE l.account_id = OLD.id AND l.state = 'active_verified'
              AND l.credentials_fingerprint = antigravity_manager_credentials_fingerprint(NEW.credentials)
        ) THEN
        source_changed := FALSE;
    END IF;
    IF source_changed OR OLD.extra->'antigravity_quota_protection' IS DISTINCT FROM NEW.extra->'antigravity_quota_protection'
    THEN
        DELETE FROM antigravity_quota_refresh WHERE account_id = OLD.id;
    END IF;
    IF source_changed OR COALESCE(NEW.extra->'antigravity_quota_protection'->>'mode','off') NOT IN ('observe','enforce') THEN
        NEW.extra := NEW.extra - 'antigravity_quota_snapshot';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS accounts_antigravity_quota_refresh ON accounts;
CREATE TRIGGER accounts_antigravity_quota_refresh
BEFORE UPDATE OF credentials, proxy_id, extra, platform, type ON accounts
FOR EACH ROW WHEN (OLD.platform = 'antigravity'
    AND (OLD.extra ? 'antigravity_quota_protection' OR OLD.extra ? 'antigravity_quota_snapshot'))
EXECUTE FUNCTION invalidate_antigravity_quota_refresh();

-- Editing the address/credentials of the same proxy keeps its numeric ID.
-- Clear both the display cache and scheduler projection for that case too.
CREATE OR REPLACE FUNCTION invalidate_antigravity_quota_proxy()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    affected_id BIGINT;
BEGIN
    FOR affected_id IN
        SELECT a.id FROM accounts a
        WHERE a.proxy_id = NEW.id AND a.deleted_at IS NULL
          AND a.platform = 'antigravity' AND a.type = 'oauth'
          AND (a.extra ? 'antigravity_quota_protection' OR a.extra ? 'antigravity_quota_snapshot')
        ORDER BY a.id FOR UPDATE
    LOOP
        DELETE FROM antigravity_quota_refresh WHERE account_id = affected_id;
        UPDATE accounts SET extra = extra - 'antigravity_quota_snapshot'
            WHERE id = affected_id AND extra ? 'antigravity_quota_snapshot';
        IF FOUND THEN
            INSERT INTO scheduler_outbox(event_type,account_id) VALUES ('account_changed',affected_id);
        END IF;
    END LOOP;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS proxies_antigravity_quota_refresh ON proxies;
CREATE TRIGGER proxies_antigravity_quota_refresh
AFTER UPDATE ON proxies FOR EACH ROW
WHEN ((OLD.protocol,OLD.host,OLD.port,OLD.username,OLD.password,OLD.status,OLD.expires_at,OLD.deleted_at,OLD.fallback_mode,OLD.backup_proxy_id)
    IS DISTINCT FROM (NEW.protocol,NEW.host,NEW.port,NEW.username,NEW.password,NEW.status,NEW.expires_at,NEW.deleted_at,NEW.fallback_mode,NEW.backup_proxy_id))
EXECUTE FUNCTION invalidate_antigravity_quota_proxy();
