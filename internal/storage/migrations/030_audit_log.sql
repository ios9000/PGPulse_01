-- Security fix 7 (docs/security/REVIEW-2026-11.md, findings 4.1, 4.2 and the
-- approval part of 2.2).

-- One append-only record of state-changing API requests. A request writes an
-- 'attempt' row before the handler runs and a 'result' row after it; a handler
-- can add 'detail' rows in between (for example the session a terminate call
-- is about to hit). The three are linked by request_id.
CREATE TABLE IF NOT EXISTS audit_log (
    id           BIGSERIAL   PRIMARY KEY,
    occurred_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    request_id   TEXT        NOT NULL DEFAULT '',
    phase        TEXT        NOT NULL CHECK (phase IN ('attempt', 'detail', 'result')),
    user_id      BIGINT,
    username     TEXT        NOT NULL,
    role         TEXT        NOT NULL DEFAULT '',
    source_ip    TEXT        NOT NULL DEFAULT '',
    action       TEXT        NOT NULL,
    target       TEXT        NOT NULL DEFAULT '',
    instance_id  TEXT,
    summary      JSONB       NOT NULL DEFAULT '{}',
    result       TEXT        CHECK (result IN ('ok', 'denied', 'error')),
    http_status  INT,
    error        TEXT
);

CREATE INDEX IF NOT EXISTS idx_audit_log_occurred ON audit_log (occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_audit_log_username ON audit_log (username, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_log_instance ON audit_log (instance_id, occurred_at DESC)
    WHERE instance_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_audit_log_request ON audit_log (request_id);

-- Rows are never changed or removed through the application. The trigger makes
-- that hold for any role that is not allowed to drop or disable it.
CREATE OR REPLACE FUNCTION audit_log_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only: % is not allowed', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

DROP TRIGGER IF EXISTS audit_log_no_update_delete ON audit_log;
CREATE TRIGGER audit_log_no_update_delete
    BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_append_only();

DROP TRIGGER IF EXISTS audit_log_no_truncate ON audit_log;
CREATE TRIGGER audit_log_no_truncate
    BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit_log_append_only();

COMMENT ON TABLE audit_log IS
    'Append-only audit trail of state-changing API requests; excluded from retention clean-up';

-- session_audit_log (migration 007) was never written by any code. Session
-- cancel/terminate is recorded in audit_log instead.
DROP TABLE IF EXISTS session_audit_log;

-- Who executed, confirmed, requested and approved a playbook run step, and a
-- SHA-256 of the SQL that the confirmation or approval was given for.
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS executed_by        TEXT;
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS confirmed_at       TIMESTAMPTZ;
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS confirmed_sql_hash TEXT;
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS requested_by       TEXT;
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS requested_at       TIMESTAMPTZ;
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS approved_by        TEXT;
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS approved_at        TIMESTAMPTZ;
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS approved_sql_hash  TEXT;

-- Before this migration confirmed_by held whoever executed the step, whether
-- or not anything was confirmed. Keep that name where it belongs.
UPDATE playbook_run_steps
SET executed_by = confirmed_by, confirmed_by = NULL
WHERE confirmed_by IS NOT NULL AND executed_by IS NULL;
