# M17_00 — Starting plan for M17 (Cluster model + cross-tier RCA)

**Status:** Approved by the owner on 2026-12-25: the five decisions in section 4.3 are locked as written, and tracks A and B start in parallel
**Date:** 2026-12-25
**Predecessor:** M16 — Cut the anchor (completed 2026-12-25)
**Scope source:** `docs/roadmap.md` (M17 table and exit criteria), `docs/security/REVIEW-2026-11.md` (fix list, items 7–13)

---

## 1. Summary

M17 has three kinds of work that can start at different times:

| Track | What | Can start | Needs a decision first |
|---|---|---|---|
| A. Hardening | The three unused retention settings and security fixes 7–13 | Now | No (fix 9 and fix 7 each carry one small choice, listed in section 3) |
| B. Specs | Write the missing cluster-entity spec, bring the three drafts up to date with M16, add two short specs | Now | Five decisions, made on 2026-12-25 (section 4.3) |
| C. Build | Cluster entity, collectors, ingest, attribution, tier chains, evidence export, demo scenario | After track B is approved | — |

Decided 2026-12-25: track A and track B start in parallel. Track A is independent of every design question, and three of its fixes (8, 12 and 7) are things the tier-adapter endpoint must build on, so finishing them first removes rework from track C.

## 2. Carried over from M16

| Item | Why it matters for M17 |
|---|---|
| Demo provisioning fix not yet run on a fresh VM | The M17 exit criterion is reproduced on the demo kit |
| Agent OS metrics path has unit tests only | The OS tier is the last link of a cross-tier chain |
| ~~`docs/CODEBASE_DIGEST.md` out of date~~ | Done 2026-12-25: brought up to master `ff0c7ad` |
| ~~No save point since `SAVEPOINT_MH_01_20260929.md`~~ | Done 2026-12-25: `docs/save-points/SAVEPOINT_M16_20261225.md` |
| The metrics API returns one value per key and drops labels (noted in the metric naming work) | PgBouncer and HAProxy metrics are per pool and per backend; they cannot be shown or reasoned about until labelled series are returned separately |
| `/confirm` and `/approve` on playbook runs do nothing; remediate and dangerous steps always roll back | Fix 7 asks for real approval records; the two belong in one change |

Both were done on 2026-12-25 together with this plan (see the two rows marked done below).

## 3. Track A — Hardening

One pull request per item, as was done for fixes 1–6. Order is by dependency and by how much later work leans on each.

| Order | Item | Scope | Notes |
|---|---|---|---|
| A1 | Retention for `settings_snapshot.retention_days`, `rca.retention_days`, `playbooks.run_retention_days` | A cleanup worker for each, at startup and then on an interval, following the `storage.retention_days` worker from M16 (a negative value keeps everything) | `PGIncidentStore.Cleanup` and the playbook store's `CleanOldRuns` already exist and have no caller; settings snapshots need a delete query. As with metric retention, the first start after the upgrade deletes rows older than the default (90 days for RCA incidents and playbook runs), so the changelog must say so |
| A2 | Fix 11 — dependencies | Upgrade the Go toolchain, pgx and x/text; fix the frontend router packages; add `govulncheck` and `npm audit` to CI | First, so every later pull request is scanned |
| A3 | Fix 12 — transport | Request body-size limits, explicit server timeouts, optional TLS | The ingest endpoint accepts batches; it needs the size limit to exist |
| A4 | Fix 8 — rate limiter | Key on the real peer address (forwarded headers only from configured trusted proxies), add a per-username limit, bound the map | Tier-adapter per-token limits (spec section 5.5) should reuse this limiter |
| A5 | Fix 13 — API read connections | A capped pool per monitored instance for API reads; a statement timeout that takes effect (today `SET LOCAL` runs outside a transaction) | Must stay within the rule of at most 3 connections per monitored instance |
| A6 | Fix 10 — DSN validation | Keyword allow-list, no Unix sockets, generic error messages, in test, create, update and bulk import | |
| A7 | Fix 9 — tokens | Token version on the user, refresh rotation, the `type` check on refresh, a separate refresh secret | Breaking: every user signs in again after the upgrade. Choice: a second configured secret, or one derived from `jwt_secret` so existing configs keep working (proposed: derived unless a second one is set) |
| A8 | Fix 7 — audit | One audit table written by every state-changing handler; real approval records for dangerous playbook steps; `session_audit_log` (migration 007) folded in or dropped | Largest item, migration 023 or later. Closes half of the M17 exit criteria ("every state-changing API call leaves an audit record"). Choice: migrate `session_audit_log` rows into the new table and drop it (proposed), or keep both. The tier-adapter spec's `ingest_adapters_audit` table should become rows in this table |

Each fix ships with the tests `.claude/rules/security.md` requires (401, 403, 200, expired token) where it touches a route.

Fixes 14–19 of the review ("Hardening") are not in M17 scope.

## 4. Track B — Specs

### 4.1 What is missing

| Spec | State | Work |
|---|---|---|
| Cluster entity | Does not exist. `tier-adapter.md` and `patroni-adapter.md` both name it as a prerequisite | Write `docs/specs/cluster-entity.md`: the `clusters` table and `instances.cluster_id`, how a cluster is declared in config and discovered from Patroni, the member map (Patroni member name to instance), who owns the timeline, how today's per-instance `patroni_url` and `etcd_endpoints` move to the cluster, and how the fleet and server pages group by cluster |
| PgBouncer and HAProxy collectors | Not specified | One short spec: connection method (PgBouncer admin console `SHOW` commands, HAProxy stats socket or HTTP endpoint), metric keys under the M16 naming standard, labels, credentials, version differences |
| Evidence export | Named in the roadmap and as fields in `app-attribution.md` section 6.2; no format | One short spec: bundle layout, what is included, redaction (the settings redaction from fix 6 applies), who may export |

### 4.2 What M16 changed under the three drafts

The drafts are dated 2026-11-04. They need these corrections before anyone builds from them:

- Migration numbers. The drafts use 020, 021 and 022; those are taken. The next free number is 023.
- Metric naming. `docs/metric-naming.md` defines the tiers `pg.`, `os.` and `cluster.`. The drafts add `ext.` and `pg.app.*` keys; they must be added to the standard and to the `internal/metrickey` catalog, whose tests fail on a key that is not catalogued.
- Tier vocabulary. `tier-adapter.md` open question 7 predates `docs/collectors.md`; the two lists need to be made one.
- Test matrix. The drafts say PG 14–17; the conformance set now includes PG 18.
- Audit and rate limiting. The drafts describe their own audit table and limiter; both should point at fix 7 and fix 8.
- Auth facts. "Current state" sections describe auth before fixes 1–6.

### 4.3 Decisions (locked 2026-12-25)

These were the open questions in the drafts that blocked implementation. The owner accepted all five as proposed on 2026-12-25; the specs are to be written to them. The remaining open questions follow the proposal already written in each draft.

| # | Question | Decision |
|---|---|---|
| 1 | Adapter tokens add a non-human principal outside the four roles (`tier-adapter.md` Q1) | Accept: scoped, hashed, revocable tokens that can only call ingest routes, managed by `instance_management` |
| 2 | Cluster-scoped samples: a `cluster:<id>` pseudo-instance in `metrics.instance_id`, or a `cluster_id` column (`tier-adapter.md` Q2) | The column. The pseudo-instance leaks into every query that lists instances |
| 3 | OTLP spans: accept the protobuf dependency or JSON only (`tier-adapter.md` Q4, `app-attribution.md` Q3) | JSON only in M17; spans are the last attribution source and the least needed for the exit criterion |
| 4 | Fix the built-in Patroni collector first (`patroni-adapter.md` Q1: the `streaming` state mapping, `lag: "unknown"`, the `/history` index bug) | Yes, as its own fix before reconciliation is built |
| 5 | Store query text by default, or the fingerprint only (`app-attribution.md` Q1) | Fingerprint only by default; review finding 2.5 already flags raw query text being visible to every role |

## 5. Track C — Build order

Starts when the specs are approved. Each line is one iteration with its own requirements and design documents.

| Order | Iteration | Depends on |
|---|---|---|
| C1 | Cluster entity: migration, config, discovery, member map, API, pages grouped by cluster | Cluster-entity spec |
| C2 | Labelled series in the metrics API and frontend | — (can run alongside C1) |
| C3 | Built-in Patroni collector fixes; PgBouncer and HAProxy collectors | C1, C2 |
| C4 | Tier-adapter ingest: adapter tokens, envelope, `ext_events`, idempotency, file drop, cluster timeline | C1, fixes 7, 8 and 12 |
| C5 | Patroni adapter contract: kind catalogue, reconciliation with the built-in collector, conformance checklist | C3, C4 |
| C6 | Attribution, stage 1: per-application session metrics and SQL comment parsing. Stage 2 (spans) only if decision 3 allows | C4 for stage 2 only |
| C7 | RCA tier nodes and chains; incidents scoped to a cluster instead of "single-instance only" | C3, C4, C6 |
| C8 | Evidence export | C7 |
| C9 | Demo kit: add PgBouncer, HAProxy and Patroni to `deploy/demo`, plus one scenario whose cause is outside PostgreSQL; run it, trace it, export it | C8 |

C9 is the exit criterion. `deploy/demo` today has a single PostgreSQL scenario set (connection flood, lock contention, replication lag and others) and no pool, proxy or HA tier, so the demo kit has to grow before the criterion can be met. That is the largest piece of work the roadmap does not list.

## 6. First pieces of work

1. The owner runs the two carried-over verifications (fresh demo VM, live agent) himself. Regenerating `docs/conformance/`, which dates from 2026-12-18, is still open.
2. A1 and A2: retention for the three settings, then the dependency upgrade with CI scanners.
3. The cluster-entity spec, with the corrections in section 4.2 applied to the three drafts in the same pull request.

## 7. Exit criteria (from the roadmap, unchanged)

- One cross-tier incident reproduced on the demo kit is traced to a cause outside PostgreSQL and exported.
- Every state-changing API call leaves an audit record.
