-- M16: metric naming standard (docs/metric-naming.md).
--
-- Renames stored metric keys to the standard and repairs rows that refer to
-- keys no collector stores. The rename table below is the same one as
-- keyRenames and prefixRenames in internal/metrickey/metrickey.go; keep the
-- two in step.
--
-- The migration runner applies this file in one transaction.

-- 1. Retired key -> current key.
CREATE TEMP TABLE metric_key_rename (
    old_key TEXT PRIMARY KEY,
    new_key TEXT NOT NULL
) ON COMMIT DROP;

INSERT INTO metric_key_rename (old_key, new_key) VALUES
    -- The value is a percentage (0 to 100), not a ratio.
    ('pg.cache.hit_ratio',               'pg.cache.hit_pct'),
    -- One spelling for time units: _seconds, _per_second, _ms.
    ('os.disk.read_bytes_per_sec',       'os.disk.read_bytes_per_second'),
    ('os.disk.write_bytes_per_sec',      'os.disk.write_bytes_per_second'),
    ('pg.db.vacuum.autovacuum_age_sec',  'pg.db.vacuum.autovacuum_age_seconds'),
    ('pg.db.vacuum.autoanalyze_age_sec', 'pg.db.vacuum.autoanalyze_age_seconds'),
    ('pg.io.read_time',                  'pg.io.read_time_ms'),
    ('pg.io.write_time',                 'pg.io.write_time_ms'),
    ('pg.io.extend_time',                'pg.io.extend_time_ms'),
    ('pg.io.fsync_time',                 'pg.io.fsync_time_ms');

-- 2. Retired prefixes that migration 012 did not cover: OS keys the SQL
--    collector once stored under pg.os., and cluster keys under pg.cluster.
--    An OS key keeps its unit rename by going through the table afterwards.
CREATE FUNCTION pg_temp.metric_key_current(k TEXT) RETURNS TEXT
LANGUAGE sql STABLE AS $$
    SELECT COALESCE(
        (SELECT r.new_key FROM metric_key_rename r WHERE r.old_key = p.key),
        p.key)
    FROM (SELECT CASE
        WHEN k LIKE 'anomaly.%'         THEN k
        WHEN k LIKE 'pg.os.diskstat.%'  THEN 'os.disk.'  || substring(k FROM 16)
        WHEN k LIKE 'pg.os.%'           THEN 'os.'       || substring(k FROM 7)
        WHEN k LIKE 'pg.cluster.%'      THEN 'cluster.'  || substring(k FROM 12)
        ELSE k END AS key) p
$$;

-- 3. Stored metric points.
--    PGPulse does not compress the metrics hypertable, but an operator may have.
--    TimescaleDB refuses an UPDATE that has to decompress more than 100000 rows
--    unless this limit is lifted; the setting lasts for this transaction only.
--    Without TimescaleDB, or on a version that has no such setting, this is a no-op.
DO $$
BEGIN
    PERFORM set_config('timescaledb.max_tuples_decompressed_per_dml_transaction', '0', true);
EXCEPTION WHEN OTHERS THEN
    NULL;
END $$;

UPDATE metrics
SET metric = pg_temp.metric_key_current(metric)
WHERE metric IN (SELECT old_key FROM metric_key_rename)
   OR metric LIKE 'pg.os.%'
   OR metric LIKE 'pg.cluster.%';

-- 4. Alert rules and alert history. A rule on an anomaly score keeps the
--    "anomaly." marker in front of the renamed key.
UPDATE alert_rules
SET metric = CASE WHEN metric LIKE 'anomaly.%'
                  THEN 'anomaly.' || pg_temp.metric_key_current(substring(metric FROM 9))
                  ELSE pg_temp.metric_key_current(metric) END
WHERE metric <> CASE WHEN metric LIKE 'anomaly.%'
                     THEN 'anomaly.' || pg_temp.metric_key_current(substring(metric FROM 9))
                     ELSE pg_temp.metric_key_current(metric) END;

UPDATE alert_history
SET metric = CASE WHEN metric LIKE 'anomaly.%'
                  THEN 'anomaly.' || pg_temp.metric_key_current(substring(metric FROM 9))
                  ELSE pg_temp.metric_key_current(metric) END
WHERE metric <> CASE WHEN metric LIKE 'anomaly.%'
                     THEN 'anomaly.' || pg_temp.metric_key_current(substring(metric FROM 9))
                     ELSE pg_temp.metric_key_current(metric) END;

-- 5. ML baselines: one row per (instance_id, metric_key). Where a baseline
--    already exists under the current key, the retired one is dropped.
DELETE FROM ml_baseline_snapshots old
WHERE pg_temp.metric_key_current(old.metric_key) <> old.metric_key
  AND EXISTS (
      SELECT 1 FROM ml_baseline_snapshots cur
      WHERE cur.instance_id = old.instance_id
        AND cur.metric_key = pg_temp.metric_key_current(old.metric_key));

UPDATE ml_baseline_snapshots
SET metric_key = pg_temp.metric_key_current(metric_key)
WHERE pg_temp.metric_key_current(metric_key) <> metric_key;

-- 6. Remediation recommendations and RCA incidents.
UPDATE remediation_recommendations
SET metric_key = pg_temp.metric_key_current(metric_key)
WHERE pg_temp.metric_key_current(metric_key) <> metric_key;

UPDATE rca_incidents
SET trigger_metric = pg_temp.metric_key_current(trigger_metric)
WHERE pg_temp.metric_key_current(trigger_metric) <> trigger_metric;

-- 7. Playbook trigger bindings. The built-in playbooks were seeded with metric
--    keys no collector stores, so no alert ever resolved to them. Seeding does
--    not update an existing playbook, so the bindings are repaired here.
CREATE TEMP TABLE playbook_metric_fix (
    old_key  TEXT PRIMARY KEY,
    new_keys JSONB NOT NULL
) ON COMMIT DROP;

INSERT INTO playbook_metric_fix (old_key, new_keys) VALUES
    ('pg.checkpoint.requested_count',    '["pg.checkpoint.requested_per_second"]'),
    ('pg.connections.used_pct',          '["pg.connections.utilization_pct"]'),
    ('pg.server.db_size_bytes',          '["pg.database.size_bytes"]'),
    ('pg.activity.longest_tx_sec',       '["pg.long_transactions.oldest_seconds"]'),
    ('pg.statements.total_exec_time_ms', '["pg.statements.top.total_time_ms"]'),
    ('pg.replication.lag_bytes',         '["pg.replication.lag.total_bytes", "pg.replication.lag.replay_bytes"]'),
    ('pg.vacuum.dead_tuple_ratio',       '["pg.db.vacuum.dead_pct"]'),
    ('pg.server.oldest_xid_age',         '["pg.server.wraparound_pct"]'),
    -- No collector stores an archiver failure count; the binding is removed.
    ('pg.server.archive_fail_count',     '[]');

UPDATE playbooks p
SET trigger_bindings = jsonb_set(
        p.trigger_bindings, '{metrics}',
        COALESCE((
            SELECT jsonb_agg(DISTINCT to_jsonb(pg_temp.metric_key_current(k.key)))
            FROM jsonb_array_elements_text(p.trigger_bindings -> 'metrics') AS e(elem)
            LEFT JOIN playbook_metric_fix f ON f.old_key = e.elem
            CROSS JOIN LATERAL jsonb_array_elements_text(
                COALESCE(f.new_keys, jsonb_build_array(e.elem))) AS k(key)
        ), '[]'::jsonb))
WHERE jsonb_typeof(p.trigger_bindings -> 'metrics') = 'array'
  AND EXISTS (
      SELECT 1 FROM jsonb_array_elements_text(p.trigger_bindings -> 'metrics') AS e(elem)
      WHERE e.elem IN (SELECT old_key FROM playbook_metric_fix)
         OR pg_temp.metric_key_current(e.elem) <> e.elem);

-- 8. Built-in alert rules whose threshold was on the wrong scale and so could
--    never fire. Only a threshold still at the shipped value is changed; one
--    an operator edited is left alone.
--    pg.cache.hit_pct and pg.transactions.commit_ratio_pct are percentages
--    (0 to 100); pg.db.bloat.table_ratio is actual size over expected size,
--    where 2 means half of the table is wasted space and 5 means 80%.
UPDATE alert_rules SET threshold = 90
WHERE id = 'cache_hit_warning' AND source = 'builtin' AND threshold = 0.90;

UPDATE alert_rules SET threshold = 95
WHERE id = 'commit_ratio_warning' AND source = 'builtin' AND threshold = 0.95;

UPDATE alert_rules SET threshold = 2
WHERE id = 'table_bloat_warning' AND source = 'builtin' AND threshold = 50;

UPDATE alert_rules SET threshold = 5
WHERE id = 'table_bloat_critical' AND source = 'builtin' AND threshold = 80;
