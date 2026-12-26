#!/usr/bin/env bash
# Node-side steps of the hardened Patroni demo cluster. Run as root on a VM by
# deploy.sh; not meant to be started by hand except for "verify" and "audit".
#
# Steps: install-bundle | ssh | firewall bootstrap|final | packages | tls | proxy
#        | time | logs | etcd | etcd-wait | etcd-auth | patroni | patroni-wait ROLE
#        | pg-roles | pgbouncer | haproxy | verify TOKEN | audit
#
# Every service step fails closed: it refuses to run unless the firewall is
# loaded with default drop and the node's TLS material is in place.
set -euo pipefail
umask 077

BUNDLE=/opt/pgcluster/bundle
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TLS=/etc/pgcluster/tls
export DEBIAN_FRONTEND=noninteractive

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

# A service must not come up at boot before the firewall is loaded.
bind_to_firewall() {
	install -d -m 0755 "/etc/systemd/system/$1.service.d"
	printf '[Unit]\nRequires=nftables.service\nAfter=nftables.service\n' >"/etc/systemd/system/$1.service.d/10-pgcluster-firewall.conf"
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
		# A fresh VM without nft: fetch only this package. Database nodes go through the proxy on mon-01.
		[ "$ROLE" = db ] && write_apt_proxy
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

step_packages() {
	if [ "$ROLE" = mon ]; then require_firewall allow-bootstrap; else require_firewall; write_apt_proxy; fi
	block_service_start
	trap unblock_service_start EXIT
	install -d -m 0755 /etc/postgresql-common
	printf 'create_main_cluster = false\n' >/etc/postgresql-common/createcluster.conf
	chmod 644 /etc/postgresql-common/createcluster.conf
	apt-get update -qq
	local common=(curl openssl chrony rsyslog rsyslog-gnutls logrotate cron etcd-server etcd-client)
	if [ "$ROLE" = mon ]; then
		apt-get install -y -qq "${common[@]}" squid haproxy "postgresql-client-$PG_VERSION"
	else
		apt-get install -y -qq "${common[@]}" "postgresql-$PG_VERSION" patroni python3-etcd python3-psycopg2 pgbouncer
	fi
	# Nothing runs until its hardened configuration is written by a later step.
	systemctl disable --now etcd patroni pgbouncer haproxy squid >/dev/null 2>&1 || true
	unblock_service_start; trap - EXIT
	ok "packages installed, services held back"
}

step_tls() {
	install -d -m 0700 /etc/pgcluster "$TLS"
	install -m 0644 "$SELF_DIR/tls/ca.crt" "$SELF_DIR/tls/node.crt" "$TLS/"
	install -m 0600 "$SELF_DIR/tls/node.key" "$TLS/node.key"
	chmod 711 /etc/pgcluster   # service accounts reach only their own tls-* copy
	require_tls
	tls_copy /etc/etcd/tls etcd
	tls_copy /etc/pgcluster/tls-syslog syslog
	[ "$ROLE" = db ] && tls_copy /etc/pgcluster/tls-postgres postgres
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
	local d="$FILES/etcd.default"
	if ! grep -q '^ETCD_CLIENT_CERT_AUTH=true' "$d" || ! grep -q '^ETCD_PEER_CLIENT_CERT_AUTH=true' "$d" \
		|| ! grep -q '^ETCD_ENABLE_V2=false' "$d" || grep -q 'http://' "$d"; then
		die "rendered etcd configuration is not TLS-only with client certificates; refusing to start etcd"
	fi
	install -m 0644 "$FILES/etcd.default" /etc/default/etcd
	install -d -m 0700 -o etcd -g etcd /var/lib/etcd/pgcluster
	bind_to_firewall etcd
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
	ETCDCTL_USER="root:$ETCD_ROOT_PASS" "${e[@]}" user list >/dev/null || die "etcd root login does not work"
	ok "etcd authentication is on; role 'patroni' is limited to /service/"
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
	local want="${1:-primary}" _
	for _ in $(seq 1 100); do
		if [ "$("${CURL_MTLS[@]}" -o /dev/null -w '%{http_code}' "https://$NODE_IP:8008/$want" 2>/dev/null)" = 200 ]; then
			ok "Patroni reports this node as $want"; return
		fi
		sleep 3
	done
	journalctl -u patroni -n 30 --no-pager || true
	die "Patroni did not report '$want' within 5 minutes"
}

step_pg_roles() {
	require_role db
	[ "$(runuser -u postgres -- psql -XAtc 'select pg_is_in_recovery()')" = f ] || die "this node is not the primary; run pg-roles on the primary"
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

# ---------- verification and negative tests ----------

FAILED=0
pass() { printf '    PASS  %s\n' "$*"; }
fail() { printf '    FAIL  %s\n' "$*"; FAILED=$((FAILED + 1)); }
expect_ok()   { local d="$1"; shift; if "$@" >/dev/null 2>&1; then pass "$d"; else fail "$d"; fi; }
expect_fail() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then fail "$d"; else pass "$d"; fi; }
tcp_open() { timeout 5 bash -c "exec 3<>/dev/tcp/$1/$2" 2>/dev/null; }
http_code() { curl -s --max-time 5 -o /dev/null -w '%{http_code}' "$@" 2>/dev/null || true; }

verify_common() {
	require_firewall; require_tls
	pass "firewall loaded with default drop, TLS material valid"

	local wild
	wild="$(ss -H -tln | awk '$4 ~ /^(0\.0\.0\.0|\*|\[::\]):/ && $4 !~ /:22$/ {print $4}')"
	if [ -z "$wild" ]; then pass "no TCP service listens on all interfaces (sshd excepted, limited by the firewall)"
	else fail "TCP services listening on all interfaces: $(tr '\n' ' ' <<<"$wild")"; fi

	local t; t="$(sshd -T 2>/dev/null)"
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
	expect_ok "clock is synchronised" bash -c 'chronyc -n tracking | grep -q "Leap status *: Normal"'

	# etcd: every unauthenticated path must be refused.
	local ep="https://$NODE_IP:2379"
	expect_fail "etcd refuses plain HTTP" curl -sf --max-time 5 "http://$NODE_IP:2379/version"
	expect_fail "etcd refuses a client without a certificate" curl -sf --max-time 5 --cacert "$TLS/ca.crt" "$ep/version"
	expect_fail "etcd refuses a certificate without credentials" etcdctl_tls --endpoints="$ep" get /service/ --prefix --keys-only
	expect_fail "etcd refuses wrong credentials" env ETCDCTL_USER="patroni:wrong" etcdctl --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" --endpoints="$ep" get /service/ --prefix --keys-only
	if [ "$(http_code --cacert "$TLS/ca.crt" --cert "$TLS/node.crt" --key "$TLS/node.key" "$ep/v2/keys")" = 404 ]; then pass "etcd v2 API is off"; else fail "etcd v2 API answers"; fi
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
	sleep 5
	for node in pg-01 pg-02; do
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
	if [ "$ROLE" = db ]; then verify_db "$token"; else verify_mon "$token"; fi
	[ "$FAILED" -eq 0 ] || die "$FAILED check(s) failed on $NODE_NAME; do not hand this cluster over"
	ok "all checks passed on $NODE_NAME"
}

# A snapshot of everything worth watching after launch. Save the output and compare it over time.
step_audit() {
	printf '######## audit %s %s\n' "$NODE_NAME" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	printf '## accepted SSH logins, last 7 days\n'
	journalctl -u ssh --since '7 days ago' --no-pager -o cat 2>/dev/null | grep -E 'Accepted ' | sed -E 's/ port [0-9]+//' | sort | uniq -c || true
	printf '## SSH logins attempted as a service account or root, last 7 days\n'
	journalctl -u ssh --since '7 days ago' --no-pager -o cat 2>/dev/null | grep -E "(for|user) (invalid user )?(root|postgres|etcd|haproxy|proxy|syslog|pgbouncer) " | sed -E 's/ port [0-9]+//' | sort | uniq -c || true
	printf '## authorized_keys files\n'
	find / -xdev \( -name authorized_keys -o -name authorized_keys2 \) -type f -exec sha256sum {} + 2>/dev/null || true
	printf '## configuration checksums\n'
	sha256sum /etc/nftables.conf /etc/ssh/sshd_config /etc/ssh/sshd_config.d/* /etc/default/etcd /etc/patroni/config.yml \
		/etc/pgbouncer/pgbouncer.ini /etc/haproxy/haproxy.cfg /etc/squid/squid.conf /etc/sudoers /etc/sudoers.d/* 2>/dev/null || true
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
	if [ "$ROLE" = db ]; then
		printf '## PostgreSQL: roles, commands, pg_hba\n'
		runuser -u postgres -- psql -XAt <<'SQL' 2>/dev/null || true
select 'role ' || rolname || ' super=' || rolsuper || ' login=' || rolcanlogin || ' repl=' || rolreplication from pg_roles where rolname !~ '^pg_' order by 1;
select name || ' = ' || setting from pg_settings where name in ('archive_command','restore_command','archive_mode','shared_preload_libraries','session_preload_libraries','local_preload_libraries','ssl') order by 1;
select 'extension ' || extname from pg_extension order by 1;
SQL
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
	etcd)           step_etcd;;
	etcd-wait)      step_etcd_wait;;
	etcd-auth)      step_etcd_auth;;
	patroni)        step_patroni;;
	patroni-wait)   step_patroni_wait "$@";;
	pg-roles)       step_pg_roles;;
	pgbouncer)      step_pgbouncer;;
	haproxy)        step_haproxy;;
	verify)         step_verify "$@";;
	audit)          step_audit;;
	*) sed -n '2,10p' "$0"; exit 2;;
esac
