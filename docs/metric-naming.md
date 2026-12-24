# PGPulse — Metric Naming Standard

**Status:** in force since M16 (2026-12-24). This closes the naming question parked in MW_01.

Every metric key PGPulse stores follows the rules below. The list of keys is in
`internal/metrickey/catalog.go`; `docs/collectors.md` says which collector stores which group, and
Section 3 of `docs/CODEBASE_DIGEST.md` lists each key with its labels.

## The rules

1. **The first segment is the tier.**

   | Tier | Meaning | Stored by |
   |---|---|---|
   | `pg.` | One PostgreSQL instance. `pg.db.` is the per-database part, always labelled `database`. | Instance, replication, progress, statements, lock and per-database collectors |
   | `os.` | The host the instance runs on. The same keys whether they come from `pgpulse-agent` or from the SQL fallback. | `OSCollector`, `OSSQLCollector` |
   | `cluster.` | The HA layer around the instance: Patroni and etcd. | `ClusterCollector` |

   There is no `pgpulse.` prefix, no `pg.os.` and no `pg.cluster.`.

2. **Segments are lowercase `snake_case`, separated by dots:** `<tier>.<area>[.<sub-area>].<name>`.
   The area is the subject the DBA would name (`connections`, `replication`, `checkpoint`), not the
   catalog view it was read from.

3. **The last segment ends in its unit when the value has one.** One spelling per unit:

   | Suffix | Meaning |
   |---|---|
   | `_pct` | Percentage, 0 to 100 |
   | `_ratio` | A plain quotient that is not a percentage, for example actual size over expected size |
   | `_bytes`, `_kb` | Size |
   | `_ms`, `_seconds` | Duration or age |
   | `_per_second` | Rate |
   | `_unix` | Point in time, seconds since the epoch |

   Not used: `_sec`, `_per_sec`, `_percent`, and a bare `_time` with no unit. A count has no suffix
   or ends in `_count`.

4. **What varies goes in a label, not in the key.** A replica, a table, a device or a wait event is a
   label (`app_name`, `table`, `device`, `wait_event`), so the set of keys is fixed.

5. **Keys that are not stored.** The ML detector passes `anomaly.<stored key>` to the alert
   evaluator, and RCA uses two signals of its own (`pg.statements.regression`,
   `pg.statements.new_query`). They follow the same rules and are never written to the metric store.

## Keys renamed in M16

| Retired key | Current key | Why |
|---|---|---|
| `pg.cache.hit_ratio` | `pg.cache.hit_pct` | The value is 0 to 100. The name said ratio, and the built-in alert compared it with 0.90, so it never fired |
| `os.disk.read_bytes_per_sec` | `os.disk.read_bytes_per_second` | One spelling for rates |
| `os.disk.write_bytes_per_sec` | `os.disk.write_bytes_per_second` | One spelling for rates |
| `pg.db.vacuum.autovacuum_age_sec` | `pg.db.vacuum.autovacuum_age_seconds` | One spelling for seconds |
| `pg.db.vacuum.autoanalyze_age_sec` | `pg.db.vacuum.autoanalyze_age_seconds` | One spelling for seconds |
| `pg.io.read_time` | `pg.io.read_time_ms` | The unit was missing |
| `pg.io.write_time` | `pg.io.write_time_ms` | The unit was missing |
| `pg.io.extend_time` | `pg.io.extend_time_ms` | The unit was missing |
| `pg.io.fsync_time` | `pg.io.fsync_time_ms` | The unit was missing |

Retired prefixes, from this and earlier iterations:

| Retired prefix | Current prefix |
|---|---|
| `pgpulse.` | `pg.` |
| `pgpulse.os.`, `pg.os.` | `os.` |
| `os.diskstat.`, `pg.os.diskstat.` | `os.disk.` |
| `pg.cluster.` | `cluster.` |
| `progress.` | `pg.progress.` |

One key is new: `pg.server.version_num` (`server_version_num`, for example 170002). The fleet and
server pages read the PostgreSQL version from it; before, they asked for a key nobody stored.

## Upgrading

- **Stored data.** Migration `022_metric_naming_units.sql` renames the keys in `metrics`,
  `alert_rules`, `alert_history`, `ml_baseline_snapshots`, `remediation_recommendations`,
  `rca_incidents` and in the trigger bindings of `playbooks`. It runs once, on the first start
  after the upgrade, in one transaction. On a large `metrics` table the nine renamed keys are
  rewritten row by row, so that start takes longer than usual (about 35,000 rows a second in a test
  container). It works on plain PostgreSQL and on a TimescaleDB hypertable, including one whose
  chunks an operator compressed; rewritten rows of compressed chunks stay uncompressed until the
  next compression run.
- **API clients.** A retired key in a request still works: `GET /instances/{id}/metrics`,
  `/metrics/history`, `/metrics/{metric}/forecast`, the alert rule endpoints, the RCA analyze
  request and the playbook resolver translate it to the current key. `/metrics/history` answers
  under the name that was asked for. `/metrics/current` and `/metrics` list keys by their current
  names only.
- **Configuration.** `ml.metrics[].key` is translated on load, including keys written without a
  tier (`cache.hit_ratio` is read as `pg.cache.hit_pct`).
- **Alert thresholds.** A custom rule on `pg.cache.hit_ratio` now points at `pg.cache.hit_pct`; the
  value was always 0 to 100, so its threshold keeps its meaning. Four built-in rules had a threshold
  on the wrong scale and could not fire. They are corrected where the threshold was still the
  shipped one: cache hit below 90 (was 0.90), commit ratio below 95 (was 0.95), table bloat above
  2 and above 5 (was 50 and 80; the metric is actual size over expected size, so 2 is half of the
  table wasted and 5 is 80%).

## Adding or changing a key

1. Name it by the rules above.
2. Add it to `internal/metrickey/catalog.go`.
3. When renaming, add the pair to `keyRenames` in `internal/metrickey/metrickey.go` and write a
   migration for the stored data.
4. Update `docs/collectors.md`.

The tests in `internal/metrickey` fail when a collector stores a key that is not in the catalog,
when a catalog key breaks a rule, and when the API, alert rules, remediation, RCA, playbooks, ML,
forecast or the frontend refer to a key that no collector stores.
