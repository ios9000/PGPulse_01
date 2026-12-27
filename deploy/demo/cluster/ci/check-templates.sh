#!/usr/bin/env bash
# CI guard for the hardened cluster kit: fails when a template or script change
# would expose a service, weaken authentication or put a secret in the repository.
# Runs without any VM: static rules, then a render with throwaway secrets.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
T="$HERE/templates"
failed=0
bad()  { printf 'FAIL  %s\n' "$*"; failed=$((failed + 1)); }
good() { printf 'ok    %s\n' "$*"; }
must_have() { if grep -Eq -- "$2" "$1"; then good "$(basename "$1"): $3"; else bad "$(basename "$1"): missing: $3"; fi; }
must_not()  { if grep -Eqr -- "$2" "$1"; then bad "$3: $(grep -Ern -- "$2" "$1" | head -3 | tr '\n' ' ')"; else good "$3"; fi; }

# --- scripts parse and lint
for f in "$HERE"/*.sh "$HERE"/ci/*.sh; do bash -n "$f" || bad "$(basename "$f") does not parse"; done
if command -v shellcheck >/dev/null; then
	if (cd "$HERE" && shellcheck -x ./*.sh ci/*.sh); then good "shellcheck"; else bad "shellcheck"; fi
else
	printf 'skip  shellcheck is not installed\n'
fi

# --- no public exposure in any template
must_not "$T" '(^|[^0-9.])0\.0\.0\.0|\[::\]|(listen|bind|listen_addr|http_port|address)[^#]*[ =:"]\*([: "]|$)' "no template binds to all interfaces"
must_not "$T" 'http://' "no template uses a plain HTTP URL"
must_not "$T" '\btrust\b|sslmode[=: ]+(disable|allow|prefer)|hostnossl|^\s*-?\s*host\s' "no trust or non-TLS PostgreSQL access rule"
must_not "$T" 'verify (none|optional)|verify_client: (none|optional)|insecure|skip.?verify' "no template turns certificate verification off"
must_not "$T" 'callbacks:|on_start|on_role_change|on_stop|pre_promote|post_bootstrap|post_init|archive_command|restore_command' "no Patroni callback or archive/restore command"

# --- required protections
for f in "$T"/nftables.*.conf.tmpl; do
	if [ "$(grep -c 'policy drop;' "$f")" -eq 3 ]; then good "$(basename "$f"): default drop on input, forward and output"
	else bad "$(basename "$f"): default drop is not set on all three chains"; fi
	must_not "$f" 'policy accept' "$(basename "$f"): no accept policy"
	# Every rule that opens a port names who may use it; DHCP renewal, NTP upstream and the squid user are the stated exceptions.
	open="$(grep -E 'dport.*accept' "$f" | grep -Ev 'ip saddr|ip daddr|meta skuid "proxy"|comment "(DHCP lease renewal|NTP upstream)"' || true)"
	if [ -z "$open" ]; then good "$(basename "$f"): every port rule names an address"; else bad "$(basename "$f"): port open to any address: $open"; fi
done
must_have "$T/nftables.mon.conf.tmpl" 'ip saddr \{ @@ADMIN_ELEMENTS@@ \} tcp dport 22 accept' "SSH only from the admin allowlist"
must_have "$T/nftables.db.conf.tmpl" 'ip saddr @@MON_IP@@ tcp dport 22 accept' "SSH only from the bastion"
must_have "$T/nftables.db.conf.tmpl" 'ip saddr @@MON_IP@@ tcp dport 9187 accept' "agent port only from mon-01"
if [ "$(grep -Ec '\b9187\b' "$T/nftables.db.conf.tmpl")" -eq 1 ]; then good "nftables.db.conf.tmpl: one rule for the agent port"
else bad "nftables.db.conf.tmpl: more than one rule names the agent port 9187"; fi
for f in nftables.mon.conf.tmpl nftables.db.conf.tmpl nftables.store.conf.tmpl; do
	if grep -Eq '\b8989\b' "$T/$f"; then bad "$f: names the PGPulse web port 8989; the pages stay behind the SSH tunnel"
	else good "$f: no rule for the PGPulse web port"; fi
done
must_have "$T/nftables.store.conf.tmpl" 'ip saddr @@MON_IP@@ tcp dport 22 accept' "SSH only from the bastion"
must_have "$T/nftables.store.conf.tmpl" 'ip saddr @@MON_IP@@ tcp dport 5432 accept' "metric store only from mon-01"
if grep -Eq '@@PG0[12]_IP@@|@@PEER_IP@@|@@ADMIN_ELEMENTS@@' "$T/nftables.store.conf.tmpl"; then bad "nftables.store.conf.tmpl: names a machine other than mon-01"
else good "nftables.store.conf.tmpl: mon-01 is the only peer"; fi
must_have "$T/store.postgresql.conf.tmpl" "^listen_addresses = '@@NODE_IP@@'\$" "listens on the private address only"
must_have "$T/store.postgresql.conf.tmpl" '^ssl = on$' "TLS"
must_have "$T/store.postgresql.conf.tmpl" "^password_encryption = 'scram-sha-256'\$" "SCRAM authentication"
if [ "$(grep -Evc '^\s*(#|$)' "$T/store.pg_hba.conf.tmpl")" -eq 2 ]; then good "store.pg_hba.conf.tmpl: two access rules"
else bad "store.pg_hba.conf.tmpl: expected exactly two access rules"; fi
must_have "$T/store.pg_hba.conf.tmpl" '^local +all +postgres +peer$' "local administration by the system user postgres"
must_have "$T/store.pg_hba.conf.tmpl" '^hostssl +pgpulse +pgpulse +@@MON_IP@@/32 +scram-sha-256$' "PGPulse from mon-01, TLS and SCRAM"
must_have "$T/pgpulse-server.yml.tmpl" '^  listen: "127\.0\.0\.1:8989"' "loopback only"
must_have "$T/pgpulse-server.yml.tmpl" '^  enabled: true$' "sign-in is on"
must_have "$T/pgpulse-server.yml.tmpl" '^  initial_admin:' "first admin from auth.initial_admin"
must_have "$T/pgpulse-server.yml.tmpl" '^  dsn: .*sslmode=verify-full ' "metric store over verified TLS"
must_not "$T/pgpulse-server.yml.tmpl" 'allow_insecure_http|seed_admin' "no plain HTTP switch and no legacy seed_admin key"
must_have "$T/pgpulse-server.service.tmpl" '^User=pgpulse$' "runs as pgpulse"
must_have "$T/pgpulse-server.service.tmpl" '^Requires=nftables.service$' "bound to the firewall"
must_have "$T/pgpulse-agent.yml.tmpl" '^  tls_cert: ' "TLS"
must_have "$T/pgpulse-agent.yml.tmpl" '^  client_ca_file: ' "client certificate required"
must_have "$T/pgpulse-agent.yml.tmpl" '^  allowed_clients: \["pgpulse"\]$' "only PGPulse's certificate is accepted"
must_have "$HERE/node.sh" '^ETCD_SHA256=[0-9a-f]{64}$' "the etcd download is pinned by checksum"
must_have "$HERE/node.sh" '"https://github\.com/etcd-io/etcd/releases/download/' "etcd comes from the project's GitHub release"
must_have "$T/etcd.default.tmpl" '^ETCD_CLIENT_CERT_AUTH=true$' "client certificates required"
must_have "$T/etcd.default.tmpl" '^ETCD_PEER_CLIENT_CERT_AUTH=true$' "mutual TLS between peers"
must_have "$T/etcd.default.tmpl" '^ETCD_ENABLE_V2=false$' "v2 API off"
must_have "$T/patroni.yml.tmpl" '^  verify_client: required$' "REST API requires a client certificate"
must_have "$T/patroni.yml.tmpl" '^  authentication:$' "REST API password for changing calls"
must_have "$T/patroni.yml.tmpl" '^  allowlist:$' "REST API allowlist"
must_have "$T/patroni.yml.tmpl" '^  protocol: https$' "etcd over TLS"
must_have "$T/patroni.yml.tmpl" '^  username: patroni$' "etcd login as the limited role"
must_have "$T/pgbouncer.ini.tmpl" '^client_tls_sslmode = require$' "TLS required"
must_have "$T/pgbouncer.ini.tmpl" '^auth_type = scram-sha-256$' "SCRAM authentication"
must_have "$T/haproxy.cfg.tmpl" 'bind 127\.0\.0\.1:7000' "statistics on loopback only"
must_have "$T/haproxy.cfg.tmpl" 'stats auth ' "statistics need a password"
must_have "$T/haproxy.cfg.tmpl" 'check-ssl verify required' "health checks verify the Patroni certificate"
for kw in 'PermitRootLogin no' 'PasswordAuthentication no' 'KbdInteractiveAuthentication no' 'AllowUsers @@ADMIN_USER@@' 'DenyUsers root postgres'; do
	must_have "$T/sshd.conf.tmpl" "^$kw" "$kw"
done
must_have "$T/squid.conf.tmpl" '^http_access deny all$' "proxy denies everything not allowlisted"
must_have "$T/rsyslog.receive.conf.tmpl" 'secpath-replace' "received host names cannot escape the log directory"
must_have "$T/rsyslog.receive.conf.tmpl" 'AuthMode="x509/name"' "log receiver pins its senders"
must_have "$T/rsyslog.forward.conf.tmpl" 'StreamDriverPermittedPeers="mon-01"' "log sender pins its receiver"
must_have "$HERE/deploy.sh" 'files/squid\.conf' "the proxy allowlist is part of the approval code"

# --- no secrets in the repository copy
must_not "$HERE" 'BEGIN [A-Z ]*PRIVATE KEY' "no private key in the kit"
literal="$(grep -Ern -i 'password|jwt_secret|stats auth' "$T" | grep -v '@@' | grep -Ev 'password_encryption|PasswordAuthentication|PermitEmptyPasswords|password_file: /|:[0-9]+:# ' || true)"
if [ -z "$literal" ]; then good "credentials in templates are tokens only"; else bad "a template holds a literal credential instead of an @@TOKEN@@: $literal"; fi
for f in cluster.conf passwords.conf; do
	if [ -z "$(git -C "$HERE" ls-files "*$f" 2>/dev/null)" ]; then good "$f is not committed"; else bad "$f is committed"; fi
done

# --- render with throwaway secrets; the guards in the scripts must hold
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
export PGCLUSTER_HOME="$tmp/state"; mkdir -p "$PGCLUSTER_HOME"
cp "$HERE/cluster.conf.example" "$PGCLUSTER_HOME/cluster.conf"
if "$HERE/pki.sh" >/dev/null && "$HERE/deploy.sh" render >/dev/null; then good "example configuration renders"; else bad "example configuration does not render"; fi
if [ -n "$(grep -rl '@@' "$PGCLUSTER_HOME"/render/*/files || true)" ]; then bad "a rendered file still holds a token"; else good "no token left in rendered files"; fi
for node in pg-01 pg-02 store-01; do
	left="$(grep -rlF -e "$(sed -n 's/^ETCD_PGPULSE_PASS="\(.*\)"$/\1/p' "$PGCLUSTER_HOME/secrets/passwords.conf")" \
		-e "$(sed -n 's/^PGPULSE_JWT_SECRET="\(.*\)"$/\1/p' "$PGCLUSTER_HOME/secrets/passwords.conf")" \
		-e "$(sed -n 's/^PGPULSE_ADMIN_PASS="\(.*\)"$/\1/p' "$PGCLUSTER_HOME/secrets/passwords.conf")" \
		-e "$(sed -n 2p "$PGCLUSTER_HOME/secrets/pgpulse.key")" "$PGCLUSTER_HOME/render/$node" || true)"
	if [ -z "$left" ]; then good "$node gets no PGPulse key or password"; else bad "$node holds a PGPulse secret: $left"; fi
done
crt="$(openssl x509 -in "$PGCLUSTER_HOME/secrets/pgpulse.crt" -noout -subject -ext extendedKeyUsage,subjectAltName)"
if grep -q 'DNS:pgpulse$' <<<"$crt" && grep -q '^ *TLS Web Client Authentication$' <<<"$crt" && ! grep -q 'CN *=' <<<"$crt"; then
	good "PGPulse's certificate is for client use only and has no CN"
else bad "PGPulse's certificate is not client-only or has a CN: $crt"; fi
if [ -n "$(grep -Erl '(^|[^0-9.])0\.0\.0\.0' "$PGCLUSTER_HOME"/render/*/files || true)" ]; then bad "a rendered config binds to all interfaces"; else good "rendered configs bind to the private address or loopback"; fi
if "$HERE/deploy.sh" all >/dev/null 2>&1; then bad "deploy.sh all ran without an approval code"; else good "deploy.sh all refuses to run without an approval code"; fi
sed -i 's#^ADMIN_CIDRS=.*#ADMIN_CIDRS="0.0.0.0/0"#' "$PGCLUSTER_HOME/cluster.conf"
if "$HERE/deploy.sh" check >/dev/null 2>&1; then bad "an open SSH allowlist (0.0.0.0/0) was accepted"; else good "an open SSH allowlist is refused"; fi
if PGCLUSTER_HOME="$HERE/.state" "$HERE/deploy.sh" check >/dev/null 2>&1; then bad "a state directory inside the repository was accepted"; else good "a state directory inside the repository is refused"; fi
# nft syntax validation needs the nft binary and root (directly or through sudo).
# Set CLUSTER_KIT_REQUIRE_NFT=1 (CI does) to make a skip a failure.
nft_cmd=()
if command -v nft >/dev/null; then
	if [ "$(id -u)" -eq 0 ]; then nft_cmd=(nft); elif sudo -n true 2>/dev/null; then nft_cmd=(sudo -n "$(command -v nft)"); fi
fi
if [ "${#nft_cmd[@]}" -gt 0 ]; then
	sed -i 's#^ADMIN_CIDRS=.*#ADMIN_CIDRS="203.0.113.10/32"#' "$PGCLUSTER_HOME/cluster.conf"; "$HERE/deploy.sh" render >/dev/null
	nft_failed=0
	for f in "$PGCLUSTER_HOME"/render/*/files/nftables*.conf; do
		if ! "${nft_cmd[@]}" -c -f "$f" 2>/dev/null; then
			bad "nft rejects $(basename "$(dirname "$(dirname "$f")")")/$(basename "$f")"; nft_failed=$((nft_failed + 1))
		fi
	done
	[ "$nft_failed" -eq 0 ] && good "nft accepts every rendered rule set"
elif [ "${CLUSTER_KIT_REQUIRE_NFT:-0}" = 1 ]; then
	bad "nft syntax validation could not run (needs nft and root) but CLUSTER_KIT_REQUIRE_NFT=1"
else
	printf 'SKIP  nft syntax validation was NOT run (needs the nft binary and root); the rule sets are unchecked here\n'
fi

[ "$failed" -eq 0 ] || { printf '\n%s check(s) failed\n' "$failed"; exit 1; }
printf '\nall checks passed\n'
