#!/usr/bin/env bash
# Node-side steps of the hardened Patroni demo cluster. Run as root on a VM by
# deploy.sh; not meant to be started by hand except for "verify" and "audit".
#
# Steps: install-bundle | ssh | firewall bootstrap|final | packages | tls | proxy
#        | etcd-install | time | logs | etcd | etcd-wait | etcd-auth | patroni
#        | patroni-wait | pg-roles | pgbouncer | haproxy | agent | metric-store | pgpulse
#        | verify TOKEN | audit
#
# Every service step fails closed: it refuses to run unless the firewall is
# loaded with default drop and the node's TLS material is in place.
set -euo pipefail
umask 077

BUNDLE=/opt/pgcluster/bundle
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TLS=/etc/pgcluster/tls
export DEBIAN_FRONTEND=noninteractive

# etcd comes from the project's GitHub release. Ubuntu 24.04 ships 3.4.30, where a
# client certificate alone, without a login, is enough to raise an alarm that stops
# all writes (CVE-2026-33413, fixed in 3.5.28). The checksum is the one published in
# SHA256SUMS of the release. etcd 3.5 is maintained until July 2027.
ETCD_VERSION=3.5.37
ETCD_SHA256=0efac60d0d5546b1745a52856fd7d3317b1485a2b5f4abbed0f45a2d39cd8974

die()  { printf 'ERROR [%s]: %s\n' "${NODE_NAME:-node}" "$*" >&2; exit 1; }
info() { printf '    %s\n' "$*"; }
ok()   { printf '    ok: %s\n' "$*"; }

[ "$(id -u)" -eq 0 ] || die "run as root"
# shellcheck disable=SC1091
. "$SELF_DIR/node.conf"
# shellcheck disable=SC1091
. "$SELF_DIR/secrets.conf"
FILES="$SELF_DIR/files"

# ---------- fail-closed guards ----------

require_firewall() {
	local rules
	rules="$(nft list table inet pgcluster 2>/dev/null)" || die "firewall table inet pgcluster is not loaded; refusing to continue"
	[ "$(grep -c 'policy drop' <<<"$rules")" -ge 3 ] || die "firewall is loaded without default drop on input, forward and output"
	if grep -q 'BOOTSTRAP ONLY' <<<"$rules" && [ "${1:-}" != allow-bootstrap ]; then
		die "the bootstrap firewall is still active; run the 'firewall final' step first"
	fi
	systemctl is-enabled --quiet nftables || die "nftables.service is not enabled; the firewall would be lost on reboot"
}

require_tls() {
	local f
	for f in ca.crt node.crt node.key; do [ -s "$TLS/$f" ] || die "missing $TLS/$f; run the tls step first"; done
	openssl verify -CAfile "$TLS/ca.crt" "$TLS/node.crt" >/dev/null 2>&1 || die "node certificate does not verify against the cluster CA"
	openssl x509 -in "$TLS/node.crt" -noout -checkend 86400 >/dev/null || die "node certificate expires within a day"
	local san
	san="$(openssl x509 -in "$TLS/node.crt" -noout -ext subjectAltName 2>/dev/null || true)"
	grep -q "IP Address:$NODE_IP" <<<"$san" || die "node certificate is not issued for $NODE_IP"
}

require_role() { [ "$ROLE" = "$1" ] || die "this step runs only on a '$1' node"; }

# Packages must not start a service with its unsafe default configuration.
block_service_start()   { printf '#!/bin/sh\nexit 101\n' >/usr/sbin/policy-rc.d; chmod 755 /usr/sbin/policy-rc.d; }
unblock_service_start() { rm -f /usr/sbin/policy-rc.d; }

tls_copy() { # tls_copy DIR OWNER: a private copy of the TLS files for one service account
	[ -d "$(dirname "$1")" ] || install -d -m 0755 "$(dirname "$1")"
	install -d -m 0750 -o "$2" -g "$2" "$1"
	install -m 0644 -o "$2" -g "$2" "$TLS/ca.crt" "$TLS/node.crt" "$1/"
	install -m 0600 -o "$2" -g "$2" "$TLS/node.key" "$1/node.key"
}

service_user() { # service_user NAME: a system account without a login shell or a password
	if ! getent passwd "$1" >/dev/null; then
		useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$1"
	fi
	[ "$(id -u "$1")" -lt 1000 ] || die "account $1 exists as a login user; the cluster needs that name for a service"
}

install_secret() { # install_secret FILE OWNER: standard input becomes a file only OWNER can read
	install -m 0600 -o "$2" -g "$2" /dev/stdin "$1"
}

# A service must not come up at boot before the firewall is loaded and its address exists.
bind_to_firewall() {
	install -d -m 0755 "/etc/systemd/system/$1.service.d"
	printf '[Unit]\nRequires=nftables.service\nWants=network-online.target\nAfter=nftables.service network-online.target\n' >"/etc/systemd/system/$1.service.d/10-pgcluster-firewall.conf"
	chmod 644 "/etc/systemd/system/$1.service.d/10-pgcluster-firewall.conf"
	systemctl daemon-reload
}

CURL_MTLS=(curl -sS --max-time 5 --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key")
etcdctl_tls() { etcdctl --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" "$@"; }
ALL_ETCD="https://$PG01_IP:2379,https://$PG02_IP:2379,https://$MON_IP:2379"

# ---------- steps ----------

step_install_bundle() {
	install -d -m 0700 /opt/pgcluster
	rm -rf "$BUNDLE"
	cp -a "$SELF_DIR" "$BUNDLE"
	chown -R root:root "$BUNDLE"; chmod -R go-rwx "$BUNDLE"
	[ "$SELF_DIR" = "$BUNDLE" ] || rm -rf "$SELF_DIR"
	ok "bundle installed in $BUNDLE"
}

step_ssh() {
	local home keys
	home="$(getent passwd "$ADMIN_USER" | cut -d: -f6)" || die "admin user $ADMIN_USER does not exist"
	keys="$home/.ssh/authorized_keys"
	[ -s "$keys" ] || die "$keys is empty; hardening SSH now would lock you out"
	# Only the admin user logs in over SSH. Keys of every other account are removed:
	# root and service accounts, and also other login users such as the image's
	# default "ubuntu" (AllowUsers already refuses them; a leftover key would
	# become usable again the moment that line is lost). Passwords of root and
	# service accounts are locked.
	local user uid uhome
	while IFS=: read -r user _ uid _ _ uhome _; do
		[ "$user" = "$ADMIN_USER" ] && continue
		if [ -e "$uhome/.ssh/authorized_keys" ] || [ -e "$uhome/.ssh/authorized_keys2" ]; then
			info "removing SSH keys of $user"
			rm -f "$uhome/.ssh/authorized_keys" "$uhome/.ssh/authorized_keys2"
		fi
		if [ "$uid" -lt 1000 ] || [ "$user" = nobody ]; then passwd -l "$user" >/dev/null 2>&1 || true; fi
	done </etc/passwd
	install -m 0644 "$FILES/sshd.conf" /etc/ssh/sshd_config.d/00-pgcluster.conf
	sshd -t || { rm -f /etc/ssh/sshd_config.d/00-pgcluster.conf; die "sshd rejected the hardened configuration; it was removed again"; }
	systemctl reload ssh
	ok "SSH: key only, $ADMIN_USER only"
}

step_firewall() {
	local mode="${1:-final}" src="$FILES/nftables.conf"
	if [ "$mode" = bootstrap ]; then
		require_role mon
		src="$FILES/nftables.bootstrap.conf"
	fi
	if ! command -v nft >/dev/null; then
		# A fresh VM without nft: fetch only this package. The other nodes go through the proxy on mon-01.
		[ "$ROLE" = mon ] || write_apt_proxy
		block_service_start; apt-get update -qq; apt-get install -y -qq nftables; unblock_service_start
	fi
	[ "$(grep -c 'policy drop' "$src")" -eq 3 ] || die "rendered firewall lacks default drop on all three chains"
	nft -c -f "$src" || die "rendered firewall does not load"
	if systemctl is-active --quiet ufw 2>/dev/null; then ufw --force disable >/dev/null; systemctl disable --now ufw >/dev/null 2>&1 || true; fi
	install -m 0600 "$src" /etc/nftables.conf
	systemctl enable nftables >/dev/null 2>&1
	nft -f /etc/nftables.conf
	if [ "$mode" = bootstrap ]; then require_firewall allow-bootstrap; else require_firewall; fi
	ok "firewall loaded ($mode), default drop in and out"
}

write_apt_proxy() {
	printf 'Acquire::http::Proxy "http://%s:3128";\nAcquire::https::Proxy "http://%s:3128";\n' "$MON_IP" "$MON_IP" \
		>/etc/apt/apt.conf.d/90pgcluster-proxy
	chmod 644 /etc/apt/apt.conf.d/90pgcluster-proxy
}

# Ubuntu has no TimescaleDB package; the PostgreSQL project's archive has the Apache-licensed
# build for its own PostgreSQL packages. The key that signs it comes with postgresql-common.
add_postgresql_archive() {
	local key=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc codename
	codename="$(. /etc/os-release && printf '%s' "$VERSION_CODENAME")"
	[ -s "$key" ] || die "postgresql-common brought no key for apt.postgresql.org"
	printf 'Types: deb\nURIs: https://apt.postgresql.org/pub/repos/apt\nSuites: %s-pgdg\nComponents: main\nSigned-By: %s\n' "$codename" "$key" \
		>/etc/apt/sources.list.d/pgdg.sources
	chmod 644 /etc/apt/sources.list.d/pgdg.sources
	apt-get update -qq -o APT::Update::Error-Mode=any \
		|| die "cannot read apt.postgresql.org through the package proxy; is it in PROXY_ALLOW_DOMAINS?"
}

# createcluster.conf keeps the package from creating its default cluster "main" on port 5432.
# An image that came with PostgreSQL can have one all the same. It may hold data, so it is not dropped here.
refuse_other_clusters() {
	local found
	found="$(pg_lsclusters -h | awk '$2 != "pgpulse" {print $1 "/" $2}' | tr '\n' ' ')"
	[ -z "$found" ] || die "this machine already has a PostgreSQL cluster: $found; if nothing in it is needed, remove it with 'pg_dropcluster --stop VERSION NAME' and run the deploy again"
}

step_packages() {
	if [ "$ROLE" = mon ]; then require_firewall allow-bootstrap; else require_firewall; write_apt_proxy; fi
	block_service_start
	trap unblock_service_start EXIT
	install -d -m 0755 /etc/postgresql-common
	printf 'create_main_cluster = false\n' >/etc/postgresql-common/createcluster.conf
	chmod 644 /etc/postgresql-common/createcluster.conf
	apt-get update -qq
	local common=(curl openssl chrony rsyslog rsyslog-gnutls logrotate cron)
	if [ "$ROLE" = mon ]; then
		apt-get install -y -qq "${common[@]}" squid haproxy "postgresql-client-$PG_VERSION"
	elif [ "$ROLE" = store ]; then
		apt-get install -y -qq "${common[@]}" postgresql-common
		add_postgresql_archive
		apt-get install -y -qq "postgresql-$PG_VERSION" "postgresql-$PG_VERSION-timescaledb"
	else
		apt-get install -y -qq "${common[@]}" "postgresql-$PG_VERSION" patroni python3-etcd python3-psycopg2 pgbouncer
	fi
	# Nothing runs until its hardened configuration is written by a later step.
	systemctl disable --now etcd patroni pgbouncer haproxy squid >/dev/null 2>&1 || true
	unblock_service_start; trap - EXIT
	if [ "$ROLE" != mon ]; then refuse_other_clusters; fi
	if [ "$ROLE" != store ]; then
		service_user etcd      # etcd itself comes from etcd-install, not from a package
		service_user pgpulse   # the agent on the database nodes, the server on mon-01
	fi
	ok "packages and service accounts installed, services held back"
}

step_tls() {
	install -d -m 0700 /etc/pgcluster "$TLS"
	install -m 0644 "$SELF_DIR/tls/ca.crt" "$SELF_DIR/tls/node.crt" "$TLS/"
	install -m 0600 "$SELF_DIR/tls/node.key" "$TLS/node.key"
	chmod 711 /etc/pgcluster   # service accounts reach only their own tls-* copy
	require_tls
	tls_copy /etc/pgcluster/tls-syslog syslog
	if [ "$ROLE" != store ]; then tls_copy /etc/etcd/tls etcd; fi
	if [ "$ROLE" != mon ]; then tls_copy /etc/pgcluster/tls-postgres postgres; fi
	if [ "$ROLE" = db ]; then tls_copy /etc/pgcluster/tls-agent pgpulse; fi
	ok "TLS material installed"
}

step_proxy() {
	require_role mon; require_firewall allow-bootstrap
	install -m 0644 "$FILES/squid.conf" /etc/squid/squid.conf
	squid -k parse >/dev/null 2>&1 || die "squid rejected its configuration"
	systemctl enable squid >/dev/null 2>&1; systemctl restart squid
	write_apt_proxy
	apt-get update -qq || die "apt does not work through the package proxy"
	ok "package proxy running; apt on mon-01 now uses it"
}

step_etcd_install() {
	require_firewall allow-bootstrap
	[ "$(dpkg --print-architecture)" = amd64 ] || die "the pinned etcd archive is for amd64, this node is $(dpkg --print-architecture)"
	local name="etcd-v$ETCD_VERSION-linux-amd64" dir=/opt/pgcluster/etcd
	local archive="$dir/$name.tar.gz"
	install -d -m 0700 "$dir"
	if ! sha256sum -c --status <<<"$ETCD_SHA256  $archive" 2>/dev/null; then
		curl -fsSL --proto '=https' --retry 3 --max-time 300 --proxy "http://$MON_IP:3128" -o "$archive" \
			"https://github.com/etcd-io/etcd/releases/download/v$ETCD_VERSION/$name.tar.gz" \
			|| die "cannot download etcd through the package proxy; are the GitHub hosts in PROXY_ALLOW_DOMAINS?"
		if ! sha256sum -c --status <<<"$ETCD_SHA256  $archive"; then
			rm -f "$archive"
			die "the etcd archive does not match the pinned checksum; it was deleted and nothing was installed"
		fi
	fi
	tar -xzf "$archive" -C "$dir" --no-same-owner "$name/etcd" "$name/etcdctl"
	install -m 0755 -o root -g root "$dir/$name/etcd" "$dir/$name/etcdctl" /usr/local/bin/
	rm -rf "${dir:?}/$name"
	install -m 0644 "$FILES/etcd.service" /etc/systemd/system/etcd.service
	systemctl daemon-reload
	ok "etcd $ETCD_VERSION installed, checksum verified"
}

step_time() {
	require_firewall allow-bootstrap
	if [ "$ROLE" = mon ]; then
		install -m 0644 "$FILES/chrony.conf" /etc/chrony/conf.d/pgcluster.conf
	else
		sed -i -E 's/^(pool|server) /#pgcluster# \1 /' /etc/chrony/chrony.conf
		rm -f /etc/chrony/sources.d/*.sources
		install -m 0644 "$FILES/chrony.sources" /etc/chrony/sources.d/pgcluster.sources
	fi
	systemctl enable chrony >/dev/null 2>&1; systemctl restart chrony
	ok "time sync configured"
}

step_logs() {
	require_firewall allow-bootstrap; require_tls
	if [ "$ROLE" = mon ]; then
		install -d -m 0750 -o syslog -g adm /var/log/remote
		install -m 0644 "$FILES/logrotate.remote" /etc/logrotate.d/pgcluster-remote
		logrotate -d /etc/logrotate.d/pgcluster-remote >/dev/null 2>&1 || die "logrotate rejected the configuration for /var/log/remote"
		# The daily logrotate run is too slow for a size cap; check this one file every hour.
		printf '#!/bin/sh\nexec /usr/sbin/logrotate /etc/logrotate.d/pgcluster-remote\n' >/etc/cron.hourly/pgcluster-logrotate
		chmod 755 /etc/cron.hourly/pgcluster-logrotate
	fi
	install -m 0644 "$FILES/rsyslog.conf" /etc/rsyslog.d/60-pgcluster.conf
	rsyslogd -N1 >/dev/null 2>&1 || { rm -f /etc/rsyslog.d/60-pgcluster.conf; die "rsyslog rejected the configuration; it was removed again"; }
	systemctl restart rsyslog
	ok "log shipping configured"
}

step_etcd() {
	require_firewall; require_tls
	[ "$(/usr/local/bin/etcd --version 2>/dev/null | head -1)" = "etcd Version: $ETCD_VERSION" ] \
		|| die "etcd $ETCD_VERSION is not installed; run the 'etcd-install' step first"
	local d="$FILES/etcd.default"
	if ! grep -q '^ETCD_CLIENT_CERT_AUTH=true' "$d" || ! grep -q '^ETCD_PEER_CLIENT_CERT_AUTH=true' "$d" \
		|| ! grep -q '^ETCD_ENABLE_V2=false' "$d" || grep -q 'http://' "$d"; then
		die "rendered etcd configuration is not TLS-only with client certificates; refusing to start etcd"
	fi
	install -m 0644 "$FILES/etcd.default" /etc/default/etcd
	install -d -m 0700 -o etcd -g etcd /var/lib/etcd /var/lib/etcd/pgcluster
	systemctl enable etcd >/dev/null 2>&1
	systemctl restart --no-block etcd   # a member waits for its peers; etcd-wait checks the result
	ok "etcd member started"
}

step_etcd_wait() {
	require_role mon
	local _
	for _ in $(seq 1 60); do
		if etcdctl_tls --endpoints="$ALL_ETCD" endpoint health >/dev/null 2>&1; then ok "all three etcd members are healthy"; return; fi
		sleep 3
	done
	etcdctl_tls --endpoints="$ALL_ETCD" endpoint health || true
	die "etcd did not become healthy within 3 minutes"
}

step_etcd_auth() {
	require_role mon; require_firewall; require_tls
	local e=(etcdctl_tls --endpoints="https://$MON_IP:2379")
	if "${e[@]}" user list >/dev/null 2>&1; then
		info "switching on etcd authentication and roles"
		"${e[@]}" user get root >/dev/null 2>&1 || printf '%s\n' "$ETCD_ROOT_PASS" | "${e[@]}" user add root --interactive=false >/dev/null
		"${e[@]}" role get root >/dev/null 2>&1 || "${e[@]}" role add root >/dev/null
		"${e[@]}" user grant-role root root >/dev/null 2>&1 || true
		"${e[@]}" role get patroni >/dev/null 2>&1 || "${e[@]}" role add patroni >/dev/null
		"${e[@]}" role grant-permission patroni readwrite --prefix=true /service/ >/dev/null
		"${e[@]}" user get patroni >/dev/null 2>&1 || printf '%s\n' "$ETCD_PATRONI_PASS" | "${e[@]}" user add patroni --interactive=false >/dev/null
		"${e[@]}" user grant-role patroni patroni >/dev/null 2>&1 || true
		"${e[@]}" auth enable >/dev/null
	fi
	"${e[@]}" user list >/dev/null 2>&1 && die "etcd still answers without credentials after 'auth enable'"
	export ETCDCTL_USER="root:$ETCD_ROOT_PASS"
	"${e[@]}" user list >/dev/null || die "etcd root login does not work"
	# PGPulse only asks who the members are and who leads. A user without a role can do that and read no key.
	"${e[@]}" user get pgpulse >/dev/null 2>&1 || printf '%s\n' "$ETCD_PGPULSE_PASS" | "${e[@]}" user add pgpulse --interactive=false >/dev/null
	unset ETCDCTL_USER
	ok "etcd authentication is on; role 'patroni' is limited to /service/, user 'pgpulse' has no role"
}

step_patroni() {
	require_role db; require_firewall; require_tls
	local y="$FILES/patroni.yml"
	if ! grep -q 'verify_client: required' "$y" || ! grep -q 'protocol: https' "$y" || ! grep -q 'certfile:' "$y" \
		|| grep -Eq '\btrust\b|http://' "$y"; then
		die "rendered Patroni configuration lacks TLS, client certificates or uses trust; refusing to start"
	fi
	etcdctl_tls --endpoints="https://$NODE_IP:2379" user list >/dev/null 2>&1 \
		&& die "etcd answers without credentials; run 'etcd-auth' on mon-01 before starting Patroni"
	install -d -m 0700 -o postgres -g postgres /etc/patroni "/var/lib/postgresql/$PG_VERSION"
	install -m 0600 -o postgres -g postgres "$y" /etc/patroni/config.yml
	install -m 0644 "$FILES/patroni.service" /etc/systemd/system/patroni.service
	systemctl daemon-reload
	systemctl enable patroni >/dev/null 2>&1; systemctl restart patroni
	ok "Patroni started"
}

step_patroni_wait() {
	require_role db
	local state _
	for _ in $(seq 1 100); do
		for state in primary replica; do
			if [ "$("${CURL_MTLS[@]}" -o /dev/null -w '%{http_code}' "https://$NODE_IP:8008/$state" 2>/dev/null)" = 200 ]; then
				ok "Patroni reports this node as $state"; return
			fi
		done
		sleep 3
	done
	journalctl -u patroni -n 30 --no-pager || true
	die "Patroni did not report this node as primary or replica within 5 minutes"
}

step_pg_roles() {
	require_role db
	case "$(runuser -u postgres -- psql -XAtc 'select pg_is_in_recovery()')" in
		f) ;;
		t) # A replica gets them from the primary; make sure that it did.
			local _
			for _ in $(seq 1 10); do
				if [ "$(runuser -u postgres -- psql -XAtc "select count(*) from pg_roles where rolname in ('pgpulse_monitor', 'app')")" = 2 ]; then
					ok "replica, roles received from the primary"; return
				fi
				sleep 1
			done
			die "the roles did not arrive from the primary";;
		*) die "PostgreSQL does not answer on this node";;
	esac
	export APP_PASS MONITOR_PASS
	runuser -u postgres -- psql -X -v ON_ERROR_STOP=1 -q <<'SQL'
\getenv app_pass APP_PASS
\getenv mon_pass MONITOR_PASS
SELECT 'CREATE ROLE pgpulse_monitor LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'pgpulse_monitor') \gexec
SELECT 'CREATE ROLE app LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'app') \gexec
ALTER ROLE pgpulse_monitor PASSWORD :'mon_pass';
ALTER ROLE app PASSWORD :'app_pass';
GRANT pg_monitor TO pgpulse_monitor;
SELECT 'CREATE DATABASE appdb OWNER app' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'appdb') \gexec
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
SQL
	ok "roles pgpulse_monitor (pg_monitor) and app, database appdb"
}

step_pgbouncer() {
	require_role db; require_firewall; require_tls
	if ! grep -q '^client_tls_sslmode = require' "$FILES/pgbouncer.ini" || ! grep -q '^auth_type = scram-sha-256' "$FILES/pgbouncer.ini"; then
		die "rendered PgBouncer configuration does not require TLS and SCRAM; refusing to start"
	fi
	install -m 0640 -o postgres -g postgres "$FILES/pgbouncer.ini" /etc/pgbouncer/pgbouncer.ini
	install -m 0600 -o postgres -g postgres "$FILES/userlist.txt" /etc/pgbouncer/userlist.txt
	bind_to_firewall pgbouncer
	systemctl enable pgbouncer >/dev/null 2>&1; systemctl restart pgbouncer
	ok "PgBouncer started"
}

step_haproxy() {
	require_role mon; require_firewall; require_tls
	grep -q 'bind 127.0.0.1:7000' "$FILES/haproxy.cfg" || die "HAProxy statistics are not bound to loopback; refusing to start"
	cat "$TLS/node.crt" "$TLS/node.key" >/etc/haproxy/pgcluster-client.pem
	chmod 600 /etc/haproxy/pgcluster-client.pem
	install -m 0644 "$TLS/ca.crt" /etc/haproxy/pgcluster-ca.crt
	install -m 0640 -o root -g haproxy "$FILES/haproxy.cfg" /etc/haproxy/haproxy.cfg
	haproxy -c -q -f /etc/haproxy/haproxy.cfg || die "HAProxy rejected its configuration"
	bind_to_firewall haproxy
	systemctl enable haproxy >/dev/null 2>&1; systemctl restart haproxy
	ok "HAProxy started"
}

step_agent() {
	require_role db; require_firewall; require_tls
	local y="$FILES/pgpulse-agent.yml" _
	if ! grep -q '^  tls_cert: ' "$y" || ! grep -q '^  client_ca_file: ' "$y" || ! grep -q '^  allowed_clients: \["pgpulse"\]$' "$y"; then
		die "rendered agent configuration lacks TLS or the client certificate check; refusing to start"
	fi
	[ -s "$SELF_DIR/pgpulse-agent" ] || die "the bundle holds no agent binary; run 'deploy.sh all'"
	install -m 0755 -o root -g root "$SELF_DIR/pgpulse-agent" /usr/local/bin/pgpulse-agent
	install -d -m 0755 /etc/pgpulse
	install -m 0644 "$y" /etc/pgpulse/pgpulse-agent.yml
	install -m 0644 "$FILES/pgpulse-agent.service" /etc/systemd/system/pgpulse-agent.service
	systemctl daemon-reload
	systemctl enable pgpulse-agent >/dev/null 2>&1; systemctl restart pgpulse-agent
	for _ in $(seq 1 10); do
		if tcp_open "$NODE_IP" 9187; then ok "PGPulse agent started"; return; fi
		sleep 1
	done
	journalctl -u pgpulse-agent -n 10 --no-pager -o cat || true
	die "the PGPulse agent does not listen on $NODE_IP:9187"
}

# PGPulse's own database: a PostgreSQL that is no part of the cluster it watches.
step_metric_store() {
	require_role store; require_firewall; require_tls
	local etc="/etc/postgresql/$PG_VERSION/pgpulse" unit="postgresql@$PG_VERSION-pgpulse" rules _
	rules="$(grep -Ev '^\s*(#|$)' "$FILES/store.pg_hba.conf" || true)"
	if [ -z "$rules" ] || ! grep -q '^ssl = on$' "$FILES/store.postgresql.conf" || grep -Eq '\btrust\b|^\s*host(nossl)?\s' <<<"$rules"; then
		die "rendered metric store configuration lacks TLS or has an open access rule; refusing to start"
	fi
	if [ ! -d "$etc" ]; then
		pg_createcluster "$PG_VERSION" pgpulse --port 5432 -- --data-checksums --encoding=UTF8 --auth-local=peer --auth-host=scram-sha-256 >/dev/null
	fi
	install -d -m 0755 -o postgres -g postgres "$etc/conf.d"
	install -m 0644 -o postgres -g postgres "$FILES/store.postgresql.conf" "$etc/conf.d/pgcluster.conf"
	grep -q "^include_dir = 'conf.d'" "$etc/postgresql.conf" || printf "include_dir = 'conf.d'\n" >>"$etc/postgresql.conf"
	install -m 0640 -o postgres -g postgres "$FILES/store.pg_hba.conf" "$etc/pg_hba.conf"
	bind_to_firewall "$unit"
	systemctl enable "$unit" >/dev/null 2>&1; systemctl restart "$unit"
	for _ in $(seq 1 30); do if runuser -u postgres -- pg_isready -q; then break; fi; sleep 1; done
	export PGPULSE_STORE_PASS
	runuser -u postgres -- psql -X -v ON_ERROR_STOP=1 -q <<'SQL' || die "the metric store does not accept its setup"
\getenv store_pass PGPULSE_STORE_PASS
SELECT 'CREATE ROLE pgpulse LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'pgpulse') \gexec
ALTER ROLE pgpulse NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD :'store_pass';
SELECT 'CREATE DATABASE pgpulse OWNER pgpulse' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'pgpulse') \gexec
SQL
	runuser -u postgres -- psql -Xq -v ON_ERROR_STOP=1 -d pgpulse -c 'SET client_min_messages = warning; CREATE EXTENSION IF NOT EXISTS timescaledb' \
		|| die "TimescaleDB does not load"
	# After a package update the database still uses the old version until this runs; it must come first in a session.
	runuser -u postgres -- psql -Xq -v ON_ERROR_STOP=1 -d pgpulse -c 'ALTER EXTENSION timescaledb UPDATE' >/dev/null 2>&1 \
		|| die "TimescaleDB does not update to the installed version"
	ok "metric store running, TimescaleDB $(runuser -u postgres -- psql -XAtd pgpulse -c "select extversion from pg_extension where extname = 'timescaledb'")"
}

# The PGPulse server, with the certificate and the logins it needs to read this cluster.
step_pgpulse() {
	require_role mon; require_firewall; require_tls
	local crt="$SELF_DIR/tls/pgpulse.crt" d=/etc/pgpulse y="$FILES/pgpulse.yml" _
	if ! grep -q '^  listen: "127\.0\.0\.1:8989"' "$y" || [ "$(grep -A1 '^auth:$' "$y" | tail -1)" != "  enabled: true" ] \
		|| ! grep -q '^  initial_admin:' "$y" || grep -Eq 'http://|sslmode=(disable|allow|prefer|require)' "$y"; then
		die "rendered PGPulse configuration is not loopback-only with sign-in and verified TLS; refusing to start"
	fi
	[ -s "$SELF_DIR/pgpulse-server" ] || die "the bundle holds no server binary; run 'deploy.sh all'"
	openssl verify -CAfile "$TLS/ca.crt" -purpose sslclient "$crt" >/dev/null 2>&1 || die "PGPulse's client certificate does not verify against the cluster CA"
	openssl verify -CAfile "$TLS/ca.crt" -purpose sslserver "$crt" >/dev/null 2>&1 && die "PGPulse's certificate could also pose as a server; create it again with pki.sh"
	install -d -m 0750 -o root -g pgpulse "$d" "$d/tls" "$d/secrets"
	install -m 0644 "$TLS/ca.crt" "$crt" "$d/tls/"
	install_secret "$d/tls/pgpulse.key" pgpulse <"$SELF_DIR/tls/pgpulse.key"
	install_secret "$d/secrets/etcd_password" pgpulse <<<"$ETCD_PGPULSE_PASS"
	install_secret "$d/secrets/pgpass" pgpulse <<<"*:5432:*:pgpulse_monitor:$MONITOR_PASS"
	install_secret "$d/secrets/store_pgpass" pgpulse <<<"$STORE_IP:5432:pgpulse:pgpulse:$PGPULSE_STORE_PASS"
	install_secret "$d/pgpulse.yml" pgpulse <"$y"
	rm -f "$d/pgpulse-cluster.yml"   # an earlier version of this kit left the settings there
	install -m 0755 -o root -g root "$SELF_DIR/pgpulse-server" /usr/local/bin/pgpulse-server
	install -m 0644 "$FILES/pgpulse-server.service" /etc/systemd/system/pgpulse-server.service
	systemctl daemon-reload
	systemctl enable pgpulse-server >/dev/null 2>&1; systemctl restart pgpulse-server
	for _ in $(seq 1 60); do
		if [ "$(http_code http://127.0.0.1:8989/api/v1/health)" = 200 ]; then ok "PGPulse server started on 127.0.0.1:8989"; return; fi
		sleep 1
	done
	journalctl -u pgpulse-server -n 15 --no-pager -o cat || true
	die "the PGPulse server does not answer on 127.0.0.1:8989"
}

# ---------- verification and negative tests ----------

FAILED=0
pass() { printf '    PASS  %s\n' "$*"; }
fail() { printf '    FAIL  %s\n' "$*"; FAILED=$((FAILED + 1)); }
expect_ok()   { local d="$1"; shift; if "$@" >/dev/null 2>&1; then pass "$d"; else fail "$d"; fi; }
expect_fail() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then fail "$d"; else pass "$d"; fi; }
tcp_open() { timeout 5 bash -c "exec 3<>/dev/tcp/$1/$2" 2>/dev/null; }
http_code() { curl -s --max-time 5 -o /dev/null -w '%{http_code}' "$@" 2>/dev/null || true; }
expect_code() { # expect_code CODE DESCRIPTION CURL_ARG...
	local want="$1" d="$2" got; shift 2
	got="$(http_code "$@")"
	if [ "$got" = "$want" ]; then pass "$d"; else fail "$d (HTTP $got, expected $want)"; fi
}

verify_common() {
	require_firewall; require_tls
	pass "firewall loaded with default drop, TLS material valid"

	local wild
	wild="$(ss -H -tln | awk '$4 ~ /^(0\.0\.0\.0|\*|\[::\]):/ && $4 !~ /:22$/ {print $4}')"
	if [ -z "$wild" ]; then pass "no TCP service listens on all interfaces (sshd excepted, limited by the firewall)"
	else fail "TCP services listening on all interfaces: $(tr '\n' ' ' <<<"$wild")"; fi

	local t; t="$(sshd -T 2>/dev/null || true)"
	if grep -qx 'passwordauthentication no' <<<"$t" && grep -qx 'permitrootlogin no' <<<"$t" \
		&& grep -qx "allowusers $ADMIN_USER" <<<"$t" && grep -qx 'kbdinteractiveauthentication no' <<<"$t"; then
		pass "SSH: key only, no root, only $ADMIN_USER"
	else fail "SSH effective settings are not hardened"; fi

	local user uid uhome found=""
	while IFS=: read -r user _ uid _ _ uhome _; do
		[ "$user" = "$ADMIN_USER" ] && continue
		if [ -e "$uhome/.ssh/authorized_keys" ] || [ -e "$uhome/.ssh/authorized_keys2" ]; then found+=" $user"; fi
	done </etc/passwd
	if [ -z "$found" ]; then pass "no SSH keys under any account except $ADMIN_USER"; else fail "SSH keys found under:$found"; fi

	expect_fail "outbound to a public address on 443 is blocked" tcp_open 1.1.1.1 443
	expect_fail "outbound to a public address on 9090 is blocked" tcp_open 1.1.1.1 9090
	# A node that asked mon-01 before mon-01 itself had the time asks again only after minutes, so ask now.
	chronyc -n burst 4/8 >/dev/null 2>&1 || true
	chronyc -n waitsync 18 0 0 10 >/dev/null 2>&1 || true
	expect_ok "clock is synchronised" bash -c 'chronyc -n tracking | grep -q "Leap status *: Normal"'
}

verify_etcd() {
	# etcd: every unauthenticated path must be refused.
	local ep="https://$NODE_IP:2379"
	expect_fail "etcd refuses plain HTTP" curl -sf --max-time 5 "http://$NODE_IP:2379/version"
	expect_fail "etcd refuses a client without a certificate" curl -sf --max-time 5 --cacert "$TLS/ca.crt" "$ep/version"
	expect_fail "etcd refuses a certificate without credentials" etcdctl_tls --endpoints="$ep" get /service/ --prefix --keys-only
	expect_fail "etcd refuses wrong credentials" env ETCDCTL_USER="patroni:wrong" etcdctl --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" --endpoints="$ep" get /service/ --prefix --keys-only
	if [ "$(http_code --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" "$ep/v2/keys")" = 404 ]; then pass "etcd v2 API is off"; else fail "etcd v2 API answers"; fi
	# Clearing an alarm that is not set changes nothing, so this is safe where it succeeds.
	# etcd also answers 400 to a malformed request, so the reason has to be the missing login.
	local reply
	reply="$(curl -s --max-time 5 --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" -w ' HTTP %{http_code}' \
		-d '{"action":"DEACTIVATE","memberID":"1","alarm":"NOSPACE"}' "$ep/v3/maintenance/alarm" 2>/dev/null || true)"
	if [[ "$reply" == *'"etcdserver: user name is empty"'*' HTTP 400' ]]; then pass "etcd refuses an alarm request without a login (CVE-2026-33413)"
	else fail "etcd did not refuse an alarm request for the missing login (CVE-2026-33413): $reply"; fi
	expect_ok "etcd accepts the Patroni role with certificate and password" env ETCDCTL_USER="patroni:$ETCD_PATRONI_PASS" etcdctl --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" --endpoints="$ep" get /service/ --prefix --keys-only
	expect_fail "etcd Patroni role cannot read outside /service/" env ETCDCTL_USER="patroni:$ETCD_PATRONI_PASS" etcdctl --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" --endpoints="$ep" get /other
}

verify_db() {
	local api="https://$NODE_IP:8008" code
	expect_fail "Patroni refuses plain HTTP" curl -sf --max-time 5 "http://$NODE_IP:8008/cluster"
	expect_fail "Patroni refuses a client without a certificate" curl -sf --max-time 5 --cacert "$TLS/ca.crt" "$api/cluster"
	expect_ok "Patroni answers a client with a cluster certificate" "${CURL_MTLS[@]}" -f "$api/cluster"
	code="$(http_code --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" -X PATCH -H 'Content-Type: application/json' -d '{}' "$api/config")"
	if [ "$code" = 401 ]; then pass "Patroni refuses a configuration change without the password"; else fail "Patroni configuration change without password returned HTTP $code"; fi
	code="$(http_code --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" -u "patroni:wrong" -X PATCH -H 'Content-Type: application/json' -d '{}' "$api/config")"
	if [ "$code" = 401 ]; then pass "Patroni refuses a configuration change with a wrong password"; else fail "Patroni configuration change with a wrong password returned HTTP $code"; fi

	local agent="https://$NODE_IP:9187"
	expect_fail "the agent refuses plain HTTP" curl -sf --max-time 5 "http://$NODE_IP:9187/health"
	expect_fail "the agent refuses a client without a certificate" curl -sf --max-time 5 --cacert "$TLS/ca.crt" "$agent/health"
	expect_code 403 "the agent refuses the certificate of a cluster node" --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" "$agent/health"
	expect_fail "the agent on the other database node cannot be reached from here" tcp_open "$PEER_IP" 9187
	expect_fail "PGPulse's metric store cannot be reached from here" tcp_open "$STORE_IP" 5432

	local hba="/var/lib/postgresql/$PG_VERSION/pgcluster/pg_hba.conf"
	local rules
	rules="$(grep -Ev '^\s*(#|$)' "$hba" || true)"
	if [ -z "$rules" ] || grep -Eq '\btrust\b|^\s*host\s|^\s*hostnossl\s' <<<"$rules"; then fail "pg_hba.conf has trust or non-TLS host rules"
	else pass "pg_hba.conf: TLS-only host rules, no trust"; fi
	export PGPASSWORD="$MONITOR_PASS" PGCONNECT_TIMEOUT=5
	expect_fail "PostgreSQL refuses a connection without TLS" psql -XAtc 'select 1' "host=$NODE_IP dbname=postgres user=pgpulse_monitor sslmode=disable"
	expect_ok "PostgreSQL accepts the monitoring role over TLS" psql -XAtc 'select 1' "host=$NODE_IP dbname=postgres user=pgpulse_monitor sslmode=verify-ca sslrootcert=$TLS/ca.crt"
	expect_fail "PostgreSQL refuses a wrong password" env PGPASSWORD=wrong psql -XAtc 'select 1' "host=$NODE_IP dbname=postgres user=pgpulse_monitor sslmode=require"
	expect_fail "PgBouncer refuses a connection without TLS" psql -XAtc 'show version' "host=$NODE_IP port=6432 dbname=pgbouncer user=pgpulse_monitor sslmode=disable"
	expect_ok "PgBouncer statistics console answers over TLS" psql -XAtc 'show version' "host=$NODE_IP port=6432 dbname=pgbouncer user=pgpulse_monitor sslmode=require"
	unset PGPASSWORD

	local cmd val
	for cmd in archive_command restore_command; do
		val="$(runuser -u postgres -- psql -XAtc "show $cmd" 2>/dev/null || echo unreadable)"
		if [ -z "$val" ] || [ "$val" = "(disabled)" ]; then pass "$cmd is empty"; else fail "$cmd is set: $val"; fi
	done
	logger -t pgcluster-verify "$1 $NODE_NAME"
	pass "test log line sent to mon-01"
}

verify_store() {
	local psql=(runuser -u postgres -- psql -XAt) listen rules roles
	listen="$(ss -H -tln 'sport = :5432' | awk '{print $4}' | sort -u | tr '\n' ' ')"
	if [ "$listen" = "$NODE_IP:5432 " ]; then pass "the metric store listens on the private address only"; else fail "the metric store listens on: $listen"; fi
	rules="$("${psql[@]}" -F ' ' -c "select type, database, user_name, address, auth_method from pg_hba_file_rules order by rule_number" 2>/dev/null || echo unreadable)"
	if [ "$rules" = "local {all} {postgres}  peer"$'\n'"hostssl {pgpulse} {pgpulse} $MON_IP scram-sha-256" ]; then
		pass "metric store: one TLS-only network rule, for PGPulse from mon-01, no trust"
	else fail "metric store: unexpected access rules: $rules"; fi
	roles="$("${psql[@]}" -c "select string_agg(rolname, ' ' order by rolname) from pg_roles where rolcanlogin" 2>/dev/null || true)"
	if [ "$roles" = "pgpulse postgres" ] && [ "$("${psql[@]}" -c "select rolsuper from pg_roles where rolname = 'pgpulse'")" = f ]; then
		pass "metric store: only the roles postgres and pgpulse can log in, pgpulse is no superuser"
	else fail "metric store: unexpected login roles: $roles"; fi
	expect_ok "TimescaleDB is loaded and up to date" bash -c "[ \"\$(runuser -u postgres -- psql -XAtd pgpulse -c \"select installed_version = default_version from pg_available_extensions where name = 'timescaledb'\")\" = t ]"
	expect_fail "the monitored PostgreSQL cannot be reached from here" tcp_open "$PG01_IP" 5432
	expect_fail "etcd cannot be reached from here" tcp_open "$MON_IP" 2379
	logger -t pgcluster-verify "$1 $NODE_NAME"
	pass "test log line sent to mon-01"
}

# With exactly the files the PGPulse server uses: it can read what it needs and change nothing.
verify_pgpulse() {
	local d=/etc/pgpulse f ip
	local cert=(--cacert "$d/tls/ca.crt" --cert "$d/tls/pgpulse.crt" --key "$d/tls/pgpulse.key")
	for f in pgpulse.yml tls/pgpulse.key secrets/etcd_password secrets/pgpass secrets/store_pgpass; do
		if [ "$(stat -c '%a %U' "$d/$f" 2>/dev/null)" = "600 pgpulse" ]; then pass "$d/$f is readable by pgpulse only"; else fail "$d/$f has the wrong owner or mode"; fi
	done
	for ip in "$PG01_IP" "$PG02_IP"; do
		expect_code 200 "PGPulse reads the agent on $ip" "${cert[@]}" "https://$ip:9187/health"
		expect_code 200 "PGPulse reads Patroni on $ip" "${cert[@]}" "https://$ip:8008/cluster"
		expect_code 401 "PGPulse cannot change the Patroni configuration on $ip" "${cert[@]}" -X PATCH -H 'Content-Type: application/json' -d '{}' "https://$ip:8008/config"
		expect_ok "PGPulse reads PostgreSQL on $ip" env PGPASSFILE="$d/secrets/pgpass" PGCONNECT_TIMEOUT=5 \
			psql -wXAtc 'select 1' "host=$ip dbname=postgres user=pgpulse_monitor sslmode=verify-full sslrootcert=$d/tls/ca.crt"
	done
	local e=(etcdctl "${cert[@]}" --endpoints="$ALL_ETCD") login
	login="pgpulse:$(cat "$d/secrets/etcd_password")"
	expect_ok "PGPulse reads the etcd members" env ETCDCTL_USER="$login" "${e[@]}" member list
	expect_ok "PGPulse reads the etcd status" env ETCDCTL_USER="$login" "${e[@]}" endpoint status
	expect_fail "PGPulse cannot read a key in etcd" env ETCDCTL_USER="$login" "${e[@]}" get /service/ --prefix --keys-only
	expect_fail "PGPulse cannot write a key in etcd" env ETCDCTL_USER="$login" "${e[@]}" put /pgpulse-verify x
}

verify_pgpulse_server() {
	local url=http://127.0.0.1:8989 pid listen page
	pid="$(systemctl show -p MainPID --value pgpulse-server)"
	if systemctl is-active --quiet pgpulse-server && [ "$(stat -c %U "/proc/$pid" 2>/dev/null)" = pgpulse ]; then
		pass "the PGPulse server runs, as user pgpulse"
	else fail "the PGPulse server does not run as user pgpulse"; fi
	listen="$(ss -H -tln 'sport = :8989' | awk '{print $4}' | sort -u | tr '\n' ' ')"
	if [ "$listen" = "127.0.0.1:8989 " ]; then pass "the PGPulse server listens on loopback only"; else fail "the PGPulse server listens on: ${listen:-nothing}"; fi
	expect_fail "the PGPulse server is not reachable on the private address" tcp_open "$MON_IP" 8989
	expect_code 200 "the PGPulse server is healthy and reaches its metric store" "$url/api/v1/health"
	expect_code 401 "the PGPulse server refuses a request without a login" "$url/api/v1/instances"
	expect_code 401 "the PGPulse server refuses a made-up token" -H 'Authorization: Bearer eyJhbGciOiJub25lIn0.eyJyb2xlIjoic3VwZXJfYWRtaW4ifQ.' "$url/api/v1/instances"
	page="$(curl -s --max-time 5 "$url/" || true)"
	if [[ "$page" == *'src="/assets/'* ]]; then pass "the PGPulse server has its web pages"; else fail "the PGPulse server has no web pages"; fi

	# The metric store, with the login that the server uses.
	local dsn="host=$STORE_IP dbname=pgpulse user=pgpulse connect_timeout=5" tls="sslmode=verify-full sslrootcert=/etc/pgpulse/tls/ca.crt"
	local q=(env PGPASSFILE=/etc/pgpulse/secrets/store_pgpass psql -wXAtc)
	expect_ok "the metric store accepts PGPulse over verified TLS" "${q[@]}" 'select 1' "$dsn $tls"
	expect_fail "the metric store refuses a connection without TLS" "${q[@]}" 'select 1' "$dsn sslmode=disable"
	expect_fail "the metric store refuses a wrong password" env PGPASSWORD=wrong psql -wXAtc 'select 1' "$dsn $tls"
	expect_fail "the metric store refuses the superuser over the network" env PGPASSWORD="$PGPULSE_STORE_PASS" psql -wXAtc 'select 1' "host=$STORE_IP dbname=postgres user=postgres connect_timeout=5 $tls"
	if [ "$("${q[@]}" "select count(*) from timescaledb_information.hypertables where hypertable_name = 'metrics'" "$dsn $tls" 2>/dev/null)" = 1 ]; then
		pass "metrics are stored in a TimescaleDB hypertable"
	else fail "the metrics table is not a TimescaleDB hypertable"; fi

	# Fresh values of every kind from both nodes. The slowest of them is collected once a minute.
	local missing="unknown" _
	info "waiting up to 3 minutes for the first metrics of both nodes"
	for _ in $(seq 1 36); do
		missing="$("${q[@]}" "select string_agg(i || ' ' || p, ', ' order by i, p) from unnest(array['pg-01', 'pg-02']) i,
			unnest(array['pg.', 'os.', 'cluster.patroni.', 'cluster.etcd.']) p where not exists (select from metrics
			where instance_id = i and starts_with(metric, p) and time > now() - interval '3 minutes')" "$dsn $tls" 2>/dev/null || echo unreadable)"
		[ -n "$missing" ] || break
		sleep 5
	done
	if [ -z "$missing" ]; then pass "PGPulse collects PostgreSQL, system, Patroni and etcd metrics of both nodes"
	else fail "PGPulse has no fresh metrics: $missing"; fi
}

verify_mon() {
	local token="$1" node
	expect_fail "HAProxy statistics are not reachable on the private address" tcp_open "$MON_IP" 7000
	expect_ok "HAProxy statistics answer on loopback" tcp_open 127.0.0.1 7000
	export PGPASSWORD="$APP_PASS" PGCONNECT_TIMEOUT=5
	if [ "$(psql -XAtc 'select pg_is_in_recovery()' "host=$MON_IP port=5000 dbname=appdb user=app sslmode=require" 2>/dev/null)" = f ]; then
		pass "HAProxy port 5000 reaches the primary through PgBouncer"
	else fail "HAProxy port 5000 does not reach the primary"; fi
	if [ "$(psql -XAtc 'select pg_is_in_recovery()' "host=$MON_IP port=5001 dbname=appdb user=app sslmode=require" 2>/dev/null)" = t ]; then
		pass "HAProxy port 5001 reaches a replica"
	else fail "HAProxy port 5001 does not reach a replica"; fi
	unset PGPASSWORD
	verify_pgpulse
	verify_pgpulse_server
	for node in pg-01 pg-02 store-01; do
		if grep -rqs "$token $node" /var/log/remote/; then pass "log line from $node arrived on mon-01"; else fail "log line from $node did not arrive on mon-01"; fi
	done
	local loaded
	loaded="$(nft list table inet pgcluster 2>/dev/null || true)"
	if grep -q 'BOOTSTRAP ONLY' <<<"$loaded"; then fail "bootstrap firewall rule is still present"; else pass "no bootstrap firewall rule left"; fi
}

step_verify() {
	local token="${1:-}"
	[ -n "$token" ] || die "verify needs a token argument"
	printf '  verification on %s\n' "$NODE_NAME"
	verify_common
	if [ "$ROLE" != store ]; then verify_etcd; fi
	case "$ROLE" in db) verify_db "$token";; mon) verify_mon "$token";; store) verify_store "$token";; esac
	[ "$FAILED" -eq 0 ] || die "$FAILED check(s) failed on $NODE_NAME; do not hand this cluster over"
	ok "all checks passed on $NODE_NAME"
}

# A snapshot of everything worth watching after launch. Save the output and compare it over time.
step_audit() {
	printf '######## audit %s %s\n' "$NODE_NAME" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	printf '## accepted SSH logins, last 7 days\n'
	journalctl -u ssh --since '7 days ago' --no-pager -o cat 2>/dev/null | grep -E 'Accepted ' | sed -E 's/ port [0-9]+//' | sort | uniq -c || true
	printf '## SSH logins attempted as a service account or root, last 7 days\n'
	journalctl -u ssh --since '7 days ago' --no-pager -o cat 2>/dev/null | grep -E "(for|user) (invalid user )?(root|postgres|etcd|haproxy|proxy|syslog|pgbouncer|pgpulse) " | sed -E 's/ port [0-9]+//' | sort | uniq -c || true
	printf '## authorized_keys files\n'
	find / -xdev \( -name authorized_keys -o -name authorized_keys2 \) -type f -exec sha256sum {} + 2>/dev/null || true
	printf '## configuration checksums\n'
	sha256sum /etc/nftables.conf /etc/ssh/sshd_config /etc/ssh/sshd_config.d/* /etc/default/etcd /etc/patroni/config.yml \
		/etc/pgbouncer/pgbouncer.ini /etc/haproxy/haproxy.cfg /etc/squid/squid.conf /etc/pgpulse/*.yml \
		/etc/postgresql/*/*/*.conf /etc/postgresql/*/*/conf.d/* /etc/apt/sources.list.d/* /etc/sudoers /etc/sudoers.d/* 2>/dev/null || true
	printf '## programs installed outside the package manager\n'
	find /usr/local -xdev -type f -perm /111 -exec sha256sum {} + 2>/dev/null || true
	printf '## enabled systemd units and timers\n'
	systemctl list-unit-files --state=enabled --no-legend --no-pager | awk '{print $1}' | sort
	printf '## cron entries\n'
	sha256sum /etc/crontab /etc/cron.d/* /var/spool/cron/crontabs/* 2>/dev/null || true
	printf '## executables outside package directories\n'
	find /tmp /var/tmp /dev/shm /home /var/lib/postgresql /var/lib/etcd -xdev -type f -perm /111 2>/dev/null | head -50 || true
	printf '## listening sockets\n'
	ss -H -tuln | awk '{print $1, $5}' | sort -u
	printf '## firewall drop counters\n'
	nft list table inet pgcluster 2>/dev/null | grep -E 'counter packets' || true
	printf '## outbound connections dropped by the firewall, last 24 hours\n'
	journalctl -k --since '24 hours ago' --no-pager -o cat 2>/dev/null | grep 'pgcluster-out-drop' | grep -oE 'DST=[0-9.]+ .*DPT=[0-9]+|UID=[0-9]+' | paste - - 2>/dev/null | sort | uniq -c | sort -rn | head -20 || true
	if [ "$ROLE" != mon ]; then
		printf '## PostgreSQL: roles, commands, pg_hba\n'
		local db=postgres; if [ "$ROLE" = store ]; then db=pgpulse; fi   # extensions are listed per database
		runuser -u postgres -- psql -XAtd "$db" <<'SQL' 2>/dev/null || true
select 'role ' || rolname || ' super=' || rolsuper || ' login=' || rolcanlogin || ' repl=' || rolreplication from pg_roles where rolname !~ '^pg_' order by 1;
select name || ' = ' || setting from pg_settings where name in ('archive_command','restore_command','archive_mode','shared_preload_libraries','session_preload_libraries','local_preload_libraries','ssl') order by 1;
select 'extension ' || extname from pg_extension order by 1;
SQL
	fi
	if [ "$ROLE" = db ]; then
		sha256sum "/var/lib/postgresql/$PG_VERSION/pgcluster/pg_hba.conf" 2>/dev/null || true
		printf '## Patroni dynamic configuration (callbacks and commands would show here)\n'
		"${CURL_MTLS[@]}" "https://$NODE_IP:8008/config" 2>/dev/null || true
		printf '\n'
	fi
}

step="${1:-}"; [ $# -gt 0 ] && shift
case "$step" in
	install-bundle) step_install_bundle;;
	ssh)            step_ssh;;
	firewall)       step_firewall "$@";;
	packages)       step_packages;;
	tls)            step_tls;;
	proxy)          step_proxy;;
	time)           step_time;;
	logs)           step_logs;;
	etcd-install)   step_etcd_install;;
	etcd)           step_etcd;;
	etcd-wait)      step_etcd_wait;;
	etcd-auth)      step_etcd_auth;;
	patroni)        step_patroni;;
	patroni-wait)   step_patroni_wait;;
	pg-roles)       step_pg_roles;;
	pgbouncer)      step_pgbouncer;;
	haproxy)        step_haproxy;;
	agent)          step_agent;;
	metric-store)   step_metric_store;;
	pgpulse)        step_pgpulse;;
	verify)         step_verify "$@";;
	audit)          step_audit;;
	*) sed -n '2,11p' "$0"; exit 2;;
esac
