## [M17 cluster kit] — 2026-12-27 — checks before the first real deploy

### Changed
- `PG_VERSION` in `cluster.conf` must be 16. Other values were accepted before, but Ubuntu 24.04 has packages for 16 only, so the deploy failed later.
- The deploy stops when a machine already has a PostgreSQL cluster, for example from the provider's image, instead of failing on port 5432. It names the command that removes it.

### Fixed
- The audit of `store-01` lists the extensions of the `pgpulse` database, TimescaleDB among them.

---

## [M17 cluster kit] — 2026-12-27 — the PGPulse server and its metric store

It changes the setup kit in `deploy/demo/cluster/` and CI only, no PGPulse code.

### Added
- `deploy.sh all` installs `pgpulse-server` on `mon-01` as a hardened systemd service: user `pgpulse`, `127.0.0.1:8989` only, sign-in on, first admin with a generated password. The settings that had to be copied by hand are part of its configuration now.
- **A fourth VM, `store-01`**, with PostgreSQL and TimescaleDB as PGPulse's metric store. It accepts SSH and port 5432 from `mon-01` only and reaches nothing else. The firewall and proxy rules on `mon-01` name it, so the approval code changes. `cluster.conf` needs `STORE_IP`.
- `PGPULSE_SERVER_BIN` and `PGPULSE_SERVER_BIN_SHA256`, like those of the agent. For both programs `deploy.sh` also notices swapped files, and a server that was built without its web pages.
- CI offers the `linux/amd64` build of `pgpulse-server` for download next to the agent, with its SHA-256 in the summary of the run.
- The verification tests the server, the metric store and that metrics of every kind arrive from both nodes.

### Fixed
- The verification failed on "clock is synchronised" when a node had asked `mon-01` for the time before `mon-01` was ready, for example after a restart. It now asks again and waits up to 3 minutes.

---

## [M17 cluster kit] — 2026-12-26 — pgpulse-agent as a CI download

### Added
- CI offers the `linux/amd64` build of `pgpulse-agent` for download on every push to `master` and once a week, with its SHA-256 in the summary of the run. With it, `deploy/demo/cluster/deploy.sh` needs no Go on the workstation.

### Changed
- The kit's README recommends 6 to 8 GB of RAM for `mon-01`; 4 GB stay the minimum.

---

## [M17 hardened clients 4] — 2026-12-26 — the cluster kit is ready for PGPulse

Last of four parts of `docs/specs/hardened-clients.md`. It changes the setup kit in `deploy/demo/cluster/` only, no PGPulse code.

### Added
- **Port 9187 on the database nodes is open to `mon-01`**, for the new agents there. The approval code of the firewall rules changes with it.
- `pgpulse-agent` on both database nodes, with TLS. It answers only PGPulse's client certificate and refuses those of the cluster nodes. `deploy.sh all` builds it from the checkout, so the workstation needs Go, or a binary built elsewhere in `PGPULSE_AGENT_BIN` with its checksum in `PGPULSE_AGENT_BIN_SHA256`.
- A client certificate for PGPulse (client use only, no common name) and an etcd user `pgpulse` without a role. `mon-01` gets both, together with the connection settings to copy into the server's config file.
- The verification also tests the agents, everything PGPulse may and may not do with its own files, and that etcd refuses an alarm request without a login.
- The audit lists programs installed outside the package manager.

### Changed
- etcd 3.5.37 from the project's GitHub release replaces Ubuntu's 3.4.30, which is open to CVE-2026-33413. It is installed only if it matches the pinned checksum, and runs with its own system user and systemd unit. etcd 3.5 is maintained until July 2027.
- The kit is for amd64 machines only.
- `pki.sh` creates only what is missing, so an existing secrets directory gets the new certificate and password without a rotation.

### Fixed
- A second `deploy.sh all` waited for `pg-01` to be the primary and failed when it was not.
- `PGCLUSTER_SSH_KEY` was not used for the hop through the bastion, so the database nodes could not be reached with it.

---

## [M17 hardened clients 3] — 2026-12-26 — pgpulse-agent needs TLS and client authentication

Third of four parts of `docs/specs/hardened-clients.md`.

### Changed (breaking for every existing agent)
**An agent that runs today with the example configuration does not start after the upgrade.** It listened on `0.0.0.0:9187` over plain HTTP and answered anyone who could reach it.

- The agent refuses to listen on a network address without TLS and client authentication.
- Without `listen_addr` it listens on `127.0.0.1:9187` instead of `0.0.0.0:9187`.
- A missing or invalid config file stops the agent. Before, it logged a warning and ran with defaults.

### Upgrade notes for existing agents
Do this before you replace the agent binary. Until an agent runs again, its instance has no OS metrics; everything else is still collected.

1. Create a certificate for each agent that carries the address or name in `agent_url`, and a client certificate for PGPulse with the DNS name `pgpulse`, both from your own CA. Without a CA for clients, use a token instead: `openssl rand -hex 32`.
2. In the agent's file set `listen_addr` to the address on the private network, `tls_cert` and `tls_key`, and either `client_ca_file` with `allowed_clients: ["pgpulse"]` or `token_file`. `configs/pgpulse-agent.example.yml` shows all keys.
3. In the PGPulse server's file add a profile under `connection_profiles`, change `agent_url` to `https://` and set `agent_profile`.
4. Make key and token files inaccessible to other users (`chmod 640` or stricter) and readable for the service user.
5. Upgrade and restart the agent and the server. If the agent refuses PGPulse, the agent's log gives the reason.

To postpone this on a trusted network, set `allow_insecure_http: true` in the agent's file. The agent then runs as before and logs a warning at every start. An agent on the same host as PGPulse can keep plain HTTP on `127.0.0.1` without any of this.

### Added
- Agent settings `tls_cert`, `tls_key`, `client_ca_file`, `allowed_clients`, `token_file` and `allow_insecure_http`. With a client CA and a token file, a caller needs both. The agent does not start with `client_ca_file` and an empty `allowed_clients`, because the CA usually signs the certificates of other hosts too.
- `agent_profile` on an instance, and `token_file` in a connection profile, for the agent only.
- Certificate, key and token files are read again when they change. The agent accepts two tokens while one is being replaced.
- Adapter tokens (`pgpa_...`) are refused as agent tokens on both sides, at startup and when a file is read again.
- Refused requests are in the agent's log with the caller's address and the reason.

---

## [M17 hardened clients 2] — 2026-12-26 — the etcd client uses the v3 API

Second of four parts of `docs/specs/hardened-clients.md`. PGPulse can now read an etcd that requires a client certificate and a login and has the v2 API switched off.

### Added
- `etcd_profile` on an instance says which connection profile to use for its `etcd_endpoints`. A profile can hold `username` and `password_file`, for etcd only. The user needs no role: PGPulse lists members and reads status, and never reads a key.
- PGPulse signs in again when its token ends, when a member restarts and when the password file is replaced.
- The startup checks of `patroni_profile` apply here too. The server also does not start when a password has no `ca_file`, its file is accessible to every user on the host or does not hold exactly one line, or an `etcd_profile` is combined with `etcd_ctl_path`.
- The startup warning about plain HTTP to another host covers etcd addresses.

### Changed
- **etcd 3.4 or newer is needed**, with its v3 JSON gateway (on by default), for the server and for `pgpulse-agent`. The v2 API is no longer used. When the gateway is missing, the log says so.
- `etcd_endpoints` that contain a user name or password stop the server at startup. Use a profile with `username` and `password_file`.
- Endpoints are asked at the same time, so an unreachable member no longer delays the others.

### Fixed
- `cluster.etcd.leader_count` was always 0. It is now 1 when the cluster has a leader and 0 when it has none. When no endpoint can say who leads, and with `etcdctl` alone, there is no value and one warning in the log.

---

## [M17 hardened clients 1] — 2026-12-26 — connection profiles and the Patroni client

First of four parts of `docs/specs/hardened-clients.md`. PGPulse can now read a Patroni that requires TLS with a private CA and a client certificate.

### Added
- **`connection_profiles`** in the YAML file: a named CA (`ca_file`), client certificate (`cert_file`, `key_file`) and optional `server_name`. `patroni_profile` on an instance says which profile to use for its `patroni_url`.
- Files behind a profile are checked at startup and read again when they change, so a renewed certificate needs no restart. PGPulse logs a warning from 30 days before a certificate expires.
- The server does not start when a profile is unknown or incomplete, a file is missing or does not fit, the private key is accessible to every user on the host, the profile is used with an `http://` address, or it is combined with `patroni_config` or `patroni_ctl_path`. There is no option to skip certificate checks, and an unusable profile never turns into a connection without one.
- A warning at startup lists Patroni addresses that use plain HTTP to another host. They keep working.

### Changed (may stop the server from starting)
- A `patroni_url` that contains a user name or password is refused at startup. Patroni does not need the password for reads, and the address is written to the log when a connection fails. Remove the `user:password@` part.

### Fixed
- One member tag with a value that is not text, such as `clonefrom: true`, made PGPulse drop Patroni's whole answer, so the instance had no Patroni metrics.
- An instance from the YAML file that was unreachable at startup, or was disabled and enabled again, was started by the hot reload without the settings that exist only in the YAML file (agent, Patroni, etcd, intervals, database filters). It now keeps them.

---

## [M17 fix] — 2026-12-25 — instances added through the API are collected

### Fixed
- The server created the orchestrator without the instance store, so the 60-second hot reload never ran: an instance added, enabled, disabled or removed through the API or CSV import was saved but collection did not follow until the instance was also in the YAML file. `cmd/pgpulse-server/main.go` now passes the store. Found by the live DSN check for security fix 10.

---

## [M17 security fix 7] — 2026-12-25 — audit log and recorded approvals

Findings 4.1 and 4.2 of `docs/security/REVIEW-2026-11.md`, and the approval part of 2.2.

### Added
- **Audit log.** Every state-changing API request (anything but `GET`) is recorded in the new `audit_log` table: who (user ID, username, role), from which address, which route and path, and the outcome. One row is written before the handler runs and one after it. If the first row cannot be written the request is refused with `503 AUDIT_UNAVAILABLE`, so nothing changes without a record. Requests refused for lack of permission are recorded as `denied`.
- Handlers add what the route alone does not say: the session a cancel or terminate is aimed at (user, application, client address, query), the statement sent to `/explain` and to plan capture, the steps of a created or updated playbook, the tier and SQL hash of an executed step with who requested, approved and confirmed it, the account a user change is aimed at, and the host and port of a created or changed instance. Passwords and DSNs are never recorded.
- `GET /api/v1/audit-log` returns the log, newest first, for `super_admin` only. Filters: `username`, `action`, `instance_id`, `request_id`, `phase`, `result`, `from`, `to`; `limit` is capped at 500.
- The table is append-only: a trigger refuses `UPDATE`, `DELETE` and `TRUNCATE`, and no retention job touches it. It grows by two rows per state-changing request.
- The request log line now carries `user` and `role`.

### Changed (breaking for API clients that run playbook steps or kill sessions)
- **A dangerous playbook step needs a recorded approval from a second user.** `/request-approval` records the requester, `/approve` records the approver and a hash of the step's SQL, and refuses the requester with `403 SELF_APPROVAL`. `/execute` runs a dangerous step only when that record exists for the SQL pinned to the run. Before, such a step ran for any caller with `instance_management`, and `/approve` did nothing. A retry of a failed step needs a new approval.
- With one administrator, or with authentication off (every caller is the same user), dangerous steps can no longer run.
- `/confirm` is no longer a no-op: it records who confirmed the step's SQL, and `/execute` accepts that confirmation only from the same user. Sending `{"confirmed": true}` to `/execute` still works and is recorded the same way.
- `/request-approval`, `/approve`, `/confirm`, `/skip` and `/retry` answer `404` for an unknown run or step and `409` when the step is not in a state the action applies to. `/skip` no longer overwrites the result of a completed step.
- Run steps report `executed_by`. `confirmed_by` is set only when someone confirmed; migration 030 moves the old values, which held the executor, to `executed_by`.
- **Session cancel and terminate** refuse sessions that are not client backends (for example a walsender) and PGPulse's own connections (`application_name` starting with `pgpulse_`), unless a `super_admin` sends `{"force": true}`. Superuser sessions stay refused in every case. An optional `reason` in the body is kept in the audit log.
- Session cancel and terminate return errors as errors: `404` when the PID is not found, `502` when the lookup or the signal fails (`permission_denied` when the monitoring role may not signal the session). Before, all of these were `200` with `success: false`.

### Migration
- `030_audit_log.sql` creates `audit_log`, adds the approval and confirmation columns to `playbook_run_steps`, and drops `session_audit_log`, which no code ever wrote to. The number was reserved for this change while others are developed in parallel, so some numbers between 022 and 030 may stay unused. Each migration is applied by name when it is missing, so a gap, or a lower number that arrives later, is harmless.

### Not covered
- `/auth/login` and `/auth/refresh` are not in the audit log (they run before a user is known).
- In live mode and log-only mode there is no database: audit entries go to the server log, and `/audit-log` answers `503`.
- The playbook run wizard in the web UI does not show the new approval state or offer a `reason` field for session actions.

---

## [M17 security fix 9] — 2026-12-25 — sign-in tokens can be revoked

Fix 9 of `docs/security/REVIEW-2026-11.md` (finding 1.4).

### Changed (breaking: every user signs in again after the upgrade)
- **Tokens carry a version.** Each user has a `token_version` (migration `029_token_revocation.sql`), embedded in every access and refresh token and compared on every authenticated request and on `/auth/refresh`. A password change, an admin password reset, a role change, deactivation and deletion end the user's tokens at once instead of when they expire. Tokens issued before the upgrade carry no version and are refused, so everyone signs in once more.
- **Refresh tokens are single-use.** `/auth/refresh` now returns a new `refresh_token` together with the access token and the old one stops working. A refresh token presented again more than 10 seconds after its first use is treated as stolen: every token of that user is revoked and the event is logged. Within 10 seconds the second request is only refused, which is what two browser tabs racing look like.
- **Refresh tokens never share a key with access tokens.** With `auth.refresh_secret` empty, a separate refresh key is derived from `auth.jwt_secret`, so existing configs keep working and an access token is no longer accepted by `/auth/refresh`. A configured `auth.refresh_secret` must be at least 32 characters and different from `auth.jwt_secret`; startup fails otherwise.
- `/auth/refresh` checks the token's `type` claim.
- `PUT /auth/me/password` returns a new token pair, so the session that changed the password continues and all others end.
- API clients that call `/auth/refresh` must store the returned `refresh_token`. The web UI does.

### Added
- `POST /auth/logout` takes a `refresh_token` and forgets it. The web UI calls it on sign-out.
- Table `auth_refresh_tokens` holds the id and expiry of issued refresh tokens (no token material). Expired rows are removed at the next sign-in.

### Notes
- An authenticated request reads the user at most once per 15 seconds (in-memory cache). Changes made through the API apply to the next request; a change made by another server process or directly in the database is seen within 15 seconds.
- If the user cannot be read (storage down), authenticated requests get 503, not 401.
- Migration numbers 023 to 028 were reserved for the other M17 hardening pull requests, and most of them turned out to need no migration, so a gap stays before 029. Migrations apply in name order and are tracked by name, so the gap is harmless.

---

## [Security fix 10] — 2026-12-25 — instance DSNs are validated and raw errors stay in the log

Findings 5.2 and 5.5 of `docs/security/REVIEW-2026-11.md`.

### Changed (breaking for some API clients)
- **Instance DSNs sent through the API are validated** in create, update, CSV import and the connection test. Only `host`, `port`, `user`, `password`, `dbname` and `sslmode` are accepted; any other parameter (`sslrootcert`, `sslcert`, `sslkey`, `passfile`, `service`, `hostaddr`, `options`, `connect_timeout`, `application_name`, `target_session_attrs` and the rest) is refused with `400 invalid_dsn`, as are a missing host or user and a list of several hosts.
- **Unix-socket hosts are refused** unless the new `server.allow_unix_socket_dsn: true` is set.
- The DSN is stored in one canonical `postgres://` form rebuilt from the accepted parts, so a keyword/value DSN comes back as a URL. A DSN without a password no longer picks up `PGPASSWORD` from the PGPulse process environment; `~/.pgpass` still applies.
- **`POST /instances/{id}/test` returns a category** (`ok`, `unreachable`, `auth_failed`, `tls_failed`, `failed`) and a fixed short message in `error`, not the driver's error text.
- **API errors no longer carry driver, database or network error text.** Playbook, snapshot, notification-test and connection failures return a stable code and a short message; the detail goes to the server log with the request ID. Where a caller's own statement fails (`/explain`, plan capture, a playbook step) the answer is PostgreSQL's message and SQLSTATE for that statement and nothing else.

### Not changed
- Instances in the config file and DSNs already stored are not re-validated; the orchestrator connects to them as before.
- There is no allow-list of networks, so the connection test still shows a caller with `instance_mgmt` whether a host and port are reachable.

---

## [Security fix 13] — 2026-12-25 — pooled, capped API connections and a working statement timeout

Fix 13 of `docs/security/REVIEW-2026-11.md` (findings 7.2 and 7.3).

### Fixed
- **API reads no longer open a connection per request.** Wait events, long transactions, locks, progress, statements, replication and logical replication are served from a per-instance pool of at most 3 connections (`application_name=pgpulse_api`), created on first use and closed after 5 idle minutes.
- **Dedicated API connections are capped at 2 per instance.** Playbook steps, `/explain`, plan capture, settings snapshots, session cancel and terminate, the forecast queries and the per-database part of logical replication share that limit. The API can therefore hold at most 5 connections on a monitored instance, whatever the number of requests.
- **`503 instance_busy` with `Retry-After: 1`** when a request waits 3 seconds without getting a connection. Before, each request dialled the monitored server, so concurrent requests could use up its `max_connections`.
- **The 5-second statement timeout on dashboard reads takes effect.** It was set with `SET LOCAL` outside a transaction, which PostgreSQL ignores. It is now a startup parameter of the pooled connections, and a session-level `SET` on the per-database logical replication connections.

### Changed
- The per-database logical replication queries appear on the monitored server as `pgpulse_api`, not `pgpulse_logical_repl`.
- A slow dashboard query on a monitored instance is now cancelled after 5 seconds and the route answers 500, where it used to run as long as the HTTP request lived.

### Docs
- README: the connections PGPulse holds per instance, and `CONNECTION LIMIT` on the monitoring role as a backstop. `docs/security/VETTING.md` describes the new connection model.

### Not in this change
- The per-user rate limit for routes that reach a monitored instance (also suggested in 7.2) is left to the rate limiter work of fix 8.
- The collector pool default stays 5; `.claude/rules/security.md` still says 3.

---

## [Security fix 8] — 2026-12-25 — login rate limiter keyed on the real peer address

Fix 8 of `docs/security/REVIEW-2026-11.md` (finding 1.3).

### Changed (breaking for deployments behind a reverse proxy)
- **The login rate limit no longer believes `X-Forwarded-For` or `X-Real-IP` from any client.** The client address is the TCP peer unless the peer is listed in the new `server.trusted_proxies` (IP addresses or CIDR ranges, empty by default). A deployment behind nginx, HAProxy or a load balancer must list the proxy there; until it does, all users share the proxy's address and one limit of 10 failed logins per 15 minutes. The server logs one warning when a login arrives with forwarding headers and the list is empty.
- For a trusted proxy, `X-Forwarded-For` is read from the right and the first address that is not a trusted proxy is the client, so entries a client adds itself are ignored. A range that trusts every address (`0.0.0.0/0`, `::/0`) and entries that are not IP addresses stop the server at startup.
- IPv6 clients are limited per /64, not per address.

### Added
- **Per-username limit:** 50 failed logins per username in the window, counted across all addresses, applied to unknown usernames too. A correct login clears it. While a username is limited, the right password is refused as well, so a distributed attacker can lock an account out for the window; `auth.login_rate_limit.per_username: -1` turns the limit off.
- `auth.login_rate_limit` (`per_ip`, `per_username`, `window`), defaults 10, 50 and 15m.

### Fixed
- **Limiter memory is bounded.** Expired keys are swept at least once a minute while the limiter is in use, a key holds at most as many timestamps as its limit, and each limiter tracks at most 20,000 keys; beyond that, new keys share one counter instead of growing the table or pushing out existing counters.

### Not changed
- `/auth/refresh` is not rate-limited. Counters are in memory: they reset on restart and are not shared between servers.

---

## [Security fix 12] — 2026-12-25 — request limits, explicit server timeouts, optional TLS

Finding 7.1 of `docs/security/REVIEW-2026-11.md`.

### Changed (breaking for servers that listen on a non-loopback address)
- **Plain HTTP is served on loopback only.** A server whose `server.listen` is not a loopback address (`:8080` counts, it means all interfaces) refuses to start unless one of these is set: `server.tls_cert` with `server.tls_key`, or `server.allow_insecure_http: true` (the `--insecure-http` flag does the same) for a server behind a TLS-terminating reverse proxy. The error message names all three ways out. Docker Compose and the demo provisioning script set `allow_insecure_http: true`, so they start as before.
- **Request bodies are limited.** 1 MiB on every route (`server.max_body_bytes`); the CSV instance import takes 8 MiB (`server.bulk_import_max_body_bytes`) and at most 1000 rows per request (`server.bulk_import_max_rows`). A larger request gets `413` with code `body_too_large` or `too_many_rows`, and an import over either limit creates nothing.

### Added
- **Optional TLS.** With `server.tls_cert` and `server.tls_key` the server speaks HTTPS only (TLS 1.2 or newer, HTTP/2) and sends `Strict-Transport-Security`. The certificate is loaded at startup: a missing file or a mismatched key stops the server with an error. A renewed certificate needs a restart.
- `server.read_header_timeout` (10 s), `server.idle_timeout` (120 s) and `server.max_header_bytes` (64 KiB) are set explicitly; before, the first two fell back to `read_timeout` and the third to 1 MiB.

### Fixed
- Live mode without a config file ran with no read, write or shutdown timeout at all, because the defaults were applied only when a config file was loaded.
- The CSV import looped forever when the request body could not be read to the end (a dropped connection). It now answers `400`.

### Not covered
- The agent (`pgpulse-agent`) still serves plain HTTP without authentication.
- `PGPULSE_SERVER_*` environment overrides do not reach settings whose name contains an underscore (`tls_cert`, `allow_insecure_http`, and older ones such as `log_level`); set them in the config file.

---

## [Security fix 11] — 2026-12-25 — dependency upgrades and vulnerability scans in CI

Fix 11 of `docs/security/REVIEW-2026-11.md` (finding 6.1).

### Changed
- **Go 1.26, toolchain pinned to go1.26.12** (`go.mod`). The review asked for the latest patch of the 1.25 line, but that line no longer receives fixes: on go1.25.14, its last release, `govulncheck` still reports standard-library vulnerabilities reachable from PGPulse (`net/http`, `crypto/x509`, `crypto/tls`), all fixed only in 1.26. Building from source now needs Go 1.26; the Docker builder image is `golang:1.26-alpine`.
- **pgx v5.8.0 → v5.13.0** (fixes GO-2026-5004, SQL injection through placeholder confusion with dollar-quoted strings) and **`golang.org/x/text` v0.34.0 → v0.45.0** (GO-2026-5970, GO-2026-6629). `puddle` and `x/sync` move with them.
- **React Router 6 → 7.18.8.** The review expected a fix inside version 6; advisories published since (open redirects, a ReDoS in route matching) are fixed only in 7.18.3 and later. No source change was needed: the app uses `BrowserRouter` through `react-router-dom`, which version 7 still provides.
- **Apache ECharts 5.6 → 6.1.0** (cross-site scripting advisory). Charts are drawn with the project's own themes and look the same before and after.
- Frontend build tooling was moved to patched versions within its current major versions (`vite`, `cross-spawn` and others).

### Added
- **CI scans.** `govulncheck` (fails on a vulnerability PGPulse code can reach) and `npm audit --omit=dev` (fails on any advisory in a package shipped in the UI) run on every push and pull request and weekly. A standard-library finding means the `toolchain` line in `go.mod` needs the next patch release.

### Fixed
- Tooltips built as HTML strings (RCA causal graph, query detail panel) escape the values they interpolate.
- `internal/alert` integration tests wait for PostgreSQL to accept connections before connecting.

### Known limits
- Go 1.26 stops receiving fixes when Go 1.28 is released (expected February 2027); the weekly scan will start failing on the standard library then, and the fix is to move the Go line again.
- `npm audit` still reports five advisories in test tooling (`vitest`, `jsdom`) that need major upgrades. They are not shipped in the binary and are not scanned in CI.

---

## [M17 retention] — 2026-12-25 — the three remaining retention settings delete old rows

### Fixed
- `settings_snapshot.retention_days`, `rca.retention_days` and `playbooks.run_retention_days` were read from the config but nothing used them, so settings snapshots, RCA incidents and playbook runs were never deleted. Each now has a cleanup that runs once at startup and then every hour. A negative value keeps everything.
- **Settings snapshots:** snapshots older than the setting are deleted, except the newest snapshot of each instance, which is always kept. The default is now 90 days (the setting had no default before).
- **RCA incidents:** incidents created before the cutoff are deleted. The cleanup runs only while `rca.enabled` is true.
- **Playbook runs:** a finished run is deleted by its completion time. A run that never finished is deleted once it has not been updated for the retention period; before, the unused cleanup would have kept abandoned runs forever. Step records go with their run. The cleanup runs only while `playbooks.enabled` is true.

### Upgrade note
- **The first start after the upgrade deletes settings snapshots, RCA incidents and playbook runs older than 90 days** unless the settings say otherwise. To keep older rows, raise the values before upgrading, or set them to `-1`.
- A recommendation that was raised from an RCA incident keeps that incident's id after the incident is deleted, so its link to the incident stops resolving.

---

## [M16 complete] — 2026-12-25 — Cut the anchor is closed

All M16 items in `docs/roadmap.md` are done; the entries below this one describe them. Not verified in the repository and carried into M17: the demo provisioning fix on a fresh VM, and the agent OS metrics path against a live server. The starting plan for M17, approved on 2026-12-25, is in `docs/iterations/M17_00_12252026_starting-plan/M17_00_plan.md`. `docs/CODEBASE_DIGEST.md` is brought up to master `ff0c7ad`, and the M16 save point is `docs/save-points/SAVEPOINT_M16_20261225.md` (also `LATEST.md`).

---

## [M16 agent default] — 2026-12-25 — the agent is the default OS metrics path

### Changed (breaking for deployments that relied on the old default)
- **`os_metrics.method` now defaults to `agent`.** OS metrics over SQL (`pg_read_file()` on `/proc`) run only where `os_metrics.method: sql` or an instance's `os_metrics_method: sql` is written in the config. A deployment that never set the method and has no agent loses OS metrics after the upgrade until it sets `agent_url` or opts in to `sql`; the server logs a warning naming each such instance.
- **One OS path per instance.** `sql` no longer also scrapes an agent when `agent_url` is set, and `disabled` no longer collects from an agent or from local `/proc`.
- An unknown `os_metrics.method` or `os_metrics_method` value stops the server at startup instead of silently collecting nothing.

### Docs and configuration
- Example configs, README, `docs/security/VETTING.md`, `docs/collectors.md` and the desktop setup guide describe `agent` as the default and `sql` as the opt-in fallback.
- `storage.use_timescaledb`: the example configs and Docker Compose keep `true` and now say it needs the extension; `configs/pgpulse.yml` keeps `false` and is marked as a plain-PostgreSQL development config; the desktop setup guide no longer claims the built-in default is `true` (it is `false`).

---

## [M16 metric naming] — 2026-12-24 — one naming standard for metric keys

The standard is in `docs/metric-naming.md`: the tier comes first (`pg.`, `os.`, `cluster.`), and the last segment carries its unit in one spelling. This closes the naming question parked in MW_01.

### Changed (breaking for API clients that list keys)
- **Nine keys are renamed.** `pg.cache.hit_ratio` is now `pg.cache.hit_pct` (the value is 0 to 100); `os.disk.read_bytes_per_sec` and `os.disk.write_bytes_per_sec` end in `_per_second`; `pg.db.vacuum.autovacuum_age_sec` and `autoanalyze_age_sec` end in `_seconds`; `pg.io.read_time`, `write_time`, `extend_time` and `fsync_time` end in `_time_ms`.
- Migration `022_metric_naming_units.sql` renames the keys in stored metrics, alert rules, alert history, ML baselines, recommendations, RCA incidents and playbook trigger bindings, and moves leftover `pg.os.*` and `pg.cluster.*` rows to `os.*` and `cluster.*`. It runs on the first start after the upgrade; on a large `metrics` table that start takes longer.
- A retired key still works in requests: the metrics, history and forecast endpoints, alert rules, RCA analyze and the playbook resolver translate it. `/metrics/history` answers under the name that was asked for. `/metrics/current` lists current names only.
- `ml.metrics[].key` is translated on load, including keys written without `pg.`.
- The server detail page shows "Blocked Sessions" in place of "Active Transactions", and the connection chart shows total connections; no collector stores the active and idle counts or an active transaction count as separate keys.

### Added
- `pg.server.version_num`, from which the fleet and server pages show the PostgreSQL version.
- `internal/metrickey`: the catalog of stored keys and the rename table. Its tests fail when a collector stores a key outside the catalog or when any other code, including the frontend, refers to a key no collector stores.

### Fixed
- **Built-in alert rules that could not fire.** Cache hit ratio compared a 0-to-100 value with 0.90, commit ratio with 0.95, and table bloat compared a size ratio with 50 and 80. The thresholds are now 90, 95, 2 and 5. Migration 022 corrects a stored threshold only where it was still the shipped value. Expect these rules to start firing where the condition is real.
- **Per-database page:** table size, bloat, index usage, unused indexes, sequences, function timings and the unlogged and partition counts were read under keys nobody stores and stayed empty. Each series is also counted once instead of once per collection cycle.
- **Built-in playbooks** were bound to metric keys nobody stores, so an alert never resolved to one. The WAL archiving playbook keeps its hook and root-cause bindings only, because no collector stores an archiver failure count.
- **ML defaults and the example configuration** named keys without `pg.` (`cache.hit_ratio`, `connections.active`), which matched no stored data.
- Fleet cards and the key metrics row read connections, maximum connections and replication lag under keys nobody stores. The OS memory chart no longer asks for cached and buffers series that are not collected.

---

## [M16 forecast and deployment fixes] — 2026-12-24 — maintenance forecasts receive data; Docker quick start works

### Fixed
- **Maintenance ETA:** the tracker read `progress.*` while collectors store `pg.progress.*`, so no running operation was ever tracked. It now reads the stored keys, takes the table from the `table_name` label, looks back 150s instead of 30s (progress collectors run every 60s, so an operation used to drop out of view between two collections) and keeps one sample per collection.
- **Maintenance need forecasts:** the evaluator filtered on `datname` and `relname`, labels the per-database collectors do not write. It now filters on `database`, `schema` and `table` and reads history oldest first. Reindex forecasts convert the collector's bloat ratio (actual over expected size) to a fraction before comparing it with the 0.40 threshold.
- **Docker (`deploy/docker`):** the builder image is `golang:1.25` to match `go.mod`, a frontend stage builds `web/dist`, and the server runs as a non-root user. Compose renders the server configuration from `deploy/docker/.env` (template `.env.example`: `POSTGRES_PASSWORD`, `PGPULSE_MONITOR_PASSWORD`, `PGPULSE_JWT_SECRET`, `PGPULSE_ADMIN_PASSWORD`), waits for a healthy database and creates a `pgpulse_monitor` role with `pg_monitor` for the collectors.
- **Demo kit (`deploy/demo`):** `provision.sh` writes `auth.initial_admin`, the key the server reads, instead of `auth.seed_admin`.
## [M16] — 2026-12-24 — `EXPLAIN ANALYZE` no longer calls functions with side effects

Closes the limitation left by security fix 4 (finding 3.2 of `docs/security/REVIEW-2026-11.md`).

### Changed
- `POST /instances/{id}/explain` with `analyze: true` refuses a query that reaches a `VOLATILE` function, with `400 side_effect_function` and the function names. This covers `pg_terminate_backend`, `pg_reload_conf`, `pg_read_file`, `dblink` and any other function PostgreSQL allows to have side effects, which the read-only transaction did not stop. Without `analyze` the query is not executed, so the plan is still returned.
- The check lets PostgreSQL parse the query: it creates a temporary view over it in a transaction that is rolled back and reads the functions from the stored parse tree. It sees functions behind operators, aggregates and views the query selects from. Each `analyze` request therefore uses one transaction ID on the monitored server.
- `random`, `clock_timestamp`, `timeofday`, `gen_random_uuid`, `random_normal`, `uuidv4` and `uuidv7` stay allowed.
- On a standby, or when the monitoring role has no `TEMP` privilege on the database, the view cannot be created. There the query text is searched for the name of every volatile function. This refuses more than necessary (a column or string with such a name is enough) and does not see operators or views.

### Known limitation
- A function declared `STABLE` or `IMMUTABLE` that has side effects anyway is not detected, nor is a call made inside another function's body, by a row-level security policy or through a foreign table. All of these need an object that already exists on the monitored server; `/explain` cannot create one.
- A query that selects from a non-system view built on a volatile function is refused with `analyze`. `pg_stat_statements` is such a view.

---

## [M16 metric retention] — 2026-12-24 — `storage.retention_days` deletes old metrics

### Fixed
- `storage.retention_days` was read from the config but nothing used it, so the `metrics` table grew without limit. The server now deletes metric data older than the setting, once at startup and then every hour.
- On a TimescaleDB hypertable, chunks that are entirely older than the cutoff are dropped and the rest of the boundary chunk is deleted. On plain PostgreSQL, rows are deleted in batches of 50,000.

### Upgrade note
- **The first start after the upgrade deletes every metric point older than `storage.retention_days` (default 30).** To keep older data, raise the value before upgrading, or set it to `-1` to keep everything.
- On plain PostgreSQL the deleted space is reused after autovacuum but is not returned to the operating system.

---

## [M16 security fix 6] — 2026-12-18 — secrets redacted in settings snapshots

Finding 5.1 of `docs/security/REVIEW-2026-11.md`.

### Changed
- **Six settings are withheld from settings snapshots:** `primary_conninfo`, `ssl_passphrase_command`, `archive_command`, `restore_command`, `archive_cleanup_command` and `recovery_end_command`. They are stored and returned as `<redacted FINGERPRINT>` for every role; an empty value stays empty. Passwords inside other values are masked.
- Diffs still report that a redacted setting changed, because equal values give equal fingerprints. The fingerprint is an HMAC with a key kept in the metadata database (migration `021_settings_redaction.sql`).
- The first start after the upgrade rewrites the snapshots already stored. Old values may remain in backups of the metadata database, so rotate any replication password that was captured.

---

## [M16 security fix 5] — 2026-12-18 — database names can no longer change the connection

Finding 3.3 of `docs/security/REVIEW-2026-11.md`.

### Fixed
- Connections to another database on a monitored server are built from the parsed DSN instead of by editing its text. A database name that contained extra keywords, such as `x host=…`, could send the monitoring credentials to another host. Names that are empty, longer than 63 bytes or contain a NUL byte are refused.

---

## [M16 security fix 4] — 2026-12-18 — read-only `/explain`

Finding 3.2 of `docs/security/REVIEW-2026-11.md`.

### Changed
- `POST /instances/{id}/explain` accepts only statements that start with `SELECT`, `WITH`, `VALUES` or `TABLE`. Anything else gets `400 statement_not_allowed` before a connection is opened.
- The statement runs in a read-only transaction that is always rolled back, with `statement_timeout` 30s and `lock_timeout` 5s.
- Each request is logged with user, instance, database, options and query text.

### Known limitation
- With `analyze: true`, a `SELECT` can still call a function whose effects are outside the transaction, such as `pg_terminate_backend`.

---

## [M16 security fix 3] — 2026-12-18 — playbook safety tiers enforced

Findings 3.1, 2.2 and 3.4 of `docs/security/REVIEW-2026-11.md`.

### Changed (breaking)
- **Every playbook mutation needs `instance_management`** (`dba`, `super_admin`). `app_admin` can no longer create or edit playbooks, and `roles_admin` can no longer promote or delete them.
- **Remediate and dangerous steps need `instance_management` and `confirmed: true`.** Diagnostic steps stay open to every role and run in a read-only transaction.
- **Only `stable` playbooks run**, and each run executes the steps as they were when it started. Editing or deprecating a playbook stops its runs in progress with `409`.
- **Runs in progress during the upgrade cannot continue.** Abandon them and start again.
- Built-in playbooks are read-only, and `is_builtin` is ignored in the request body.

### Fixed
- An unknown safety tier skipped every execution gate. Unknown tiers are now refused on write, by a database constraint and at execution. Migration `020_playbook_safety.sql` moves existing steps with an unknown tier to `dangerous`.

---

## [M16 security fix 2] — 2026-12-18 — administrator accounts protected

Finding 2.1 of `docs/security/REVIEW-2026-11.md`.

### Changed
- Only a `super_admin` can update, deactivate, delete or reset the password of a `super_admin` or `roles_admin` account. Other callers get `403`. A `roles_admin` changes their own password with `PUT /auth/me/password`.
- Updating or deleting an unknown user returns `404`.

### Fixed
- At least one active `super_admin` always remains, also when two requests arrive at the same moment.

---

## [M16 security fix 1] — 2026-12-18 — fail-closed authentication

Findings 1.1 and 1.2 of `docs/security/REVIEW-2026-11.md`.

### Changed (breaking)
- **Auth is on by default when `storage.dsn` is set.** A config with storage and no `auth.enabled` key now needs `auth.jwt_secret` (and `auth.initial_admin` for the first start). To keep running without auth, set `auth.enabled: false` or pass `--no-auth`.
- **With auth off the server listens on loopback only.** An address without a host (`:8989`, `:8080`) is narrowed to `127.0.0.1` with a warning. Any other host is refused at startup unless the new `--allow-remote-no-auth` flag is given. This applies to live mode (`--target`), which cannot have auth.
- **Example secrets are rejected.** Startup fails when `auth.jwt_secret` or `auth.refresh_secret` is one of the published example values, or when `auth.initial_admin.password` is `changeme`, `CHANGE_ME` or `change-me`. The first start also refuses an empty initial admin username or password.
- The shipped configs (`pgpulse.yml`, `configs/pgpulse.example.yml`, `config.sample.yaml`, the desktop examples) have `auth.enabled: true` with empty secrets to fill in.

### Added
- Startup warning when the `admin` account, or the account named in `auth.initial_admin`, still has one of the example passwords.

---

## [M16] — 2026-12-18 — docs: roadmap commitment and M16 scope

### Changed
- Roadmap: M16 and M17 are committed; M18 and M19 are outlines whose scope is confirmed at M17 exit.
- Roadmap: M16 gains a status column, the first group of security fixes (1–6) from `docs/security/REVIEW-2026-11.md`, the maintenance ETA tracker key mismatch, and the Docker and demo provisioning defects. M17 gains the second group of security fixes (7–13).

---

## [M16_S2] — 2026-11-04 — docs: reframe around the fleet product

### Changed
- Project direction documented as a fleet incident-intelligence system with cross-tier RCA, product form a DBA agent system (PGPulse = evidence layer, DBPortal = execution with human approval). New "Direction" section in the README; problem statement in the development strategy rewritten around the fleet product; the PGAM-rewrite header line and the 76-query preservation row removed.
- Roadmap: M15_02 marked superseded by M18; M12_02, M9 and M10 retired (Windows build frozen, reports → incident evidence export, polish → per-milestone exit criteria); M16 Cut the anchor, M17 Cluster model + cross-tier RCA, M18 Operation forecasting and M19 Agent loop defined.
- `docs/legacy/` moved to `docs/archive/pgam/` with a README marking it historical. `.claude/CLAUDE.md`, `docs/README.md`, `docs/RESTORE_CONTEXT.md` and the strategy doc updated for the move; the "Legacy Reference" sections became "Archive".
- Metric naming standardization un-parked: the MW_01 handoff rule "do NOT rename keys until then" replaced by a note that standardization is M16 work.

### Added
- `scripts/check-doc-links.sh` — fails on broken relative links in `docs/` and `README.md`.

---

## [MH_01] — 2026-09-29 — chore: repository hygiene

### Changed
- Rewrote git history with git-filter-repo to remove committed binaries and tarballs, personal Claude Code settings files, the demo-server address and SSH login, and the links to the legacy repository. All commit SHAs changed.
- Moved the Linux server binary and the demo kit to the `M15_01-demo` GitHub release. Build outputs and `*.tar.gz` are ignored, and release builds use `-trimpath`.
- Configs and docs use `CHANGE_ME` for passwords. The demo scripts read `MONITOR_PASS`, `REPL_PASS` and `ADMIN_PASS` from the environment, and docker-compose reads `POSTGRES_PASSWORD`. The demo VM is `demo.example.com`.
- License: "All rights reserved" in the README, the Windows installer and the desktop READMEs, replacing the MIT text.
- Moved the personal `env` settings out of `.claude/settings.json`. `.claude/settings.local.json` and `*.old` are ignored.
- Rewrote the README from the code and merged `README.txt` into it. Added `docs/README.md` as a docs index. `scripts/build-release.sh` now packs `README.md`.

### Fixed
- Broken references in `.claude/CLAUDE.md`, `.claude/rules/codebase-digest-rules.md`, the development strategy, the roadmap and the desktop guides.

---

## [M15_01] — 2026-03-28 — Maintenance Operation Forecasting (ETA + Need Forecasting)

### Added
- **`internal/forecast/` package** — new domain package for maintenance operation tracking, ETA estimation, and predictive need forecasting
- **OperationTracker** — background goroutine that detects start/end of VACUUM, ANALYZE, REINDEX CONCURRENTLY, and BASEBACKUP via progress metrics; debounce gate (MissedPolls >= 2); REINDEX identification via `pg_stat_activity.query` substring match; ring buffer for WMA samples
- **ETACalculator** — stateless per-request WMA-based ETA computation; minimum samples gate (`eta_min_samples`, default 4); confidence classification (high/medium/estimating/stalled); stall detection when rate <= 0
- **NeedEvaluator** — background goroutine on 5-minute ticker; queries dead_tuples, mod_since_analyze, bloat metrics; reads pg_settings + reloptions for per-table thresholds; projects threshold crossing via linear regression; classifies forecasts as overdue/imminent/predicted/not_needed/insufficient_data
- **PGThresholdQuerier** — per-database autovacuum threshold discovery using transaction-scoped `SET LOCAL` (never session-level SET on pooled connections); parses reloptions for per-table overrides
- **ForecastEngine** — top-level coordinator owning tracker, evaluator, ETA calculator; deferred ConnProvider wiring via `SetConnProvider()`; daily retention cleanup
- **Migration 019** — `maintenance_operations` table (CHECK on outcome/operation) + `maintenance_forecasts` table (UNIQUE constraint for UPSERT, partial index on actionable statuses)
- **LinearRegression** (`internal/ml/linear.go`) — OLS slope/intercept/R² computation for accumulation rate estimation
- **WeightedMovingAverage** (`internal/ml/wma.go`) — configurable window size and exponential decay factor for ETA rate smoothing
- **5 API endpoints** — `/forecast/eta` (all active ops), `/forecast/eta/{pid}` (single op), `/forecast/needs` (cached forecasts + summary), `/forecast/needs/{db}/{table}` (per-table), `/forecast/history` (paginated completed ops)
- **ETABadge** — confidence-colored inline ETA display with human-readable time formatting
- **ETAConfidenceIndicator** — visual dot indicator (green/yellow/gray-pulsing/red)
- **NeedForecastCard** — summary card: overdue/imminent/predicted counts with "next operation" preview
- **NeedForecastTable** — sortable table with status badges, current/threshold values, accumulation rate, method
- **OperationHistoryTable** — paginated completed operations log with outcome coloring
- **useMaintenanceForecast.ts** — 3 React Query hooks: `useETAForInstance` (15s poll), `useMaintenanceForecasts` (60s poll), `useOperationHistory` (on-demand)
- **MaintenanceForecastConfig** — 15-field config struct with `ApplyDefaults()` method (C6: renamed from ForecastConfig to avoid M8 collision)
- **`forecastInstanceLister`** adapter in main.go — wraps `storage.InstanceStore.List()` to satisfy `forecast.InstanceLister` (C3)

### Changed
- **ProgressSection.tsx** — added ETA column using ETABadge, matched by PID from useETAForInstance hook
- **ServerDetail.tsx** — added NeedForecastCard to dashboard grid after ProgressSection
- **server.go** — added `forecastEngine` field, `SetForecastEngine()` setter, route registration in both auth-enabled and auth-disabled groups
- **main.go** — forecast engine wiring with deferred ConnProvider, `startServer` parameter extended
- **config.go** — added `MaintenanceForecastConfig` struct (49 lines)
- **load.go** — added `ApplyDefaults()` call for maintenance forecast config

### Corrections Applied
- **C1:** ConnForDB already existed — did not modify connprovider.go
- **C2/Option B:** baselineProvider=nil — ML enhancement deferred to M15_02
- **C3:** forecastInstanceLister adapter wraps InstanceStore.List()
- **C4:** No pg.wal.bytes_rate metric — basebackup forecasting disabled (interval=0)
- **C5:** Basebackup operations use empty Database/Table
- **C6:** Renamed to MaintenanceForecastConfig (avoids M8 ForecastConfig collision)
- **C7:** ApplyDefaults() method on MaintenanceForecastConfig
- **C8:** Per-operation work unit mapping (heap_blks_vacuumed, sample_blks_scanned, blocks_done, backup_streamed)
- **C9:** conn.Close(ctx) not conn.Release()

### Notes
- Single-agent execution (Backend + Frontend sequential)
- 30 new files, 6 modified files, ~4,456 lines added (3,950 Go + 506 TypeScript)
- 57 new tests (12 ML + 26 forecast + 10 API + 9 integration), all passing
- All checks pass: Go build, vet, tests, golangci-lint (0 issues), frontend build, typecheck, lint

---

## [M14_04] — 2026-03-25 — Guided Remediation Playbooks

### Added
- **Playbook engine** — database-stored playbooks with version management (draft/stable/deprecated lifecycle), 4-tier execution safety model (diagnostic, remediate, dangerous, external)
- **Migration 018** — 4 tables: `playbooks`, `playbook_steps`, `playbook_runs`, `playbook_run_steps` with GIN index on trigger_bindings, partial index on in-progress runs
- **Transaction-scoped executor** — `BEGIN` + `SET LOCAL` + `defer tx.Rollback()` pattern; never session-level SET (prevents connection pool poisoning)
- **Multi-statement injection guard** — rejects SQL templates containing semicolons (prevents `SET LOCAL ... = OFF; DROP TABLE` bypass)
- **Result interpreter** — static declarative rules with row count checks, column comparisons, template expansion (`{{column_name}}`), scope "first" for MVP
- **Playbook Resolver** — 5-level priority ranking: hook > root_cause > metric > adviser_rule > manual. Only stable playbooks, highest version wins.
- **10 seed playbooks** (Core 10): WAL archive failure, replication lag, connection saturation, lock contention, long transactions, checkpoint storm, disk full, autovacuum failing, wraparound risk, heavy query diagnostics
- **3 new RCA hook constants** — `HookWALArchive`, `HookReplicationLag`, `HookDiskCapacity` in ontology.go (design doc used hypothetical names that didn't exist)
- **Feedback worker** — background goroutine (60s ticker) detects implicit alert resolution for completed playbook runs
- **Concurrency guard** — `LockStepForExecution` atomic CAS prevents double-click and client retry races (409 Conflict)
- **Error state machine** — failed steps stay retryable (`can_retry: true`), run remains `in_progress`
- **Lightweight approval flow** — `pending_approval` status, `/request-approval` endpoint for L1 operators, DBA approves from same run URL
- **19 API endpoints** — playbook CRUD (8), run execution (8), resolver (1), feedback (1), run listing (1)
- **Playbook Catalog page** (`/playbooks`) — grid layout with status/category/search filters
- **Playbook Detail page** (`/playbooks/:id`) — steps list with tier badges, trigger bindings, action buttons
- **Playbook Wizard page** (`/servers/:id/playbook-runs/:runId`) — step-by-step guided execution with inline results, verdict badges, branch indicators, progress bar, resume capability
- **Playbook Editor page** (`/playbooks/:id/edit`) — step builder with SQL textarea, interpretation rules, branch rules, trigger bindings
- **Run History page** (`/playbook-runs`) — fleet-wide run listing with filters
- **11 reusable components** — TierBadge, VerdictBadge, ResultTable, RunProgressBar, BranchIndicator, PlaybookCard, PlaybookFilters, StepCard, StepBuilder, FeedbackModal, ResolverButton
- **Alert → Playbook integration** — ResolverButton on AlertDetailPanel
- **RCA → Playbook integration** — "Guided Remediation" card on RCAIncidentDetail
- **Adviser → Playbook integration** — "Remediate" button on AdvisorRow
- **Sidebar navigation** — "Playbooks" item between Advisor and RCA Incidents

### Changed
- **Config** — added `PlaybooksConfig` struct (enabled, default_statement_timeout, default_lock_timeout, result_row_limit, run_retention_days, implicit_feedback_window)
- **main.go** — playbook subsystem wiring: store, executor, resolver, seed, feedback worker
- **server.go** — 19 new routes registered in auth-enabled and auth-disabled blocks

### Notes
- 2-agent execution (Backend ~26min + Frontend ~16min, parallel worktrees)
- 48 new files, 11 modified files, ~6,225 lines added
- All checks pass: Go build, vet, tests (18 packages), golangci-lint (0 issues), frontend build, typecheck, lint
- Security corrections C1–C9 applied from design review

---

## [M14_03] — 2026-03-22 — RCA Expansion, Calibration, and Knowledge Integration

### Added
- **Threshold fallback hardening** — 4h baseline window (was 1h), 15min calm period check, unreliable source marking when baseline is volatile
- **WhileEffective temporal semantics** — `SettingsProvider` interface + `SnapshotSettingsProvider` adapter for chain 19 (config change → behavioral shift)
- **Statement snapshot diff integration** — `StatementDiffSource` detects query regressions (>2× avg time) and new queries (>5% workload) for chains 12/13
- **Tier B chain activation** — all 20 causal chains now active (was 16 Tier A only)
- **RCA→Adviser bridge** — `EvaluateHook()` on remediation engine, Unified Upsert with urgency scoring and incident linking
- **Migration 017** — `source`, `urgency_score FLOAT8`, `incident_ids BIGINT[]`, `last_incident_at` columns on recommendations table with GIN index and urgency backfill
- **Hook-to-rule mapping** — 15 ontology hooks mapped to remediation rule IDs (`internal/remediation/hooks.go`)
- **Urgency scoring** — base from priority (critical=3.0, warning=2.0, info=1.0) + configurable RCA delta (+1.0 per incident), soft cap at 10.0
- **Review instrumentation** — `PUT /rca/incidents/{id}/review` endpoint + `ReviewWidget` component (Confirmed / False Positive / Inconclusive + notes)
- **RCABadge component** — "Linked to N incident(s)" badge on adviser recommendations
- **Inline recommendations** — Incident Detail page shows linked remediation actions
- **`useRecommendationsByIncident` hook** — fetches recommendations filtered by incident ID

### Changed
- **JSON tags on CausalNode/CausalEdge** — PascalCase → snake_case; lag fields now seconds (was nanoseconds)
- **Confidence model refinement** — Gaussian temporal weight formula + evidence multiplier (z>5 → 1.1× boost, z<2 → penalty)
- **Summary generation** — includes specific metric values, baselines, timestamps, direction verbs ("spiked to"/"dropped to")
- **Adviser dashboard** — default sort by `urgency_score DESC` (was `created_at`); added source filter (Background/RCA/Alert)
- **Recommendation struct** — added `Source`, `UrgencyScore`, `IncidentIDs`, `LastIncidentAt` fields
- **RecommendationStore** — added `Upsert()` and `ListByIncident()` methods
- **Frontend RCA types** — graph types updated to snake_case; Recommendation type extended

### Notes
- 2-agent execution (Backend + Frontend), ~17 min total
- 48 files changed, +4,353 lines / -131 lines
- 11 new files, 33 modified files
- All checks pass: Go build, tests, lint, frontend build, typecheck

---

## [M14_02] — 2026-03-21 — RCA UI

### Added
- **RCA Incidents list page** — fleet-wide (`/rca/incidents`) and per-instance (`/servers/:id/rca/incidents`) with filters (instance, confidence, auto/manual)
- **Incident Detail page** — header card, chain summary banner, quality banner, vertical timeline visualization, alternative chain (collapsible), remediation hooks, analysis metadata
- **Causal graph reference page** — ECharts force-directed visualization of 20-chain knowledge graph
- **Timeline components** — `TimelineNode` (role/layer badges, strength bar, z-score), `TimelineEdge` (dashed connector with description)
- **ConfidenceBadge** — color-coded pill (green=high, yellow=medium, red=low) with score percentage
- **QualityBanner** — dismissible info bar showing telemetry completeness and anomaly source mode
- **ChainSummaryCard** — prominent callout with qualified summary text
- **IncidentFilters** — instance/confidence/trigger-kind filter bar
- **"Investigate" button** — on AlertRow and AlertDetailPanel, triggers on-demand RCA analysis
- **Sidebar navigation** — RCA Incidents in fleet nav + per-server sub-items
- **5 React Query hooks** — `useRCAIncidents`, `useInstanceRCAIncidents`, `useRCAIncident`, `useRCAGraph`, `useRCAAnalyze`
- **TypeScript interfaces** — `RCAIncident`, `RCACausalChainResult`, `RCATimelineEvent`, `RCAQualityStatus`, graph types

### Notes
- Pure frontend iteration — zero Go files modified
- 20 files changed, +1,184 lines
- 15 new files, 5 modified files

---

## [M14_01] — 2026-03-21 — RCA Engine (Causal Graph + Reliable Correlation Engine)

### Added
- **`internal/rca/` package** — 12 production files, 6 test files (3,808 lines total)
- **20 causal chains** — 16 Tier A (active) + 4 Tier B (stubbed), 47 shared nodes with exact metric keys from collector catalog
- **9-step Analyze() algorithm** — window → scope → query → detect → traverse+prune → rank → build → store → return
- **Dual anomaly source** — `MLAnomalySource` (wraps ml.Detector) + `ThresholdAnomalySource` (2σ + rate-of-change, fuzzy window)
- **Required-evidence pruning** — branches killed when required evidence absent (D407)
- **Temporal proximity scoring** — rewards anomalies at expected lag, penalizes edge cases
- **Incident timeline** — `Incident`, `CausalChainResult`, `TimelineEvent`, `QualityStatus` types with qualified summary language
- **Auto-trigger** — `AutoTrigger` registers via `OnAlert` hook, fires on CRITICAL alerts with 15-min cooldown
- **5 API endpoints** — POST analyze, GET incidents (instance + fleet), GET incident detail, GET causal graph
- **Migration 016** — `rca_incidents` table with JSONB timeline, 4 indexes
- **MetricStatsProvider** — batch stats optimization on PGStore and MemoryStore
- **30 tests** — graph, chains, engine (full chain + pruning + confidence), anomaly, stores

### Notes
- 3-agent execution (RCA Engine + API/Integration + QA), ~20 min total
- 26 files changed, +3,808 lines
- All checks pass: Go build, tests, lint, frontend unchanged

---

## [M12_01] — 2026-03-17 — Core Desktop (Wails v3)

### Added
- **Wails v3 desktop shell** — native Windows window via `go build -tags desktop`
- **`internal/desktop/` package** — `DesktopApp` (app.go), `SystemTray` (tray.go), icon embedding (icon.go)
- **`--mode` flag** — `--mode=desktop` activates Wails native window; `--mode=server` (default) runs headless HTTP server
- **System tray** — green/yellow/red severity icons, left-click show/hide toggle, right-click context menu (Show / Status / Quit)
- **Window close → hide** — close button minimizes to tray instead of quitting
- **Build-tag gating** — ALL Wails code behind `//go:build desktop`; standard build unchanged, zero Wails symbols
- **Chi router as AssetOptions.Handler** — zero frontend changes; React app works identically through Wails in-memory IPC
- **Placeholder icons** — generated via `cmd/icongen/main.go` (64x64 colored circles + 32x32 ICO)
- **Wails v3 alpha.74** dependency pinned in go.mod

### Changed
- Go version bumped from 1.24 to 1.25 (required by Wails v3 alpha.74)

### Notes
- 2-agent execution (Desktop/Backend + QA/Build), ~20 min total
- 16 files changed, +565 lines
- All checks pass: standard build, desktop build, symbol verification, tests, lint, frontend

---

## [M9_01] — 2026-03-14 — Alert & Advisor Polish

### Fixed
- **12 alert rule metric key mismatches** corrected to match canonical collector keys:
  - Wraparound: `pg.databases.wraparound_pct` → `pg.server.wraparound_pct`
  - Multixact: `pg.databases.multixact_pct` → `pg.server.multixact_pct`
  - Commit ratio: `pg.transactions.commit_ratio` → `pg.transactions.commit_ratio_pct`
  - Replication slot: `pg.replication.slot_active` → `pg.replication.slot.active`
  - Long transactions: `pg.transactions.longest_seconds` → `pg.long_transactions.oldest_seconds`
  - Table bloat: `pg.tables.bloat_pct` → `pg.db.bloat.table_ratio`
  - PGSS fill: `pg.statements.dealloc_count` → `pg.extensions.pgss_fill_pct` (threshold 0 → 95)
  - Replication lag: `pg.replication.lag_bytes` → `pg.replication.lag.total_bytes`
- **DSN port parsing**: `parseHostPort()` and `extractHostPort()` now handle keyword/value DSN format (`host=x port=5433 dbname=z`)

### Added
- **AlertsTabBar**: Three-tab navigation (Active | History | Rules) on AlertsDashboard and AlertRules pages
- **Sidebar expandable Alerts group**: Dashboard and Rules sub-items, auto-expands on `/alerts*`
- **Diagnose MetricKey/MetricValue**: `RuleResult` now carries MetricKey and MetricValue; `Diagnose()` propagates them; all 25 rules (17 PG + 8 OS) set them
- **DiagnosePanel formatting**: Metric values formatted by suffix (`_pct` → %, `_bytes` → bytes, `_seconds` → duration)
- **New tests**: `TestBuiltinRulesMetricKeys`, `TestParseHostPort`, `TestExtractHostPort`, `TestDiagnose_PopulatesMetricKeyAndValue`

### Notes
- 2-agent parallel execution (Backend + Frontend)
- 17 files changed, +374 lines
- All checks pass: go build, go test (14 packages), golangci-lint (0), npm build + typecheck + lint (0 errors)

---

## [REM_01c] — 2026-03-14 — Remediation Metric Key Fix (Bugfix)

### Fixed
- **13 remediation rules** had metric keys that didn't match actual collector output — all corrected:
  - Connection rules: `pg.connections.active` + `max_connections` → `pg.connections.utilization_pct` (already a percentage, no division needed)
  - Commit ratio: `pg.transactions.commit_ratio` → `pg.transactions.commit_ratio_pct`
  - Replication lag: `pg.replication.replay_lag_bytes` → `pg.replication.lag.replay_bytes`
  - Replication slot: `pg.replication.slot_inactive` → `pg.replication.slot.active` (inverted logic: 0 = inactive fires)
  - Long transactions: `pg.transactions.oldest_active_sec` → `pg.long_transactions.oldest_seconds`
  - Statements fill: `pg.statements.fill_pct` → `pg.extensions.pgss_fill_pct`
  - Bloat: `pg.db.bloat.ratio` → `pg.db.bloat.table_ratio`
- **Replication slot Diagnose mode**: returns nil (per-slot labeled metrics don't map to flat snapshot lookup)

### Added
- **Dual OS prefix support**: `getOS()`/`isOSMetric()` helpers check both `os.*` (agent) and `pg.os.*` (SQL collector) prefixes — all 8 OS rules updated
- **Wraparound metric**: `pg.server.wraparound_pct` emitted by `ServerInfoCollector` via `max(age(datfrozenxid))::float / 2147483647 * 100`
- **New tests**: `TestGetOS_BothPrefixes`, `TestOSRules_PGOSPrefix`, `TestWraparound_Fires`

### Notes
- Single-agent bugfix — no new packages, no new files, no migrations
- All 25 remediation rules retain test coverage
- All checks pass: go build, go test (17 packages), golangci-lint (0), npm build + typecheck + lint

---

## [REM_01b] — 2026-03-14 — Remediation Frontend + Backend Gaps

### Added
- **Advisor Page**: Fleet-wide recommendation browser with filters (priority, category, status, instance), expandable rows, pagination, and acknowledge workflow
  - `web/src/pages/Advisor.tsx` — full page with AdvisorFilters, AdvisorRow, PriorityBadge components
  - `web/src/components/advisor/` — PriorityBadge (color-coded badge), AdvisorFilters (4 dropdowns), AdvisorRow (expandable table row with acknowledge)
  - `web/src/hooks/useRecommendations.ts` — 5 hooks: useRecommendations, useInstanceRecommendations, useDiagnose, useAcknowledge, useRemediationRules
  - Sidebar nav entry with Lightbulb icon, route at `/advisor`
- **Diagnose Button**: On-demand instance diagnosis from ServerDetail page
  - `web/src/components/server/DiagnosePanel.tsx` — slide-down results panel with summary, recommendation list, close button
  - HeaderCard receives `instanceId` prop + Diagnose button (Lightbulb icon, loading spinner)
  - ServerDetail wires useDiagnose hook, passes results to DiagnosePanel
- **Alert Row Expand/Collapse**: AlertRow now expandable with chevron toggle
  - Expanded row shows "View Server" link and recommendations sub-section
  - Recommendations display PriorityBadge + title + description + optional doc URL link
- **Alert Response Enrichment**: Alert API responses include per-event recommendations
  - `alertEventResponse` wrapper struct in `internal/api/alerts.go`
  - `enrichAlertEvents()` calls `remediationStore.ListByAlertEvent()` for each event
  - Both `handleGetActiveAlerts` and `handleGetAlertHistory` return enriched responses
- **Email Template Recommendations**: Alert notification emails include recommendation section
  - HTML: colored left border (info=#3B82F6, suggestion=#EAB308, action_required=#EF4444), bold priority, title, description, optional doc link
  - Plain text: bracketed priority labels with description
  - Section omitted entirely when no recommendations exist
- **Handler Tests**: `internal/api/remediation_test.go` — 14 test cases across 5 endpoint test functions
- **Store Integration Tests**: `internal/remediation/pgstore_test.go` — 5 integration tests behind `//go:build integration` tag

### Changed
- `internal/alert/alert.go` — added `ID int64` and `Recommendations []RemediationResult` (transient) fields to `AlertEvent`
- `internal/alert/pgstore.go` — prepended `id` to `eventColumns`, added to `scanEvent()`, `Record()` uses `RETURNING id`
- `internal/alert/dispatcher.go` — `runRemediation()` moved before notification loop, returns `[]RemediationResult`, populates `event.Recommendations`
- `internal/alert/template.go` — `templateData` includes `Recommendations`, render functions accept recommendations parameter
- `internal/alert/notifier/email.go` — passes `event.Recommendations` to render functions
- `web/src/pages/AlertsDashboard.tsx` — table header updated for new expand column
- `web/src/types/models.ts` — added `id` and `recommendations` to AlertEvent, added Recommendation/DiagnoseResponse/RemediationRule types

### Notes
- 3-agent team (API Agent + Frontend Agent + QA Agent), parallel execution
- 27 files changed, +2708 lines
- All checks pass: go build, go test (17 packages), golangci-lint (0), npm build + typecheck + lint (0 errors)
- No new API endpoints — existing 5 from REM_01a enriched with additional data

---

## [REM_01a] — 2026-03-13 — Rule-Based Remediation Engine (Backend)

### Added
- **Remediation Engine**: 25 compiled-in rules (17 PG + 8 OS) evaluate metrics and generate actionable recommendations
  - `internal/remediation/engine.go` — `Engine` with `EvaluateMetric()` (alert-triggered, single metric) and `Diagnose()` (full snapshot scan)
  - `internal/remediation/rule.go` — `Rule`, `Priority` (critical/warning/suggestion/info), `Category` (connections/cache/replication/locks/transactions/bloat/vacuum/checkpoints/statements/temp_files/deadlocks/wal/cpu/memory/swap/disk/io/load/network/oom), `EvalContext`, `MetricSnapshot`
  - `internal/remediation/rules_pg.go` — 17 PostgreSQL rules: conn_high (80-99%), conn_exhausted (>=99%), cache_low (<95%), repl_lag_high, repl_lag_critical, lock_contention, long_tx, bloat_high, vacuum_behind, checkpoint_freq, statements_slow, temp_files_high, deadlocks_detected, wal_growth, idle_in_tx, disabled_autovacuum, connection_pool_sizing
  - `internal/remediation/rules_os.go` — 8 OS rules: cpu_high, memory_pressure, swap_active, disk_full, disk_io_saturated, load_high, net_errors, oom_risk
- **Recommendation Persistence**: `remediation_recommendations` table with PGStore
  - `internal/remediation/pgstore.go` — Write, ListByInstance, ListAll, ListByAlertEvent, Acknowledge, CleanOld
  - `internal/remediation/nullstore.go` — NullStore for live mode (matches NullAlertHistoryStore pattern)
  - `internal/storage/migrations/013_remediation.sql` — table with 4 indexes
- **Alert Pipeline Integration**: Remediation fires automatically when alerts trigger
  - `internal/alert/remediation.go` — `RemediationProvider` interface + `RemediationResult` struct (no import of internal/remediation)
  - `internal/remediation/adapter.go` — `AlertAdapter` bridges Engine to `alert.RemediationProvider`
  - `internal/remediation/metricsource.go` — `StoreMetricSource` queries MetricStore for last 2 minutes to build snapshot
  - `internal/alert/dispatcher.go` — `SetRemediationProvider()` setter, `runRemediation()` called after cooldown
- **5 new API endpoints** (57 total):
  - `GET /api/v1/instances/{id}/recommendations` — list recommendations for instance
  - `POST /api/v1/instances/{id}/diagnose` — on-demand full snapshot scan
  - `GET /api/v1/recommendations` — list all recommendations across instances
  - `GET /api/v1/recommendations/rules` — introspect all 25 rules
  - `PUT /api/v1/recommendations/{id}/acknowledge` — acknowledge a recommendation
- **34 new tests**: 7 engine tests + 27 table-driven rule tests (all 25 rules with positive/negative/boundary/missing-key cases, unique ID check, NullStore compliance)

### Changed
- `internal/api/server.go` — added `SetRemediation()` setter, 5 new routes in both auth-enabled and auth-disabled sections
- `cmd/pgpulse-server/main.go` — wired Engine, PGStore, StoreMetricSource, AlertAdapter; connected to dispatcher and API server

### Notes
- Agent team crashed with OOM — recovered in single-agent session
- Import cycle prevention: alert defines interface, remediation implements it, main.go wires them
- Dual-mode: alert-triggered (real-time, single metric) + Diagnose (advisory, full snapshot)
- All checks pass: go build, go vet, go test, golangci-lint (0), npm build + typecheck

---

## [M8_10] — 2026-03-10 — Hotfix: Explain + Scan Errors

### Fixed
- **Explain handler recreated** (`internal/api/explain.go`) — handler was deleted in M8_02 cleanup, never recreated; now properly wired with SubstituteDatabase, one-shot pgx.Conn, 30s timeout
- **Breadcrumb "Servers" link** — changed from `/servers` (404) to `/fleet`
- **Replication client_addr inet scan** — added `::text` cast for pgx binary protocol compatibility
- **Progress command_desc column** — fixed column name for PG 16 compatibility
- **Lock tree datname NULL scan** — added `COALESCE(d.datname, '')` for non-database-specific locks
- **ConnForDB method** — added to orchestrator for explain handler database-specific connections

### Changed
- `internal/api/server.go` — explain route registered in both auth-enabled and auth-disabled paths
- `internal/orchestrator/orchestrator.go` — added `ConnForDB()` method (connects to specific database on instance)

---

## [M8_09] — 2026-03-09 — Hotfix: Production Crash + PG16 Compat

### Fixed
- **CRITICAL: TDZ crash in production bundle** — circular import `useForecastChart -> ForecastBand -> useForecast` broke minified build; moved `buildForecastSeries` from `components/ForecastBand.ts` to `lib/forecastUtils.ts`
- **CSP blocks Google Fonts** — added `fonts.googleapis.com` and `fonts.gstatic.com` to CSP header in middleware
- **Bloat CTE wrong column names** — used `pg_stats` view (`null_frac`, `avg_width`) instead of `pg_statistic` columns
- **WAL receiver `received_lsn` not found** — changed to `flushed_lsn` in `replication_status.go`
- **Sequences `pct_used` NULL scan** — added `COALESCE` and `IS NOT NULL` guard
- **`server.port` config ignored** — wired `cfg.Server.Port` to listen address when `server.listen` not set
- **Bloat query GROUP BY** — added missing `bitlength` column to GROUP BY clause
- **Bloat query subquery** — passed `bs` through `sml` subquery correctly
- **Databases handler metric prefix** — uses `pgpulse.db.` prefix for DB-level metrics

### Changed
- `internal/api/middleware.go` — updated CSP header
- `internal/collector/database.go` — bloat CTE fixes, sequences NULL fix
- `internal/collector/replication_status.go` — WAL receiver column fix
- `internal/config/config.go` + `load.go` — server.port config wiring
- `web/src/hooks/useForecastChart.ts` — imports from `lib/forecastUtils` instead of `components/ForecastBand`
- `internal/api/databases.go` — metric prefix alignment

---

## [M8_08] — 2026-03-09 — Logical Replication Monitoring

### Added
- **Logical Replication Sub-Collector**: PGAM Q41 ported — 17th DB sub-collector
  - `internal/collector/database.go` — `collectLogicalReplication` queries `pg_subscription_rel JOIN pg_subscription WHERE srsubstate <> 'r'` per database
  - Produces metric: `logical_replication_pending_sync_tables` (count of non-ready tables per DB)
  - Graceful error handling when `pg_subscription` doesn't exist
- **Logical Replication API**: `GET /api/v1/instances/{id}/logical-replication`
  - `internal/api/logical_replication.go` — handler + response structs + per-DB connection logic using `SubstituteDatabase()`
  - Returns: subscriptions array with pending tables, sync states, subscription stats
  - PG 15+ version gate: includes `apply_error_count`, `sync_error_count` when available
  - Route registered in viewer permission group (both auth-enabled and auth-disabled)
- **Logical Replication Frontend Section**
  - `web/src/hooks/useLogicalReplication.ts` — React Query hook, 30s refetch
  - `web/src/components/server/LogicalReplicationSection.tsx` — 4 UI states: no subscriptions (info card), all synced (green checkmark), pending sync (expandable subscription cards with table list and colour-coded state badges), error counts (red badge for PG 15+)
  - Placed after physical ReplicationSection in ServerDetail
- **Alert Rule**: `logical_repl_pending_sync` — builtin, disabled by default, warns when pending tables > 0
- **4 new TypeScript interfaces**: LogicalReplicationResponse, SubscriptionStatus, PendingTable, SubscriptionStats

### Changed
- `internal/alert/rules_test.go` — expected builtin rule count 21 → 22

### Notes
- 3-specialist team (Collector + Frontend + QA), ~10 min execution
- Query porting progress: ~70/76 PGAM queries ported (Q41 added)
- All checks pass: go build, go vet, go test, golangci-lint (0), tsc (0), eslint (0), vite build

---

## [M8_07] — 2026-03-09 — Deferred UI + Small Fixes

### Added
- **Plan Capture History UI**: Browse auto-captured query plans and regressions
  - `web/src/hooks/usePlanHistory.ts` — hooks for plan list, detail, regressions, manual capture
  - `web/src/components/PlanHistory.tsx` — "All Plans" / "Regressions" tabs, expandable rows with PlanNode tree reuse, trigger type badges (duration=blue, scheduled=gray, manual=green, hash_diff=amber), "Capture Now" button (permission-gated)
  - Added as "Plan History" tab in ServerDetail
- **Temporal Settings Timeline UI**: Compare pg_settings at time A vs time B
  - `web/src/hooks/useSettingsTimeline.ts` — hooks for snapshots, time-based diff, pending restart, manual snapshot
  - `web/src/components/SettingsTimeline.tsx` — snapshot timeline list, dual-dropdown selectors for compare, accordion diff view with colour-coded changes (amber=changed, green=added, red=removed), "Take Snapshot" button (permission-gated), "Pending Restart" quick-view
  - Added as "Settings Timeline" tab in ServerDetail (distinct from "Settings Diff" which shows current vs defaults)

### Changed
- `internal/api/activity.go` — Added `ApplicationName` field to `LongTransaction` struct, `COALESCE(application_name, '')` in SQL SELECT, updated `Scan()` call
- `internal/plans/capture.go` — Added JSON tags for proper API serialization (missing from M8_02)
- `web/src/pages/Administration.tsx` — Moved `useState` above early return to fix conditional hook violation (**0 lint errors achieved** — first time in project history)
- `web/src/components/server/LongTransactionsTable.tsx` — Passes `application_name` to `SessionActions` (enables pgpulse_* self-protection guard)
- `web/src/types/models.ts` — Added `application_name` to `LongTransaction` interface

### Notes
- 2-specialist team (Frontend + QA), ~9 min execution
- Route verification: all M8_02 handler routes were already registered in server.go
- All checks pass: 0 lint errors, 0 typecheck errors, go build + go test clean

---

## [M8_06] — 2026-03-09 — UI Catch-Up + Forecast Extension

### Added
- **Session Kill UI**: Cancel/Terminate buttons in activity table with confirmation modals
  - `ConfirmModal.tsx` — generic reusable modal (warning/danger variants, Escape key, backdrop click, loading spinner)
  - `SessionActions.tsx` — role-gated buttons (hidden for viewer, hidden for pgpulse_* connections), toast notifications for all response codes (200/403/404/500)
  - Integrated into `LongTransactionsTable.tsx` as actions column with refresh callback
- **Settings Diff UI**: Per-instance settings diff with accordion layout
  - `SettingsDiff.tsx` — grouped by pg_settings category, pending_restart amber badges, client-side CSV export with proper quoting
  - Added as "Settings Diff" tab in ServerDetail (lazy-loaded)
- **Query Plan Viewer UI**: Interactive EXPLAIN tree with cost highlighting
  - `PlanNode.tsx` — recursive tree rendering with highlight rules (amber >100ms actual time, red border >10x row estimate error)
  - `InlineQueryPlanViewer.tsx` — fetch plan, loading/error states, "Show Raw JSON" toggle
  - `StatementRow.tsx` + `StatementsSection.tsx` — expandable rows in top queries table
- **Forecast Overlay Extension**: Forecast bands on all metric charts
  - `useForecastChart.ts` — reusable helper hook (eliminates copy-paste across charts)
  - Applied to: `connections_active`, `cache_hit_ratio`, `transactions_commit_ratio_pct`, `replication_lag_replay_bytes`
- **Toast Notification System**: Reusable toast infrastructure
  - `Toast.tsx` — success/error/warning toast component
  - `toastStore.ts` — centralized toast state management
  - `AppShell.tsx` — ToastContainer added to root layout

### Changed
- `ServerDetail.tsx` — tab bar (Overview | Settings Diff), forecast overlay on 4 charts, expandable query rows

### Notes
- Frontend-only iteration — zero backend changes, zero new API endpoints
- 2-specialist team (Frontend Agent + QA Agent) — 18 min execution time
- All checks pass: tsc, eslint (pre-existing Administration.tsx error only), vite build, go build, go test

---

## [M8_05] — 2026-03-09 — Forecast Alerts + Forecast Chart

### Added
- **Forecast Alert Wiring**: ML forecasts trigger threshold alerts with sustained-crossing logic
  - `internal/mlerrors/errors.go` — shared sentinel errors (`ErrNotBootstrapped`, `ErrNoBaseline`), breaks `ml` ↔ `alert` circular import
  - `internal/alert/forecast.go` — `ForecastProvider` interface + `ForecastPoint` mirror struct (4 fields, intentionally thin)
  - `internal/ml/detector_alert.go` — `ForecastForAlert` adapter; `*ml.Detector` satisfies `alert.ForecastProvider`
  - `internal/alert/evaluator.go` — `SetForecastProvider(fp, minConsecutive)` setter + `runForecastAlerts()` called from `Evaluate()`
  - `internal/alert/alert.go` — `Rule.ConsecutivePointsRequired int` (0 = use global default of 3)
  - `migrations/011_forecast_alert_consecutive.sql` — column added with DEFAULT 0
  - `internal/config/config.go` + `load.go` — `ForecastConfig.AlertMinConsecutive int`, default 3
  - `cmd/pgpulse-server/main.go` — wiring: `evaluator.SetForecastProvider(mlDetector, cfg.ML.Forecast.AlertMinConsecutive)`
- **Forecast Chart Overlay**: ECharts confidence band + centre line on time-series charts
  - `web/src/hooks/useForecast.ts` — polls forecast API every 5 minutes, returns `ForecastResult | null`
  - `web/src/components/ForecastBand.ts` — `buildForecastSeries(points)` (custom polygon + dashed line), `getNowMarkLine(nowMs)`
  - `web/src/components/charts/TimeSeriesChart.tsx` — new props: `extraSeries`, `xAxisMax`, `nowMarkLine`
  - Wired to `connections_active` chart in ServerDetail

### Notes
- Sustained crossing is the only mode — N consecutive forecast points must cross threshold before alert fires
- `ConsecutivePointsRequired = 0` means "use global default (3)", not "first crossing"
- 4-specialist team (Collector, API & Security, Frontend, QA & Review)
- 13 new tests (9 forecast evaluator + 4 detector alert), all pass
- ECharts custom polygon for confidence band — dark-mode safe, no stack-trick delta pre-computation
- "Now" markLine placed on historical series (not forecast) for correct X positioning
- `internal/ml/errors.go` re-exports sentinels from `mlerrors` for backward compatibility

---

## [M8_04] — 2026-03-09 — Forecast Horizon

### Added
- **STL-based N-step-ahead forecasting** with confidence bounds
  - `internal/ml/forecast.go` — `ForecastPoint`, `ForecastResult`, `residualStddev()` helper
  - `internal/ml/errors.go` — `ErrNotBootstrapped`, `ErrNoBaseline` sentinel errors
  - `STLBaseline.Forecast(n, z, interval, now)` method: linear trend extrapolation (slope from last 2 EWMA values) + seasonal repeat + ±z·σ confidence bounds; returns nil when not warm
  - `trendHistory [2]float64` + `seasonIdx int` added to `STLBaseline`
  - `bootstrapped` flag on `Detector` to gate `Forecast()` calls before `Bootstrap()` completes
- **Forecast REST API**: `GET /api/v1/instances/{id}/metrics/{metric}/forecast?horizon=N`
  - Horizon cap enforced; `ErrNoBaseline` → 404, `ErrNotBootstrapped` → 503
  - Registered in viewer permission group (read-only)
  - `mlDetector` + `mlConfig` fields added to API server, `SetMLDetector()` setter
- **Forecast Configuration**: `ForecastConfig` struct in config package
  - `ForecastZ`, `ForecastHorizon` fields on `DetectorConfig`
  - `MLMetricConfig.ForecastHorizon` per-metric override
  - `ml.forecast` section added to `pgpulse.example.yml`
- **Forecast Alert Rule Type**: `RuleTypeForecastThreshold` constant, `Type` and `UseLowerBound` fields on `Rule` struct (evaluation deferred to M8_05)

### Notes
- Forecast is pure in-memory arithmetic — no DB access, no new table
- `runForecastAlerts()` not implemented this iteration (deferred to M8_05)
- ~7 minute agent execution time (ML Agent + API Agent + QA Agent)

---

## [M8_03] — 2026-03-09 — Instance Lister Fix + Session Kill API + ML Persistence

### Added
- **DB-backed Instance Lister**: `internal/ml/lister.go` — `DBInstanceLister` querying `instances WHERE enabled = true`
  - Replaces `configInstanceLister` which ignored instances added via API after startup
- **ML Baseline Persistence**: Fitted state survives restarts
  - `internal/ml/persistence.go` — `PersistenceStore` interface + `DBPersistenceStore` (JSONB upsert on `(instance_id, metric_key)`)
  - `BaselineSnapshot` struct, `Snapshot()` (exports live ring residuals in chronological order), `LoadFromSnapshot()`
  - Two-phase Bootstrap: snapshot load → TimescaleDB replay fallback
  - `Evaluate` persists all baselines after each cycle
  - `migrations/010_ml_baseline_snapshots.sql` — `ml_baseline_snapshots` table with unique on `(instance_id, metric_key)`
  - `MLPersistenceConfig` added to config, 5th `persist PersistenceStore` param on `NewDetector` (nil-safe)
- **Session Kill API** (reintroduced from M8_01 — routes now properly wired):
  - `internal/api/session_actions.go` — `handleSessionCancel` + `handleSessionTerminate` with own-PID guard, superuser guard, audit log via slog
  - Routes registered in `PermInstanceManagement` group (both auth-enabled and auth-disabled paths)

### Changed
- `configInstanceLister` removed from `main.go`; replaced by `ml.NewDBInstanceLister(storagePool)`
- `ml.NewDetector` expanded to 5-arg signature with persist store
- `Snapshot()` exports only live residuals (ring buffer has pre-allocated stale slots — exporting full slice would corrupt residual distribution)

### Housekeeping
- Removed accidentally committed agent worktree (`.claude/worktrees/agent-a87dfd96`)
- Added `.claude/worktrees/` to `.gitignore` to prevent recurrence

---

## [M8_02] — 2026-03-09 — Auto-Capture Plans + Temporal Settings Diff + ML Anomaly Detection

### Added
- **Auto-Capture Query Plans**: Four trigger modes with dedup
  - `internal/plans/capture.go` — duration threshold, scheduled top-N, manual API, plan hash diff triggers; dedup cache with configurable window
  - `internal/plans/store.go` — `PGPlanStore`: `SavePlan` (upsert on plan hash), `ListPlans`, `GetPlan`, `ListRegressions`, `LatestPlanHash`; `nullInt64` helper for nullable columns
  - `internal/plans/retention.go` — hourly cleanup goroutine
  - `migrations/008_plan_capture.sql` — `query_plans` table with dedup unique index on `(instance_id, query_fingerprint, plan_hash)`
  - Plan API: `ListPlans`, `GetPlan`, `ListRegressions`, `ManualCapture` handlers
  - `PlanCaptureConfig` in config package
- **Temporal Settings Snapshots**: Scheduled pg_settings capture with Go-side diff
  - `internal/settings/snapshot.go` — startup/scheduled/manual capture from `pg_catalog.pg_settings`
  - `internal/settings/store.go` — `PGSnapshotStore`: `SaveSnapshot`, `GetSnapshot`, `ListSnapshots`, `LatestSnapshot`
  - `internal/settings/diff.go` — `DiffSnapshots`: changed/added/removed/pending_restart (Go-side, no SQL diff)
  - `migrations/009_settings_snapshots.sql` — `settings_snapshots` table
  - Settings API: `SettingsHistory`, `SettingsDiff`, `SettingsLatest`, `PendingRestart`, `ManualSnapshot` handlers
  - `SettingsSnapshotConfig` in config package
- **STL-based ML Anomaly Detection**: Baseline fitting + Z-score/IQR scoring
  - `internal/ml/config.go` — `DetectorConfig`, `MetricConfig`, `DefaultConfig()`
  - `internal/ml/baseline.go` — `STLBaseline`: EWMA trend, period-folded seasonal mean, Z-score + IQR residual scoring via gonum (simplified STL — honest about being EWMA + folded mean, not full Loess)
  - `internal/ml/detector.go` — `Detector` with `Bootstrap` (loads TimescaleDB history) and `Evaluate` (online update + alert dispatch)
  - `internal/ml/baseline_test.go` — 10 tests
  - `internal/ml/detector_test.go` — 9 tests with mock `MetricStore`, `AlertEvaluator`, `InstanceLister`
  - Two ML anomaly alert rules seeded in `internal/alert/rules.go` (Z=3 warning, Z=5 critical)
- **`InstanceLister` interface**: Separate from `MetricStore` — ML Bootstrap needs instance list but shouldn't expand MetricStore's contract
- **`MetricAlertAdapter`**: `internal/alert/adapter.go` — wraps `*alert.Evaluator` (batch `[]MetricPoint`) to satisfy `collector.AlertEvaluator` (single metric call); wired in `main.go` via `Detector.SetAlertEvaluator()` setter
- **29 new tests** (10 baseline + 9 detector + ~10 plans/settings)
- **gonum v0.17.0** added to go.mod

### Changed
- `cmd/pgpulse-server/main.go` — full wiring: `PGPlanStore` + `PlanCollector` + `RetentionWorker`, `PGSnapshotStore` + `SnapshotCollector`, `ml.Detector` with 30s Bootstrap timeout, `MetricAlertAdapter` upgrade from noOp
- `configs/pgpulse.example.yml` — `plan_capture`, `settings_snapshot`, `ml` sections added
- `InstanceContext` confirmed to lack `InstanceID` — collectors take `instanceID string` as explicit param alongside `ic InstanceContext`

### Removed
- `internal/api/plans.go`, `internal/api/sessions.go`, `internal/api/settings_diff.go` — deleted (12 unused functions from M8_01; handlers written but routes never registered in `server.go`). Functions reintroduced properly in M8_03.

### Notes
- 5 design-doc issues caught and fixed before agent spawn (migration numbering, missing interfaces, gonum version, nullInt64 helper, InstanceContext field)
- Go-side diff for settings (not SQL JSONB diff) — testable without a database, extensible with custom filtering
- Plan dedup by plan hash — identical plan shapes stored once; regressions always produce new row

---

## [M8_01] — 2026-03-09 — P1 Features: Session Kill, Query Plans, Settings Diff

### Added
- **Session Kill**: Cancel or terminate PostgreSQL backend sessions from the UI
  - `POST /api/v1/instances/{id}/sessions/{pid}/cancel` — pg_cancel_backend (dba/super_admin only)
  - `POST /api/v1/instances/{id}/sessions/{pid}/terminate` — pg_terminate_backend (dba/super_admin only)
  - `session_audit_log` table (migration 007) — every operation logged with operator, PID, result
  - SessionKillButtons component with confirmation modals (cancel = neutral, terminate = destructive red)
- **On-Demand Query Plans**: Run EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) against any database
  - `POST /api/v1/instances/{id}/explain` — one-shot pgx.Conn, 30s statement_timeout, application_name=pgpulse_explain
  - `SubstituteDatabase()` helper for DSN database substitution (key=value and postgres:// formats)
  - QueryPlanViewer page: database selector, SQL textarea, ANALYZE/BUFFERS toggles, recursive plan tree with cost/row discrepancy highlighting (>10x yellow, >100x red), raw JSON toggle
- **Cross-Instance Settings Diff**: Compare pg_settings between any two monitored instances
  - `GET /api/v1/settings/compare?instance_a=X&instance_b=Y` — all authenticated users (viewer OK)
  - Concurrent fetch via errgroup (10s timeout per instance)
  - Noise filter: excludes server_version, data_directory, lc_* etc. by default (?show_all=true to override)
  - SettingsDiff page: dual instance selectors, accordion groups by category, CSV export
- **4 new API endpoints** (37 total)
- **6 new TypeScript interfaces**: SessionKillResult, ExplainRequest, ExplainResponse, PlanNode, SettingEntry, SettingsDiffResponse
- **Settings Diff nav item** in sidebar

### Changed
- `server.go`: 4 new routes registered in both auth-enabled and auth-disabled branches
- `ServerDetail.tsx`: Added "Explain Query" link to instance pages
- `App.tsx`: 2 new routes — /servers/:serverId/explain and /settings/diff
- `Sidebar.tsx`: Added Settings Diff with GitCompareArrows icon

### Notes
- All three features are stateless (no new collection loops or background workers)
- EXPLAIN query body intentionally NOT parameterized (cannot use $1 — auth gate is protection, documented in code)
- Migration is 007 (not 006 as design doc specified — 006 already taken by instances table)
- Backend: 3 new files, 1 modified — go build, go vet, go test, golangci-lint all pass (0 issues)
- Frontend: 3 new files, 4 modified — tsc 0 errors, vite build success
- Pre-existing lint error in Administration.tsx unrelated to M8_01

## [M7_01] — 2026-03-08 — Per-Database Analysis

### Added
- **DBCollector + Queryer interfaces** appended to collector.go (parallel to Collector — not merged)
- **DBRunner** (internal/orchestrator/db_runner.go): dynamic pool map per database, TTL eviction at 3 missed cycles, semaphore fan-out (MaxConcurrentDBs=5), 5 internal telemetry MetricPoints per cycle
- **16 DB sub-collectors** (internal/collector/database.go): bloat CTE, vacuum need, index usage, unused indexes, schema sizes, TOAST sizes, partition hierarchy, large objects, sequences, functions, catalog sizes, autovacuum options, table sizes, cache hit per table, unlogged objects
- **Discovery via pg_database** with include_databases / exclude_databases glob filters
- **New API endpoints**: GET /instances/:id/databases, GET /instances/:id/databases/:dbname/metrics
- **DatabaseDetail.tsx** page: Tables, Vacuum Health, Indexes, Schema Sizes (ECharts bar), Large Objects, Unlogged, Sequences, Functions
- **IncludeDatabases, ExcludeDatabases, MaxConcurrentDBs** fields in InstanceConfig
- ~69/76 PGAM queries ported

## [M6_01] — 2026-03-05 — Agent Mode + Cluster Providers

### Added
- **pgpulse-agent binary** (cmd/pgpulse-agent/): Linux-only OS metrics via procfs/sysfs
- **internal/agent/**: CPU, memory, disk, diskstats, load, uptime, os-release collectors with //go:build linux
- **internal/cluster/patroni/**: Patroni REST API + patronictl provider
- **internal/cluster/etcd/**: ETCD v3 status + health provider
- **New API endpoints**: GET /instances/:id/os, GET /instances/:id/cluster
- **Frontend sections**: OSSystemSection, DiskSection, IOStatsSection, ClusterSection

## [M5_07] — 2026-03-04 — User Management Enhancement

### Added
- **DELETE /api/v1/auth/users/{id}** — Delete user (user_management permission)
- **PUT /api/v1/auth/users/{id}/password** — Admin reset password (user_management permission)

## [M5_06] — 2026-03-04 — Stabilization + Instance Management

### Added
- **Connection pool refactor**: Replaced single `*pgx.Conn` per instance with `*pgxpool.Pool` (min 1, max configurable via `max_conns`) — eliminates connection contention between collectors
- **NoOp evaluator pattern**: `NoOpAlertEvaluator` and `NoOpAlertDispatcher` in orchestrator package — evaluator/dispatcher are never nil, removing nil-guard crashes when alerting is disabled
- **Instance name field**: Added `Name` and `MaxConns` to `InstanceConfig` with koanf tags and defaults
- **Instance store**: `PGInstanceStore` with full CRUD + `Seed()` (INSERT ON CONFLICT DO NOTHING) — DB is source of truth for instances
- **Migration 006_instances.sql**: `instances` table (id, name, dsn, host, port, enabled, source, max_conns, timestamps)
- **YAML seeding**: Startup seeds instances from config YAML with `source='yaml'`, DB overrides after first run
- **Orchestrator hot-reload**: Polls `InstanceStore` every 60s, starts/stops/restarts runners on instance changes without server restart
- **5 new API endpoints** (29 total):
  - `POST /api/v1/instances` — Create instance (requires `instance_management` permission)
  - `PUT /api/v1/instances/{id}` — Update instance
  - `DELETE /api/v1/instances/{id}` — Delete instance
  - `POST /api/v1/instances/bulk` — CSV bulk import (partial success, per-row results)
  - `POST /api/v1/instances/{id}/test` — Test connection (5s timeout, SELECT version(), reports latency)
- **DSN masking**: All API responses mask DSN passwords (`postgres://user:***@host:port/db`)
- **Administration page**: Tabbed layout (Instances + Users) replacing placeholder, permission-gated per tab
- **InstancesTab component**: Table with name, host:port, source badge (yaml=blue, manual=green), enabled toggle, edit/delete actions
- **InstanceForm modal**: Create/edit form with name, DSN (monospace), max connections, enabled toggle, test connection button (edit mode)
- **BulkImportModal**: CSV textarea + file upload + preview table + per-row import results
- **DeleteInstanceModal**: Confirmation dialog with yaml-source reappearance warning
- **useInstanceManagement hooks**: 6 hooks — useManagedInstances, useCreateInstance, useUpdateInstance, useDeleteInstance, useTestConnection, useBulkImport
- **ManagedInstance types**: TypeScript interfaces for instance CRUD request/response shapes

### Changed
- Orchestrator runners changed from slice to `map[string]*instanceRunner` for efficient lookup during hot-reload
- `startServer()` accepts `orchestrator.AlertEvaluator` interface instead of `*alert.Evaluator` concrete type
- `intervalGroup` acquires connection from pool per collect cycle (`pool.Acquire` + `defer conn.Release`)
- Instance list/get endpoints read from `InstanceStore` DB with config fallback, response includes `name` and `source` fields
- `api.New()` signature expanded to accept `InstanceStore`
- Sidebar shows Administration nav for users with `user_management` OR `instance_management` permission
- Sidebar server name uses fallback chain: `name || id || host:port`
- Removed `PermissionGate` from `/admin` route — page handles its own tab-level permissions

### Notes
- 4 commits: pool refactor, instance backend, frontend UI, lint fix
- Backend: 3 new files, 8 modified — go build, go vet, go test, golangci-lint all pass
- Frontend: 5 new files, 4 modified — 935 lines added, tsc + vite build pass

## [M5_05] — 2026-03-04 — Alert Management UI

### Added
- **AlertsDashboard page**: Full active alerts view replacing placeholder — severity/state/instance filters, sortable table with live duration, count badge, "All clear" empty state with CheckCircle icon
- **AlertRules page**: Full rule management replacing placeholder — create/edit/delete rules, enable/disable toggle, system rule protection, channel management
- **RuleFormModal component**: Create/edit alert rule form with validation — builtin rules restrict editable fields (threshold, cooldown, channels, enabled only), test notification button, escape/click-outside to close
- **DeleteConfirmModal component**: Confirmation dialog for custom rule deletion with useDeleteAlertRule mutation
- **AlertFilters component**: Toggle buttons for severity (All/Warning/Critical) and state (Firing/Resolved/All) with instance dropdown, matching TimeRangeSelector button style
- **AlertRow component**: Table row with severity badge, rule name, instance, metric, value vs threshold, state, fired timestamp, live/static duration — click navigates to server detail
- **RuleRow component**: Table row with system badge for builtin rules, operator/threshold display, severity, cooldown, channel chips, toggle switch, edit/delete action buttons
- **useAlerts hook**: Fetches GET /api/v1/alerts with client-side filtering (backend has no query params), 30s refetch
- **useAlertHistory hook**: Fetches GET /api/v1/alerts/history with server-side query params (instance_id, severity, unresolved, limit)
- **useAlertRules hook**: Fetches GET /api/v1/alerts/rules (60s refetch), useSaveAlertRule (POST/PUT mutation), useDeleteAlertRule (DELETE), useTestNotification (POST single channel)
- **AlertRule TypeScript type**: Matches Go alert.Rule struct exactly (operator, source, single threshold+severity, consecutive_count, cooldown_minutes)
- **AlertSeverityFilter, AlertStateFilter types**: Filter state types for alerts page

### Changed
- InstanceAlerts component now includes "View all alerts" link navigating to `/alerts?instance_id=${instanceId}`
- useInstanceAlerts fixed: removed misleading query param from GET /alerts (backend ignores it), now filters client-side

### Notes
- Frontend-only iteration — zero backend changes
- All TypeScript types aligned to actual Go backend structs (not design doc assumptions)
- 11 files, ~1,415 lines of frontend code
- tsc, eslint, vite build, go build, go test, golangci-lint all pass

## [M5_04] — 2026-03-03 — Statements, Lock Tree & Progress Monitoring

### Added
- **StatementsSection component**: Top-N query table with sort by total_time/io_time/cpu_time/calls/rows, pg_stat_statements config display, fill percentage indicator
- **LockTreeSection component**: Hierarchical lock tree with indented depth display, root blocker highlighting, blocked-by/blocking counts, summary card
- **ProgressSection component**: Active maintenance operations (vacuum, analyze, create_index, cluster, basebackup, copy) with phase display and progress bar
- **useStatements hook**: Fetches GET /instances/{id}/activity/statements with sort and limit params, 10s refetch
- **useLockTree hook**: Fetches GET /instances/{id}/activity/locks, 10s refetch
- **useProgress hook**: Fetches GET /instances/{id}/activity/progress, 10s refetch
- **3 new API endpoints**: GET statements, GET locks, GET progress (added to server detail activity group)
- **TypeScript types**: StatementsResponse, StatementEntry, StatementsConfig, LockTreeResponse, LockEntry, LockTreeSummary, ProgressResponse, ProgressOperation

### Changed
- Server Detail page expanded from 8 to 11 sections with statements, lock tree, and progress tabs

## [M5_03] — 2026-03-03 — Live Data Integration

### Added
- **5 new API endpoints**: GET metrics/current, metrics/history, replication, wait-events, long-transactions (24 total)
- **InstanceConnProvider interface**: Live pgx.Conn per API request to monitored instances (separate from collector connections)
- **Orchestrator.ConnFor()**: Opens fresh connection by instance ID with 5s timeout and application_name = pgpulse_api
- **Storage query methods**: CurrentMetrics (DISTINCT ON), HistoryMetrics (date_trunc aggregation), CurrentMetricValues (fleet enrichment)
- **Fleet enrichment**: `?include=metrics,alerts` query param on GET /instances for one-call fleet loading
- **Fleet Overview page**: Real data via useInstances hook, InstanceCard grid with status dots, metric sparklines, alert badges
- **Server Detail page**: 8 sections — header, key metrics row, time range selector, connection/cache charts, replication, wait events, long transactions, alerts
- **TimeRangeSelector component**: Preset buttons (1h, 6h, 24h, 7d, 30d) + custom date range picker
- **ECharts components**: TimeSeriesChart (line/area with reference lines), ConnectionGauge (semicircular green/amber/red), WaitEventsChart (horizontal bars)
- **TanStack Query hooks**: useInstances, useCurrentMetrics, useMetricsHistory, useReplication, useWaitEvents, useLongTransactions, useInstanceAlerts
- **Zustand timeRangeStore**: Preset-based time ranges computing from/to at query time
- **Formatter library**: formatBytes, formatUptime, formatDuration, formatPercent, formatPGVersion, formatTimestamp, thresholdColor
- **ECharts dark theme**: pgpulse-dark registered globally with brand color palette
- **Server detail components**: HeaderCard, KeyMetricsRow, ReplicationSection, WaitEventsSection, LongTransactionsTable, InstanceAlerts
- **AlertBadge component**: Pill badges for critical/warning counts on fleet cards
- **68 API tests passing** (6 new for metrics, 6 for activity, 3 for replication)

### Changed
- Fleet Overview and Server Detail pages fully rewritten — all mock data removed
- Sidebar dynamically loads instance list from API via useInstances()
- `?include=metrics,alerts` enriches instance list response with latest metric values and active alert counts
- ECharts MarkLineComponent added to echarts-setup for reference lines

### Housekeeping
- Fixed static.go errcheck: `f.Close()` → `_ = f.Close()`
- Wired `apiServer.SetConnProvider(orch)` in main.go so replication/activity endpoints work with real instances
- golangci-lint: 0 issues (was 1 pre-existing + 3 new, all fixed)

## [M5_02] — 2026-03-03 — Auth + RBAC UI

### Added
- **Permission-based RBAC**: 4 roles (super_admin, roles_admin, dba, app_admin) × 5 permissions replacing 2-role hierarchy
- **Separate JWT refresh secret**: `refresh_secret` config field with backwards-compatible fallback to `jwt_secret`
- **Claims include permissions**: Access tokens carry `perms` array and `type` (access/refresh) discriminator
- **ValidateRefreshToken()**: Dedicated method using refresh secret, rejects access tokens
- **UserStore expanded**: 5 new methods — GetByID, List, Update, UpdatePassword, UpdateLastLogin
- **User active/deactivation**: `active` field on User, deactivated users rejected on login and refresh
- **5 new API endpoints**: POST /auth/register, GET /auth/users, PUT /auth/users/{id}, PUT /auth/me/password (19 total)
- **RequirePermission middleware**: Permission-based route guards replacing RequireRole
- **Security headers middleware**: CSP, X-Frame-Options: DENY, X-Content-Type-Options: nosniff, Referrer-Policy
- **Migration 005_expand_roles.sql**: admin→super_admin, viewer→dba, adds `active` and `last_login` columns
- **Frontend auth store**: Access token in Zustand memory, refresh token in localStorage with auto-refresh
- **Frontend API client**: apiFetch() with 401 auto-refresh and concurrent request queuing
- **Frontend permissions**: hasPermission(), getPermissions() mirroring backend RBAC
- **ProtectedRoute + PermissionGate**: Route guards for authentication and permission checks
- **Login page**: Real form with error display and 429 rate limit countdown
- **User management page**: UsersPage with create, activate/deactivate, role change
- **User dropdown in TopBar**: Username, role badge, change password, sign out
- **Sidebar permission filtering**: Nav items filtered by user permissions
- **CreateUserModal, DeactivateUserDialog, ChangePasswordModal**: Admin UI components
- **TanStack Query hooks**: useUsers, useCreateUser, useUpdateUser, useChangePassword

### Changed
- Login response now includes `user` object alongside token pair
- Login handler checks `active` field, updates `last_login` timestamp
- Refresh handler validates via separate refresh secret and checks user active status
- Alert mutation routes use `RequirePermission(PermAlertManagement)` instead of `RequireRole("admin")`
- Initial admin seed uses `super_admin` role (was: `admin`)
- `api.New()` signature unchanged but internal wiring uses permission middleware
- User.id in frontend models changed from `string` to `number`

## [M5_01] — 2026-03-03 — Frontend Scaffold & Application Shell

### Added
- **React 18 + TypeScript frontend** with Vite build pipeline
- **Dark-first theme system** with CSS variables, light mode toggle, system preference detection
- **Application shell** layout: collapsible sidebar (240px/64px), top bar with breadcrumb, content area, status bar
- **Component library skeleton**: StatusBadge, MetricCard, DataTable, PageHeader, Spinner, EmptyState, ErrorBoundary, ThemeToggle, EChartWrapper
- **Apache ECharts integration** via echarts-for-react with custom dark/light themes and tree-shaking
- **React Router v6** with 9 routes: Fleet Overview, Server Detail, Database Detail, Alerts Dashboard, Alert Rules, Administration, User Management, Login, 404
- **State management**: Zustand (theme, layout, auth stores) + TanStack Query v5 (server data fetching)
- **Fleet Overview showcase page** with mock metric cards, ECharts line chart with data zoom, sortable server table
- **go:embed integration**: frontend builds to web/dist/, embedded into Go binary, served by chi router with SPA fallback
- **CORS middleware** (optional, for Vite dev server proxy during development)
- **Health check hook**: StatusBar shows API connection status via /api/v1/health

### Changed
- Server continues running when orchestrator has no connected instances (graceful degradation)
- Go test commands use `./cmd/... ./internal/...` instead of `./...` to skip web/node_modules/

### Tech Stack
- React 18.3, TypeScript 5.8, Vite 6.4, Tailwind CSS 4.1
- Apache ECharts 5.6 via echarts-for-react 3.0
- Zustand 5.0, TanStack Query 5.75, React Router 7.6
- Lucide React for icons, ESLint 9.x with flat config
