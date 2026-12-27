#!/usr/bin/env bash
# shellcheck disable=SC2034,SC2029
# (template variables are read through indirect expansion in render(); commands
# given to ssh are meant to expand on this side)
#
# Deploy the hardened Patroni demo cluster from the operator's workstation.
#
#   deploy.sh check                 validate cluster.conf and the secrets
#   deploy.sh render                render every config into ~/.pgpulse-cluster/render
#   deploy.sh exposure-plan         show the firewall, SSH and proxy rules and their approval code
#   deploy.sh all --approve CODE    deploy the four VMs, then run the verification
#   deploy.sh verify                run the verification and the negative tests again
#   deploy.sh audit                 print the detection baseline of every node
#   deploy.sh step NODE STEP [ARG]  run one node.sh step (see node.sh)
#
# Exposure rules (firewall, SSH and the proxy allowlist) are applied only when the approval code of
# exactly these rules was given once with --approve. A changed rule set has a
# new code. Approvals are recorded in ~/.pgpulse-cluster/approvals.log.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=common.sh
. "$HERE/common.sh"

SSH_OPTS=(-o StrictHostKeyChecking=accept-new -o ConnectTimeout=15 -o ServerAliveInterval=30)
[ -n "${PGCLUSTER_SSH_KEY:-}" ] && SSH_OPTS+=(-i "$PGCLUSTER_SSH_KEY")

join_by() { local sep="$1"; shift; local out="" x; for x in "$@"; do out+="${out:+$sep}$x"; done; printf '%s' "$out"; }

load_secrets() {
	local f
	for f in ca.crt ca.key passwords.conf mon-01.crt mon-01.key pg-01.crt pg-01.key pg-02.crt pg-02.key store-01.crt store-01.key pgpulse.crt pgpulse.key; do
		[ -s "$SECRETS_DIR/$f" ] || die "missing $SECRETS_DIR/$f (run pki.sh first)"
	done
	# shellcheck disable=SC1091
	. "$SECRETS_DIR/passwords.conf"
	local v
	for v in "${PASSWORDS[@]}"; do
		[[ "${!v:-}" =~ ^[0-9a-f]{32,}$ ]] || die "$v in passwords.conf is missing or not a generated value (run pki.sh)"
	done
}

# render TEMPLATE OUTPUT: replace @@NAME@@ tokens; fail if one is left over.
TOKENS=(CLUSTER_NAME PG_VERSION ADMIN_USER PG01_IP PG02_IP MON_IP STORE_IP NODE_NAME NODE_IP PEER_IP
	ADMIN_ELEMENTS DNS_ELEMENTS BOOTSTRAP_RULES SSH_TCP_FORWARDING PROXY_ALLOW_DOMAINS
	PG_SUPERUSER_PASS PG_REPL_PASS PATRONI_REST_PASS ETCD_PATRONI_PASS APP_PASS MONITOR_PASS HAPROXY_STATS_PASS
	PGPULSE_JWT_SECRET PGPULSE_ADMIN_PASS)
render() {
	local content name
	content="$(cat "$HERE/templates/$1"; printf x)"; content="${content%x}"
	for name in "${TOKENS[@]}"; do content="${content//@@$name@@/${!name:-}}"; done
	[[ "$content" != *@@* ]] || die "template $1 has an unknown token"
	printf '%s' "$content" >"$2"
}

render_node() {
	local node="$1" out="$RENDER_DIR/$1"
	NODE_NAME="$node"; NODE_IP="$(node_ip "$node")"; BOOTSTRAP_RULES=""
	mkdir -p "$out/files" "$out/tls"
	cp "$SECRETS_DIR/ca.crt" "$out/tls/ca.crt"
	cp "$SECRETS_DIR/$node.crt" "$out/tls/node.crt"
	cp "$SECRETS_DIR/$node.key" "$out/tls/node.key"
	cp "$HERE/node.sh" "$out/node.sh"
	{
		printf 'NODE_NAME=%q\nNODE_IP=%q\nCLUSTER_NAME=%q\nPG_VERSION=%q\nADMIN_USER=%q\n' "$NODE_NAME" "$NODE_IP" "$CLUSTER_NAME" "$PG_VERSION" "$ADMIN_USER"
		printf 'PG01_IP=%q\nPG02_IP=%q\nMON_IP=%q\nSTORE_IP=%q\n' "$PG01_IP" "$PG02_IP" "$MON_IP" "$STORE_IP"
	} >"$out/node.conf"
	if [ "$node" = mon-01 ]; then
		SSH_TCP_FORWARDING=yes   # the bastion forwards SSH and the UI tunnels
		printf 'ROLE=mon\n' >>"$out/node.conf"
		printf 'ETCD_ROOT_PASS=%q\nETCD_PATRONI_PASS=%q\nETCD_PGPULSE_PASS=%q\nAPP_PASS=%q\nMONITOR_PASS=%q\nPGPULSE_STORE_PASS=%q\n' \
			"$ETCD_ROOT_PASS" "$ETCD_PATRONI_PASS" "$ETCD_PGPULSE_PASS" "$APP_PASS" "$MONITOR_PASS" "$PGPULSE_STORE_PASS" >"$out/secrets.conf"
		cp "$SECRETS_DIR/pgpulse.crt" "$SECRETS_DIR/pgpulse.key" "$out/tls/"
		render pgpulse-server.yml.tmpl "$out/files/pgpulse.yml"
		render pgpulse-cluster.yml.tmpl "$out/files/pgpulse-cluster.yml"
		cat "$out/files/pgpulse-cluster.yml" >>"$out/files/pgpulse.yml"; rm "$out/files/pgpulse-cluster.yml"
		render pgpulse-server.service.tmpl "$out/files/pgpulse-server.service"
		render nftables.mon.conf.tmpl "$out/files/nftables.conf"
		BOOTSTRAP_RULES=$'\t\tmeta skuid "_apt" tcp dport { 80, 443 } accept comment "BOOTSTRAP ONLY: apt before the proxy exists"'
		render nftables.mon.conf.tmpl "$out/files/nftables.bootstrap.conf"
		render haproxy.cfg.tmpl "$out/files/haproxy.cfg"
		render squid.conf.tmpl "$out/files/squid.conf"
		render rsyslog.receive.conf.tmpl "$out/files/rsyslog.conf"
		render logrotate.remote.tmpl "$out/files/logrotate.remote"
		render chrony.mon.conf.tmpl "$out/files/chrony.conf"
	elif [ "$node" = store-01 ]; then
		SSH_TCP_FORWARDING=no
		printf 'ROLE=store\n' >>"$out/node.conf"
		printf 'PGPULSE_STORE_PASS=%q\n' "$PGPULSE_STORE_PASS" >"$out/secrets.conf"
		render nftables.store.conf.tmpl "$out/files/nftables.conf"
		render store.postgresql.conf.tmpl "$out/files/store.postgresql.conf"
		render store.pg_hba.conf.tmpl "$out/files/store.pg_hba.conf"
	else
		SSH_TCP_FORWARDING=no
		if [ "$node" = pg-01 ]; then PEER_IP="$PG02_IP"; else PEER_IP="$PG01_IP"; fi
		printf 'ROLE=db\nPEER_IP=%q\n' "$PEER_IP" >>"$out/node.conf"
		printf 'ETCD_PATRONI_PASS=%q\nPATRONI_REST_PASS=%q\nAPP_PASS=%q\nMONITOR_PASS=%q\n' \
			"$ETCD_PATRONI_PASS" "$PATRONI_REST_PASS" "$APP_PASS" "$MONITOR_PASS" >"$out/secrets.conf"
		render nftables.db.conf.tmpl "$out/files/nftables.conf"
		render patroni.yml.tmpl "$out/files/patroni.yml"
		render patroni.service.tmpl "$out/files/patroni.service"
		render pgbouncer.ini.tmpl "$out/files/pgbouncer.ini"
		render pgbouncer.userlist.tmpl "$out/files/userlist.txt"
		render pgpulse-agent.yml.tmpl "$out/files/pgpulse-agent.yml"
		render pgpulse-agent.service.tmpl "$out/files/pgpulse-agent.service"
	fi
	if [ "$node" != mon-01 ]; then
		render rsyslog.forward.conf.tmpl "$out/files/rsyslog.conf"
		render chrony.db.sources.tmpl "$out/files/chrony.sources"
	fi
	if [ "$node" != store-01 ]; then
		render etcd.default.tmpl "$out/files/etcd.default"
		render etcd.service.tmpl "$out/files/etcd.service"
	fi
	render sshd.conf.tmpl "$out/files/sshd.conf"
}

render_all() {
	load_conf; load_secrets
	umask 077
	rm -rf "$RENDER_DIR"; mkdir -p "$RENDER_DIR"
	# shellcheck disable=SC2086
	ADMIN_ELEMENTS="$(join_by ', ' $ADMIN_CIDRS)"
	# shellcheck disable=SC2086
	DNS_ELEMENTS="$(join_by ', ' $DNS_SERVERS)"
	local node
	for node in "${NODES[@]}"; do render_node "$node"; done
}

# ship_binary NAME PREFIX NODE...: put a program into the bundles of the nodes that run it.
# It is built from this checkout, or taken from PREFIX_BIN when that is set. PREFIX_BIN_SHA256
# ships such a file only if it has that checksum.
ship_binary() {
	local name="$1" var="$2_BIN" sumvar="$2_BIN_SHA256" sum node; shift 2
	local file="${!var:-}" want="${!sumvar:-}" bin="$RENDER_DIR/$name"
	want="${want,,}"   # PowerShell's Get-FileHash prints capitals
	if [ -n "$want" ]; then
		[ -n "$file" ] || die "$sumvar is set without $var"
		[[ "$want" =~ ^[0-9a-f]{64}$ ]] || die "$sumvar is not a SHA-256 checksum (64 hexadecimal digits)"
	fi
	if [ -n "$file" ]; then cp "$file" "$bin" || die "cannot read $file, named in $var"; else "build_${name//-/_}" "$bin"; fi
	[[ "$(head -c 20 "$bin" | od -An -v -tx1 | tr -d ' \n')" =~ ^7f454c4602.{26}3e00$ ]] || die "the $name binary is not for linux/amd64"
	# Go records the program's import path in the file, so two swapped files are noticed here.
	grep -aqF "PGPulse_01/cmd/$name" "$bin" || die "${file:-the build result} is not $name"
	sum="$(sha256sum <"$bin" | cut -d' ' -f1)"
	if [ -n "$want" ]; then
		[ "$sum" = "$want" ] || die "$file has the SHA-256 $sum, expected $want; nothing was sent to the nodes"
		info "$name sha256 $sum (matches $sumvar)"
	elif [ -n "$file" ]; then
		info "$name sha256 $sum (not checked, $sumvar is not set)"
	else
		info "$name sha256 $sum"
	fi
	for node in "$@"; do cp "$bin" "$RENDER_DIR/$node/$name"; done
}

go_build() { # go_build NAME OUTPUT LDFLAGS
	(cd "$HERE/../../.." && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$3" -o "$2" "./cmd/$1") \
		|| die "$1 does not build"
}

build_pgpulse_agent() {
	command -v go >/dev/null || die "go is not installed; install it or set PGPULSE_AGENT_BIN to a pgpulse-agent for linux/amd64"
	local version; version="$(git -C "$HERE" describe --always --dirty --abbrev=12)"
	info "building pgpulse-agent $version"
	go_build pgpulse-agent "$1" "-s -w -X main.Version=$version"
}

# The server carries the web pages inside, so they are built first.
build_pgpulse_server() {
	if ! command -v go >/dev/null || ! command -v npm >/dev/null; then
		die "go and npm are needed to build pgpulse-server; install them or set PGPULSE_SERVER_BIN to a pgpulse-server for linux/amd64"
	fi
	local web="$HERE/../../../web" keep="$RENDER_DIR/tsconfig.tsbuildinfo"
	info "building pgpulse-server and its web pages"
	# The web build rewrites this tracked file, which would mark the next agent build as changed.
	cp "$web/tsconfig.tsbuildinfo" "$keep"
	(cd "$web" && npm ci --no-audit --no-fund && npm run build) >"$RENDER_DIR/web-build.log" 2>&1 \
		|| { cp "$keep" "$web/tsconfig.tsbuildinfo"; tail -20 "$RENDER_DIR/web-build.log" >&2; die "the web pages do not build"; }
	cp "$keep" "$web/tsconfig.tsbuildinfo"
	go_build pgpulse-server "$1" "-s -w"
}

add_binaries() {
	ship_binary pgpulse-agent PGPULSE_AGENT pg-01 pg-02
	ship_binary pgpulse-server PGPULSE_SERVER mon-01
	# A server built without the web build starts, but shows an empty page.
	grep -aqE 'dist/assets/[A-Za-z0-9_-]+\.js' "$RENDER_DIR/pgpulse-server" || die "the pgpulse-server binary holds no web pages; build them before the server"
}

exposure_files() {
	local node
	for node in "${NODES[@]}"; do
		printf '%s\n' "$RENDER_DIR/$node/files/nftables.conf" "$RENDER_DIR/$node/files/sshd.conf"
	done
	printf '%s\n' "$RENDER_DIR/mon-01/files/nftables.bootstrap.conf"
	printf '%s\n' "$RENDER_DIR/mon-01/files/squid.conf"   # the proxy allowlist decides what mon-01 may reach
}
exposure_code() { exposure_files | xargs cat | sha256sum | cut -c1-12; }

exposure_plan() {
	local f
	while read -r f; do printf '\n######## %s\n' "${f#"$RENDER_DIR"/}"; cat "$f"; done < <(exposure_files)
	printf '\nApproval code for exactly these rules: %s\n' "$(exposure_code)"
}

require_approval() {
	local code given="${1:-}" log="$STATE_DIR/approvals.log"
	code="$(exposure_code)"
	if [ -f "$log" ] && grep -q " $code " "$log"; then return 0; fi
	if [ "$given" != "$code" ]; then
		exposure_plan
		die "these firewall, SSH and proxy rules are not approved yet; review them above and re-run with --approve $code"
	fi
	printf '%s %s approved-by=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$code" "$(id -un)" >>"$log"
	info "exposure rules $code approved and recorded in $log"
}

ssh_node() {
	local node="$1"; shift
	local tty=(); [ -t 0 ] && tty=(-t)
	if [ "$node" = mon-01 ]; then
		ssh "${SSH_OPTS[@]}" "${tty[@]}" "$ADMIN_USER@$MON_SSH_HOST" "$@"
	else
		# Not -J: ssh does not hand -i on to the jump host, so PGCLUSTER_SSH_KEY would not work there.
		local jump; jump="ssh $(printf '%q ' "${SSH_OPTS[@]}")-W %h:%p $ADMIN_USER@$MON_SSH_HOST"
		ssh "${SSH_OPTS[@]}" "${tty[@]}" -o ProxyCommand="$jump" "$ADMIN_USER@$(node_ip "$node")" "$@"
	fi
}

ship() {
	local node="$1"
	info "$node: copying the bundle"
	tar -C "$RENDER_DIR/$node" -cf - . | ssh_node "$node" \
		'umask 077 && rm -rf ~/pgcluster-bundle && mkdir ~/pgcluster-bundle && tar -C ~/pgcluster-bundle -xf -'
	ssh_node "$node" 'sudo bash ~/pgcluster-bundle/node.sh install-bundle'
}

step() {
	local node="$1"; shift
	info "$node: $*"
	ssh_node "$node" "sudo bash /opt/pgcluster/bundle/node.sh $*"
}

deploy_all() {
	local node
	render_all
	require_approval "${APPROVE:-}"
	add_binaries

	ship mon-01
	for s in ssh "firewall bootstrap" packages tls proxy etcd-install time logs "firewall final"; do step mon-01 "$s"; done
	for node in pg-01 pg-02; do
		ship "$node"
		for s in ssh "firewall final" packages tls etcd-install time logs; do step "$node" "$s"; done
	done
	ship store-01
	for s in ssh "firewall final" packages tls time logs metric-store; do step store-01 "$s"; done

	for node in "${ETCD_NODES[@]}"; do step "$node" etcd; done
	step mon-01 etcd-wait
	step mon-01 etcd-auth

	# On the first run pg-01 becomes the primary. On a later run either node may be it, and
	# restarting Patroni on the primary hands over to the other node, so one node at a time.
	for node in pg-01 pg-02; do step "$node" patroni; step "$node" patroni-wait; done
	for node in pg-01 pg-02; do step "$node" pg-roles; done
	for node in pg-01 pg-02; do step "$node" pgbouncer; done
	step mon-01 haproxy
	for node in pg-01 pg-02; do step "$node" agent; done
	step mon-01 pgpulse
	verify_all
}

verify_all() {
	local token node
	token="pgcluster-verify-$(date +%s)-$RANDOM"
	for node in pg-01 pg-02 store-01; do step "$node" "verify $token"; done
	step mon-01 "verify $token"
	info "verification passed on all four nodes"
}

cmd="${1:-}"; [ $# -gt 0 ] && shift
APPROVE=""
args=()
while [ $# -gt 0 ]; do
	case "$1" in
		--approve)
			[ $# -ge 2 ] && [[ "$2" =~ ^[0-9a-f]{12}$ ]] || die "--approve needs the 12-character code printed by 'deploy.sh exposure-plan'"
			APPROVE="$2"; shift 2;;
		*) args+=("$1"); shift;;
	esac
done

case "$cmd" in
	check)         load_conf; load_secrets; info "configuration and secrets are complete";;
	render)        render_all; info "rendered into $RENDER_DIR (contains secrets)";;
	exposure-plan) render_all; exposure_plan;;
	all)           deploy_all;;
	verify)        render_all; verify_all;;
	audit)         load_conf; for node in "${NODES[@]}"; do step "$node" audit; done;;
	step)
		[ "${#args[@]}" -ge 2 ] || die "usage: deploy.sh step NODE STEP [ARG]"
		[[ "${args[*]:1}" =~ ^[a-z0-9\ -]+$ ]] || die "step and its argument may hold only lowercase letters, digits and dashes"
		render_all
		# The step may arrive as one quoted word ("firewall final"); judge its first word.
		case "${args[1]%% *}" in firewall|ssh|proxy|install-bundle) require_approval "$APPROVE";; esac
		step "${args[0]}" "${args[*]:1}";;
	*) sed -n '6,18p' "$0"; exit 2;;
esac
