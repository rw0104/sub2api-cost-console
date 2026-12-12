-- Exceptions for native Antigravity metering. Token counts and money remain
-- in the original usage ledger. No request bodies or provider responses here.
CREATE TABLE IF NOT EXISTS antigravity_usage_evidence (
    request_id TEXT NOT NULL CHECK (request_id <> ''),
    api_key_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    user_id BIGINT NOT NULL,
    usage_state TEXT NOT NULL CHECK (usage_state IN ('pending', 'partial')),
    requested_model TEXT NOT NULL,
    upstream_model TEXT NOT NULL,
    stream BOOLEAN NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (request_id, api_key_id, account_id)
);

CREATE INDEX IF NOT EXISTS antigravity_usage_pending_by_time
    ON antigravity_usage_evidence (observed_at)
    WHERE usage_state='pending';

-- The regular ledger may be written asynchronously, including on another
-- worker. Its logical request key wins over an older pending observation.
CREATE OR REPLACE VIEW antigravity_usage_pending AS
SELECT e.request_id, e.api_key_id, e.account_id, e.user_id, e.requested_model,
       e.upstream_model, e.stream, e.observed_at
FROM antigravity_usage_evidence e
WHERE e.usage_state='pending' AND NOT EXISTS (
    SELECT 1 FROM usage_logs u
    WHERE u.request_id=e.request_id AND u.api_key_id=e.api_key_id
);
