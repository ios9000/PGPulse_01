# Spec — Cluster Entity

**Milestone:** M17 — Cluster model + cross-tier RCA
**Status:** Draft for review
**Date:** 2026-12-25
**Build iteration:** C1 in `docs/iterations/M17_00_12252026_starting-plan/M17_00_plan.md`
**Prerequisite for:** `docs/specs/tier-adapter.md`, `docs/specs/patroni-adapter.md`, `docs/specs/app-attribution.md`

---

## 1. Goal

Make the cluster, not the instance, the entity PGPulse reasons about. Today every
row PGPulse stores belongs to one instance, and the HA layer is polled once per
instance that happens to carry a `patroni_url`. This spec defines:

1. The **cluster record**: what a cluster is, how it is declared, how it is
   discovered, and which instances, Patroni members, poolers and proxies hang off it.
2. The **member map**: how a name that arrives from outside (a Patroni member
   name, a hostname in an ingested event) resolves to a PGPulse instance.
3. **Cluster-scoped metrics**: a `cluster_id` column on `metrics` for series that
   describe the cluster and not one instance (decision 2 of the M17 plan, locked
   2026-12-25).
4. Where the per-instance `patroni_url` and `etcd_endpoints` settings move.
5. The **cluster timeline**: who owns it, what it merges, and its API.
6. How the fleet and server pages group by cluster.

## 2. Non-goals

- No logical-replication topologies. A cluster here is one physical replication
  group: one primary and its physical standbys, with or without Patroni.
- No sharding or multi-primary products (Citus, BDR). A Citus coordinator and
  each worker group are separate clusters if registered at all.
- No control. PGPulse does not switch over, restart or reconfigure anything
  through the cluster entity.
- No cluster-wide RCA in this spec. The schema leaves room for it (§7.5); the
  engine change belongs to the tier nodes and chains iteration (C7).
- No PgBouncer or HAProxy metric collection. This spec only registers those
  components on the cluster (§5.4); their collectors have their own spec.
- No change to the 27 instance collectors or to the rows they write.

## 3. Current state (what the code has today)

Checked against `master` at `ff0c7ad`.

| Area | Fact | Location |
|---|---|---|
| Cluster identity | None. There is no `clusters` table and no `cluster_id` anywhere. | `internal/storage/migrations/` |
| Instance record | `instances(id, name, dsn, host, port, enabled, source, max_conns, created_at, updated_at)`. | `006_instances.sql`, `internal/storage/instances.go` |
| HA settings | Per instance, in YAML only: `patroni_url`, `patroni_config`, `patroni_ctl_path`, `etcd_endpoints`, `etcd_ctl_path` on `InstanceConfig`. | `internal/config/config.go` |
| HA settings are lost for stored instances | YAML instances are seeded into `instances` without the HA fields. An instance added through the API runs with a config built from the stored record only, so it has no Patroni, etcd or agent settings. An instance that is also in the YAML file keeps them when the hot reload starts it (since 2026-12-26). | `cmd/pgpulse-server/main.go` (`seedInstancesFromConfig`), `internal/orchestrator/orchestrator.go` (`configForRecord`) |
| HA collection | `ClusterCollector` is appended to each instance's medium group. A three-member cluster configured on three instances is polled three times and stored under three `instance_id`s. | `internal/orchestrator/runner.go`, `internal/collector/cluster.go` |
| HA metric keys | Eight keys under `cluster.patroni.` and `cluster.etcd.`, all written with an `instance_id`. | `internal/metrickey/catalog.go` |
| Cluster name | `ClusterState.ClusterName` carries the Patroni scope. It is read and then dropped; nothing stores it. | `internal/cluster/patroni/rest.go`, `shell.go` |
| Member data | `ClusterMember` has `Name`, `Host`, `Port`, `Role`, `State`, `Timeline`, `Lag`, `Tags`. Only state, lag and counts are stored, as metrics. | `internal/cluster/patroni/provider.go` |
| HA in the API | `GET /instances/{id}/cluster` does not read stored metrics. It calls the instance's agent (`/metrics/cluster`) live and returns "not available" when there is no `agent_url`. | `internal/api/os.go` |
| Metric storage | `metrics(time, instance_id NOT NULL, metric, value, labels JSONB)`, hypertable when TimescaleDB is enabled. | `001_metrics.sql`, `002_timescaledb.sql` |
| Alerts and incidents | `alert_history.instance_id` and `rca_incidents.instance_id` are `NOT NULL`. Every incident records `ScopeLimitations: ["single-instance only"]`. | `004_alerts.sql`, `016_rca_incidents.sql`, `internal/rca/incident.go` |
| Pages | The fleet page is a flat list of instance cards. The server page has a `ClusterSection` fed by the live agent call above. | `web/src/pages/FleetOverview.tsx`, `web/src/pages/ServerDetail.tsx` |
| `internal/cluster` | Holds only the `patroni` and `etcd` provider packages. | `internal/cluster/` |

## 4. Concepts

| Term | Meaning |
|---|---|
| **Cluster** | One physical replication group. Has a stable text `id`, a `kind`, and optional Patroni and etcd connection settings. |
| **Kind** | `patroni` (HA managed by Patroni), `streaming` (primary and standbys, no HA manager PGPulse knows of). The list is closed. |
| **Member** | A PostgreSQL node of the cluster as the cluster's own tooling names it. For `patroni` clusters the member name is the Patroni member name. A member may or may not be a registered PGPulse instance. |
| **Member map** | The table that resolves a member name, hostname or alias to an `instance_id`. |
| **Component** | A non-PostgreSQL part of the cluster's access path that PGPulse registers by address: a PgBouncer, an HAProxy, a virtual IP or other fixed endpoint. |
| **Standalone instance** | An instance with no cluster (`instances.cluster_id IS NULL`). A single server needs no cluster record (confirmed 2026-12-25). |
| **Cluster-scoped row** | A metric or event that describes the cluster and has no single instance (`leader_count`, etcd quorum, an ingested UPS event). |

## 5. Data model

### 5.1 Migration

One migration, `NNN_clusters.sql`. `NNN` is the next free number when the pull
request is merged; `022_metric_naming_units.sql` is the last one on `master` and
the M17 hardening work takes numbers from 023, so no number is fixed here.

```sql
CREATE TABLE IF NOT EXISTS clusters (
    id           TEXT PRIMARY KEY CHECK (id ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
    name         TEXT        NOT NULL DEFAULT '',
    kind         TEXT        NOT NULL CHECK (kind IN ('patroni', 'streaming')),
    source       TEXT        NOT NULL DEFAULT 'manual'
                 CHECK (source IN ('config', 'manual', 'discovered')),
    patroni      JSONB       NOT NULL DEFAULT '{}',  -- {scope, urls[], profile, config, ctl_path}
    etcd         JSONB       NOT NULL DEFAULT '{}',  -- {endpoints[], profile, ctl_path}
    system_identifier TEXT,                          -- from pg_control_system(), see §6.2
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE instances
    ADD COLUMN IF NOT EXISTS cluster_id TEXT REFERENCES clusters(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS system_identifier TEXT;
CREATE INDEX IF NOT EXISTS idx_instances_cluster ON instances (cluster_id);

CREATE TABLE IF NOT EXISTS cluster_members (
    cluster_id   TEXT        NOT NULL REFERENCES clusters(id) ON DELETE CASCADE,
    name         TEXT        NOT NULL,   -- Patroni member name, or the instance id for kind 'streaming'
    instance_id  TEXT        REFERENCES instances(id) ON DELETE SET NULL,
    host         TEXT        NOT NULL DEFAULT '',
    port         INTEGER,
    aliases      TEXT[]      NOT NULL DEFAULT '{}',
    mapping      TEXT        NOT NULL DEFAULT 'auto'
                 CHECK (mapping IN ('auto', 'manual', 'unresolved')),
    last_role    TEXT,
    last_state   TEXT,
    first_seen   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster_id, name)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_cluster_members_instance
    ON cluster_members (instance_id) WHERE instance_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS cluster_components (
    id           BIGSERIAL PRIMARY KEY,
    cluster_id   TEXT        NOT NULL REFERENCES clusters(id) ON DELETE CASCADE,
    kind         TEXT        NOT NULL CHECK (kind IN ('pgbouncer', 'haproxy', 'endpoint')),
    name         TEXT        NOT NULL,
    host         TEXT        NOT NULL,
    port         INTEGER     NOT NULL,
    role         TEXT        NOT NULL DEFAULT ''   -- 'write', 'read', '' when not known
                 CHECK (role IN ('', 'write', 'read')),
    instance_id  TEXT        REFERENCES instances(id) ON DELETE SET NULL, -- set when it runs on a member's host
    settings     JSONB       NOT NULL DEFAULT '{}', -- collector connection settings, defined by the collectors spec
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (cluster_id, kind, name)
);

-- Collected HA transitions (§8.2). Ingested events live in ext_events (tier-adapter spec).
CREATE TABLE IF NOT EXISTS cluster_events (
    id           BIGSERIAL PRIMARY KEY,
    cluster_id   TEXT        NOT NULL,
    instance_id  TEXT,
    member       TEXT,
    tier         TEXT        NOT NULL,
    kind         TEXT        NOT NULL,
    severity     TEXT        NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    summary      TEXT        NOT NULL,
    at           TIMESTAMPTZ NOT NULL,
    attributes   JSONB       NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_cluster_events_cluster_time ON cluster_events (cluster_id, at DESC);

-- Cluster-scoped metrics (§5.3)
ALTER TABLE metrics ALTER COLUMN instance_id DROP NOT NULL;
ALTER TABLE metrics ADD COLUMN IF NOT EXISTS cluster_id TEXT;
CREATE INDEX IF NOT EXISTS idx_metrics_cluster_metric_time
    ON metrics (cluster_id, metric, time DESC) WHERE cluster_id IS NOT NULL;
```

Notes:

- `clusters.id` is immutable. It appears in adapter token scopes, in ingested
  items and in exported evidence, so a rename is a new cluster.
- `cluster_events.cluster_id` and `metrics.cluster_id` have no foreign key, for
  the reason given in `tier-adapter.md` §7.2: deleting a cluster must not delete
  evidence an incident review still points at. Orphaned rows age out by retention.
- An instance belongs to at most one cluster. The partial unique index on
  `cluster_members.instance_id` enforces the same on the member map.
- `patroni` and `etcd` are JSONB because their shape is the existing
  `PatroniConfig` and `ETCDConfig` structs, and because only the cluster runner
  reads them. They are never searched by SQL.
- The Patroni REST URLs and etcd endpoints are addresses the server connects to.
  They are validated on write (scheme `http` or `https`, host and port present,
  no user information in the URL) and may be set only with
  `instance_management`, the same trust level as an instance DSN.
- `profile` is the name of an entry in `connection_profiles`
  (`docs/specs/hardened-clients.md`). The files and secrets behind it stay in the
  YAML file: the table and the API carry the name only. The rules of that spec
  apply here too: a `profile` needs `https` addresses and excludes `config` and
  `ctl_path`.

**To verify in C1 on the conformance harness, with and without TimescaleDB:**
`ALTER COLUMN instance_id DROP NOT NULL` and `ADD COLUMN cluster_id` on a
hypertable that has compressed chunks. If dropping the constraint is refused on
compressed chunks in a supported TimescaleDB version, the fallback is to keep
`NOT NULL` and write the empty string for cluster-scoped rows, with every
instance-listing query filtering `instance_id <> ''`. The fallback is worse
(it is the pseudo-instance in a milder form) and is taken only if the first
form cannot be made to work.

### 5.2 Go types

New package `internal/cluster` (the directory exists and today holds only the
`patroni` and `etcd` provider packages):

```go
// internal/cluster/cluster.go

type Kind string // "patroni", "streaming"

type Cluster struct {
    ID               string
    Name             string
    Kind             Kind
    Source           string // "config", "manual", "discovered"
    Patroni          patroni.PatroniConfig
    Etcd             etcd.ETCDConfig
    SystemIdentifier string
    CreatedAt        time.Time
    UpdatedAt        time.Time
}

type Member struct {
    ClusterID  string
    Name       string
    InstanceID string // empty when the member is not a registered instance
    Host       string
    Port       int
    Aliases    []string
    Mapping    string // "auto", "manual", "unresolved"
    LastRole   string
    LastState  string
    FirstSeen  time.Time
    LastSeen   time.Time
}

type Component struct {
    ID         int64
    ClusterID  string
    Kind       string // "pgbouncer", "haproxy", "endpoint"
    Name       string
    Host       string
    Port       int
    Role       string
    InstanceID string
    Settings   map[string]any
}

// Store is implemented in internal/storage and injected in main.go.
type Store interface {
    ListClusters(ctx context.Context) ([]Cluster, error)
    GetCluster(ctx context.Context, id string) (*Cluster, error)
    CreateCluster(ctx context.Context, c Cluster) (*Cluster, error)
    UpdateCluster(ctx context.Context, c Cluster) (*Cluster, error)
    DeleteCluster(ctx context.Context, id string) error
    SeedCluster(ctx context.Context, c Cluster) error

    ListMembers(ctx context.Context, clusterID string) ([]Member, error)
    UpsertMember(ctx context.Context, m Member) error
    SetMemberInstance(ctx context.Context, clusterID, name, instanceID string) error

    ListComponents(ctx context.Context, clusterID string) ([]Component, error)
    PutComponent(ctx context.Context, c Component) (*Component, error)
    DeleteComponent(ctx context.Context, clusterID string, id int64) error

    ClusterOfInstance(ctx context.Context, instanceID string) (string, error)
    WriteEvents(ctx context.Context, events []Event) error
}
```

`internal/cluster` imports nothing from `internal/api`, `internal/auth` or
`internal/storage`. The PostgreSQL implementation (`internal/storage/clusters.go`)
imports `internal/cluster` for the types, as `internal/storage` already imports
the collector package for `MetricPoint`.

Two shared structs in `internal/collector/collector.go` gain one field each,
appended after the existing fields. This is a change to the shared interfaces
file and needs Team Lead coordination under `.claude/rules/code-style.md`:

```go
type MetricPoint struct {
    // existing fields unchanged
    ClusterID string // set for cluster-scoped points; see docs/specs/cluster-entity.md
}

type MetricQuery struct {
    // existing fields unchanged
    ClusterID string // when set, selects by cluster_id instead of instance_id
}
```

### 5.3 Cluster-scoped metrics

Rule for every row in `metrics`: **at least one of `instance_id` and
`cluster_id` is set.** The metric store's `Write` rejects a point with neither.

| Row | `instance_id` | `cluster_id` |
|---|---|---|
| Everything the 27 instance collectors write today | set | NULL (unchanged, no backfill) |
| Collected cluster-wide HA series (`cluster.patroni.leader_count`, `cluster.etcd.member_count`, …) | NULL | set |
| Collected per-member HA series (`cluster.patroni.member_lag_bytes`, …), label `member` | set when the member resolves, else NULL | set |
| Ingested sample whose `member` resolves to an instance | set | set |
| Ingested sample with no member, or an unresolved one | NULL | set |

Consequences:

- Queries by instance (`WHERE instance_id = $1`) are unchanged and keep using
  the existing indexes.
- A query that lists instances from `metrics` adds `instance_id IS NOT NULL`.
  No query in `internal/` or `cmd/` does that today (none selects distinct or
  grouped `instance_id` values from `metrics`); C1 re-checks before merging.
- Cluster queries use `WHERE cluster_id = $1 AND metric = $2` and the new
  partial index.
- To find the cluster of an instance-only row, join through
  `instances.cluster_id`. That gives the instance's current cluster, not the one
  it had when the row was written. Acceptable: moving an instance between
  clusters is rare and is recorded on the timeline (§8.2).
- Retention (`storage.retention_days`) deletes by time and needs no change.
- The metric naming standard (`docs/metric-naming.md`) is unaffected by the
  column. Which tier prefix a key carries and which column scopes its row are
  independent.

**Existing `cluster.*` history.** Rows already stored under an `instance_id`
are left alone and age out by retention. From the first start after the upgrade
the cluster runner (§7.1) writes the same keys with `cluster_id`. A chart over
the changeover reads both: the cluster page queries by `cluster_id` and, for
windows that begin before the upgrade, also by the member instances'
`instance_id` for the eight `cluster.*` keys, taking one instance's series.

**Consumers of `cluster.*` keys that assume an instance.** Alert rules are
evaluated per instance and `alert_history.instance_id` is `NOT NULL`. In C1 the
cluster runner evaluates cluster-scoped points against the alert evaluator with
the **current leader's** `instance_id` (or, when there is no leader, the first
member in name order that is a registered instance), and adds label
`cluster_id`. This keeps existing rules on `cluster.patroni.*` firing without a
schema change to alerts. A `cluster_id` column on `alert_history` and
`rca_incidents` is added by the iteration that first needs cluster-scoped
alerts and incidents (C7), not here.

## 6. Declaring and discovering clusters

### 6.1 Configuration

```yaml
clusters:
  - id: orders-prod
    name: Orders (production)
    kind: patroni
    patroni:
      scope: orders                      # optional; when set it must match what Patroni reports
      urls: ["https://db-01.dc1.example.internal:8008", "https://db-02.dc1.example.internal:8008"]
      profile: orders                    # entry in connection_profiles (CA, client certificate)
      # config, ctl_path                 # patronictl fallback, only without a profile
    etcd:
      endpoints: ["https://etcd-01.dc1.example.internal:2379"]
      profile: orders-etcd
      # ctl_path                         # etcdctl fallback, only without a profile
    members:                             # optional; overrides automatic mapping
      - name: pg-orders-1                # Patroni member name
        instance: orders-db-01
        aliases: ["db-01", "10.20.7.11"]
    components:
      - { kind: pgbouncer, name: pool-rw, host: db-vip.dc1.example.internal, port: 6432, role: write }
      - { kind: haproxy, name: lb, host: lb-01.dc1.example.internal, port: 5000, role: write }

instances:
  - id: orders-db-01
    dsn: "postgres://pgpulse_monitor@db-01.dc1.example.internal:5432/postgres"
    cluster: orders-prod
```

- Clusters follow the rule instances already follow: YAML entries are seeded
  into the database on startup and never overwrite a stored record. The
  database is the source of truth; `source` says where a record came from.
- `patroni.urls` is a list. The cluster runner tries them in order and uses the
  first that answers, so one unreachable member does not blind the cluster.
- `instances[].cluster` must name a declared cluster; an unknown id fails
  config validation.
- Config validation rejects a `patroni` cluster with neither `urls` nor
  `ctl_path`, an id that breaks the `clusters.id` pattern, and a duplicate id.

### 6.2 Discovery

Discovery fills in what the operator did not declare. A declared value always
wins and is never overwritten by a discovered one.

| What | How | Result |
|---|---|---|
| Members of a declared `patroni` cluster | Each successful Patroni poll returns `members[]` with name, host and port | Rows in `cluster_members`, `last_seen` updated; a member not seen for 30 days and not mapped to an instance is removed |
| Member to instance | Match the member's `(host, port)` against `instances.host` and `instances.port`, exact and case-insensitive; then against `aliases` | `mapping = auto` and `instance_id` set, or `mapping = unresolved` |
| Instance to cluster | A member that resolves to an instance with no cluster sets `instances.cluster_id` | The instance appears under the cluster with no config change |
| Patroni scope | The scope reported by Patroni, when `patroni.scope` is empty | Stored in `clusters.patroni.scope`; later polls that report another scope are refused and logged, and the cluster is marked `scope_mismatch` in the API |
| Physical identity | `SELECT system_identifier FROM pg_control_system()` once per connect, next to version detection | Stored in `instances.system_identifier` and, on first sight, in `clusters.system_identifier` |
| Members of a `streaming` cluster | The instances whose `cluster` names it. Standbys are confirmed by `pg_stat_wal_receiver` on the standby and `pg_stat_replication` on the primary, which the replication collectors already read | Rows in `cluster_members` with `name` = instance id |

Hostname matching is exact on purpose. Patroni may report an IP address where
the instance was registered by name, or the reverse. PGPulse does not resolve
DNS to bridge them: the member stays `unresolved`, the cluster page shows it
with a "map to instance" action, and the operator sets it once (`mapping =
manual`, never changed by discovery afterwards) or adds an alias.

`pg_control_system()` must be confirmed executable by a role that holds only
`pg_monitor` on PostgreSQL 14 to 18; this is a conformance check in C1. If it
is not, the identifier is left empty and nothing that follows depends on it.

The system identifier is evidence, not proof: a server restored from a base
backup of another keeps its identifier. It is used in two ways only:

1. **A guard.** An instance whose identifier differs from its cluster's is
   reported as `identity_mismatch` on the cluster and is not used for member
   resolution until an operator confirms it. This catches a DSN that points at
   the wrong server.
2. **A suggestion.** Instances with no cluster that share an identifier are
   listed by `GET /api/v1/clusters/suggestions`. Nothing is grouped
   automatically from the identifier alone.

### 6.3 Moving the per-instance HA settings

`patroni_url`, `patroni_profile`, `patroni_config`, `patroni_ctl_path`,
`etcd_endpoints`, `etcd_profile` and `etcd_ctl_path` on an instance are
deprecated and keep working for M17:

1. On load, an instance that has any of them and no `cluster:` logs one warning
   that names the replacement.
2. The server polls Patroni once through that instance's settings to learn the
   scope. Instances whose polls report the same scope **and** whose member lists
   share at least one member are placed in one cluster with
   `id = <scope, lowercased, characters outside [a-z0-9-] replaced by ->`,
   `kind = patroni`, `source = discovered`, `patroni.urls` = the union of their
   `patroni_url` values and `etcd.endpoints` = the union of their
   `etcd_endpoints`. The profile names are carried over; instances that name
   different profiles are not grouped, and a warning says the cluster must be
   declared. If that id is already taken by a different cluster, a numeric
   suffix is added.
3. From then on the cluster record is what is polled. The instance-level
   settings are ignored once the instance has a `cluster_id`, and
   `ClusterCollector` is no longer appended to the instance's medium group.
4. The fields are removed from `InstanceConfig` in the milestone after M17. The
   changelog entry for C1 says so.

An instance with only `etcd_endpoints` and no Patroni setting cannot be grouped
this way. It keeps the old per-instance collection and the warning says the
cluster must be declared.

This also closes the gap in §3: because the HA settings now live on a stored
cluster record, an instance added through the API or picked up by hot reload is
covered as soon as it has a `cluster_id`. The same gap for `agent_url` is not
addressed here (open question 5).

## 7. Collection

### 7.1 Cluster runner

The orchestrator gains one runner per enabled cluster, next to the instance
runners, started and stopped by the same hot reload that watches `instances`.

- It owns the Patroni and etcd providers for the cluster and runs
  `ClusterCollector` on the medium interval (default 60 s). It opens no
  PostgreSQL connection, so the limit of three connections per monitored
  instance is untouched.
- It writes points with `ClusterID` set and `InstanceID` set only for
  per-member series whose member resolves (§5.3).
- After each poll it updates the member map (§6.2) and compares the snapshot
  with the previous one to derive events (§8.2).
- A failed poll is logged and counted; the runner keeps the last good snapshot
  for comparison, so one missed poll does not produce a spurious "member left".

The Patroni collector defects listed in `patroni-adapter.md` §3 (the
`streaming` state mapping, `lag: "unknown"`, the `/history` field order) are
fixed in C3 before reconciliation is built (decision 4, locked 2026-12-25).
The cluster runner is written against the provider interface and does not
depend on the order of those two pieces of work.

### 7.2 What stays per instance

Everything else. The instance runners, their three interval groups, the
per-database runner and the OS path do not change. `InstanceContext` does not
gain a cluster field: a collector that needs to know its cluster is a cluster
collector.

### 7.3 The agent's cluster endpoint

`pgpulse-agent` has its own Patroni and etcd settings and serves
`/metrics/cluster`, which `GET /instances/{id}/cluster` calls live. Both stay
in M17 for compatibility. The server page stops using them (§10); the endpoint
is marked deprecated in the API documentation. Whether the agent keeps cluster
duties at all is open question 4.

## 8. Cluster timeline

### 8.1 Ownership and shape

`internal/cluster` owns the timeline. There is **no timeline table**: the
timeline is assembled at read time from the tables that already hold each kind
of fact, so nothing is stored twice and each source keeps its own retention.

```go
// internal/cluster/timeline.go

type Entry struct {
    At         time.Time  `json:"at"`
    Until      *time.Time `json:"until,omitempty"`
    Lane       string     `json:"lane"`
    Provenance string     `json:"provenance"`  // "collected" or "ingested"
    Kind       string     `json:"kind"`
    Severity   string     `json:"severity"`
    Member     string     `json:"member,omitempty"`
    InstanceID string     `json:"instance_id,omitempty"`
    Summary    string     `json:"summary"`
    Ref        string     `json:"ref"`
    // Ingested entries add adapter_id, source and link (tier-adapter spec §8).
}

type Source interface {
    Lane() string
    Entries(ctx context.Context, clusterID string, instanceIDs []string, from, to time.Time) ([]Entry, error)
}
```

Sources are registered in `main.go`. A source that fails returns its error to
the assembler, which returns the other lanes and lists the failed lane in
`unavailable_lanes`, so one broken source does not blank the page.

| Lane | Source | Reads | `ref` | Built in |
|---|---|---|---|---|
| tier lanes `patroni`, `etcd` | Collected HA transitions | `cluster_events` | `cluster_event:<id>` | C1 |
| `alerts` | PGPulse alerts of member instances | `alert_history` | `alert:<id>` | C1 |
| `incidents` | RCA incidents of member instances | `rca_incidents` | `rca_incident:<id>` | C1 |
| `settings` | Settings changes of member instances | settings snapshot diffs | `settings_diff:<instance>:<snapshot>` | C1 |
| one lane per ingested tier | Ingested events | `ext_events` | `ext_event:<id>` | C4 (tier-adapter spec) |

Lane names for tiers come from the single tier vocabulary in `tier-adapter.md`
§4. `alerts`, `incidents` and `settings` are lanes for PGPulse's own records
and are not tiers.

### 8.2 Collected events

Written by the cluster runner to `cluster_events` when two consecutive
snapshots differ. Kinds use the same names as the Patroni adapter contract
(`patroni-adapter.md` §5.3) wherever the meaning is the same, so the
reconciliation rules in that spec compare like with like.

| Kind | Tier | Severity | When |
|---|---|---|---|
| `patroni.member.state_changed` | patroni | info; warning when the new state is not `running` or `streaming` | A member's state differs from the previous snapshot |
| `patroni.member.role_changed` | patroni | warning | A member's role differs |
| `patroni.leader.lost` | patroni | critical | The previous snapshot had a leader and this one has none |
| `patroni.leader.acquired` | patroni | warning | The leader's member name differs from the previous snapshot's |
| `patroni.member.joined` / `patroni.member.left` | patroni | info / warning | A member name appears, or is absent for three consecutive polls |
| `patroni.timeline.changed` | patroni | warning | A member's timeline number increases |
| `etcd.member.unhealthy` | etcd | critical | An endpoint's health goes from healthy to unhealthy |
| `etcd.quorum.lost` | etcd | critical | Healthy members fall below a majority |
| `cluster.instance.assigned` / `cluster.instance.removed` | patroni or `replication` for kind `streaming` | info | An instance's `cluster_id` changes |

`at` is the time of the poll that saw the change. The real change happened
somewhere in the interval before it; the entry carries
`attributes.resolution_seconds` (the poll interval) and the page shows it. That
imprecision is the reason the external Patroni tool exists.

For a `streaming` cluster, a role change is a change in
`InstanceContext.IsRecovery` between two collection cycles. The instance runner
reads that flag every cycle but does not compare it with the previous value
today; C1 adds the comparison and writes `replication.role_changed` with tier
`replication`.

### 8.3 Retention

| Data | Default | Config key |
|---|---|---|
| `cluster_events` | 180 days | `clusters.events_retention_days` (a negative value keeps everything, as for `storage.retention_days`) |
| `cluster_members` | Rows not seen for 30 days with no `instance_id` | — |
| Cluster-scoped metrics | `storage.retention_days` | — |

The cleanup follows the retention worker pattern from M16 and the three workers
the hardening track adds: at startup and then on an interval.

## 9. API

All routes are under the authenticated group. Reads need `view_all`; writes
need `instance_management` (`super_admin` and `dba`), the permission that
already guards instance create, update and delete.

| Method | Path | Permission | Purpose |
|---|---|---|---|
| GET | `/api/v1/clusters` | `view_all` | List clusters with member count, current leader, worst member status and flags (`scope_mismatch`, `identity_mismatch`, unresolved member count) |
| GET | `/api/v1/clusters/suggestions` | `view_all` | Ungrouped instances that share a system identifier (§6.2) |
| GET | `/api/v1/clusters/{clusterId}` | `view_all` | One cluster with members and components. Patroni and etcd URLs are returned; they hold no credentials (§5.1) |
| POST | `/api/v1/clusters` | `instance_management` | Create |
| PUT | `/api/v1/clusters/{clusterId}` | `instance_management` | Change name, Patroni and etcd settings. `id` and `kind` cannot change |
| DELETE | `/api/v1/clusters/{clusterId}` | `instance_management` | Delete. Member instances become standalone; stored metrics and events stay until retention removes them |
| PUT | `/api/v1/clusters/{clusterId}/members/{name}` | `instance_management` | Map a member to an instance, clear the mapping, or set aliases |
| POST | `/api/v1/clusters/{clusterId}/components` | `instance_management` | Register a component |
| DELETE | `/api/v1/clusters/{clusterId}/components/{componentId}` | `instance_management` | Remove a component |
| GET | `/api/v1/clusters/{clusterId}/timeline` | `view_all` | Timeline (§8). Parameters: `from`, `to` (RFC 3339, window at most 7 days, default the last 6 hours), `lanes` (comma-separated), `min_severity`, `limit` (default 500, at most 2000). The response has `entries`, `truncated` and `unavailable_lanes` |
| GET | `/api/v1/clusters/{clusterId}/metrics/current` | `view_all` | Latest cluster-scoped points |
| GET | `/api/v1/clusters/{clusterId}/metrics/history` | `view_all` | Cluster-scoped series for one key and window |

Existing routes:

- `POST /instances`, `PUT /instances/{id}` and `POST /instances/bulk` accept an
  optional `cluster_id`. `GET /instances` and `GET /instances/{id}` return it.
- `GET /instances/{id}/cluster` is unchanged and deprecated (§7.3).

The two metrics routes return every label set as its own series. The instance
metrics routes return one value per key and drop labels today, which the plan
lists as its own piece of work (C2); the cluster routes are new and start
correct instead of inheriting that.

Every state-changing route above writes an audit record through the audit
table that security fix 7 introduces. If C1 merges before fix 7, the handlers
are written against the audit interface and the records start when the table
exists; C1 is not complete for the M17 exit criterion until they do.

Requests are validated with struct tags as the other handlers are. Errors
returned to the client are generic; a Patroni or etcd error text is logged, not
returned.

## 10. Frontend

| Page | Change |
|---|---|
| Fleet (`/fleet`, `FleetOverview.tsx`) | Instance cards are grouped under a cluster header: name, kind, leader, member count, worst status, and a link to the cluster page. Members are ordered leader first, then by name. Instances with no cluster come last under "Standalone". A cluster with unresolved members or a mismatch flag shows a warning marker on its header |
| Cluster (`/clusters/:clusterId`, new `ClusterDetail.tsx`) | Member table (name, instance link, role, state, timeline, lag, mapping, last seen) with the "map to instance" action for `instance_management`; components list; the timeline as lanes over a shared time axis with the severity filter; charts of cluster-scoped series |
| Server (`/servers/:id`, `ServerDetail.tsx`) | A line under the title naming the cluster and the instance's current role, linking to the cluster page. `ClusterSection` reads the cluster API instead of the live agent call and is hidden for a standalone instance |
| Administration | Cluster create, edit and delete beside instance management; the instance form gains a cluster selector |

Summaries and names that reach the page from Patroni, etcd or an adapter are
untrusted text and are rendered escaped.

## 11. What the other M17 specs take from this one

| Spec | Uses |
|---|---|
| `tier-adapter.md` | `clusters.id` as the scope of adapter tokens and the required `cluster_id` of every item; the member map for `member` resolution (order: instance id, member name, alias, instance name, host); `metrics.cluster_id` for samples; the `Source` interface to add the `ext_events` lanes to the timeline |
| `patroni-adapter.md` | `clusters.patroni.scope` for the `scope_mismatch` check; the member map keyed by Patroni member name; the collected event kinds in §8.2 for reconciliation |
| `app-attribution.md` | `cluster_components` to resolve a span's `server_address` that is a pooler or proxy to the cluster; `role` to pick the primary for a write endpoint |
| PgBouncer and HAProxy collectors spec (not yet written) | `cluster_components` rows as the targets to collect; `settings` for connection details; cluster-scoped rows for per-pool and per-backend series |

## 12. Test plan

**Unit (table-driven):**
- Config validation: unknown cluster on an instance, duplicate id, bad id
  pattern, `patroni` kind with no way to reach Patroni, URL with user information.
- Member resolution order and case handling; alias match; manual mapping not
  overwritten by discovery; unresolved member kept.
- Legacy grouping (§6.3): same scope with overlapping members grouped, same
  scope with disjoint members kept apart, id collision suffix.
- Snapshot comparison: each event kind in §8.2; a failed poll produces no
  event; `member.left` only after three absent polls.
- Metric store: a point with neither id rejected; cluster-scoped write and
  query; instance queries unaffected by cluster-scoped rows.
- Timeline assembly: ordering, window and limit, `truncated`, a failing source
  reported in `unavailable_lanes`.
- Alert evaluation of cluster-scoped points against the leader's instance id.

**Auth (per `.claude/rules/security.md`), for each new route:** unauthenticated
(401), expired token (401), valid token (200); and for each write route
`app_admin` and `roles_admin` (403), `dba` (200).

**Integration (`//go:build integration`, testcontainers, PG 14–18, with and
without TimescaleDB):** the migration applies on a fresh database and on one at
the previous migration, including a hypertable with compressed chunks (§5.1);
`pg_control_system()` under a role with only `pg_monitor`; cluster-scoped
insert and query; retention of `cluster_events`.

**Integration with Patroni (CI only):** a three-member Patroni and etcd cluster;
discovery fills the member map; a switchover produces `leader.acquired`,
`role_changed` and `timeline.changed` in `cluster_events` and on the timeline;
the cluster is polled once per interval, not once per member.

**Frontend:** fleet grouping with clusters, standalone instances and an
unresolved member; the cluster page timeline with an unavailable lane.

**Security checks:** the QA scan for SQL built by concatenation covers
`internal/storage/clusters.go` and the timeline sources; Patroni and etcd URLs
cannot carry credentials; no error text from a monitored system reaches a
response body.

## 13. Open questions

1. **Standalone instances.** *Decided 2026-12-25:* a standalone server gets
   no cluster record. There are no implicit one-member clusters; code that
   works per cluster (the timeline, cluster-scoped RCA in C7) must handle an
   instance whose `cluster_id` is NULL.
2. **Cascading and delayed standbys, and standbys in another data centre** are
   members like any other. Is a cluster-level notion of "site" needed in M17
   for chains such as a network partition between sites? Proposal: no; a
   `site` tag on the member can be added later without a schema change to
   `clusters`.
3. **Cluster-scoped alert rules.** §5.3 evaluates cluster-scoped points against
   the leader's instance so existing rules keep working. A rule that fires for
   a cluster as such needs `alert_history.cluster_id` and a change to the
   evaluator's key. Proposal: with C7, not before.
4. **The agent's Patroni and etcd duties.** With the cluster runner polling
   Patroni and etcd from the server, the agent's `/metrics/cluster` is a second
   path to the same data. Keep it as the path for networks where the server
   cannot reach Patroni's REST port, or remove it after M17?
5. **`agent_url` for stored instances.** The gap in §3 remains for the agent:
   an instance added through the API has no `agent_url`. It belongs with the
   instance record, not the cluster. Fix it in C1 while the instance form is
   being changed, or separately?
6. **Automatic grouping by system identifier.** §6.2 only suggests. Should a
   deployment be able to turn on automatic grouping when it knows it has no
   restored copies registered?
