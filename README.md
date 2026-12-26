# PGPulse

PGPulse is a PostgreSQL health and activity monitor: a single Go binary with an embedded React UI.
It collects metrics from PostgreSQL 14+, alerts on them, traces incidents to likely root causes and guides remediation.

## Direction

PGPulse is becoming a fleet incident-intelligence system with cross-tier root cause analysis: the cluster, not the instance, is the entity, and an incident is followed across application, PgBouncer, HAProxy, Patroni/etcd, PostgreSQL and OS tiers on one timeline. Its product form is a DBA agent system in which PGPulse is the evidence layer and DBPortal is the execution layer with human approval. Four milestones carry it there: **M16 Cut the anchor** (archive the PGAM lineage, collectors documented by tier, metric naming standardized, agent as the default OS path, PG 18 in the conformance set), **M17 Cluster model + cross-tier RCA** (cluster timeline, PgBouncer and HAProxy collectors, tier adapters, attribution, evidence export), **M18 Operation forecasting** (window feasibility validated on live runs, playbook hand-off to the execution seam) and **M19 Agent loop** (propose → approve → execute → verify). Details are in [docs/roadmap.md](docs/roadmap.md).

## Features

Counts are taken from the code.

- **Collection.** 27 collector types: 26 instance-level collectors on 10 s / 60 s / 300 s tiers, plus a per-database collector that runs 17 queries against every database.
  - PostgreSQL activity: connections, wait events, lock trees, long transactions.
  - Replication: physical and logical, slots and lag.
  - Query and background stats: `pg_stat_statements`, checkpoints, I/O stats (PG 16+).
  - Progress: vacuum, analyze, index builds, base backups, `COPY` and `CLUSTER`.
  - Configuration: settings and extensions.
  - Per database: sizes, bloat, table and index statistics.
  - Environment: OS metrics, and Patroni/etcd cluster state.
- **Version-adaptive SQL.** Queries are version-gated for PostgreSQL 14–17. Newer versions use the latest variant but are untested.
- **Alerting.** 22 built-in rules: thresholds with hysteresis and cooldown, plus forecast and ML-anomaly rules. Notifications go out by email.
- **Root cause analysis.** A causal graph of 49 nodes and 38 edges forms 20 causal chains (16 stable, 4 experimental). Analysis runs on critical alerts or on demand.
- **Remediation.**
  - 25 advisor rules: 17 for PostgreSQL, 8 for the OS.
  - 10 built-in guided playbooks with 45 steps. Steps are grouped into diagnostic, external and dangerous safety tiers.
  - You can write your own playbooks in the UI or through the API.
- **Forecasting.**
  - Per-metric baselines (EWMA trend and folded seasonality) with forecast bands, Z-score/IQR anomaly scoring and forecast alerts.
  - Maintenance operation forecasting: ETAs for running vacuum, analyze, base backup and concurrent reindex, and need forecasts for vacuum, analyze and reindex. This part has not yet been validated against a live instance.
- **Operations.**
  - EXPLAIN plan viewer and settings snapshots with diff.
  - Workload report.
  - Session cancel and terminate.
- **Security.**
  - JWT authentication with bcrypt and login rate limiting.
  - Four-role RBAC: `super_admin`, `roles_admin`, `dba`, `app_admin`.
  - Parameterized SQL only.
  - The monitoring user needs `pg_monitor`, never superuser.
- **Deployment.**
  - One binary serves 96 REST routes and the UI.
  - Storage: PostgreSQL, optionally with TimescaleDB, or an in-memory live mode.
  - Optional Linux OS-metrics agent.
  - Optional Windows desktop build (Wails v3) with tray icon and installer.

## Quick start

### Build from source

Needs Go 1.26 and Node.js with npm. The UI is embedded at build time, so build it first:

```bash
git clone https://github.com/ios9000/PGPulse_01.git
cd PGPulse_01
cd web && npm ci && npm run build && cd ..
go build -o pgpulse-server ./cmd/pgpulse-server
```

`scripts/build-release.sh <version>` builds the same thing for Linux and Windows (amd64) into `dist/`.

### Monitor one instance (live mode)

No config file and no storage database needed:

```bash
./pgpulse-server --target "postgres://pgpulse_monitor:PASSWORD@db-host:5432/postgres"
```

Then open <http://localhost:8989>.
- Live mode has no authentication, so the server listens on `127.0.0.1` only. To reach it from another machine, use an SSH tunnel or a reverse proxy, or pass `--allow-remote-no-auth` and accept that anyone who can reach the port has full access.
- Metrics stay in memory for 2 hours (`--history`).
- Live mode shows the monitoring dashboards only. Alerting, authentication, ML, RCA, remediation, playbooks and forecasting need persistent mode.

### Persistent mode (full feature set)

```bash
cp config.sample.yaml pgpulse.yml   # configs/pgpulse.example.yml is a fuller example
# edit pgpulse.yml: storage.dsn, instances, and the features you want (auth, alerting, ml, rca, ...)
./pgpulse-server --config pgpulse.yml
```

- **Listen address:** with a config file the server listens on `:8080` unless `server.listen` is set.
- **Authentication:** on by default when `storage.dsn` is set. The server refuses to start until `auth.jwt_secret` has at least 32 random characters (`openssl rand -base64 32`); the example secrets and the `changeme` admin password are rejected. With `auth.enabled: false` every request is served as `super_admin`, so the server listens on loopback only: an address without a host is narrowed to `127.0.0.1`, and any other host is refused unless `--allow-remote-no-auth` is given.
- **TLS:** plain HTTP is served on a loopback address only. To listen on any other address, set `server.tls_cert` and `server.tls_key` (PEM files; the server then speaks HTTPS only, TLS 1.2 or newer, and sends HSTS). If a reverse proxy terminates TLS in front of PGPulse, set `server.allow_insecure_http: true` or pass `--insecure-http` instead. Without one of these the server refuses to start on a non-loopback address.
- **Request limits:** request bodies are limited to 1 MiB (`server.max_body_bytes`); the CSV instance import accepts 8 MiB and 1000 rows per request (`server.bulk_import_max_body_bytes`, `server.bulk_import_max_rows`). Larger requests get `413`.
- **Storage:** PGPulse applies its own migrations to the `storage.dsn` database on startup.
- **Initial admin:** when auth is on and no users exist yet, the first start creates a `super_admin` from `auth.initial_admin` and logs `created initial admin user — change password immediately`.

### Docker Compose

Runs the server together with one TimescaleDB container, which holds PGPulse's storage and is also the first monitored instance. Needs Docker Compose 2.23.1 or newer.

```bash
cd deploy/docker
cp .env.example .env     # set the four values; the file explains each
docker compose up -d --build
```

Then open <http://localhost:8080> and sign in as `admin` with `PGPULSE_ADMIN_PASSWORD`.
- The container serves plain HTTP (`allow_insecure_http: true` in the `configs` block). Put a TLS-terminating reverse proxy in front of it, or mount a certificate and set `tls_cert` and `tls_key`, before exposing the port beyond your machine.
- Compose writes the server's config file from `.env`; there is no file to edit by hand. To change other settings, edit the `configs` block in `deploy/docker/docker-compose.yml`.
- Collectors connect as `pgpulse_monitor`, a `pg_monitor` role created on first start. OS metrics are off in this setup.
- Add your own servers under Administration → Instances, or in the `instances` list of the `configs` block.

### Command-line options

| Flag | Default | Meaning |
|---|---|---|
| `--target DSN` | | PostgreSQL connection string (live mode) |
| `--target-host`, `--target-port`, `--target-user`, `--target-password`, `--target-dbname` | –, `5432`, `pgpulse_monitor`, –, `postgres` | The same target as separate fields |
| `--listen ADDR:PORT` | `:8989` with `--target` | HTTP listen address. Loopback only while auth is off |
| `--history DURATION` | `2h` | In-memory retention in live mode |
| `--no-auth` | | Disable authentication. The server then listens on loopback only |
| `--allow-remote-no-auth` | | With auth off, allow a non-loopback listen address. Every request is served as `super_admin` |
| `--insecure-http` | | Allow plain HTTP on a non-loopback address, for a server behind a TLS-terminating reverse proxy. Same as `server.allow_insecure_http: true` |
| `--config PATH` | `pgpulse.yml` | Config file |

### PostgreSQL user

```sql
CREATE ROLE pgpulse_monitor LOGIN PASSWORD 'your_password';
GRANT pg_monitor TO pgpulse_monitor;
-- Optional, only for the opt-in SQL fallback (os_metrics.method: sql), which reads /proc with pg_read_file().
-- Both grants are needed; the same two also add the hostname and OS name to the server panel.
GRANT pg_read_server_files TO pgpulse_monitor;
GRANT EXECUTE ON FUNCTION pg_read_file(text) TO pgpulse_monitor;
-- Optional: cancel or terminate sessions from the UI
GRANT pg_signal_backend TO pgpulse_monitor;
```

PGPulse holds a bounded number of connections per monitored instance: the collector pool (`instances[].max_conns`, default 5), two connections per database for the per-database collectors, two for `pg_stat_statements` snapshots, and at most five for the API (a read pool of three and two dedicated connections). When the API connections are all in use, the request gets `503` with `Retry-After` instead of a new connection. As a backstop on the server side, cap the role, sized for the number of databases you monitor:

```sql
ALTER ROLE pgpulse_monitor CONNECTION LIMIT 20;
```

`pg_monitor` alone is enough for every PostgreSQL metric. With `os_metrics.method: sql` but without the two file-read grants PGPulse logs one warning per instance, reports no OS metrics over SQL, and checks again every 10 minutes, so a grant added later is picked up without a restart. The [conformance matrix](docs/conformance/README.md) records this for PostgreSQL 14 to 18.

OS metrics come from the Linux agent by default (`os_metrics.method: agent`): run `cmd/pgpulse-agent` on the database host and set the instance's `agent_url` and `agent_profile`. On a network address the agent serves HTTPS only and asks callers for a client certificate or a token; see [configs/pgpulse-agent.example.yml](configs/pgpulse-agent.example.yml). An instance without `agent_url` has no OS metrics, unless PostgreSQL runs on the same Linux machine as PGPulse, and the server logs a warning naming it. Where no agent can be installed, `os_metrics.method: sql` (or `os_metrics_method: sql` on one instance) opts in to reading `/proc` through PostgreSQL, which needs the two file-read grants above.

## Download

Prebuilt demo artifacts are attached to the [M15_01-demo release](https://github.com/ios9000/PGPulse_01/releases/tag/M15_01-demo):
- a Linux x86-64 server binary;
- a kit that provisions a single Ubuntu 24.04 VM with a primary, a replica, a chaos target and PGPulse. See [deploy/demo/README.md](deploy/demo/README.md).

Both are built from the tagged commit with `scripts/build-release.sh M15_01-demo`; the kit bundles that same binary
with the scripts from `deploy/demo/`.

## Architecture

```
cmd/pgpulse-server   one binary: orchestrator, storage, REST API, embedded UI, alerting, ML, RCA, remediation
cmd/pgpulse-agent    optional Linux agent that serves OS metrics from procfs over HTTP
internal/            collector, version, orchestrator, storage (+ migrations), api, auth, alert, ml, rca,
                     remediation, playbook, forecast, plans, settings, statements, cluster, agent, config, desktop
web/                 React + TypeScript + Tailwind CSS + Apache ECharts, embedded with go:embed
deploy/              Docker, demo VM kit, NSIS installer, systemd unit
```

How it runs:
- **Collection.** Each monitored instance gets its own collector goroutines and a small pgx pool. Collectors choose SQL by the detected PostgreSQL version.
- **Storage.** Metrics are written to PostgreSQL or TimescaleDB, or kept in memory in live mode.
- **Serving.** Dashboards read collected metrics from storage. Interactive features (EXPLAIN, session actions, playbook steps) connect to the monitored instance on demand.

Where to read more:
- [docs/CODEBASE_DIGEST.md](docs/CODEBASE_DIGEST.md): file inventory, interfaces, metric keys and API routes.
- [docs/save-points/LATEST.md](docs/save-points/LATEST.md): architecture snapshot and decision log.
- [docs/README.md](docs/README.md): index of all project documents.

## How it was built

PGPulse began in February 2026 as a Go rewrite of an older PHP activity monitor; that lineage is closed and archived under [docs/archive/pgam/](docs/archive/pgam/README.md).

**My role.** I set the requirements and made the architecture decisions, working through designs with Claude.ai.

**The code.** Claude Code wrote it: parallel agent teams in separate git worktrees for larger milestones, and single-agent sessions for smaller ones.

**Iteration documents.** Each iteration has a folder in [docs/iterations/](docs/iterations/). Most folders have a requirements document, a design, a team prompt and a session log. Checklists start at M8.

**Decisions** are recorded in four places:
- numbered decision tables in the save points;
- the decision sections of session logs;
- the "DO NOT RE-DISCUSS" list in every handoff;
- two formal ADRs (M14_03, M14_04).

**Save points.** [docs/save-points/](docs/save-points/) lets any new session resume from a known state.

**Testing.** The agents write and test the code, and the session logs record the build, vet, lint and test results. `make test` runs the tests with the race detector. On the Windows development machine they run without it, because cgo is not available there.

## Development

```bash
cd web && npm run build && npm run lint && npm run typecheck && cd ..
go build ./... && go vet ./...
go test ./cmd/... ./internal/...     # never ./... (it would scan web/node_modules)
golangci-lint run
```

`make build`, `make test` (with `-race`) and `make lint` wrap the Go steps. Integration tests are tagged `integration` and need Docker or `PGPULSE_TEST_DSN`.

## License

Copyright (c) 2026 PGPulse Project. All rights reserved.
