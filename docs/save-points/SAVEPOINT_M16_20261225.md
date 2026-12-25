# PGPulse — Save Point

**Save Point:** M16 — Cut the anchor
**Date:** 2026-12-25
**Commit:** ff0c7ad (master, merge of pull request 25)
**Developer:** Archer
**AI Tool:** Claude Code in cloud sessions (claude.ai project threads); earlier milestones: Claude.ai (Opus 4.6) + Claude Code 2.1.63+ (Agent Teams) on Windows

---

## 1. PROJECT IDENTITY

**Name:** PGPulse — fleet incident intelligence for PostgreSQL
**Repo:** https://github.com/ios9000/PGPulse_01
**Go module:** github.com/ios9000/PGPulse_01
**License:** All rights reserved (stated in the README and the Windows installer; no LICENSE file)

### What PGPulse Does

PGPulse is a fleet incident-intelligence system for PostgreSQL with cross-tier root cause analysis. Its product form is a DBA agent system in two parts: PGPulse is the evidence layer, and DBPortal (a separate product, not in this repository) is the execution layer with human approval. PGPulse collects, correlates and explains; it does not execute changes on its own in the target design.

What the code does today: it connects to one or more PostgreSQL instances with the pg_monitor role, collects 206 metric keys through 27 collectors (PostgreSQL instance, per-database, replication, progress, statements, locks, OS, Patroni and etcd), stores them in PostgreSQL or TimescaleDB, evaluates 23 alert rules (threshold and ML forecast based), runs root cause analysis over a causal graph of 20 chains, produces remediation recommendations from 25 adviser rules, offers guided remediation playbooks with a four-tier safety model, and forecasts maintenance needs (VACUUM, ANALYZE, REINDEX, base backup) with ETA estimation. An embedded React web UI serves all of it over 96 API endpoints.

It supports PostgreSQL 14–18 through version-adaptive SQL gates, runs as a single binary with the frontend embedded via go:embed, uses JWT authentication with four roles, and can run as a Windows desktop application through Wails v3 (frozen at M12_01). OS metrics come from `pgpulse-agent` by default; the SQL path over `pg_read_file()` is an explicit opt-in. Authentication is on by default and the server refuses the example JWT secret and placeholder admin passwords.

Where it is going: M17 makes the cluster, not the instance, the entity PGPulse reasons about, adds PgBouncer and HAProxy collectors and a tier-adapter endpoint for external evidence, and lets an RCA chain start or end outside PostgreSQL. M18 (operation forecasting) and M19 (agent loop) are outlines whose scope is confirmed when M17 meets its exit criteria.

### Origin (historical)

PGPulse began as a rewrite of PGAM, a 2019 PHP PostgreSQL activity monitor. That lineage was closed in M16: its documents are archived under `docs/archive/pgam/`, lineage comments were removed from the code, and nothing further is ported from it. Section 4 keeps the record for history only.

---

## 2. ARCHITECTURE SNAPSHOT

### Tech Stack

| Component | Choice | Version | Why |
|---|---|---|---|
| Language | Go | 1.25.0 | Performance, single binary, goroutines for collectors |
| PG Driver | jackc/pgx v5 | 5.8.0 | Best Go PG driver, parameterized queries |
| HTTP Router | go-chi/chi v5 | 5.2.5 | Lightweight, middleware-friendly |
| JWT | golang-jwt/jwt v5 | 5.2.2 | Authentication tokens |
| Storage | PostgreSQL + TimescaleDB | — | Time-series hypertables for metrics |
| Frontend | React 18 + TypeScript + Tailwind CSS + Apache ECharts | — | Embedded via go:embed |
| State Mgmt | Zustand 5.0 + TanStack Query 5 | — | Client state + server state |
| Config | koanf v2 | 2.3.2 | YAML + env vars |
| Logging | log/slog | stdlib | Structured logging |
| ML | gonum | 0.17.0 | Pure Go statistics (STL, Holt-Winters, OLS regression, WMA) |
| Testing | testcontainers-go | 0.40.0 | Real PG instances in tests |
| Concurrency | golang.org/x/sync | 0.19.0 | errgroup for parallel operations |
| Crypto | golang.org/x/crypto | 0.47.0 | bcrypt password hashing |
| Desktop | Wails v3 | alpha.74 | Optional desktop mode with system tray |
| CI | GitHub Actions | — | Lint + test + build |
| Linter | golangci-lint | v2.10.1 | v2 config format required |

### Architecture Diagram

```
+-----------------------------------------+
|         PGPulse Server (Go binary)      |
|                                         |
|  +---------+  +------+  +----------+   |
|  |Collectors|->|Storage|<-| REST API |   |
|  |(pgxpool) |  |(TSDB) |  |(chi+JWT) |   |
|  +----+----+  +-------+  +----+-----+   |
|       |                       |          |
|  +----v----+            +----v-----+    |
|  | Version |            |  Auth    |    |
|  |  Gate   |            | (RBAC)   |    |
|  +---------+            +----------+    |
|                                         |
|  +---------+  +------------------+      |
|  |  Alert  |  |  Web UI (embed)  |      |
|  | Engine  |  |  React+Tailwind  |      |
|  +---------+  +------------------+      |
|                                         |
|  +------------------------------+       |
|  |  ML Engine (M8)             |       |
|  |  STL Decomposition +        |       |
|  |  Holt-Winters Forecast +    |       |
|  |  Anomaly Detection          |       |
|  +------------------------------+       |
|                                         |
|  +------------------------------+       |
|  |  Remediation Engine (REM)   |       |
|  |  25 rules (17 PG + 8 OS)   |       |
|  |  Background evaluator       |       |
|  +------------------------------+       |
|                                         |
|  +------------------------------+       |
|  |  RCA Engine (M14)           |       |
|  |  20 causal chains           |       |
|  |  ML + threshold anomalies   |       |
|  |  Incident timeline          |       |
|  +------------------------------+       |
|                                         |
|  +------------------------------+       |
|  |  Playbook Engine (M14_04)   |       |
|  |  10 seed playbooks          |       |
|  |  SQL executor + interpreter |       |
|  |  Tier-based safety model    |       |
|  +------------------------------+       |
|                                         |
|  +------------------------------+       |
|  |  Forecast Engine (M15_01)   |       |
|  |  OperationTracker + ETA     |       |
|  |  NeedEvaluator (5-min)      |       |
|  |  Threshold projection       |       |
|  +------------------------------+       |
|                                         |
|  +------------------------------+       |
|  |  Instance Store (DB-backed)  |       |
|  |  YAML seed -> DB truth       |       |
|  |  Hot-reload every 60s        |       |
|  +------------------------------+       |
|                                         |
|  +------------------------------+       |
|  |  Plan Capture + Settings     |       |
|  |  Snapshots (background)      |       |
|  +------------------------------+       |
+-----------------------------------------+
         |
    +----v-----+
    | PGPulse  |  (optional, separate binary)
    |  Agent   |  OS metrics via procfs
    +----------+
```

### Key Design Decisions

| # | Decision | Rationale | Date |
|---|----------|-----------|------|
| D1 | Single binary deployment | Simplicity, go:embed frontend | 2026-02-25 |
| D2 | pgx v5 (not database/sql) | Named args, COPY protocol, pgx-specific features | 2026-02-25 |
| D3 | Version-adaptive SQL via Gate pattern | Support PG 14-18 without code branches | 2026-02-25 |
| D4 | No COPY TO PROGRAM ever | PGAM's worst security flaw — eliminated entirely | 2026-02-25 |
| D5 | pg_monitor role only | Least privilege, never superuser | 2026-02-25 |
| D6 | One Collector per module | Testable, enable/disable, independent intervals | 2026-02-25 |
| D7 | React 18 + TypeScript | Type safety, ecosystem maturity | 2026-03-03 |
| D8 | pgxpool.Pool per instance | Eliminates connection contention between collectors | 2026-03-04 |
| D9 | DB is source of truth for instances | YAML seeds on first start, DB overrides after | 2026-03-04 |
| D10 | DBCollector parallel to Collector | Per-database metrics without touching instance-level interface | 2026-03-08 |
| D11 | Simplified STL (EWMA + folded mean) | Full Loess too complex for pure-Go implementation | 2026-03-09 |
| D12 | mlerrors package breaks circular import | alert cannot import ml; shared sentinel errors in mlerrors | 2026-03-09 |
| D13 | Sustained crossing for forecast alerts | N consecutive points must cross threshold before alert fires | 2026-03-09 |
| D400 | RCA output: Incident Timeline + Lightweight Causal Graph | Graph is internal reasoning model; timeline is user-facing explanation | 2026-03-21 |
| D401 | RCA trigger: Auto on CRITICAL + on-demand for any | CRITICAL alerts get automatic RCA; user can trigger for WARNING or manual investigation | 2026-03-21 |
| D402 | RCA time window: 30-min lookback (configurable to 2h) | Most PG incident chains fit in 30 min | 2026-03-21 |
| D403 | UI output: inline summary on alert detail + dedicated RCA page | Inline is cheap, full page for deep investigation | 2026-03-21 |
| D404 | ML dependency: ML-enhanced, not required | With ML: use Z-scores. Without: rate-of-change threshold fallback | 2026-03-21 |
| D405 | 3 sub-iterations: Engine Reliability, UI, Expansion/Calibration | Staged delivery with increasing capability | 2026-03-21 |
| D406 | 20 causal chains, tiered A/B | Core PG failure modes; Tier A in M14_01, Tier B activated in M14_03 | 2026-03-21 |
| D407 | Negative evidence required in M14_01 | RCA must prune unsupported branches; otherwise false positives unacceptable | 2026-03-21 |
| D408 | Shared RCA + Adviser ontology | RCA chains and adviser rules evolve from shared knowledge base with stable identifiers and remediation hooks | 2026-03-21 |
| D500 | M14_03 tier ordering (W1-W10 as specified) | Calibration before expansion, integration last | 2026-03-22 |
| D501 | Comprehensive ML metric mapping | All metrics any chain references must be tracked, not just minimum-to-fire | 2026-03-22 |
| D502 | 2 agents for M14_03 (Backend + Frontend) | No file overlap, parallel execution | 2026-03-22 |
| D503 | Threshold fallback: 4h window + 15min calm period | Robust threshold calibration for RCA without ML | 2026-03-22 |
| D504 | JSON tags on CausalNode/CausalEdge with seconds conversion | Frontend needs duration fields in seconds for display | 2026-03-22 |
| D505 | RCA-Adviser bridge uses Unified Upsert | Not a separate bridge type; extends existing Upsert | 2026-03-22 |
| D506 | Schema uses BIGINT[] + urgency_score FLOAT8 | Not JSONB + boolean; migration 017 | 2026-03-22 |
| D507 | EvaluateHook() lives on remediation.Engine | Not a new type; engine extended | 2026-03-22 |
| D508 | Migration 017 includes partial unique index + GIN index | Performance for RCA-linked queries | 2026-03-22 |
| D600 | M14_04 under M14 (RCA family) | Playbooks are the action layer for RCA findings | 2026-03-24 |
| D601 | Database-stored playbooks, editable from UI | Maximum flexibility; seed pack for bootstrapping | 2026-03-24 |
| D602 | Four-tier execution safety model | Diagnostic (read-only), Remediate (DML), Dangerous (DDL/kill), External (manual) | 2026-03-24 |
| D603 | Playbook steps with SQL templates, safety tiers, result interpretation, branching | Declarative step definitions; no scripting engine | 2026-03-24 |
| D604 | Playbook Resolver with 5-level priority ranking | hook > root_cause > metric > adviser_rule > manual | 2026-03-24 |
| D605 | Core 10 seed pack | WAL, replication, connections, locks, long-tx, checkpoint, disk, vacuum, wraparound, query | 2026-03-24 |
| D606 | Bounded conditional branching, no loops/nesting | Linear step progression with optional skip-ahead; prevents infinite loops | 2026-03-24 |
| D607 | Static declarative rules for result interpretation | Column comparisons and row-count rules; no dynamic scripting | 2026-03-24 |
| D608 | 2 agents (Backend + Frontend) for M14_04 | Same parallel strategy as M14_03 | 2026-03-24 |
| D609 | PlaybookRun persisted with resume; approval queue deferred | Core run persistence; notification/delegation deferred | 2026-03-24 |
| D700 | Core 4 operations: VACUUM, ANALYZE, REINDEX CONCURRENTLY, BASEBACKUP | Not CLUSTER, CREATE INDEX, COPY | Tractable scope with highest DBA value | 2026-03-27 |
| D701 | WMA for ETA, not simple linear | Phase-aware too complex for M15_01 | WMA adapts to rate changes better than simple average | 2026-03-27 |
| D702 | Tracker debounce MissedPolls >= 2 | Single-poll gap tolerance | Network hiccups don't close operations | 2026-03-27 |
| D703 | REINDEX CONCURRENTLY via pg_stat_activity.query | Not relname heuristics | Eliminates false positives from CREATE INDEX CONCURRENTLY | 2026-03-27 |
| D704 | ETA in-memory only (no DB persistence) | Intentional exception to "all state in PostgreSQL" | ETA is transient; persistence overhead not justified | 2026-03-27 |
| D705 | Threshold projection primary, ML enhancement deferred (C2/Option B) | ML-only would require GetBaselineStats | Incremental; threshold alone provides 80% value | 2026-03-27 |
| D706 | SET LOCAL transactions for threshold queries | Never session-level SET on pooled connections | Prevents connection pool poisoning | 2026-03-27 |
| D707 | MaintenanceForecastConfig (renamed from ForecastConfig per C6) | Avoids collision with M8 ForecastConfig | Clean namespace separation | 2026-03-27 |
| DMH1 | Build outputs are never committed | Linux binary and demo kit ship as GitHub Release assets (`M15_01-demo`), built with `-trimpath` | Small history, reproducible artifacts, no local paths in binaries | 2026-09-29 |
| DMH2 | History rewritten with git-filter-repo | Removed binaries, personal settings files, the demo-server address and the links to the legacy repository from every commit | Public, CV-linked repository; every commit SHA changed | 2026-09-29 |
| DMH3 | Personal Claude Code settings stay local | `settings.local.json` and `*.old` ignored; personal `env` moved out of `.claude/settings.json` | Shared settings hold only tool permissions | 2026-09-29 |
| DMH4 | No passwords in the repository | Configs and docs use `CHANGE_ME`; demo scripts read `MONITOR_PASS`, `REPL_PASS` and `ADMIN_PASS` from the environment; docker-compose reads `POSTGRES_PASSWORD`; the demo VM is `demo.example.com` | No real credentials or hosts in the tree | 2026-09-29 |
| DMH5 | License: all rights reserved | Stated in the README and the Windows installer (replaces the MIT text); no LICENSE file | Owner decision | 2026-09-29 |
| DMH6 | The legacy repository is not linked | Links removed from the tree and from history | Owner decision | 2026-09-29 |
| D800 | PGPulse is the evidence layer; DBPortal is the execution layer with human approval | Chosen over a standalone monitoring product and over PGPulse executing its own playbooks | 2026-12-18 |
| D801 | Only M16 and M17 are committed; M18 and M19 are outlines | Both depend on DBPortal's execution seam, which is not in this repository; scope is confirmed at M17 exit | 2026-12-18 |
| D802 | Security fixes 1–6 of `docs/security/REVIEW-2026-11.md` in M16, fixes 7–13 in M17, one pull request per fix | Fixes 1–6 are required before PGPulse is reachable from anything but localhost | 2026-12-18 |
| D803 | PGAM lineage archived, not deleted | `docs/archive/pgam/` is read-only history; no new "PGAM query #N" comments | 2026-12-18 |
| D804 | Fail closed on authentication | Auth on by default; loopback-only listener when it is off; example JWT secret and placeholder admin passwords rejected | 2026-12-24 |
| D805 | One metric naming standard: tier first (`pg.`, `os.`, `cluster.`), unit in the last segment | `docs/metric-naming.md`; the catalog in `internal/metrickey` fails the build on a key nobody stores; retired names still accepted by the API | 2026-12-24 |
| D806 | `storage.retention_days` is applied by a retention worker | Whole chunks dropped on TimescaleDB, batched deletes on plain PostgreSQL; a negative value keeps everything | 2026-12-24 |
| D807 | The three other retention settings (`settings_snapshot`, `rca`, `playbooks.run_retention_days`) wait for M17 | Kept M16 focused | 2026-12-24 |
| D808 | `os_metrics.method` defaults to `agent`; `sql` is an explicit opt-in; one OS path per instance; unknown values stop the server | The `pg_read_file()` path needs extra grants and is the weaker default | 2026-12-25 |
| D809 | `configs/pgpulse.yml` keeps `storage.use_timescaledb: false` | It is the plain-PostgreSQL development config; example configs and Docker Compose keep `true` | 2026-12-25 |

---

## 3. CODEBASE STATE

### Summary

- **Go files:** 340 (59,338 lines)
- **TypeScript files:** 187 (18,094 lines)
- **Metric keys:** 206 (`internal/metrickey/catalog.go`)
- **API endpoints:** 96
- **Collectors:** 26 instance-level + 1 per-database
- **Alert rules:** 23; **adviser rules:** 25; **RCA chains:** 20; **seed playbooks:** 10
- **SQL migrations:** 22
- **Tracked files:** 980
- **CI on this commit:** `build` and `web` jobs green
- `docs/CODEBASE_DIGEST.md` (regenerated 2026-12-25) holds the per-file inventory, every metric key, every route and every config key.

### File Tree (at save point)

From `git ls-files`. Iteration folders, `web/src` subfolders, the archive and the committed demo bundle are shown as counts; `docs/CODEBASE_DIGEST.md` lists the source files one by one.

```
.claude/CLAUDE.md
.claude/rules/Chat_Transition_Process.md
.claude/rules/Save_Point_System.md
.claude/rules/architecture.md
.claude/rules/code-style.md
.claude/rules/codebase-digest-rules.md
.claude/rules/postgresql.md
.claude/rules/security.md
.claude/settings.json
.dockerignore
.gitattributes
.github/workflows/ci.yml
.github/workflows/conformance.yml
.gitignore
.golangci.yml
Makefile
README.md
build/pgpulse-demo/  (13 files)
cmd/icongen/main.go
cmd/pgpulse-agent/main.go
cmd/pgpulse-server/desktop.go
cmd/pgpulse-server/desktop_stub.go
cmd/pgpulse-server/main.go
cmd/pgpulse-server/main_test.go
config.sample.yaml
configs/pgpulse-agent.example.yml
configs/pgpulse.example.yml
configs/pgpulse.yml
deploy/demo/Makefile.demo
deploy/demo/README.md
deploy/demo/bloat-generator.sh
deploy/demo/cache-thrash.sh
deploy/demo/chaos/Makefile.demo
deploy/demo/chaos/README.md
deploy/demo/chaos/bloat-generator.sh
deploy/demo/chaos/cache-thrash.sh
deploy/demo/chaos/cleanup-all.sh
deploy/demo/chaos/connection-flood.sh
deploy/demo/chaos/lock-contention.sh
deploy/demo/chaos/logical-repl-pause.sh
deploy/demo/chaos/long-transaction.sh
deploy/demo/chaos/provision.sh
deploy/demo/chaos/query-regression.sh
deploy/demo/chaos/replication-lag.sh
deploy/demo/chaos/settings-drift.sh
deploy/demo/cleanup-all.sh
deploy/demo/connection-flood.sh
deploy/demo/lock-contention.sh
deploy/demo/logical-repl-pause.sh
deploy/demo/long-transaction.sh
deploy/demo/provision.sh
deploy/demo/query-regression.sh
deploy/demo/replication-lag.sh
deploy/demo/settings-drift.sh
deploy/docker/.env.example
deploy/docker/Dockerfile
deploy/docker/docker-compose.yml
deploy/docker/initdb/10-pgpulse-monitor.sh
deploy/helm/.gitkeep
deploy/nsis/DESKTOP_README.md
deploy/nsis/DESKTOP_SETUP_GUIDE.md
deploy/nsis/DESKTOP_USER_GUIDE.md
deploy/nsis/configs/pgpulse.example.yml
deploy/nsis/license.txt
deploy/nsis/pgpulse.nsi
deploy/systemd/.gitkeep
deploy/systemd/pgpulse-agent.service
docs/CHANGELOG.md
docs/CODEBASE_DIGEST.md
docs/HANDOFF_MW_01_to_next.md
docs/PGPulse_Development_Strategy_v2.md
docs/README.md
docs/RESTORE_CONTEXT.md
docs/archive/  (2 files)
docs/collectors.md
docs/conformance/README.md
docs/conformance/results.json
docs/desktop/DESKTOP_EMAIL_ALERTS_GUIDE.md
docs/desktop/DESKTOP_README.md
docs/desktop/DESKTOP_SETUP_GUIDE.md
docs/desktop/DESKTOP_USER_GUIDE.md
docs/desktop/pgpulse-desktop-example.yml
docs/iterations/  (34 files)
docs/iterations/M0_01_02262026_project-setup/  (4 files)
docs/iterations/M10_01_03162026_advisor-background-eval/  (6 files)
docs/iterations/M11_01_03162026_pgss-snapshots/  (6 files)
docs/iterations/M11_02_03162026_query-insights-ui/  (6 files)
docs/iterations/M12_01_03172026_core-desktop/  (5 files)
docs/iterations/M12_02_03172026_ux-installer/  (7 files)
docs/iterations/M14_01_03212026_rca-engine/  (6 files)
docs/iterations/M14_02_03212026_rca-ui/  (6 files)
docs/iterations/M14_03_03222026_expansion-calibration/  (8 files)
docs/iterations/M14_04_03242026_guided-remediation/  (8 files)
docs/iterations/M15_01_03282026_maintenance-forecasting/  (6 files)
docs/iterations/M17_00_12252026_starting-plan/  (1 files)
docs/iterations/M1_01_02252026_collector-instance/  (7 files)
docs/iterations/M1_02_02262026_replication/  (1 files)
docs/iterations/M1_02a_02252026_interface-refactor/  (3 files)
docs/iterations/M1_02b_02252026_replication-collectors/  (3 files)
docs/iterations/M1_03_02262026_progress-checkpoint-bgwriter/  (5 files)
docs/iterations/M1_04_02262026_statements/  (4 files)
docs/iterations/M1_05_02262026_Locks-Wait-Events-Collectors/  (4 files)
docs/iterations/M2_01_02262026_config-orchestrator/  (4 files)
docs/iterations/M2_02_02262026_storage-layer/  (4 files)
docs/iterations/M2_03_02272026_rest-api/  (3 files)
docs/iterations/M3_01_03012026_auth-security/  (4 files)
docs/iterations/M4_01_03012026_alert-evaluator/  (4 files)
docs/iterations/M4_02_03012026_email-dispatcher/  (4 files)
docs/iterations/M4_03_03012026_alert-wiring/  (4 files)
docs/iterations/M5_01_03022026_frontend-scaffold/  (4 files)
docs/iterations/M5_02_03032026_auth-rbac-ui/  (4 files)
docs/iterations/M5_03_03032026_live-data/  (4 files)
docs/iterations/M5_04_03032026_statements-locks-progress/  (4 files)
docs/iterations/M5_05_03032026_alert-management-ui/  (3 files)
docs/iterations/M5_06_03042026_stabilization-instance-mgmt/  (4 files)
docs/iterations/M5_07_03082026_user-management-ui/  (4 files)
docs/iterations/M6_01_03082026_os-agent/  (4 files)
docs/iterations/M7_01_03082026_per-database-analysis/  (4 files)
docs/iterations/M8_01_03082026_p1-features/  (5 files)
docs/iterations/M8_02_03092026_plan-capture-settings-ml/  (5 files)
docs/iterations/M8_03_03092026_lister-sessionkill-mlpersist/  (5 files)
docs/iterations/M8_04_03092026_forecast-horizon/  (4 files)
docs/iterations/M8_05_03092026_forecast-alerts-chart/  (4 files)
docs/iterations/M8_06_03092026_ui-catchup/  (5 files)
docs/iterations/M8_07_03092026_deferred-ui/  (5 files)
docs/iterations/M8_08_03092026_logical-repl/  (5 files)
docs/iterations/M8_09_03092026_hotfix/  (2 files)
docs/iterations/M8_10_03102026_hotfix2/  (2 files)
docs/iterations/M8_11_03102026_os-metrics-sql/  (6 files)
docs/iterations/M9_01_03142026_alert-rules-fix/  (4 files)
docs/iterations/MN_01_03132026_metric-naming/  (5 files)
docs/iterations/MW_01_03112026_portable-windows/  (6 files)
docs/iterations/MW_01b_03122026_bugfixes/  (3 files)
docs/iterations/M_UX_01_03162026_ux-polish/  (3 files)
docs/iterations/REM_01a_03132026_remediation-engine/  (5 files)
docs/iterations/REM_01b_03142026_remediation-frontend/  (5 files)
docs/iterations/REM_01c_03142026_metric-key-fix/  (6 files)
docs/metric-naming.md
docs/roadmap.md
docs/save-points/LATEST.md
docs/save-points/SAVEPOINT_M0_20260225.md
docs/save-points/SAVEPOINT_M14_20260326.md
docs/save-points/SAVEPOINT_M15_01_20260328.md
docs/save-points/SAVEPOINT_M1_05_20260226.md
docs/save-points/SAVEPOINT_M1_20260225.md
docs/save-points/SAVEPOINT_M1_20260226.md
docs/save-points/SAVEPOINT_M1_20260226b.md
docs/save-points/SAVEPOINT_M1_20260226c.md
docs/save-points/SAVEPOINT_M2_20260226.md
docs/save-points/SAVEPOINT_M2_20260227.md
docs/save-points/SAVEPOINT_M3_20260301.md
docs/save-points/SAVEPOINT_M4_20260301.md
docs/save-points/SAVEPOINT_M5_02_20260303.md
docs/save-points/SAVEPOINT_M5_06_20260304.md
docs/save-points/SAVEPOINT_M8_01_20260309.md
docs/save-points/SAVEPOINT_M8_10_20260310.md
docs/save-points/SAVEPOINT_M8_20260309.md
docs/save-points/SAVEPOINT_MH_01_20260929.md
docs/security/REVIEW-2026-11.md
docs/security/VETTING.md
docs/specs/app-attribution.md
docs/specs/patroni-adapter.md
docs/specs/tier-adapter.md
go.mod
go.sum
internal/agent/osmetrics.go
internal/agent/osmetrics_linux.go
internal/agent/osmetrics_stub.go
internal/agent/osmetrics_test.go
internal/agent/scraper.go
internal/agent/scraper_test.go
internal/agent/server.go
internal/alert/adapter.go
internal/alert/alert.go
internal/alert/alert_test.go
internal/alert/dispatcher.go
internal/alert/dispatcher_test.go
internal/alert/evaluator.go
internal/alert/evaluator_forecast_test.go
internal/alert/evaluator_test.go
internal/alert/forecast.go
internal/alert/notifier.go
internal/alert/notifier/email.go
internal/alert/notifier/email_test.go
internal/alert/nullstore.go
internal/alert/pgstore.go
internal/alert/pgstore_test.go
internal/alert/remediation.go
internal/alert/rules.go
internal/alert/rules_test.go
internal/alert/seed.go
internal/alert/seed_test.go
internal/alert/store.go
internal/alert/template.go
internal/alert/template_test.go
internal/api/.gitkeep
internal/api/activity.go
internal/api/activity_test.go
internal/api/alerts.go
internal/api/alerts_test.go
internal/api/auth.go
internal/api/auth_test.go
internal/api/auth_users_test.go
internal/api/connprovider.go
internal/api/databases.go
internal/api/databases_test.go
internal/api/explain.go
internal/api/explain_integration_test.go
internal/api/explain_sideeffects.go
internal/api/explain_test.go
internal/api/forecast.go
internal/api/forecast_maint.go
internal/api/forecast_maint_test.go
internal/api/handler_locks.go
internal/api/handler_locks_test.go
internal/api/handler_progress.go
internal/api/handler_progress_test.go
internal/api/handler_report_html.go
internal/api/handler_snapshots.go
internal/api/handler_snapshots_test.go
internal/api/handler_statements.go
internal/api/handler_statements_test.go
internal/api/health.go
internal/api/health_test.go
internal/api/helpers_test.go
internal/api/instances.go
internal/api/instances_crud.go
internal/api/instances_test.go
internal/api/logical_replication.go
internal/api/metrics.go
internal/api/metrics_test.go
internal/api/middleware.go
internal/api/middleware_test.go
internal/api/os.go
internal/api/plan_handlers.go
internal/api/playbooks.go
internal/api/playbooks_security_test.go
internal/api/rca.go
internal/api/remediation.go
internal/api/remediation_test.go
internal/api/replication.go
internal/api/replication_test.go
internal/api/response.go
internal/api/server.go
internal/api/session_actions.go
internal/api/settings_handlers.go
internal/api/static.go
internal/api/templates/workload_report.html
internal/auth/.gitkeep
internal/auth/jwt.go
internal/auth/jwt_test.go
internal/auth/middleware.go
internal/auth/middleware_test.go
internal/auth/password.go
internal/auth/password_test.go
internal/auth/ratelimit.go
internal/auth/ratelimit_test.go
internal/auth/rbac.go
internal/auth/rbac_test.go
internal/auth/store.go
internal/auth/store_test.go
internal/cluster/etcd/fallback.go
internal/cluster/etcd/fallback_test.go
internal/cluster/etcd/http.go
internal/cluster/etcd/http_test.go
internal/cluster/etcd/noop.go
internal/cluster/etcd/provider.go
internal/cluster/etcd/scenarios_test.go
internal/cluster/etcd/shell.go
internal/cluster/patroni/fallback.go
internal/cluster/patroni/fallback_test.go
internal/cluster/patroni/noop.go
internal/cluster/patroni/provider.go
internal/cluster/patroni/provider_test.go
internal/cluster/patroni/rest.go
internal/cluster/patroni/rest_scenarios_test.go
internal/cluster/patroni/rest_test.go
internal/cluster/patroni/shell.go
internal/cluster/patroni/shell_test.go
internal/collector/base.go
internal/collector/cache.go
internal/collector/cache_test.go
internal/collector/checkpoint.go
internal/collector/checkpoint_test.go
internal/collector/cluster.go
internal/collector/collector.go
internal/collector/connections.go
internal/collector/connections_test.go
internal/collector/database.go
internal/collector/database_sizes.go
internal/collector/database_sizes_test.go
internal/collector/extensions.go
internal/collector/extensions_test.go
internal/collector/io_stats.go
internal/collector/io_stats_test.go
internal/collector/lock_tree.go
internal/collector/lock_tree_test.go
internal/collector/long_transactions.go
internal/collector/long_transactions_test.go
internal/collector/os.go
internal/collector/os_sql.go
internal/collector/os_sql_test.go
internal/collector/privilege.go
internal/collector/privilege_integration_test.go
internal/collector/privilege_test.go
internal/collector/progress_maintenance.go
internal/collector/progress_maintenance_test.go
internal/collector/progress_operations.go
internal/collector/progress_operations_test.go
internal/collector/progress_vacuum.go
internal/collector/progress_vacuum_test.go
internal/collector/registry.go
internal/collector/registry_test.go
internal/collector/replication_lag.go
internal/collector/replication_lag_test.go
internal/collector/replication_slots.go
internal/collector/replication_slots_test.go
internal/collector/replication_status.go
internal/collector/replication_status_test.go
internal/collector/server_info.go
internal/collector/server_info_test.go
internal/collector/settings.go
internal/collector/settings_test.go
internal/collector/statements_config.go
internal/collector/statements_config_test.go
internal/collector/statements_top.go
internal/collector/statements_top_test.go
internal/collector/testutil_test.go
internal/collector/transactions.go
internal/collector/transactions_test.go
internal/collector/wait_events.go
internal/collector/wait_events_test.go
internal/config/.gitkeep
internal/config/config.go
internal/config/config_test.go
internal/config/load.go
internal/config/osmetrics_test.go
internal/config/security.go
internal/config/security_test.go
internal/desktop/app.go
internal/desktop/app_test.go
internal/desktop/dialog.go
internal/desktop/dialog.html
internal/desktop/dialog_bindings.go
internal/desktop/icon.go
internal/desktop/icons/pgpulse-tray-critical.png
internal/desktop/icons/pgpulse-tray-warning.png
internal/desktop/icons/pgpulse-tray.png
internal/desktop/icons/pgpulse.ico
internal/desktop/notifications.go
internal/desktop/settings.go
internal/desktop/stub.go
internal/desktop/tray.go
internal/desktop/tray_test.go
internal/forecast/engine.go
internal/forecast/eta.go
internal/forecast/eta_test.go
internal/forecast/evaluator.go
internal/forecast/evaluator_test.go
internal/forecast/nullstore.go
internal/forecast/pgstore.go
internal/forecast/pgstore_test.go
internal/forecast/store.go
internal/forecast/threshold.go
internal/forecast/threshold_test.go
internal/forecast/tracker.go
internal/forecast/tracker_test.go
internal/forecast/types.go
internal/metrickey/catalog.go
internal/metrickey/metrickey.go
internal/metrickey/metrickey_test.go
internal/ml/.gitkeep
internal/ml/baseline.go
internal/ml/baseline_test.go
internal/ml/config.go
internal/ml/detector.go
internal/ml/detector_alert.go
internal/ml/detector_alert_test.go
internal/ml/detector_test.go
internal/ml/errors.go
internal/ml/forecast.go
internal/ml/linear.go
internal/ml/linear_test.go
internal/ml/lister.go
internal/ml/persistence.go
internal/ml/wma.go
internal/ml/wma_test.go
internal/mlerrors/errors.go
internal/mlerrors/errors_test.go
internal/orchestrator/db_runner.go
internal/orchestrator/dbconn.go
internal/orchestrator/dbconn_integration_test.go
internal/orchestrator/dbconn_test.go
internal/orchestrator/group.go
internal/orchestrator/group_test.go
internal/orchestrator/logstore.go
internal/orchestrator/logstore_test.go
internal/orchestrator/noop.go
internal/orchestrator/orchestrator.go
internal/orchestrator/orchestrator_test.go
internal/orchestrator/runner.go
internal/orchestrator/runner_osmethod_test.go
internal/plans/capture.go
internal/plans/capture_test.go
internal/plans/retention.go
internal/plans/store.go
internal/playbook/executor.go
internal/playbook/executor_test.go
internal/playbook/feedback_worker.go
internal/playbook/interpreter.go
internal/playbook/interpreter_test.go
internal/playbook/nullstore.go
internal/playbook/pgstore.go
internal/playbook/resolver.go
internal/playbook/resolver_test.go
internal/playbook/security_integration_test.go
internal/playbook/seed.go
internal/playbook/seed_checkpoint.go
internal/playbook/seed_connections.go
internal/playbook/seed_disk.go
internal/playbook/seed_locks.go
internal/playbook/seed_longtx.go
internal/playbook/seed_query.go
internal/playbook/seed_replication.go
internal/playbook/seed_vacuum.go
internal/playbook/seed_wal.go
internal/playbook/seed_wraparound.go
internal/playbook/store.go
internal/playbook/types.go
internal/playbook/validate.go
internal/rca/.gitkeep
internal/rca/anomaly.go
internal/rca/anomaly_test.go
internal/rca/chains.go
internal/rca/chains_test.go
internal/rca/config.go
internal/rca/engine.go
internal/rca/engine_test.go
internal/rca/graph.go
internal/rca/graph_test.go
internal/rca/incident.go
internal/rca/nullstore.go
internal/rca/nullstore_test.go
internal/rca/ontology.go
internal/rca/pgstore.go
internal/rca/pgstore_test.go
internal/rca/settings.go
internal/rca/settings_adapter.go
internal/rca/settings_adapter_test.go
internal/rca/statement_source.go
internal/rca/statement_source_test.go
internal/rca/statsource.go
internal/rca/store.go
internal/rca/trigger.go
internal/remediation/adapter.go
internal/remediation/background.go
internal/remediation/background_test.go
internal/remediation/engine.go
internal/remediation/engine_test.go
internal/remediation/hooks.go
internal/remediation/metricsource.go
internal/remediation/nullstore.go
internal/remediation/pgstore.go
internal/remediation/pgstore_test.go
internal/remediation/rule.go
internal/remediation/rules_os.go
internal/remediation/rules_pg.go
internal/remediation/rules_test.go
internal/remediation/store.go
internal/remediation/urgency.go
internal/settings/diff.go
internal/settings/diff_test.go
internal/settings/redact.go
internal/settings/redact_test.go
internal/settings/snapshot.go
internal/settings/store.go
internal/settings/store_integration_test.go
internal/statements/capture.go
internal/statements/capture_test.go
internal/statements/diff.go
internal/statements/diff_test.go
internal/statements/insights.go
internal/statements/insights_test.go
internal/statements/nullstore.go
internal/statements/pgstore.go
internal/statements/report.go
internal/statements/report_test.go
internal/statements/store.go
internal/statements/types.go
internal/storage/.gitkeep
internal/storage/instances.go
internal/storage/memory.go
internal/storage/memory_test.go
internal/storage/migrate.go
internal/storage/migrate_test.go
internal/storage/migrations/001_metrics.sql
internal/storage/migrations/002_timescaledb.sql
internal/storage/migrations/003_users.sql
internal/storage/migrations/004_alerts.sql
internal/storage/migrations/005_expand_roles.sql
internal/storage/migrations/006_instances.sql
internal/storage/migrations/007_session_audit_log.sql
internal/storage/migrations/008_plan_capture.sql
internal/storage/migrations/009_settings_snapshots.sql
internal/storage/migrations/010_ml_baseline_snapshots.sql
internal/storage/migrations/011_forecast_alert_consecutive.sql
internal/storage/migrations/012_metric_naming_standardization.sql
internal/storage/migrations/013_remediation.sql
internal/storage/migrations/014_remediation_status.sql
internal/storage/migrations/015_pgss_snapshots.sql
internal/storage/migrations/016_rca_incidents.sql
internal/storage/migrations/017_recommendation_rca_bridge.sql
internal/storage/migrations/018_playbooks.sql
internal/storage/migrations/019_maintenance_forecasting.sql
internal/storage/migrations/020_playbook_safety.sql
internal/storage/migrations/021_settings_redaction.sql
internal/storage/migrations/022_metric_naming_units.sql
internal/storage/pgstore.go
internal/storage/pgstore_test.go
internal/storage/pool.go
internal/storage/pool_test.go
internal/storage/queries.go
internal/storage/retention.go
internal/storage/retention_integration_test.go
internal/version/gate.go
internal/version/gate_test.go
internal/version/version.go
internal/version/version_test.go
migrations/.gitkeep
pgpulse-desktop.yml
pgpulse.yml
scripts/build-release.sh
scripts/check-doc-links.sh
scripts/conformance/README.md
scripts/conformance/harness.go
scripts/conformance/harness_test.go
scripts/conformance/initdb/01-conformance.sql
scripts/conformance/main.go
scripts/conformance/report.go
scripts/conformance/run.sh
web/.env.development
web/.env.production
web/.gitignore
web/.gitkeep
web/.prettierrc
web/embed.go
web/eslint.config.js
web/index.html
web/package-lock.json
web/package.json
web/postcss.config.js
web/public/  (1 files)
web/src/  (4 files)
web/src/components/  (107 files)
web/src/hooks/  (28 files)
web/src/lib/  (10 files)
web/src/pages/  (23 files)
web/src/stores/  (5 files)
web/src/test/  (3 files)
web/src/types/  (4 files)
web/tailwind.config.ts
web/tsconfig.json
web/tsconfig.node.json
web/tsconfig.node.tsbuildinfo
web/tsconfig.tsbuildinfo
web/vite.config.d.ts
web/vite.config.js
web/vite.config.ts
web/vitest.config.ts
```

### Key Interfaces

Copied from the source at this commit.

```go
// internal/collector/collector.go

type InstanceContext struct {
	// IsRecovery is true when the instance is a standby (replica).
	// Derived from pg_is_in_recovery() queried once per cycle by the orchestrator.
	IsRecovery bool
}

type MetricPoint struct {
	InstanceID string
	Metric     string
	Value      float64
	Labels     map[string]string
	Timestamp  time.Time
}

type MetricQuery struct {
	InstanceID string
	Metric     string            // optional: filter by metric name prefix
	Labels     map[string]string // optional: filter by label values
	Start      time.Time         // time range start
	End        time.Time         // time range end
	Limit      int               // max results (0 = no limit)
}

type Collector interface {
	// Name returns the collector's identifier (e.g., "instance", "replication").
	Name() string
	// Collect executes queries and returns metric points.
	// ic provides per-cycle instance state (e.g., recovery role) without additional queries.
	Collect(ctx context.Context, conn *pgx.Conn, ic InstanceContext) ([]MetricPoint, error)
	// Interval returns how often this collector should run.
	Interval() time.Duration
}

type MetricStore interface {
	// Write persists a batch of metric points.
	Write(ctx context.Context, points []MetricPoint) error
	// Query retrieves metric points matching the query parameters.
	Query(ctx context.Context, query MetricQuery) ([]MetricPoint, error)
	// Close releases storage resources.
	Close() error
}

type AlertEvaluator interface {
	// Evaluate checks a metric value against configured thresholds.
	Evaluate(ctx context.Context, metric string, value float64, labels map[string]string) error
}

type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type DBCollector interface {
	Name() string
	Interval() time.Duration
	CollectDB(ctx context.Context, q Queryer, dbName string, ic InstanceContext) ([]MetricPoint, error)
}
```

```go
// internal/auth/rbac.go — 4 roles, 5 permissions
var RolePermissions = map[Role][]Permission{
    RoleSuperAdmin: {PermUserManagement, PermInstanceManagement, PermAlertManagement, PermViewAll, PermSelfManagement},
    RoleRolesAdmin: {PermUserManagement, PermViewAll, PermSelfManagement},
    RoleDBA:        {PermInstanceManagement, PermAlertManagement, PermViewAll, PermSelfManagement},
    RoleAppAdmin:   {PermAlertManagement, PermViewAll, PermSelfManagement},
}
```

```go
// internal/auth/store.go

type UserStore interface {
	GetByUsername(ctx context.Context, username string) (*User, error)
	GetByID(ctx context.Context, id int64) (*User, error)
	Create(ctx context.Context, username, passwordHash, role string) (*User, error)
	Count(ctx context.Context) (int64, error)
	CountActiveByRole(ctx context.Context, role string) (int64, error)
	List(ctx context.Context) ([]*User, error)
	Update(ctx context.Context, id int64, fields UpdateFields) error
	UpdatePassword(ctx context.Context, id int64, passwordHash string) error
	UpdateLastLogin(ctx context.Context, id int64) error
	Delete(ctx context.Context, id int64) error
}
```

```go
// internal/storage/instances.go

type InstanceStore interface {
	List(ctx context.Context) ([]InstanceRecord, error)
	Get(ctx context.Context, id string) (*InstanceRecord, error)
	Create(ctx context.Context, rec InstanceRecord) (*InstanceRecord, error)
	Update(ctx context.Context, rec InstanceRecord) (*InstanceRecord, error)
	Delete(ctx context.Context, id string) error
	Seed(ctx context.Context, rec InstanceRecord) error
}
```

```go
// internal/playbook/store.go

type PlaybookStore interface {
	// CRUD
	Create(ctx context.Context, pb *Playbook) (int64, error)
	Get(ctx context.Context, id int64) (*Playbook, error)
	GetBySlug(ctx context.Context, slug string) (*Playbook, error)
	Update(ctx context.Context, pb *Playbook) error
	Delete(ctx context.Context, id int64) error
	List(ctx context.Context, opts PlaybookListOpts) ([]Playbook, int, error)

	// Status lifecycle
	Promote(ctx context.Context, id int64) error
	Deprecate(ctx context.Context, id int64) error

	// Resolver query
	FindByTriggerBinding(ctx context.Context, bindingType, bindingValue string) (*Playbook, error)

	// Runs
	CreateRun(ctx context.Context, run *Run) (int64, error)
	GetRun(ctx context.Context, id int64) (*Run, error)
	UpdateRun(ctx context.Context, run *Run) error
	ListRuns(ctx context.Context, opts RunListOpts) ([]Run, int, error)
	ListRunsByInstance(ctx context.Context, instanceID string, opts RunListOpts) ([]Run, int, error)

	// Run steps
	CreateRunStep(ctx context.Context, step *RunStep) (int64, error)
	UpdateRunStep(ctx context.Context, step *RunStep) error
	GetRunSteps(ctx context.Context, runID int64) ([]RunStep, error)

	// C5: Concurrency guard — atomically lock a step for execution.
	LockStepForExecution(ctx context.Context, runID int64, stepOrder int) (bool, error)

	// C6: Retry failed steps — reset step status to pending.
	ResetStepForRetry(ctx context.Context, runID int64, stepOrder int) error

	// C7: Request approval — set step status to pending_approval.
	RequestStepApproval(ctx context.Context, runID int64, stepOrder int) error

	// Seed
	SeedBuiltins(ctx context.Context, playbooks []Playbook) error

	// Feedback
	UpdateFeedback(ctx context.Context, runID int64, useful, resolved *bool, notes string) error
	ListCompletedRunsWithoutFeedback(ctx context.Context, since time.Time) ([]Run, error)

	// Cleanup
	CleanOldRuns(ctx context.Context, olderThan time.Duration) (int64, error)
}
```

```go
// internal/rca/store.go

type IncidentStore interface {
	// Create persists a new incident and returns its ID.
	Create(ctx context.Context, incident *Incident) (int64, error)
	// Get retrieves an incident by ID with full JSONB deserialization.
	Get(ctx context.Context, id int64) (*Incident, error)
	// ListByInstance returns incidents for a specific instance, paginated.
	// Returns the page of incidents and the total count.
	ListByInstance(ctx context.Context, instanceID string, limit, offset int) ([]Incident, int, error)
	// ListAll returns incidents across all instances, paginated.
	ListAll(ctx context.Context, limit, offset int) ([]Incident, int, error)
	// UpdateReview updates the review status and comment for an incident.
	UpdateReview(ctx context.Context, id int64, status, comment string) error
	// Cleanup deletes incidents older than the given duration. Returns rows deleted.
	Cleanup(ctx context.Context, olderThan time.Duration) (int64, error)
}
```

```go
// internal/forecast/store.go

type ForecastStore interface {
	// --- Operation history ---
	WriteOperation(ctx context.Context, op *MaintenanceOperation) error
	ListOperations(ctx context.Context, filter OperationFilter) ([]MaintenanceOperation, int, error)
	CleanOldOperations(ctx context.Context, olderThan time.Time) (int64, error)

	// --- Forecasts ---
	UpsertForecast(ctx context.Context, f *MaintenanceForecast) error
	UpsertForecasts(ctx context.Context, forecasts []MaintenanceForecast) error
	ListForecasts(ctx context.Context, filter ForecastFilter) ([]MaintenanceForecast, error)
	DeleteForecasts(ctx context.Context, instanceID string) error

	// --- Cleanup ---
	Close() error
}
```

```go
// internal/version/version.go

type PGVersion struct {
	Major int    // e.g., 16
	Minor int    // e.g., 4
	Num   int    // e.g., 160004 (raw server_version_num)
	Full  string // e.g., "16.4 (Ubuntu 16.4-1.pgdg22.04+1)"
}
```

```go
// internal/version/gate.go

type Gate struct {
	Name     string
	Variants []SQLVariant
}
```

```go
// internal/version — functions
func Detect(ctx context.Context, conn *pgx.Conn) (PGVersion, error)
func (v PGVersion) AtLeast(major, minor int) bool
func (g Gate) Select(v PGVersion) (string, bool)
```

```go
// internal/config/config.go — OS metrics method (M16)
const (
    OSMetricsMethodAgent    = "agent"    // default
    OSMetricsMethodSQL      = "sql"      // explicit opt-in, pg_read_file() on /proc
    OSMetricsMethodDisabled = "disabled"
)
func (c Config) EffectiveOSMetricsMethod(inst InstanceConfig) string // per-instance > global > "agent"
func (c Config) ValidateOSMetrics() error                            // unknown value stops the server
```

### Dependencies (go.mod)

Direct requirements; indirect ones are in `go.mod`.

```
module github.com/ios9000/PGPulse_01

go 1.25

require (
	github.com/go-chi/chi/v5 v5.2.5
	github.com/golang-jwt/jwt/v5 v5.2.2
	github.com/jackc/pgx/v5 v5.8.0
	github.com/knadh/koanf/parsers/yaml v1.1.0
	github.com/knadh/koanf/providers/env v1.1.0
	github.com/knadh/koanf/providers/file v1.2.1
	github.com/knadh/koanf/v2 v2.3.2
	github.com/stretchr/testify v1.11.1
	github.com/testcontainers/testcontainers-go v0.40.0
	github.com/testcontainers/testcontainers-go/modules/postgres v0.40.0
	github.com/wailsapp/wails/v3 v3.0.0-alpha.74
	golang.org/x/crypto v0.47.0
	gonum.org/v1/gonum v0.17.0
)
```

### SQL Migrations (001-022)

| # | Name | Purpose |
|---|------|---------|
| 001 | metrics | Core metrics table |
| 002 | timescaledb | TimescaleDB hypertable conversion |
| 003 | users | Users table with bcrypt passwords |
| 004 | alerts | Alert rules, history, notification channels |
| 005 | expand_roles | 4-role RBAC expansion |
| 006 | instances | Instance registry table |
| 007 | session_audit_log | Session action audit trail |
| 008 | plan_capture | Plan capture tables |
| 009 | settings_snapshots | Settings snapshot tables |
| 010 | ml_baseline_snapshots | ML baseline persistence |
| 011 | forecast_alert_consecutive | Forecast alert state tracking |
| 012 | metric_naming_standardization | Metric key prefix standardization |
| 013 | remediation | Recommendations table |
| 014 | remediation_status | Recommendation status fields |
| 015 | pgss_snapshots | pg_stat_statements snapshot tables |
| 016 | rca_incidents | RCA incidents and timeline events |
| 017 | recommendation_rca_bridge | RCA-Adviser bridge (BIGINT[] + urgency_score) |
| 018 | playbooks | Playbooks, steps, runs, run_steps (4 tables) |
| 019 | maintenance_forecasting | maintenance_operations + maintenance_forecasts tables (CHECK constraints, UPSERT) |
| 020 | playbook_safety | Playbook safety: validated safety tiers, step SQL pinned to the run (security fix 3) |
| 021 | settings_redaction | Redacts secret-bearing settings in stored settings snapshots (security fix 6) |
| 022 | metric_naming_units | Metric naming units: renames nine keys in stored metrics, alert rules, ML baselines, recommendations, RCA incidents and playbook bindings; moves leftover `pg.os.*` and `pg.cluster.*` rows |

Next free migration number: 023. Migrations are embedded from `internal/storage/migrations/` and run in filename order at startup, before the retention worker.

---

## 4. LEGACY KNOWLEDGE (PGAM) — historical, closed at M16

Kept for the record. The lineage is archived in `docs/archive/pgam/`; nothing further is ported, and this section is not a reference for new work.

### Query Porting Status

| Source | Queries | Ported | Status |
|--------|---------|--------|--------|
| analiz2.php #1-19 | 19 | 13 | Q4-Q8 OS -> agent M6 |
| analiz2.php #20-41 | 22 | 5 | Q20-Q21, Q37-Q40, Q41 |
| analiz2.php #42-47 | 6 | 6 | Complete |
| analiz2.php #48-52 | 5 | 4 | Q52 deferred |
| analiz2.php #53-58 | 6 | 5 | Q58 deferred |
| analiz_db.php #1-18 | 18 | 17 | Q1 dup skip |
| New (not in PGAM) | -- | 6 | checkpoint, pg_stat_io, OS agent, cluster |
| **Total** | **76** | **~70** | |

### PGAM Bugs Fixed During Port

1. Q11: Connection count includes own connection -- added WHERE pid != pg_backend_pid()
2. Q14: Cache hit ratio division by zero -- added NULLIF guard
3. Q42-Q47: Progress views missing completion_pct calculation -- added derived column
4. Replication: client_addr needs ::text cast for pgx binary protocol
5. Lock tree: datname can be NULL -- needs COALESCE
6. Bloat CTE: use pg_stats (null_frac, avg_width), not pg_statistic (PG16 compat)
7. WAL receiver: flushed_lsn not received_lsn
8. Sequences: COALESCE for NULL pct_used

### Version Gates Implemented

1. ServerInfoCollector: pg_is_in_backup() removed in PG 15 -- return false
2. CheckpointCollector: pg_stat_bgwriter split in PG 17 -- separate views
3. IOStatsCollector: pg_stat_io only in PG 16+ -- nil collector for older
4. ReplicationSlotsCollector: additional columns in PG 15+, PG 16+
5. ClusterProgressCollector: command column name differs in PG 16
6. StatementsConfigCollector: pg_stat_statements_info in PG 14+
7. PG 18 joined the conformance set in M16; results and the per-version gate table are in `docs/conformance/` and `docs/collectors.md`

---

## 5. MILESTONE STATUS

### Roadmap

| Milestone | Name | Status | Completion Date |
|---|---|---|---|
| M0 | Project Setup | Done | 2026-02-25 |
| M1 | Core Collector | Done | 2026-02-26 |
| M2 | Storage & API | Done | 2026-02-27 |
| M3 | Auth & Security | Done | 2026-03-01 |
| M4 | Alerting | Done | 2026-03-01 |
| M5 | Web UI (MVP) | Done | 2026-03-04 |
| M6 | Agent Mode + Cluster | Done | 2026-03-05 |
| M7 | Per-Database Analysis | Done | 2026-03-08 |
| M8 | P1 Features + ML Phase 1 | Done | 2026-03-10 |
| REM_01 | Remediation Engine | Done | 2026-03-14 |
| M9_01 | Alert & Advisor Polish | Done | 2026-03-14 |
| M_UX_01 | Alert Detail Panel + UX Polish | Done | 2026-03-15 |
| M10_01 | Advisor Background Evaluation | Done | 2026-03-16 |
| M11 | PGSS Snapshots + Query Insights | Done | 2026-03-16 |
| M12_01 | Core Desktop (Wails v3) | Done | 2026-03-17 |
| M14_01 | RCA Engine (Backend) | Done | 2026-03-21 |
| M14_02 | RCA UI | Done | 2026-03-21 |
| M14_03 | RCA Expansion + Calibration | Done | 2026-03-22 |
| M14_04 | Guided Remediation Playbooks | Done | 2026-03-25 |
| M15_01 | Maintenance Forecasting (ETA + Need) | Done | 2026-03-28 |
| MH_01 | Repository Hygiene (public-repo clean-up) | Done | 2026-09-29 |
| M16 | Cut the anchor | Done | 2026-12-25 |
| M17 | Cluster model + cross-tier RCA | In progress (hardening and specs) | -- |
| M18 | Operation forecasting | Outline, confirmed at M17 exit | -- |
| M19 | Agent loop | Outline, confirmed at M17 exit | -- |
| M15_02 | Window Feasibility + Full UI + Integrations | Superseded by M18 | -- |
| M12_02 | UX + Installer (Wails v3) | Frozen; desktop stays at M12_01 | -- |
| M9 | Reports & Export | Retired; became incident evidence export in M17 | -- |
| M10 | Polish & Release | Retired; every milestone carries its own exit criteria | -- |

Sub-iteration tables for M1–M15 are in `docs/roadmap.md` and in `SAVEPOINT_MH_01_20260929.md`.

### What Was Just Completed (M16 — Cut the anchor)

M16 removed the PGAM lineage from the project, put the collector and metric foundations in a state M17 can build on, and closed the security and deployment gaps M17 would otherwise inherit. Work ran from 2026-11 to 2026-12-25 as pull requests 1–25.

| Item | Result |
|---|---|
| Archive PGAM docs | `docs/legacy/` and the PGAM material moved to `docs/archive/pgam/` with a README marking it historical; strategy, roadmap, README and CLAUDE.md reframed |
| Strip lineage comments | "PGAM query #N" and `analiz2.php` references removed from code comments and live docs |
| Collectors by tier | `docs/collectors.md`: every collector by tier with metric keys and version gates |
| Security-vetting package | `docs/security/VETTING.md`: threat model, privilege list, SQL audit, dependency review |
| PG 18 in the conformance set | `scripts/conformance/`, results in `docs/conformance/` (PG 14, 15, 16, 17, 18) |
| Security review | `docs/security/REVIEW-2026-11.md`, with a 19-item fix list |
| Security fixes 1–6 | One pull request each (14–19): fail-closed auth; protection of `super_admin` and `roles_admin` accounts; playbook tier validation, permissions and SQL pinning; `/explain` read-only with an allow-list; parsed DSN in place of `substituteDBName`; settings redaction (migrations 020, 021) |
| `EXPLAIN ANALYZE` side effects | `/explain` with `analyze` refuses a query that reaches a `VOLATILE` function (pull request 23) |
| Metric naming | Standard in `docs/metric-naming.md`, catalog and rename table in `internal/metrickey`, migration 022, retired names accepted by the API; consumers that read keys nobody stores were repaired (pull request 24) |
| Metric retention | `storage.retention_days` applied by a worker in `internal/storage/retention.go` (pull request 22) |
| Forecast and deployment defects | Maintenance ETA tracker receives data; Docker quick start works; demo provisioning writes `auth.initial_admin` (pull request 21) |
| Agent as default OS path | `os_metrics.method` defaults to `agent`; `sql` is opt-in; one OS path per instance; unknown values rejected (pull request 25) |

Not verified in the repository, carried into M17:

- The demo provisioning fix has not been run on a fresh VM.
- The agent OS path has unit tests only; it has not been exercised against a live server with an agent.
- `docs/conformance/` was last generated on 2026-12-18 at commit `3250e3c`, before the metric naming and OS-path changes.

Known gaps left open (from the M16 work, none of them M16 items):

- Playbooks: remediate and dangerous steps always roll back; `/confirm` and `/approve` do nothing; the run wizard does not match the API response shape.
- The metrics API returns one value per key and drops labels, so per-replica lag and connections by state cannot be shown separately; ML mixes labelled series as well.
- Three frontend calls have no server route (RCA review path, `/settings/compare`, inline statement plan). They are listed in `docs/CODEBASE_DIGEST.md` section 5.
- Config keys that are parsed and have no effect are marked in `docs/CODEBASE_DIGEST.md` section 7; three of them are the retention settings below.
- Security review fixes 14–19 ("Hardening") are not scheduled.

### What's Next

M17 — Cluster model + cross-tier RCA. Scope, from `docs/roadmap.md`:

- Cluster entity: `internal/cluster` owns the cluster and its timeline; instances, pools, proxies and HA state hang off it.
- PgBouncer and HAProxy collectors.
- Tier-adapter endpoint for external evidence; first adapter is an external Patroni tool.
- Attribution by `application_name` and trace context.
- Tier nodes and chains in the causal graph (application, pool, proxy, HA, PostgreSQL, OS).
- Evidence export for an incident.
- Cleanup for `settings_snapshot.retention_days`, `rca.retention_days` and `playbooks.run_retention_days`. `PGIncidentStore.Cleanup` and the playbook store's `CleanOldRuns` exist and have no caller.
- Security fixes 7–13: one audit table with real approval records; rate limiter keyed on the peer address; token versioning and refresh rotation; DSN validation; dependency upgrades with `govulncheck` and `npm audit` in CI; body-size limits and optional TLS; pooled API read connections with an effective statement timeout.

Exit criteria: one cross-tier incident reproduced on the demo kit is traced to a cause outside PostgreSQL and exported; every state-changing API call leaves an audit record.

Specs (drafts dated 2026-11-04, written before M16 finished): `docs/specs/tier-adapter.md`, `docs/specs/app-attribution.md`, `docs/specs/patroni-adapter.md`. They use migration numbers 020–022, which are now taken, and they depend on a cluster-entity spec that has not been written.

The starting plan was approved by the owner on 2026-12-25: `docs/iterations/M17_00_12252026_starting-plan/M17_00_plan.md`. Hardening (the three retention settings, then fixes 11, 12, 8, 13, 10, 9 and 7, one pull request each) and spec work (a new cluster-entity spec and corrections to the three drafts) run in parallel; the build follows the specs. The demo kit has no PgBouncer, HAProxy or Patroni yet and has to grow for the exit criterion.

Decisions locked on 2026-12-25 (do not re-discuss):

1. Adapter tokens are a non-human principal outside the four roles, limited to ingest routes.
2. Cluster-scoped samples use a `cluster_id` column, not a `cluster:<id>` pseudo-instance.
3. OTLP spans are JSON only in M17; no protobuf dependency.
4. The built-in Patroni collector bugs are fixed before reconciliation is built.
5. Query text: only the fingerprint is stored by default.

---

## 6. DEVELOPMENT ENVIRONMENT

### How M16 was developed

M16 was done by Claude Code in cloud sessions started from a claude.ai project, one thread per piece of work, each ending in a pull request that the owner reviewed and asked to merge. The cloud container is Linux with Docker, so integration tests and the PG 14–18 conformance harness run there (see `scripts/conformance/README.md`). GitHub Actions runs on every pull request and on `master`: `.github/workflows/ci.yml` (jobs `build` and `web`) and `.github/workflows/conformance.yml`.

### Developer Workstation (as recorded on 2026-09-29, not re-checked)

| Component | Value |
|---|---|
| OS | Windows 10 Education 10.0.19045 |
| Shell | Git Bash (MSYS2) |
| Go | 1.25.0 |
| Claude Code | 2.1.63+ |
| Git | 2.52.0+ |
| golangci-lint | v2.10.1 |
| Node.js | 22+ (for web/ builds) |
| Docker Desktop | Not installed (BIOS virtualization disabled) |
| C compiler | None (cgo unavailable, so `go test -race` cannot run locally) |

### Development Method

- Planning and review by the owner; implementation by Claude Code, one pull request per item.
- Security fixes: one pull request per fix, each with tests for the finding it closes.
- Iteration documents live in `docs/iterations/<iteration>_<MMDDYYYY>_<name>/`, files prefixed with the iteration ID.
- At iteration end: regenerate `docs/CODEBASE_DIGEST.md`, update `docs/roadmap.md` and `docs/CHANGELOG.md`; at milestone end, write a save point.
- The Agent Teams module ownership in `.claude/CLAUDE.md` still applies when several agents work in parallel.

### Demo Server

| Component | Value |
|---|---|
| Host | demo.example.com |
| OS | Ubuntu 24 |
| PostgreSQL | 16.13 |
| Service | systemd `pgpulse` |

The demo kit in `deploy/demo` provisions a single PostgreSQL instance with chaos scripts (connection flood, lock contention, replication lag and others). It has no PgBouncer, HAProxy or Patroni tier.

### Build Commands

```bash
cd web && npm run build && npm run typecheck && npm run lint && cd ..
go build ./cmd/pgpulse-server && go build ./cmd/pgpulse-agent
go vet ./cmd/... ./internal/...
go test -race -count=1 ./cmd/... ./internal/...
golangci-lint run ./cmd/... ./internal/...
scripts/check-doc-links.sh
```

NEVER use `go test ./...` -- it scans web/node_modules/ and fails.
`-race` needs cgo; on the Windows workstation run the tests without it.
`web/dist` is gitignored and embedded with go:embed, so the frontend must be built (or a stub `web/dist` created) before any Go package that imports it compiles.

Release artifacts come from `scripts/build-release.sh <version>` (linux and windows amd64, `-trimpath`). The demo kit comes from `make -f deploy/demo/Makefile.demo demo-package`.

### Known Environment Issues

| Issue | Status | Workaround |
|---|---|---|
| Docker Desktop unavailable on the workstation | BIOS virtualization disabled | Integration tests run in CI and in cloud sessions |
| No C compiler on the workstation | Open | Tests run without `-race` locally |
| History rewritten on 2026-09-29 | Permanent | Delete and re-clone every copy made before that date; never push from an old clone |
| Upgrade from a pre-M16 build | One-time | The first start runs migrations 020–022 (022 rewrites the `metrics` table and takes longer on a large one) and the retention worker deletes metrics older than `storage.retention_days` (default 30; a negative value keeps everything). Deployments that relied on the old OS metrics default must set `agent_url` or `os_metrics.method: sql`. The example JWT secret and placeholder admin passwords are rejected |

---

## 7. KEY LEARNINGS & DECISIONS LOG

### Architecture Decisions

| Date | Decision | Alternatives Considered | Why This Choice |
|---|---|---|---|
| 2026-02-25 | Go over Rust | Rust has steeper learning curve | Faster development, goroutines natural for collectors |
| 2026-02-25 | pgx over database/sql | database/sql lacks PG-specific features | Named args, COPY, notifications |
| 2026-02-25 | TimescaleDB over InfluxDB | InfluxDB requires separate service | PG-native, one less dependency |
| 2026-02-25 | Agent Teams (4 agents) | 7 agents (enterprise template) | Right-sized for 1-dev project |
| 2026-03-01 | Agents run bash directly | Hybrid mode (files only) | EINVAL bug fixed in Claude Code v2.1.63 |
| 2026-03-03 | React 18 over Svelte | Svelte ecosystem smaller | React ecosystem maturity, TypeScript support |
| 2026-03-04 | pgxpool.Pool per instance | Shared pool | Eliminates connection contention |
| 2026-03-04 | DB source of truth for instances | YAML-only config | Enables UI-based instance management |
| 2026-03-08 | DBCollector parallel to Collector | Merged interface | Clean separation of instance vs per-database |
| 2026-03-09 | EWMA + folded mean STL | Full Loess | Pure Go complexity constraint |
| 2026-03-09 | mlerrors breaks circular import | Interface wrapping | Simplest solution for alert->ml dependency |
| 2026-03-09 | Sustained crossing for forecast alerts | Single-point threshold | Reduces false positives dramatically |
| 2026-03-13 | Rule-based remediation (25 rules) | ML-based recommendations | Deterministic, auditable, immediate value |
| 2026-03-16 | PGSS snapshots with diff engine | Live-only query stats | Enables workload comparison and regression detection |
| 2026-03-17 | Wails v3 with build tags | Electron | Go-native, single binary, no JS runtime |
| 2026-03-21 | RCA: Causal graph + incident timeline | Simple rule chains | Graph enables pruning, confidence scoring, and expansion |
| 2026-03-21 | RCA: ML-enhanced but not required | ML-only anomaly detection | Works without ML via threshold fallback |
| 2026-03-21 | 20 causal chains with Tier A/B | Start with fewer | Comprehensive coverage of PG failure modes |
| 2026-03-22 | Threshold fallback: 4h + 15min calm | Simpler thresholds | Avoids false positives from noisy baseline |
| 2026-03-22 | Unified Upsert for RCA-Adviser bridge | Separate bridge type | Reuses existing remediation infrastructure |
| 2026-03-24 | Playbooks: DB-stored, editable from UI | Config-file playbooks | Maximum flexibility, version control via DB |
| 2026-03-24 | Four-tier safety model | Binary safe/unsafe | Graduated permissions match DBA workflows |
| 2026-03-24 | Transaction-scoped SQL execution | Session-level SET | Prevents connection pool poisoning on panic/timeout |
| 2026-03-24 | Multi-statement injection guard | Trust SQL templates | Defense-in-depth against template manipulation |
| 2026-03-24 | Interpreter scope "first" only (MVP) | any/all evaluation | Single-row authoring rule eliminates need for complex logic |
| 2026-03-27 | WMA for ETA (not simple linear) | Phase-aware, simple average | WMA adapts to rate changes, good accuracy with few samples |
| 2026-03-27 | Threshold projection primary, ML deferred | ML-only, hybrid | Threshold provides 80% value; ML adds confidence bands in M15_02 |
| 2026-03-27 | OperationTracker debounce (2 missed polls) | Single-poll, 3-poll | Network hiccups don't close operations; 30s reasonable detection |
| 2026-03-27 | SET LOCAL for threshold queries | Session-level SET | Prevents connection pool poisoning on pooled connections |
| 2026-03-27 | MaintenanceForecastConfig (C6 rename) | ForecastConfig | Avoids collision with existing M8 ForecastConfig struct |
| 2026-09-29 | Rewrite history to clean the public repo | Squash into a new repository | Keeps the history and the CV link; git-filter-repo with a fixed replacement list |
| 2026-09-29 | Binaries as GitHub Release assets | Commit binaries | Small clones; artifacts reproducible from the tag |
| 2026-09-29 | Demo scripts take passwords from the environment | Built-in demo passwords | No credentials in the repository; each run chooses its own |
| 2026-12-18 | PGPulse as evidence layer, DBPortal as execution layer | Standalone monitoring product (M15_02, installer, reports, 1.0); PGPulse executing its own playbooks | One product does not both diagnose and act without a human approval step in between |
| 2026-12-18 | Commit M16 and M17 only | Commit M16–M19 now | M18 and M19 depend on an execution interface that does not exist in this repository yet |
| 2026-12-24 | Metric naming with a storage migration and a compatibility read path | Rename without migration; keep both names forever | Stored history stays readable; old API clients keep working; one name in new code |
| 2026-12-24 | A key catalog whose tests scan collectors, consumers and the frontend | Documentation only | The MW_01 and REM_01c bugs were all "reader asks for a key nobody stores" |
| 2026-12-25 | Agent as the default OS path | Keep `sql` as default | `pg_read_file()` needs grants beyond pg_monitor; a default should not require them |

### Issues & Resolutions

| Date | Issue | Resolution |
|---|---|---|
| 2026-02-25 | TMPDIR path mangling in Claude Code | Fixed in v2.1.63 |
| 2026-02-25 | GitHub PAT missing workflow scope | Added workflow scope to PAT |
| 2026-02-25 | WSL2 install failed (BIOS virtualization) | Abandoned WSL, using native Git Bash |
| 2026-02-25 | New chat lost context | Created handoff document system |
| 2026-03-09 | TDZ crash in prod bundle | ForecastBand moved to lib/forecastUtils.ts |
| 2026-03-09 | CSP blocked Google Fonts | Added fonts.googleapis.com + fonts.gstatic.com |
| 2026-03-09 | Bloat CTE fails on PG16 | Use pg_stats instead of pg_statistic |
| 2026-03-10 | EXPLAIN handler deleted in M8_02 cleanup | Recreated in M8_10 |
| 2026-03-10 | Replication client_addr scan error | Added ::text cast for pgx binary protocol |
| 2026-03-14 | 13 broken remediation metric keys | Corrected with dual OS prefix support |
| 2026-03-21 | Causal graph edges not rendering in UI | Fixed edge coordinate mapping in ECharts config |
| 2026-03-22 | ML metric keys mismatch with RCA chains | Comprehensive metric key alignment (D501) |
| 2026-03-24 | 6/10 seed playbook hooks don't match ontology | Added 3 new hook constants, corrected 3 mappings (G1 finding) |
| 2026-03-24 | Potential connection pool poisoning via SET | Transaction-scoped execution with SET LOCAL (C1) |
| 2026-03-28 | ForecastConfig name collision with M8 | Renamed to MaintenanceForecastConfig (C6) |
| 2026-03-28 | ConnProvider not available at ForecastEngine creation | Added SetConnProvider() for deferred wiring |
| 2026-03-28 | Circular import: forecast cannot import api | Redefined InstanceConnProvider in forecast/types.go |
| 2026-03-28 | Existing useForecast.ts name collision | Created useMaintenanceForecast.ts with distinct hook names |
| 2026-09-29 | Local master had diverged from GitHub (two web edits) | Rebased the unpushed local commits onto GitHub's master before the rewrite |
| 2026-09-29 | Files untracked with `git rm --cached` were deleted from disk by a later branch switch and fast-forward | Restored from history; move a branch with `git fetch . <branch>:master` instead of switching |
| 2026-09-29 | Committed binaries embedded local build paths | Release builds use `-trimpath` |
| 2026-11 | Security review found 3 Critical and 6 High findings (auth off by default, example JWT secret accepted, bypassable login rate limiter, `roles_admin` takeover of `super_admin`, author-controlled playbook safety tier, `/explain` running DML, DSN injection, settings snapshots exposing passwords) | Fixes 1–6 merged 2026-12-24, each with tests; the rate limiter (finding 1.3) is fix 8 and waits for M17; details in `docs/security/REVIEW-2026-11.md` and `docs/CHANGELOG.md` |
| 2026-12-24 | `storage.retention_days` was parsed but never applied; metrics were never deleted | Retention worker in `internal/storage/retention.go` |
| 2026-12-24 | Maintenance ETA tracker read `progress.*` while collectors store `pg.progress.*` | Fixed, then carried through the naming standard |
| 2026-12-24 | Built-in alert rules compared 0–100 values with 0.90 and 0.95 and could not fire | Thresholds corrected; migration 022 fixes stored thresholds that were still the shipped value |
| 2026-12-24 | `EXPLAIN ANALYZE` could call side-effect functions inside a read-only transaction | `/explain` refuses a query that reaches a `VOLATILE` function when `analyze` is set |
| 2026-12-24 | pgx: `Exec` with no arguments uses the simple protocol and accepts several statements | Use `Query` where user text is in the SQL |
| 2026-12-24 | Docker quick start and demo provisioning were broken as committed | Fixed; Docker verified end to end, demo provisioning verified against the config loader only |

### Competitive Intelligence Summary

- pgwatch v3: Go-based, SQL metrics, 4 storage backends -- closest architectural cousin
- Percona PMM: heavyweight but comprehensive, QAN is the gold standard for query analytics
- pganalyze: SaaS, $149/mo, HypoPG index advisor -- sets bar for query-level analytics
- Tantor Platform: most feature-rich Russian solution, microservice arch, Kubernetes
- SolarWinds DPA: ML anomaly detection with seasonal baselines -- our ML target

---

## 8. HOW TO RESTORE THIS SAVE POINT

### Option A: Continue in Same Claude.ai Project

1. Open new chat in the PGPulse project
2. Upload this save point file
3. Say: "Restoring from save point. Continue from M17."

### Option B: New Claude.ai Project from Scratch

1. Create new Claude.ai Project named "PGPulse"
2. Upload to Project Knowledge:
   - This save point file
   - PGPulse_Development_Strategy_v2.md
   - `docs/roadmap.md` and the M17 starting plan
3. Open new chat, upload this save point
4. Say: "Restoring PGPulse project from save point. All context is in this file."

### Option C: Different AI Tool / New Developer

1. Clone repo: `git clone https://github.com/ios9000/PGPulse_01.git`. The history was rewritten on 2026-09-29, so only use clones made after that date.
2. Read this save point file -- it contains complete project context
3. Read `.claude/CLAUDE.md` for module ownership and interfaces
4. Read `docs/roadmap.md` for current milestone status and `docs/iterations/M17_00_12252026_starting-plan/M17_00_plan.md` for the proposed M17 plan
5. Read `docs/CODEBASE_DIGEST.md` for file inventory, metrics, endpoints
6. Continue development from the "What's Next" section above

### Option D: Complete Disaster Recovery

If the repo is lost:

1. This save point contains all interfaces and key code snippets
2. The architecture and decisions are documented in Section 2 and Section 7
3. The collectors and their SQL are described by tier in `docs/collectors.md`; the metric keys are in `docs/metric-naming.md`
4. Rebuild from: interfaces -> implement collectors -> add storage -> add API -> add auth -> add alerting -> add ML -> add RCA -> add playbooks -> add forecasting
5. Migration SQL schemas provide the database structure (Section 3)
6. The API endpoints are listed in CODEBASE_DIGEST.md Section 4
