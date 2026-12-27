#!/usr/bin/env bash
# Shared helpers for pki.sh and deploy.sh (workstation side).
# shellcheck shell=bash
# shellcheck disable=SC2034  # variables are used by the scripts that source this file

STATE_DIR="${PGCLUSTER_HOME:-$HOME/.pgpulse-cluster}"
CONF_FILE="$STATE_DIR/cluster.conf"
SECRETS_DIR="$STATE_DIR/secrets"
RENDER_DIR="$STATE_DIR/render"
NODES=(mon-01 pg-01 pg-02 store-01)
ETCD_NODES=(mon-01 pg-01 pg-02)
PASSWORDS=(PG_SUPERUSER_PASS PG_REPL_PASS PATRONI_REST_PASS ETCD_ROOT_PASS ETCD_PATRONI_PASS ETCD_PGPULSE_PASS
	APP_PASS MONITOR_PASS HAPROXY_STATS_PASS PGPULSE_STORE_PASS PGPULSE_JWT_SECRET PGPULSE_ADMIN_PASS)

die()  { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
info() { printf '==> %s\n' "$*"; }

# Secrets and rendered configs must never land inside a git working tree.
refuse_git_tree() {
	local dir="$1" probe="$1"
	while [ ! -d "$probe" ]; do probe="$(dirname "$probe")"; done
	if git -C "$probe" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
		die "$dir is inside a git working tree; set PGCLUSTER_HOME to a directory outside any repository"
	fi
}

is_ipv4() {
	local ip="$1" o
	[[ "$ip" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || return 1
	IFS=. read -r -a o <<<"$ip"
	for x in "${o[@]}"; do [ "$x" -le 255 ] || return 1; done
}

load_conf() {
	refuse_git_tree "$STATE_DIR"
	[ -f "$CONF_FILE" ] || die "missing $CONF_FILE (copy cluster.conf.example there and edit it)"
	# shellcheck disable=SC1090
	. "$CONF_FILE"
	local v
	for v in CLUSTER_NAME PG_VERSION ADMIN_USER ADMIN_CIDRS MON_SSH_HOST PG01_IP PG02_IP MON_IP STORE_IP DNS_SERVERS PROXY_ALLOW_DOMAINS; do
		[ -n "${!v:-}" ] || die "$v is not set in $CONF_FILE"
	done
	[[ "$CLUSTER_NAME" =~ ^[a-z0-9][a-z0-9-]{1,30}$ ]] || die "CLUSTER_NAME must be lowercase letters, digits and dashes"
	[[ "$ADMIN_USER" =~ ^[a-z_][a-z0-9_-]{0,30}$ ]] || die "ADMIN_USER is not a valid user name"
	case "$ADMIN_USER" in root|postgres|etcd|haproxy|proxy|syslog|pgbouncer|pgpulse) die "ADMIN_USER must not be a service account or root";; esac
	# Ubuntu 24.04 packages this version only, and the setup needs psql 15 or later (\getenv).
	[ "$PG_VERSION" = 16 ] || die "PG_VERSION must be 16, the version that Ubuntu 24.04 has packages for"
	for v in PG01_IP PG02_IP MON_IP STORE_IP; do is_ipv4 "${!v}" || die "$v is not an IPv4 address"; done
	[ -z "$(printf '%s\n' "$PG01_IP" "$PG02_IP" "$MON_IP" "$STORE_IP" | sort | uniq -d)" ] || die "the four private addresses must differ"
	local c ip prefix
	for c in $ADMIN_CIDRS; do
		ip="${c%/*}"; prefix="${c#*/}"
		[ "$c" != "$ip" ] || die "ADMIN_CIDRS entry $c needs a prefix length, for example $c/32"
		is_ipv4 "$ip" || die "ADMIN_CIDRS entry $c is not an IPv4 CIDR"
		[[ "$prefix" =~ ^[0-9]+$ ]] && [ "$prefix" -ge 16 ] && [ "$prefix" -le 32 ] \
			|| die "ADMIN_CIDRS entry $c is refused: the SSH allowlist must be /16 or narrower"
	done
	for c in $DNS_SERVERS; do is_ipv4 "$c" || die "DNS_SERVERS entry $c is not an IPv4 address"; done
	for c in $PROXY_ALLOW_DOMAINS; do
		[[ "$c" =~ ^\.?[a-z0-9-]+(\.[a-z0-9-]+)+$ ]] || die "PROXY_ALLOW_DOMAINS entry $c is not a host name"
	done
}

node_ip() {
	case "$1" in
		pg-01) echo "$PG01_IP";; pg-02) echo "$PG02_IP";; mon-01) echo "$MON_IP";; store-01) echo "$STORE_IP";;
		*) die "unknown node $1";;
	esac
}
