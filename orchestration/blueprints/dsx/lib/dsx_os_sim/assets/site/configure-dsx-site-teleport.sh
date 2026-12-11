#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
# The site's Teleport (the site_teleport setting). Operators reach a production site's CSC hosts through Teleport,
# and tools such as the CSC host reimage check the operator's tsh session against the site's proxy and reach the host
# with `tsh proxy ssh`. This gives the simulator the same path:
#
# - a Teleport Community Edition auth and proxy service on the simulator host, on the site-admin gateway
#   (10.44.0.1:443), with a certificate for that address from a CA of this simulator;
# - a Teleport SSH agent in csc-host that joins the proxy with a static token of this simulator and keeps the guest's
#   own host name as its node name, and the simulator host itself as the node dsx-site-host (a site's ISO server is
#   such a node);
# - a CI user that may log in as the guest's operator (vm on the NVKE image, ubuntu on the node image), and for the
#   simulator's operator a short-lived tsh identity file and the same identity as an OpenSSH key and certificate.
#
# What the operator gets is in $DSX_SITE_OPERATOR_HOME/dsx-site-teleport, published by publish-dsx-site-access.sh:
# ca.pem, identity (tsh -i, TELEPORT_IDENTITY_FILE), id_ecdsa and id_ecdsa-cert.pub, known_hosts (the nodes' host
# CA), and tsh.
#
# Usage: configure-dsx-site-teleport.sh install | credentials | remove
#   install      start the service, put the agent in csc-host and issue the credentials. Idempotent.
#   credentials  issue the operator's credentials again (they expire after DSX_SITE_TELEPORT_CREDENTIAL_TTL).
#   remove       stop the service and remove it, its state and the operator's credentials. The agent goes with
#                csc-host.
set -Eeuo pipefail

readonly action=${1:-install}
readonly version=18.7.4
declare -A tarball_sha256=(
  [arm64]=bdd85c3c2719a5a8698676fdd7f3f1b7759e3184811d95ff54c1489eb84779b1
  [amd64]=1cf687d01f1ff5fdfcf80fc282d5f273ef129728d6bf3950714951f3090386c4
)
readonly address=10.44.0.1
readonly proxy=$address:443
readonly guest=csc-host
readonly user=dsx-site-ci
readonly etc=${DSX_SITE_TELEPORT_ETC:-/etc/dsx-site-teleport}
readonly data=${DSX_SITE_TELEPORT_DATA:-/var/lib/dsx-site-teleport}
readonly units=${DSX_SITE_TELEPORT_UNIT_DIR:-/etc/systemd/system}
readonly unit=dsx-site-teleport.service
readonly ttl=${DSX_SITE_TELEPORT_CREDENTIAL_TTL:-24h}
readonly operator=${DSX_SITE_OPERATOR:-ubuntu}
operator_home=${DSX_SITE_OPERATOR_HOME:-$(getent passwd "$operator" | cut -d: -f6)}
readonly operator_home
readonly credentials=$operator_home/dsx-site-teleport
readonly vm=${VM_BIN:-$operator_home/vm}

fail() { echo "configure-dsx-site-teleport: $*" >&2; exit 1; }
as_root() { if [[ $(id -u) == 0 ]]; then "$@"; else sudo "$@"; fi; }
as_operator() {
  local uid
  uid=$(id -u "$operator")
  sudo -n -u "$operator" -H env HOME="$operator_home" XDG_RUNTIME_DIR="/run/user/$uid" "$@"
}
# tctl reaches the auth service through the proxy, whose certificate the site CA signs.
tctl() { as_root env SSL_CERT_FILE="$etc/ca.pem" "$bin/tctl" -c "$etc/teleport.yaml" "$@"; }

# Teleport's release tarball for the host's architecture, checked against its pinned digest and unpacked once.
fetch() {
  local arch=${DSX_SITE_HOST_ARCH:?DSX_SITE_HOST_ARCH is required} root=${DSX_SITE_ROOT:?DSX_SITE_ROOT is required}
  local digest=${tarball_sha256[$arch]:-} archive work
  [[ -n $digest ]] || fail "no Teleport $version build for $arch"
  bin=$root/teleport/$version-$arch
  [[ -x $bin/teleport && -x $bin/tctl && -x $bin/tsh ]] && return 0
  work=$(mktemp -d "$root/.teleport.XXXXXX")
  archive=$work/teleport.tar.gz
  curl --fail --silent --show-error --location --retry 3 --output "$archive" \
    "${DSX_SITE_TELEPORT_URL:-https://cdn.teleport.dev}/teleport-v$version-linux-$arch-bin.tar.gz" ||
    { rm -rf -- "$work"; fail "could not download Teleport $version"; }
  printf '%s  %s\n' "$digest" "$archive" | sha256sum -c --status ||
    { rm -rf -- "$work"; fail "the Teleport $version tarball does not match its digest"; }
  tar -xzf "$archive" -C "$work" teleport/teleport teleport/tctl teleport/tsh
  mkdir -p "$(dirname "$bin")"
  rm -rf -- "$bin"
  mv -T -- "$work/teleport" "$bin"
  rm -rf -- "$work"
}

# The CA, the proxy's certificate for the gateway address and the agents' join token are made once and kept.
make_secrets() {
  as_root install -d -m 0700 "$etc"
  if ! as_root test -s "$etc/ca.pem"; then
    as_root openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
      -subj "/CN=DSX site Teleport CA" -keyout "$etc/ca.key" -out "$etc/ca.pem" \
      -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign 2>/dev/null ||
      fail "could not make the Teleport CA"
    as_root rm -f -- "$etc/proxy.pem"
  fi
  if ! as_root test -s "$etc/proxy.pem"; then
    as_root openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=$address" \
      -keyout "$etc/proxy.key" -out "$etc/proxy.csr" 2>/dev/null || fail "could not make the proxy key"
    as_root openssl x509 -req -in "$etc/proxy.csr" -CA "$etc/ca.pem" -CAkey "$etc/ca.key" -CAcreateserial \
      -days 825 -out "$etc/proxy.pem" \
      -extfile <(printf '%s\n' "subjectAltName=IP:$address" extendedKeyUsage=serverAuth basicConstraints=CA:FALSE) \
      2>/dev/null || fail "could not sign the proxy certificate"
    as_root rm -f -- "$etc/proxy.csr"
  fi
  as_root test -s "$etc/token" || openssl rand -hex 32 | as_root install -m 0600 /dev/stdin "$etc/token"
  # The CA certificate is public: agents and clients verify the proxy with it.
  as_root chmod 0644 "$etc/ca.pem"
  as_root chmod 0755 "$etc"
  as_root chmod 0600 "$etc/ca.key" "$etc/proxy.key" "$etc/token"
}

start_service() {
  local token deadline
  token=$(as_root cat "$etc/token")
  as_root install -d -m 0700 "$data"
  as_root install -m 0600 /dev/stdin "$etc/teleport.yaml" <<CONF
# The DSX site's Teleport: auth and proxy on the site-admin gateway, and the simulator host as a node (the site's
# ISO server for tools that stage installer media there).
version: v3
teleport:
  nodename: dsx-site-host
  data_dir: $data
  log:
    output: stderr
    severity: WARN
auth_service:
  enabled: true
  cluster_name: dsx-site
  listen_addr: 127.0.0.1:3025
  proxy_listener_mode: multiplex
  tokens:
    - "node:$token"
proxy_service:
  enabled: true
  web_listen_addr: $proxy
  public_addr: $proxy
  https_keypairs:
    - key_file: $etc/proxy.key
      cert_file: $etc/proxy.pem
ssh_service:
  enabled: true
  listen_addr: $address:3022
  labels:
    dsx-site-node: simulator-host
CONF
  as_root install -m 0644 /dev/stdin "$units/$unit" <<UNIT
[Unit]
Description=DSX site Teleport auth and proxy on $proxy
After=network-online.target

[Service]
# The proxy dials itself through its own certificate, which the site CA signs.
Environment=SSL_CERT_FILE=$etc/ca.pem
ExecStart=$bin/teleport start -c $etc/teleport.yaml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
  as_root systemctl daemon-reload
  as_root systemctl enable "$unit" >/dev/null
  as_root systemctl restart "$unit" || fail "could not start $unit"
  deadline=$((SECONDS + ${DSX_SITE_TELEPORT_WAIT_SECONDS:-120}))
  until tctl status >/dev/null 2>&1 &&
      curl --silent --fail --output /dev/null --cacert "$etc/ca.pem" "https://$proxy/webapi/ping"; do
    ((SECONDS < deadline)) || {
      as_root journalctl -u "$unit" -n 40 --no-pager >&2 || true
      fail "Teleport did not come up on $proxy"
    }
    sleep 2
  done
}

# The CI user may log in as the guest's operator on any node; its sessions may last the reimage's install.
make_user() {
  tctl create -f - >/dev/null <<ROLE || fail "could not create the $user role"
kind: role
version: v7
metadata:
  name: $user
spec:
  options:
    max_session_ttl: 30h
  allow:
    logins: [vm, ubuntu]
    node_labels:
      '*': '*'
ROLE
  tctl create -f - >/dev/null <<USER || fail "could not create the $user user"
kind: user
version: v2
metadata:
  name: $user
spec:
  roles: [$user]
USER
}

# The agent in csc-host: the teleport binary, its configuration and a unit. The guest keeps its own host name as the
# node name, which is the name a cluster spec gives the host.
install_agent() {
  local token
  token=$(as_root cat "$etc/token")
  as_operator "$vm" cp "$bin/teleport" "$guest:/tmp/teleport" || fail "could not copy teleport into $guest"
  as_operator "$vm" cp "$etc/ca.pem" "$guest:/tmp/dsx-site-teleport-ca.pem" || fail "could not copy the CA into $guest"
  printf '%s' "$token" | as_operator "$vm" shell "$guest" -- sudo bash -c '
set -Eeuo pipefail
install -d -m 0700 /etc/dsx-site-teleport /var/lib/dsx-site-teleport
install -m 0600 /dev/stdin /etc/dsx-site-teleport/token
install -m 0755 /tmp/teleport /usr/local/bin/teleport
install -m 0644 /tmp/dsx-site-teleport-ca.pem /etc/dsx-site-teleport/ca.pem
rm -f /tmp/teleport /tmp/dsx-site-teleport-ca.pem
cat >/etc/dsx-site-teleport/teleport.yaml <<CONF
version: v3
teleport:
  data_dir: /var/lib/dsx-site-teleport
  proxy_server: '"$proxy"'
  join_params:
    method: token
    token_name: /etc/dsx-site-teleport/token
  log:
    output: stderr
    severity: WARN
auth_service:
  enabled: false
proxy_service:
  enabled: false
ssh_service:
  enabled: true
  labels:
    dsx-site-node: '"$guest"'
CONF
cat >/etc/systemd/system/dsx-site-teleport.service <<UNIT
[Unit]
Description=DSX site Teleport SSH agent
After=network-online.target
Wants=network-online.target

[Service]
Environment=SSL_CERT_FILE=/etc/dsx-site-teleport/ca.pem
ExecStart=/usr/local/bin/teleport start -c /etc/dsx-site-teleport/teleport.yaml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable dsx-site-teleport.service >/dev/null
systemctl restart dsx-site-teleport.service
' >/dev/null || fail "could not start the Teleport agent in $guest"
  local deadline=$((SECONDS + ${DSX_SITE_TELEPORT_WAIT_SECONDS:-120}))
  until tctl get nodes --format=json 2>/dev/null | python3 -c '
import json, sys
nodes = json.load(sys.stdin) or []
sys.exit(not any(n["metadata"].get("labels", {}).get("dsx-site-node") == sys.argv[1] for n in nodes))' "$guest"; do
    ((SECONDS < deadline)) || fail "the Teleport agent in $guest did not join"
    sleep 2
  done
}

issue_credentials() {
  local group work
  group=$(id -gn "$operator")
  work=$(as_root mktemp -d)
  tctl auth sign --user="$user" --ttl="$ttl" --format=file --out="$work/identity" --overwrite >/dev/null ||
    fail "could not issue the tsh identity"
  tctl auth sign --user="$user" --ttl="$ttl" --format=openssh --out="$work/id_ecdsa" --overwrite >/dev/null ||
    fail "could not issue the OpenSSH certificate"
  as_root install -d -m 0700 -o "$operator" -g "$group" "$credentials"
  as_root install -m 0600 -o "$operator" -g "$group" "$work/identity" "$credentials/identity"
  as_root install -m 0600 -o "$operator" -g "$group" "$work/id_ecdsa" "$credentials/id_ecdsa"
  as_root install -m 0644 -o "$operator" -g "$group" "$work/id_ecdsa-cert.pub" "$credentials/id_ecdsa-cert.pub"
  as_root install -m 0644 -o "$operator" -g "$group" "$etc/ca.pem" "$credentials/ca.pem"
  # Trust for the nodes' host certificates, for ssh through `tsh proxy ssh`. tctl names the cluster's own domain; the
  # nodes are reached by their node names, so the line names every host.
  tctl auth export --type=host | sed -E 's/^@cert-authority [^ ]+ /@cert-authority * /' |
    as_root install -m 0644 -o "$operator" -g "$group" /dev/stdin "$credentials/known_hosts"
  grep -q '^@cert-authority \* ' "$credentials/known_hosts" || fail "could not export the Teleport host CA"
  as_root install -m 0755 -o "$operator" -g "$group" "$bin/tsh" "$credentials/tsh"
  as_root rm -rf -- "$work"
  # The identity works as the operator would use it.
  as_operator env SSL_CERT_FILE="$credentials/ca.pem" TELEPORT_IDENTITY_FILE="$credentials/identity" \
    "$credentials/tsh" status --proxy="$proxy" --format=json >/dev/null ||
    fail "tsh status fails with the issued identity"
}

remove() {
  if [[ -e $units/$unit ]]; then
    as_root systemctl disable --now "$unit" >/dev/null 2>&1 || true
    ! as_root systemctl is-active --quiet "$unit" || fail "$unit is still running; its state is kept"
  fi
  as_root rm -f -- "$units/$unit"
  as_root systemctl daemon-reload || fail "systemctl daemon-reload failed after Teleport was removed"
  as_root rm -rf -- "$etc" "$data" "$credentials"
  echo "removed the site Teleport"
}

case "$action" in
  install)
    fetch
    make_secrets
    start_service
    make_user
    install_agent
    issue_credentials
    echo "PASS: the site Teleport answers on $proxy and $guest is a node"
    ;;
  credentials)
    fetch
    issue_credentials
    echo "PASS: issued the site Teleport credentials in $credentials"
    ;;
  remove) remove ;;
  *) fail "unknown action: $action (install, credentials or remove)" ;;
esac
