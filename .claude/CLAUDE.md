# PGPulse

## ⚡ START HERE — Project Continuity

If you're starting a new session on this project, read in this order:

1. **This file** — project overview, stack, interfaces, rules
2. **Latest save point** → `docs/save-points/LATEST.md`
   Full project snapshot: architecture, decisions, codebase state, milestone status.
   If this file exists, it IS your comprehensive context. Start from there.
3. **Latest handoff** → most recent `docs/iterations/HANDOFF_*.md`
   What changed in the last iteration, what's next, known issues.
4. **Rules** → `.claude/rules/` directory
   - `code-style.md` — Go conventions, commit format
   - `architecture.md` — module boundaries, concurrency model
   - `security.md` — SQL injection prevention, auth requirements
   - `cloud-vm-security.md` — mandatory hardening for every cloud-hosted VM
   - `postgresql.md` — version gates, PG-specific conventions
   - `Chat_Transition_Process.md` — how context transfers between Claude.ai chats
   - `Save_Point_System.md` — how to create/restore project snapshots
5. **Roadmap** → `docs/roadmap.md` — milestone status; M16–M19 define the current direction
6. **Archive** → `docs/archive/pgam/` — historical PGAM lineage. Read-only; not a reference for new work.

> **DO NOT** make architecture decisions without checking the save point first.
> Decisions were already made. Check before re-deciding.

---

## Description
Fleet incident intelligence for PostgreSQL with cross-tier root cause analysis — the evidence
layer of a DBA agent system (PGPulse = evidence, DBPortal = execution with human approval).
Cluster timeline, tier collectors, alerting, ML-based anomaly detection, and cross-tier RCA.

## Stack
- Language: Go 1.26 (toolchain pinned in go.mod: go1.26.12)
- PG Driver: jackc/pgx v5 (5.13.0)
- HTTP: go-chi/chi v5 (5.2.5)
- JWT: golang-jwt/jwt v5 (5.2.2)
- Crypto: x/crypto (bcrypt)
- Storage: PostgreSQL + TimescaleDB (conditional)
- Config: koanf v2 (YAML + env vars)
- Logging: log/slog
- Testing: testing + testcontainers-go
- Linter: golangci-lint v2.10.1 (v2 config format)
- Frontend: React + TypeScript + Tailwind CSS + Apache ECharts 6 + React Router 7 (embedded via go:embed, M5)
- ML: gonum.org/v1/gonum (M8)
- Desktop: Wails v3 alpha.74 (build-tag gated `//go:build desktop`, M12)

## Agent Teams Configuration
This project uses Claude Code Agent Teams (in-process mode on Windows/Git Bash).

### Build & Test
Claude Code v2.1.63 — bash works on Windows. EINVAL temp path bug is FIXED.
Agents run go build, go test, golangci-lint, git commit directly.
No hybrid workflow needed.

All team prompts should include validation steps:
  cd web && npm run build && npm run lint && npm run typecheck && cd ..
  go mod tidy && go build ./... && go vet ./...
  go test -race ./cmd/... ./internal/... && golangci-lint run
Note: NEVER use `go test ./...` — it scans web/node_modules/ and fails.
Fix any issues before declaring done.

### Team Structure
- **Team Lead**: Reads this file + design.md, decomposes tasks, coordinates
- **Collector Agent**: internal/collector/*, internal/version/*, cmd/pgpulse-agent/
- **API & Security Agent**: internal/api/*, auth/*, alert/*, storage/*, migrations/*
- **QA & Review Agent**: *_test.go, .golangci.yml, CI config

### Module Ownership (DO NOT CROSS)
Each agent works ONLY in its owned directories. If work requires
cross-module changes, the Team Lead coordinates the handoff via
shared task list.

| Agent | Owns | Does NOT touch |
|-------|------|----------------|
| Collector | internal/collector/*, internal/version/*, internal/agent/*, internal/cluster/*, cmd/pgpulse-agent/ | internal/api/*, internal/auth/*, internal/storage/* |
| API & Security | internal/api/*, internal/auth/*, internal/alert/*, internal/storage/*, migrations/*, configs/* | internal/collector/*, internal/version/*, internal/agent/*, internal/cluster/* |
| QA & Review | *_test.go, .golangci.yml, testdata/, .github/workflows/ | Production code (only tests and CI) |

### Merge Rules
- All agents work in separate git worktrees
- Team Lead merges only after QA Agent confirms tests pass
- Merge order: version/interfaces → collector → storage → API → auth → QA tests

## Project Structure
- cmd/ — binary entrypoints (server + agent + icongen tool)
- internal/ — all business logic (collector, storage, api, auth, alert, config, orchestrator, version, desktop)
- internal/desktop/ — Wails v3 desktop shell (build-tag gated, M12)
- web/ — embedded frontend (React/TS/Tailwind/ECharts, complete as of M5, go:embed)
- migrations/ — SQL migrations embedded in internal/storage/migrations/
- deploy/ — Docker, Helm, systemd
- docs/ — documentation, iterations, save points; docs/archive/pgam/ holds the historical PGAM lineage
- docs/save-points/ — project snapshots for continuity and disaster recovery
- .claude/rules/ — development process rules

## Archive
- Historical PGAM lineage: docs/archive/pgam/ (see its README). The PGAM feature audit was never
  committed to this repository; it stays in Claude.ai project knowledge and is not needed for development.
- Collectors are documented by tier in docs/collectors.md (M16); do not add new "PGAM query #N" comments.

## Shared Interfaces

```go
// internal/collector/collector.go

type InstanceContext struct {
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
    Metric     string
    Labels     map[string]string
    Start      time.Time
    End        time.Time
    Limit      int
}

type Collector interface {
    Name() string
    Collect(ctx context.Context, conn *pgx.Conn, ic InstanceContext) ([]MetricPoint, error)
    Interval() time.Duration
}

type MetricStore interface {
    Write(ctx context.Context, points []MetricPoint) error
    Query(ctx context.Context, query MetricQuery) ([]MetricPoint, error)
    Close() error
}

type AlertEvaluator interface {
    Evaluate(ctx context.Context, metric string, value float64, labels map[string]string) error
}

// M7 — per-database analysis interfaces (append only — do NOT modify above)

// Queryer is the minimal SQL execution interface.
// Both *pgx.Conn and *pgxpool.Pool satisfy it natively.
// Use Queryer in DBCollectors to enable mock injection in unit tests.
type Queryer interface {
    Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
    QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DBCollector collects metrics for a single database.
// Dispatched once per discovered database per cycle by DBRunner.
// Parallel interface to Collector — DO NOT merge them.
type DBCollector interface {
    Name() string
    Interval() time.Duration
    CollectDB(ctx context.Context, q Queryer, dbName string, ic InstanceContext) ([]MetricPoint, error)
}
```

```go
// internal/auth/ (complete as of M5_07)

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
    // Token revocation and refresh rotation (security fix 9)
    SaveRefreshToken(ctx context.Context, tokenID string, userID int64, expiresAt time.Time) error
    ConsumeRefreshToken(ctx context.Context, tokenID string, userID int64) (RefreshUse, error)
    DeleteRefreshToken(ctx context.Context, tokenID string, userID int64) error
    RevokeTokens(ctx context.Context, userID int64) error
}

// JWT: HS256, access (24h) + refresh (7d, single-use, rotated on /auth/refresh)
// Revocation: users.token_version is embedded in tokens and checked by RequireAuth
//   through auth.SessionGuard (15s cache); refresh token ids live in auth_refresh_tokens
// RBAC — 4 roles:
//   super_admin: user_management + instance_management + alert_management + view_all + self_management
//   roles_admin: user_management + view_all + self_management
//   dba:         instance_management + alert_management + view_all + self_management
//   app_admin:   alert_management + view_all + self_management
// Rate limiting: 10 failed attempts / 15 min window on login
```

## Rules
- Code in English, comments in English
- All SQL must use parameterized queries (pgx named args) — NEVER string concatenation
- Every collector must handle PG version ranges via internal/version gate
- Commits in English: "feat: ...", "fix: ...", "docs: ...", "refactor: ..."
- Do not change architecture without agreement (discuss in Claude.ai first)
- No COPY TO PROGRAM — OS metrics via Go agent only
- Cloud-hosted VMs: follow `.claude/rules/cloud-vm-security.md`; never change what is exposed without the owner's explicit approval
- Monitoring user: pg_monitor role, never superuser
- Test against PG 14, 15, 16, 17 using testcontainers-go
- Design docs: always write full paths, never use "..." or abbreviations
- Design docs: never use XXXXXXXX or similar placeholders for dates — use real dates or omit the path until the date is known
- Iteration deliverables: prefix files with iteration ID (e.g. M4_01_requirements.md)
- All procfs/sysfs code (internal/agent/) MUST use `//go:build linux` with `//go:build !linux` stubs — dev machine is Windows, /proc does not exist

## Current Iteration
**M17 — Cluster model + cross-tier RCA (planning)**

Docs: docs/iterations/M17_00_12252026_starting-plan/
  - M17_00_plan.md (starting plan, approved 2026-12-25; its section 4.3 holds five locked decisions)
Specs: docs/specs/cluster-entity.md (draft, 2026-12-25), docs/specs/tier-adapter.md, docs/specs/app-attribution.md, docs/specs/patroni-adapter.md (drafts of 2026-11-04, revised 2026-12-25), docs/specs/hardened-clients.md (approved 2026-12-26)
Status: IN PROGRESS (hardening and specs in parallel)

### What Was Just Completed
M16 — Cut the anchor (completed 2026-12-25):
- PGAM lineage archived to docs/archive/pgam/, lineage comments stripped, collectors documented by tier (docs/collectors.md)
- Security review (docs/security/REVIEW-2026-11.md), vetting package (docs/security/VETTING.md), security fixes 1–6
- PG 18 in the conformance set (docs/conformance/)
- Metric naming standard (docs/metric-naming.md, internal/metrickey, migration 022)
- Metric retention worker (storage.retention_days), EXPLAIN ANALYZE side-effect guard
- Agent is the default OS metrics path; SQL path is opt-in
- Docker quick start and demo provisioning fixes
See: docs/roadmap.md, docs/CHANGELOG.md

### What's Next
M17 — cluster entity, PgBouncer and HAProxy collectors, tier-adapter endpoint, attribution, tier nodes
and chains, evidence export, the three unused retention settings, security fixes 7–13.
M18 and M19 are outlines until M17 meets its exit criteria. M12_02 is frozen; M15_02 is superseded by M18.
Next free migration number: 023.
See: docs/roadmap.md
