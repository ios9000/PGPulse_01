# Spec — Hardened Patroni, etcd and Agent Clients

**Milestone:** M17 — Cluster model + cross-tier RCA
**Status:** Approved 2026-12-26 (all five decisions in §7); build status in §8
**Date:** 2026-12-26
**Related:** `.claude/rules/cloud-vm-security.md`, `docs/specs/cluster-entity.md`, `docs/specs/tier-adapter.md`, `deploy/demo/cluster/`

---

## 1. Goal

PGPulse must be able to read a cluster that follows `.claude/rules/cloud-vm-security.md`:
Patroni and etcd behind mutual TLS with a private CA, etcd with authentication and
without the v2 API, and an agent that does not answer strangers.

## 2. Non-goals

- No write access to Patroni or etcd. PGPulse stays a reader.
- No option to skip certificate checks.
- No certificate or secret handling in the API or the database.
- The Patroni collector defects listed in `docs/specs/patroni-adapter.md` §3 stay with C3.

## 3. Connection profiles

A profile names the material for one kind of connection. Addresses refer to it by name.

```yaml
connection_profiles:
  - name: demo                                 # used for Patroni and the agents
    ca_file: /etc/pgpulse/tls/ca.crt           # trust only this CA; empty means the system's public CAs
    cert_file: /etc/pgpulse/tls/client.crt     # PGPulse's own client certificate
    key_file: /etc/pgpulse/tls/client.key
  - name: demo-etcd
    ca_file: /etc/pgpulse/tls/ca.crt
    cert_file: /etc/pgpulse/tls/client.crt
    key_file: /etc/pgpulse/tls/client.key
    username: pgpulse                          # etcd only
    password_file: /etc/pgpulse/secrets/etcd_password

instances:
  - id: pg-01
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: demo
    etcd_endpoints: ["https://10.20.0.11:2379", "https://10.20.0.12:2379", "https://10.20.0.10:2379"]
    etcd_profile: demo-etcd
    agent_url: "https://10.20.0.11:9187"
    agent_profile: demo
```

Two more keys are optional: `server_name`, for a certificate that does not carry the
address PGPulse connects to, and `token_file` (agent only).

Profiles live only in the YAML file. The database and the API carry the profile name,
never a path or a secret, so an API user cannot make the server read a file. Secrets come
from files because `PGPULSE_*` variables cannot reach keys that contain an underscore.

With the cluster entity (C1) the names move to the cluster record:
`clusters[].patroni.profile` and `clusters[].etcd.profile`.

### 3.1 Startup stops when

- a profile name is unknown or used twice, a file is missing, or a certificate and key do not match;
- a key, password or token file is accessible to every user on the host (not checked on Windows);
- a profile is used with an `http://` address, or an address contains a user name or password;
- a password is set for anything but etcd, or a token for anything but the agent;
- a password or token has no `ca_file`: a secret goes only to a server that CA signed;
- a profile is combined with `patroni_ctl_path`, `patroni_config` or `etcd_ctl_path`, because
  the command-line fallback would hide a failed TLS connection.

### 3.2 While running

- An expired certificate stops only that connection and is logged; other instances carry on.
  A warning starts 30 days before expiry.
- Certificate, key and secret files are read again when they change, so rotation needs no
  restart. If the new files cannot be used, the previous ones stay in use and the reason is logged.
- TLS 1.2 is the minimum and redirects are not followed.
- `http://` addresses without a profile keep working. They log a warning at startup unless
  they are loopback.
- A profile that cannot be used never falls back to a connection without it.

## 4. What PGPulse can do with its credentials

| Server | PGPulse holds | It can | It cannot |
|---|---|---|---|
| Patroni | client certificate, no password | read cluster state, history and configuration | restart, switch over or change configuration (401) |
| etcd | client certificate and a user with no role | list members, read status and health | read or write any key (403) |
| Agent | client certificate, or a token | read OS metrics | nothing else is offered |

Checked on 2026-12-26 against Patroni 3.2.2, 4.1.6 and 5.0.0, and etcd 3.4.30 (Ubuntu 24.04
package), 3.4.45, 3.5.37, 3.6.18 and 3.7.5.

- PGPulse's certificate carries no common name, `DNS:pgpulse` and the `clientAuth` usage only.
  etcd's v3 JSON gateway rejects a client certificate that has a common name.
- The etcd client uses the v3 JSON gateway. The v2 API is off in a hardened cluster.
- etcd 3.4.45 gives the status call to root only. There the leader is found through
  `etcd_server_is_leader` on `/metrics`, which needs only the certificate.
- PGPulse asks every endpoint and takes the leader named in the newest raft term, so a
  member that is cut off cannot report a second leader. When no endpoint can say who leads,
  `cluster.etcd.leader_count` has no value; 0 means that there is no leader.

## 5. The agent

```yaml
agent:
  listen_addr: "10.20.0.11:9187"
  tls_cert: /etc/pgpulse/tls/agent.crt
  tls_key: /etc/pgpulse/tls/agent.key
  client_ca_file: /etc/pgpulse/tls/ca.crt      # a client certificate from this CA is required
  allowed_clients: ["pgpulse"]                 # and it must carry one of these DNS names
  # token_file: /etc/pgpulse/secrets/agent_token   # for sites without their own CA
```

- The agent refuses to start on an address other than loopback without TLS and client
  authentication, unless `allow_insecure_http: true`. The default address is `127.0.0.1:9187`.
  A missing config file is an error. **This breaks agents that run without a certificate today**,
  so the changelog entry and the upgrade notes must say so.
- `client_ca_file` with an empty `allowed_clients` is refused. The same CA usually signs the
  node certificates, and without the list each node could read the other's agent.
- With `client_ca_file` and `token_file` both set, a caller needs both. Every route is
  protected, `/health` included.
- The certificate is checked on every request and not only when the connection is opened,
  because PGPulse's connections stay open: an expired certificate or a removed CA ends those too.
- `token_file` holds one token per line, at most two, so a token can be replaced without a gap.
  White space and line endings are trimmed and blank lines ignored. A token has at least 32
  characters (`openssl rand -hex 32`). The rules hold on every re-read, not only at startup.
- PGPulse's own `token_file`, in the connection profile, holds exactly one token. To replace a
  token: add the new one to the agent's file, change PGPulse's file, then remove the old one
  from the agent's file. No restart is needed.

## 6. Agent authentication and adapter tokens

| | Agent certificate or token | Adapter token (`pgpa_...`) |
|---|---|---|
| Who calls whom | PGPulse server calls the agent | external tool calls the PGPulse server |
| Who checks it | the agent, which has no database | the server, against a hash in its database |
| What it opens | the agent's read-only pages on that host | the ingest routes only, within the adapter's scope |
| Where it is managed | files on both hosts | the adapter admin routes (`docs/specs/tier-adapter.md`) |

Neither side accepts a `pgpa_` token in an agent `token_file`, at startup or on a re-read, so
one secret cannot serve both purposes. The agent is not a user or an adapter in PGPulse.

## 7. Decisions (approved 2026-12-26)

1. The agent refuses plain HTTP off loopback unless `allow_insecure_http: true` (§5).
2. PGPulse supports no Patroni REST password. Patroni never asks for it on reads, and holding
   it would let a compromised PGPulse restart or switch over the cluster.
3. The agent accepts a client certificate, a token, or both. The cluster kit uses the certificate.
4. Per-instance `*_profile` keys are built now and move to the cluster record in C1.
5. The cluster kit replaces Ubuntu's etcd package with upstream 3.5.37, pinned by SHA-256.
   etcd 3.5 is maintained until July 2027.

## 8. Build order

| # | Pull request | Status |
|---|---|---|
| 1 | Profiles and Patroni client: `ca_file`, `cert_file`, `key_file`, `server_name`, `patroni_profile` | merged (PR 39) |
| 2 | etcd client on the v3 API: `username`, `password_file`, `etcd_profile` | merged (PR 40) |
| 3 | Agent TLS and authentication, in the agent and in the server's scraper: `token_file`, `agent_profile` | merged (PR 41) |
| 4 | Cluster kit: client-only certificate and etcd user for PGPulse, etcd 3.5.37, the agent on both database nodes, new negative tests. Opens port 9187 from the management node, so it needs the owner's explicit approval | built, open for review |

A key is accepted by the server only from the pull request that makes it work.
