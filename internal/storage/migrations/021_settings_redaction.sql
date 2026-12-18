-- Security fix 6 (docs/security/REVIEW-2026-11.md, finding 5.1).
--
-- Settings snapshots no longer store secret-bearing values. Each is replaced
-- by a keyed fingerprint so that a diff still shows that the value changed.
-- This table holds the fingerprint key and records when the snapshots that
-- were stored before this change were cleaned. The cleaning itself is done by
-- the server on startup, because it needs the key.
CREATE TABLE IF NOT EXISTS settings_redaction (
    id           BOOLEAN     PRIMARY KEY DEFAULT true CHECK (id),
    hmac_key     BYTEA       NOT NULL,
    scrubbed_at  TIMESTAMPTZ
);

COMMENT ON TABLE settings_redaction IS
    'One row: HMAC key for redacted settings fingerprints, and when old snapshots were cleaned';
