-- Security fix 9 (docs/security/REVIEW-2026-11.md, finding 1.4).
--
-- Tokens become revocable. Every token carries the user's token_version; a
-- token whose version differs from this column is rejected. The version is
-- increased on a password change, a role change, deactivation, and when a
-- refresh token is used a second time.
--
-- Tokens issued before this migration carry no version (read as 0), so the
-- default of 1 ends all of them: every user signs in again after the upgrade.
ALTER TABLE users ADD COLUMN IF NOT EXISTS token_version BIGINT NOT NULL DEFAULT 1;

COMMENT ON COLUMN users.token_version IS
    'Embedded in issued tokens; increasing it revokes every token of the user';

-- One row per issued refresh token, so that each can be used exactly once
-- (rotation) and a second use can be detected. Rows are removed when they
-- expire, when the user signs out, and when the user''s tokens are revoked.
CREATE TABLE IF NOT EXISTS auth_refresh_tokens (
    token_id    TEXT        PRIMARY KEY,
    user_id     BIGINT      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    issued_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_auth_refresh_tokens_user ON auth_refresh_tokens (user_id);
CREATE INDEX IF NOT EXISTS idx_auth_refresh_tokens_expires ON auth_refresh_tokens (expires_at);

COMMENT ON TABLE auth_refresh_tokens IS
    'Issued refresh token ids (no token material); consumed_at marks a token already exchanged';
