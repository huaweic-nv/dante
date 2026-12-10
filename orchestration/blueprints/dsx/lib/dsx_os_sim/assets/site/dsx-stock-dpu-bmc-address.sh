#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Print the current OOB address of a stock DPU BMC (stock_dpu_bmc.units).
#
# Stock firmware takes its address from DHCP alone: the site's bootstrap DHCP gives it the unit's bootstrap address
# (configure-dsx-site-dhcp.sh), and NICo's DHCP may lease it another one after the hand-off (handoff-dsx-dhcp.sh).
# No vm shell reaches the firmware, so the address is found from this host: the BMC is the machine on its OOB network
# that answers with the BMC's management MAC. The bootstrap address is tried first; otherwise the /24 is swept once.
#
#   dsx-stock-dpu-bmc-address.sh <unit>-dpu-bmc
set -euo pipefail

fail() { echo "dsx-stock-dpu-bmc-address: $*" >&2; exit 1; }

(($# == 1)) || fail "usage: dsx-stock-dpu-bmc-address.sh <unit>-dpu-bmc"
case $1 in
  dhs-dpu-bmc) mac=02:00:00:02:00:01 bootstrap=10.44.1.21 ;;
  dh-dpu-bmc) mac=02:00:00:03:00:01 bootstrap=10.45.1.31 ;;
  dh2-dpu-bmc) mac=02:00:00:04:00:01 bootstrap=10.45.1.41 ;;
  dh3-dpu-bmc) mac=02:00:00:05:00:01 bootstrap=10.45.1.51 ;;
  *) fail "$1 is not the DPU BMC of a DPF unit (dhs, dh, dh2, dh3)" ;;
esac
readonly mac bootstrap
readonly prefix=${bootstrap%.*}

# The address this host's neighbour table holds for the MAC, if that machine still answers there.
answering() {
  local address
  while read -r address; do
    [[ $address == "$prefix".* ]] || continue
    ping -c 1 -W 1 -n "$address" >/dev/null 2>&1 || continue
    ip -4 neigh show "$address" | grep -qi "lladdr $mac" || continue
    echo "$address"
    return 0
  done < <(ip -4 neigh show | awk -v mac="$mac" 'tolower($0) ~ "lladdr " tolower(mac) { print $1 }')
  return 1
}

ping -c 1 -W 1 -n "$bootstrap" >/dev/null 2>&1 || true
if answering; then exit 0; fi
# Not at its bootstrap address and not yet a neighbour: ask every address of the OOB network once.
for host in {2..254}; do
  ping -c 1 -W 1 -n "$prefix.$host" >/dev/null 2>&1 &
done
wait
answering || fail "no machine with MAC $mac answers on $prefix.0/24"
