#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# csc-host around a reimage through its BMC, as cscHostAutoImage does on a real CSC: the CSC OS installer and its
# Config ISO (NoCloud, labelled CIDATA) as virtual media, a one-time CD boot and a reset. Runs as the operator on the
# outer host, before and after the reimage. Idempotent.
#
#   reimage-dsx-csc-host.sh prepare
#     Before the reset. vmctl's config drive is a second file system labelled CIDATA, and the installed OS mounts the
#     first CIDATA device blkid names: it could take vmctl's drive for the Config ISO and never configure itself. A
#     real CSC has no such drive. Detach it; csc-host restarts once on its current OS, which needs the drive only on
#     its first boot.
#   reimage-dsx-csc-host.sh adopt KEY
#     After the reimage. The installed OS authorizes only the vm key its Config ISO carries, whose private half is KEY,
#     has new host keys and no SSH on vmctl's vsock. With KEY: authorize vmctl's guest key for vm, serve SSH on the
#     vsock as vmctl's images do, and trust the new host key in vm's managed known_hosts, so that vm shell, the site
#     hooks and the bring-up reach csc-host again as before. Then prepare it as the deploy prepares csc-host: its root
#     grown, its data volume mounted for Kubernetes and kubelet's pod limit raised. Fails unless csc-host now runs the
#     installed CSC OS (its Config ISO was consumed).
set -Eeuo pipefail

readonly guest=csc-host address=10.44.0.13
readonly vm=${VM_BIN:-${DSX_SITE_OPERATOR_HOME:-$HOME}/vm}
readonly state_dir=${DSX_VMCTL_STATE_DIR:?DSX_VMCTL_STATE_DIR is required}
readonly known_hosts="$state_dir/ssh/identity.known_hosts"
here=$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")
readonly here

fail() { echo "reimage-dsx-csc-host: $*" >&2; exit 1; }

# One field of vm inspect csc-host. The vm daemon sometimes answers an inspect with an unrelated error: a few tries.
field() {
  local attempt value
  for attempt in 1 2 3 4 5 6; do
    if value=$("$vm" inspect "$guest" </dev/null 2>/dev/null |
      python3 -c 'import json, sys; print(json.load(sys.stdin).get(sys.argv[1]) or "")' "$1" 2>/dev/null); then
      printf '%s\n' "$value"
      return 0
    fi
    sleep 1
  done
  fail "cannot inspect $guest"
}

answers() { timeout 60 "$vm" shell "$guest" -- "$@" </dev/null >/dev/null 2>&1; }

wait_for_shell() {
  local attempt
  for attempt in {1..120}; do
    answers true && return 0
    sleep 5
  done
  fail "$guest does not answer vm shell"
}

prepare() {
  local attempt state
  if [[ -n $(field config_drive_path) ]]; then
    "$vm" stop "$guest" </dev/null >/dev/null || "$vm" kill "$guest" </dev/null >/dev/null || fail "cannot stop $guest"
    for attempt in {1..30}; do
      "$vm" machine detach-config-drive "$guest" </dev/null >/dev/null && break
      ((attempt < 30)) || fail "$guest: config drive could not be detached"
      sleep 2
    done
    "$vm" start "$guest" </dev/null >/dev/null || fail "cannot start $guest"
  fi
  state="$(field state) $(field config_drive_path)"
  [[ $state == 'running ' ]] || fail "$guest: expected running without a config drive, got: $state"
  wait_for_shell
  echo "PASS $guest runs without vmctl's config drive"
}

# The public halves of vmctl's guest keys for csc-host: its stack's key, which vm shell uses, and the state directory's
# ssh/identity, which the site hooks and the bring-up wrapper use (the same key when it links to the stack's).
guest_keys() {
  local stack
  stack=$(field stack)
  {
    [[ -z $stack ]] || "$vm" stack identity "$stack" --public </dev/null 2>/dev/null || true
    [[ ! -r $state_dir/ssh/identity ]] || ssh-keygen -y -f "$state_dir/ssh/identity" 2>/dev/null || true
  } | awk '$1 == "ssh-ed25519" && $2 ~ /^[A-Za-z0-9+\/]+=*$/ && !seen[$2]++ { print $1, $2 }'
}

# Runs as root on the reinstalled csc-host, through the Config ISO's vm key. Arguments: the keys to authorize.
# shellcheck disable=SC2016  # expanded on csc-host
readonly guest_script='set -eu
[ -e /var/lib/dsxos/.cidata-consumed ] || { echo "csc-host has not consumed a Config ISO: not a reimaged CSC OS" >&2; exit 3; }
home=$(getent passwd vm | cut -d: -f6)
[ -d "${home:-/nonexistent}" ] || { echo "no home directory for vm" >&2; exit 1; }
install -d -o vm -g vm -m 0700 "$home/.ssh"
authorized_keys=$home/.ssh/authorized_keys
[ ! -L "$authorized_keys" ]
touch "$authorized_keys"
for key in "$@"; do
  grep -qxF "$key" "$authorized_keys" || printf "%s\n" "$key" >>"$authorized_keys"
done
chown vm:vm "$authorized_keys"
chmod 0600 "$authorized_keys"
# vm shell reaches a guest over its vsock port 22. The simulator only, like the vm key: proxy it to the local sshd.
proxy=/usr/lib/systemd/systemd-socket-proxyd
[ -x "$proxy" ] || { echo "no $proxy" >&2; exit 1; }
printf "%s\n" "[Unit]" "Description=SSH on the VM vsock for vm shell (DSX simulator)" "[Socket]" "ListenStream=vsock::22" \
  "[Install]" "WantedBy=sockets.target" >/etc/systemd/system/vm-vsock-ssh.socket
printf "%s\n" "[Unit]" "Description=Proxy the VM vsock to the local sshd (DSX simulator)" "Requires=vm-vsock-ssh.socket" \
  "After=vm-vsock-ssh.socket ssh.service" "[Service]" "ExecStart=$proxy 127.0.0.1:22" \
  >/etc/systemd/system/vm-vsock-ssh.service
systemctl daemon-reload
systemctl enable --now vm-vsock-ssh.socket >/dev/null
cat /etc/ssh/ssh_host_ed25519_key.pub'

# Authorize vmctl's guest keys on the reinstalled csc-host, bridge vm shell and trust its new host key.
adopt_access() {
  local key=$1 machine_id scratch out session presented pending
  local -a keys
  machine_id=$(field id)
  [[ $machine_id =~ ^[0-9a-f-]{36}$ ]] || fail "invalid machine ID for $guest: $machine_id"
  mapfile -t keys < <(guest_keys)
  ((${#keys[@]})) || fail "no vmctl guest key for $guest"
  [[ -f $known_hosts && ! -L $known_hosts ]] || fail "$known_hosts is not vm's managed known_hosts"
  scratch=$(mktemp -d)
  # The first contact records the reinstalled OS's host key: nothing else knows it yet. The site-admin network is
  # the simulator's own, between this host and csc-host.
  # The keys are "ssh-ed25519 BASE64": quoted for the guest's shell, one argument each.
  if ! out=$(ssh -i "$key" -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=20 -o LogLevel=ERROR \
    -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile="$scratch/known_hosts" -o GlobalKnownHostsFile=/dev/null \
    -o HostKeyAlgorithms=ssh-ed25519 "vm@$address" "sudo -n sh -s -- $(printf "'%s' " "${keys[@]}")" \
    <<<"$guest_script"); then
    rm -rf -- "$scratch"
    fail "cannot reach $guest at $address as vm with $key"
  fi
  session=$(awk '$2 == "ssh-ed25519" { print $2, $3; exit }' "$scratch/known_hosts" 2>/dev/null || true)
  rm -rf -- "$scratch"
  presented=$(awk '$1 == "ssh-ed25519" { print $1, $2; exit }' <<<"$out")
  [[ $session =~ ^ssh-ed25519\ [A-Za-z0-9+/]+=*$ ]] || fail "$guest presented no Ed25519 host key"
  [[ $presented == "$session" ]] || fail "$guest's host key file does not match the key its SSH server presented"
  # The DPU host key follower (capture-dsx-dpu-host-key.sh) replaces this file under the same lock.
  exec 9>"$known_hosts.dpu-host-key.lock"
  flock 9
  if ! grep -q -x -F "vm-$machine_id $session" "$known_hosts"; then
    pending=$(mktemp "$(dirname "$known_hosts")/.known-hosts.XXXXXX")
    chmod 0600 "$pending"
    { grep -v "^vm-$machine_id " "$known_hosts" || true; printf 'vm-%s %s\n' "$machine_id" "$session"; } >"$pending"
    mv -f -- "$pending" "$known_hosts"
  fi
  exec 9>&-
  echo "$guest: vmctl's guest key authorized, vsock SSH served, its installed host key trusted"
}

adopt() {
  local key=${1:-}
  [[ -n $key ]] || fail "usage: reimage-dsx-csc-host.sh adopt KEY"
  [[ -f $key && -r $key ]] || fail "no private key at $key"
  if ! answers true; then
    adopt_access "$key"
    wait_for_shell
  fi
  answers sudo -n test -e /var/lib/dsxos/.cidata-consumed ||
    fail "$guest has not consumed a Config ISO: it was not reimaged"
  # The reimage replaced the root the deploy grew and left the data volume unmounted. The CSC OS, like the NVKE node
  # image, roots on LVM.
  DSX_CSC_ROOT_LAYOUT=lvm bash "$here/grow-dsx-csc-root.sh"
  bash "$here/nvke/configure-nvke-csc-host.sh"
  echo "PASS $guest runs its reinstalled CSC OS, reachable with vmctl's guest key and prepared for the bring-up"
}

case ${1:-} in
  prepare) prepare ;;
  adopt) adopt "${2:-}" ;;
  *) fail "usage: reimage-dsx-csc-host.sh prepare | adopt KEY" ;;
esac
