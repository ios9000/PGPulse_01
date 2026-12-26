#!/usr/bin/env bash
# Generate the cluster's certificate authority, one certificate per node, a
# client certificate for PGPulse and all passwords. Runs on the operator's
# workstation. Everything is written to ~/.pgpulse-cluster/secrets (or
# $PGCLUSTER_HOME/secrets), never to the repository.
#
# Usage: pki.sh            create what is missing, keep what exists
#        pki.sh --rotate   move the old secrets aside and create new ones
set -euo pipefail
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'   # Git Bash: keep "/CN=..." intact
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=common.sh
. "$HERE/common.sh"
load_conf
umask 077

if [ "${1:-}" = "--rotate" ] && [ -d "$SECRETS_DIR" ]; then
	mv "$SECRETS_DIR" "$SECRETS_DIR.old.$(date +%Y%m%d%H%M%S)"
	info "old secrets moved aside; redeploy every node after rotation"
fi
mkdir -p "$SECRETS_DIR"
chmod 700 "$STATE_DIR" "$SECRETS_DIR"
cd "$SECRETS_DIR"

if [ ! -f ca.key ]; then
	info "creating the certificate authority"
	openssl ecparam -name prime256v1 -genkey -noout -out ca.key
	openssl req -x509 -new -key ca.key -sha256 -days 825 -subj "/CN=$CLUSTER_NAME cluster CA" \
		-addext "basicConstraints=critical,CA:TRUE,pathlen:0" -addext "keyUsage=critical,keyCertSign,cRLSign" -out ca.crt
fi

for node in "${NODES[@]}"; do
	[ -f "$node.crt" ] && continue
	ip="$(node_ip "$node")"
	info "creating the certificate for $node ($ip)"
	openssl ecparam -name prime256v1 -genkey -noout -out "$node.key"
	# No CN on purpose: with authentication on, etcd rejects gateway requests (the
	# path Patroni uses) from a client certificate that carries a CN. Identity is
	# in the subjectAltName; etcd users log in with a password on top of the certificate.
	openssl req -new -key "$node.key" -subj "/O=$CLUSTER_NAME/OU=$node" -out "$node.csr"
	printf 'basicConstraints=CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth,clientAuth\nsubjectAltName=DNS:%s,IP:%s\n' \
		"$node" "$ip" >"$node.ext"
	openssl x509 -req -in "$node.csr" -CA ca.crt -CAkey ca.key -CAcreateserial -sha256 -days 397 \
		-extfile "$node.ext" -out "$node.crt" 2>/dev/null
	rm -f "$node.csr" "$node.ext"
	openssl verify -CAfile ca.crt "$node.crt" >/dev/null || die "certificate for $node does not verify"
done

if [ ! -f pgpulse.crt ]; then
	info "creating the client certificate for PGPulse"
	openssl ecparam -name prime256v1 -genkey -noout -out pgpulse.key
	# Client use only, so it cannot pose as a server, and no CN for the reason above.
	openssl req -new -key pgpulse.key -subj "/O=$CLUSTER_NAME/OU=pgpulse" -out pgpulse.csr
	printf 'basicConstraints=CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=clientAuth\nsubjectAltName=DNS:pgpulse\n' >pgpulse.ext
	openssl x509 -req -in pgpulse.csr -CA ca.crt -CAkey ca.key -CAcreateserial -sha256 -days 397 \
		-extfile pgpulse.ext -out pgpulse.crt 2>/dev/null
	rm -f pgpulse.csr pgpulse.ext
	openssl verify -CAfile ca.crt -purpose sslclient pgpulse.crt >/dev/null || die "the certificate for PGPulse does not verify"
fi

touch passwords.conf
for name in "${PASSWORDS[@]}"; do
	grep -q "^$name=" passwords.conf && continue
	info "creating $name"
	printf '%s="%s"\n' "$name" "$(openssl rand -hex 24)" >>passwords.conf
done
chmod 600 ./*.key passwords.conf
info "secrets are in $SECRETS_DIR (keep this directory private and backed up)"
