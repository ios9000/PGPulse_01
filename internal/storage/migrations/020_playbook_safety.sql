-- Security fix 3 (docs/security/REVIEW-2026-11.md, findings 3.1 and 3.4).

-- A step whose tier is not one of the four known values used to skip every
-- execution gate. Move any such step to the most restrictive executable tier
-- before the constraint is added, so the migration cannot fail on old data.
UPDATE playbook_steps
SET safety_tier = 'dangerous'
WHERE safety_tier NOT IN ('diagnostic', 'remediate', 'dangerous', 'external');

ALTER TABLE playbook_steps DROP CONSTRAINT IF EXISTS playbook_steps_safety_tier_check;
ALTER TABLE playbook_steps ADD CONSTRAINT playbook_steps_safety_tier_check
    CHECK (safety_tier IN ('diagnostic', 'remediate', 'dangerous', 'external'));

-- The step definition as it was when the run started. Execution reads this
-- copy, so editing a playbook cannot change what a run in progress executes.
ALTER TABLE playbook_run_steps ADD COLUMN IF NOT EXISTS step_snapshot JSONB;

COMMENT ON COLUMN playbook_run_steps.step_snapshot IS
    'Step definition pinned when the run started; NULL for runs created before migration 020';
