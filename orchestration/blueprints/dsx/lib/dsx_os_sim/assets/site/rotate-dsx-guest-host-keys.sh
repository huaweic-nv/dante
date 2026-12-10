#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
readonly state_dir=${DSX_VMCTL_STATE_DIR:?DSX_VMCTL_STATE_DIR is required}
readonly known_hosts="$state_dir/ssh/identity.known_hosts"
# stock_dpu_bmc.units: these units' DPU BMCs run stock BlueField-3 BMC firmware. It has its own host key, and vm shell
# does not reach it, so there is no key to rotate or to trust here.
# The setting, or what the deploy recorded when a hook calls this script by itself (stock-dpu-bmc-units.sh).
# shellcheck source=stock-dpu-bmc-units.sh
. "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/stock-dpu-bmc-units.sh"
readonly stock_units=" ${DSX_SITE_STOCK_DPU_BMC_UNITS:-} "
stock_bmc() { [[ $1 == *-dpu-bmc && $stock_units == *" ${1%-dpu-bmc} "* ]]; }
guests=()
candidates=(
  csc-host csc-dpu csc-host-bmc csc-dpu-bmc
  dhs-host dhs-dpu dhs-host-bmc dhs-dpu-bmc
  dh-host dh-dpu dh-host-bmc dh-dpu-bmc
  dh2-host dh2-dpu dh2-host-bmc dh2-dpu-bmc
  dh3-host dh3-dpu dh3-host-bmc dh3-dpu-bmc
  site-router
)
for guest in "${candidates[@]}"; do
  stock_bmc "$guest" && continue
  image=$("$vm" inspect "$guest" 2>/dev/null |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["image"])' 2>/dev/null) || continue
  # Blank hosts (DANTE topology) run no OS until NICo installs one; blank DPF DPUs none until DPF installs the stock
  # BFB, which brings its own host keys.
  [[ $image == nico-local/blank-* ]] || guests+=("$guest")
done
readonly guests
# DSX_SITE_ROLES limits a rerun to some units (e.g. "dhs" after recreating it); "site" is the fabric router.
readonly all_roles=" csc dhs dh dh2 dh3 site "
readonly roles=" ${DSX_SITE_ROLES:-csc dhs dh dh2 dh3 site} "
selected() { [[ $roles == *" ${1%%-*} "* ]]; }

wait_for_shell() {
  local guest=$1 attempt
  for attempt in {1..10}; do
    if timeout --kill-after=2s 15s "$vm" shell "$guest" -- true; then
      return 0
    fi
    printf 'waiting for stable SSH to %s (%d/10)\n' "$guest" "$attempt" >&2
    sleep 2
  done
  printf 'SSH to %s did not stabilize\n' "$guest" >&2
  return 1
}

pending=$(mktemp "$state_dir/ssh/.known-hosts.XXXXXX")
trap 'rm -f -- "$pending"' EXIT HUP INT TERM
chmod 0600 "$pending"
if [[ $roles != "$all_roles" && -f $known_hosts ]]; then
  # Keep the other units' per-guest entries; the selected guests get new ones below.
  # Drop the baked-image wildcards so no shared image key stays trusted.
  for guest in "${guests[@]}"; do
    selected "$guest" || continue
    "$vm" inspect "$guest" | python3 -c 'import json, sys; print("vm-" + json.load(sys.stdin)["id"] + " ")'
  done >"$pending.ids"
  grep -v -F -f "$pending.ids" "$known_hosts" | awk '$1 ~ /^vm-[0-9a-f-]+$/' >"$pending" || true
  rm -f -- "$pending.ids"
fi

for guest in "${guests[@]}"; do
  selected "$guest" || continue
  wait_for_shell "$guest"
  machine_id=$(
    "$vm" inspect "$guest" | python3 -c \
      'import json, sys; print(json.load(sys.stdin)["id"])'
  )
  [[ $machine_id =~ ^[0-9a-f-]{36}$ ]] || {
    echo "invalid machine ID returned by $guest: $machine_id" >&2
    exit 1
  }
  public_key=$("$vm" shell "$guest" -- sudo sh -c '
    set -eu
    rm -f /etc/ssh/ssh_host_*
    ssh-keygen -q -t ed25519 -N "" -f /etc/ssh/ssh_host_ed25519_key
    cat /etc/ssh/ssh_host_ed25519_key.pub
    systemd-run --quiet --on-active=2s systemctl restart ssh.service
  ')
  [[ $public_key == ssh-ed25519\ * ]] || {
    echo "invalid SSH host key returned by $guest" >&2
    exit 1
  }
  printf 'vm-%s %s\n' "$machine_id" "$public_key" >>"$pending"
done

mv -f -- "$pending" "$known_hosts"
trap - EXIT HUP INT TERM
sleep 4
for guest in "${guests[@]}"; do
  selected "$guest" || continue
  wait_for_shell "$guest"
done
