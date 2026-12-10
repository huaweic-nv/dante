#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Trust each named DPU's installed SSH host key in vm's managed known_hosts, from the DPU's own serial console.
#
# A stock BFB install gives the DPU a new host key, and the bf.cfg suffix prints it on the console as
#   DSX-HOSTKEY <32 hex digits> ssh-ed25519 <key>
# For a DPU behind the DPU BMC proxy, the proxy reads that line after its own install. A DPU whose BMC runs stock
# firmware (stock_dpu_bmc.units) is installed by the firmware, with no proxy to see it, so this script reads the
# console instead: the last such line is the newest install's. The console belongs to that machine alone, so no
# network path is trusted. A DPU that has printed no key yet is left as it is. Rerunning is safe.
#
#   capture-dsx-dpu-host-key.sh <vm> <known_hosts> <dpu> [<dpu>...]
set -Eeuo pipefail

fail() { echo "capture-dsx-dpu-host-key: $*" >&2; exit 1; }

(($# >= 3)) || fail "usage: capture-dsx-dpu-host-key.sh <vm> <known_hosts> <dpu> [<dpu>...]"
readonly vm=$1 known_hosts=$2
shift 2
[[ -f $known_hosts && ! -L $known_hosts ]] || fail "$known_hosts is not vm's managed known_hosts"

# Serialize with other runs of this script; the file is replaced atomically either way.
exec 9>"$known_hosts.dpu-host-key.lock"
flock 9

for dpu in "$@"; do
  machine_id=$("$vm" inspect "$dpu" </dev/null |
    python3 -c 'import json, sys; print(json.load(sys.stdin)["id"])') || fail "cannot inspect $dpu"
  [[ $machine_id =~ ^[0-9a-f-]{36}$ ]] || fail "invalid machine ID for $dpu: $machine_id"
  key=$("$vm" logs "$dpu" </dev/null | LC_ALL=C python3 -c '
import re, sys
found = re.findall(rb"DSX-HOSTKEY [0-9a-f]{32} (ssh-ed25519 [A-Za-z0-9+/]{68})(?![A-Za-z0-9+/=])", sys.stdin.buffer.read())
print(found[-1].decode() if found else "")') || fail "cannot read $dpu's console"
  if [[ -z $key ]]; then
    echo "$dpu: no installed host key on its console yet"
    continue
  fi
  alias="vm-$machine_id"
  if grep -q -x -F "$alias $key" "$known_hosts"; then
    echo "$dpu: installed host key already trusted"
    continue
  fi
  pending=$(mktemp "$(dirname "$known_hosts")/.known-hosts.XXXXXX")
  chmod 0600 "$pending"
  { grep -v "^$alias " "$known_hosts" || true; printf '%s %s\n' "$alias" "$key"; } >"$pending"
  mv -f -- "$pending" "$known_hosts"
  echo "$dpu: trusted its installed host key"
done
