# Cloud VM Security Rules

Mandatory for every cloud-hosted VM this project provisions or deploys to: demo
stands, test clusters and any script, template or document that sets one up.
`deploy/demo/cluster/` is the reference implementation.

## 1. Network isolation, inbound and outbound
- Patroni (8008), etcd (2379/2380), HAProxy statistics (7000), PostgreSQL and
  PgBouncer live on a private management or cluster segment only. No public exposure.
- Never bind a service to all interfaces. Host firewall with default drop in both
  directions, in addition to the provider firewall.
- Outbound traffic from database nodes is limited to explicitly required
  destinations. Everything else is dropped and logged.

## 2. Patroni and etcd
- Patroni REST API: TLS, authentication and a strict IP allowlist.
- etcd: TLS with client certificates, authentication and RBAC. No unauthenticated
  or plain HTTP endpoint, no v2 API. Check compatibility with Patroni's DCS client.

## 3. SSH, agent access and secrets
- No direct SSH login for `postgres`, `root` or any other service account.
- One dedicated, least-privilege admin or agent user, key-only, reachable only
  from an explicit allowlist, a bastion or a VPN.
- Secrets, private keys, real addresses and incident details never go into the
  repository, pull requests or issues.

## 4. Fail closed, verify, review
- Setup scripts abort when authentication, TLS or a firewall or network
  restriction is missing.
- Before handoff, negative tests must prove that unauthenticated Patroni API and
  etcd requests are rejected.
- CI checks templates for accidental public exposure.
- Firewall, configuration and key changes stay reviewable. Changing what is
  exposed needs the owner's explicit approval first, every time.

## 5. Logging and detection
- NTP time sync on every VM; logs are shipped off the node.
- Every deployment documents what to watch after launch: SSH logins as `postgres`
  and new SSH keys; changes to Patroni or etcd configuration and callbacks,
  `pg_hba.conf`, `archive_command` and `restore_command`; new database roles, cron
  entries, systemd units and binaries; unexpected outbound connections.
