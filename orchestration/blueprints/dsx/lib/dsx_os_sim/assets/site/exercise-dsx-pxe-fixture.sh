#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

readonly vm=${VMCTL_BIN:-${DSX_SITE_OPERATOR_HOME:-$HOME}/vm}
# The DH DPU's OOB port: the DH host has no dh-admin NIC in the DANTE topology. A DPF DPU has no OS until DPF
# installs the stock BFB, so the DPF data hall uses its BMC's port on the same OOB network.
guest=dh-dpu parent_mac=02:00:00:03:00:03
if [[ $("$vm" inspect dh-dpu | python3 -c 'import json,sys; print(json.load(sys.stdin)["image"])') == nico-local/blank-dpu ]]; then
  guest=dh-dpu-bmc parent_mac=02:00:00:03:00:01
  # A stock DPU BMC (stock_dpu_bmc.units) takes no vm shell: use the host BMC's port on the same OOB network.
  if [[ " ${DSX_SITE_STOCK_DPU_BMC_UNITS:-} " == *" dh "* ]]; then
    guest=dh-host-bmc parent_mac=02:00:00:03:00:04
  fi
fi
readonly guest parent_mac
if ! "$vm" shell "$guest" -- sh -c 'command -v busybox' >/dev/null; then
  echo "SKIP DH DHCP/PXE/TFTP client exercise: $guest has no busybox"
  exit 0
fi
readonly test_interface=dsxpxe
readonly test_mac=02:00:00:03:fe:03
parent=$("$vm" shell "$guest" -- ip -o link show |
  awk -v mac="$parent_mac" 'tolower($0) ~ tolower(mac) {gsub(":", "", $2); print $2; exit}')
readonly parent
[[ -n $parent ]] || {
  echo "DH DPU interface with MAC $parent_mac was not found" >&2
  exit 1
}

cleanup() {
  "$vm" shell "$guest" -- sudo ip link del "$test_interface" >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup

"$vm" shell "$guest" -- sudo ip link add link "$parent" name "$test_interface" \
  address "$test_mac" type macvlan mode bridge
"$vm" shell "$guest" -- sudo ip link set "$test_interface" up
"$vm" shell "$guest" -- sudo busybox udhcpc -f -n -q -t 5 -T 2 \
  -i "$test_interface" -s /bin/true
"$vm" shell "$guest" -- sudo ip address add 10.45.1.253/24 dev "$test_interface"
"$vm" shell "$guest" -- sudo busybox tftp -g -r boot.ipxe \
  -l /tmp/dsx-pxe-test.out 10.45.1.1
"$vm" shell "$guest" -- grep -q 'DSX PXE fixture consumed' /tmp/dsx-pxe-test.out

echo 'PASS DH DHCP/PXE/TFTP client exercise'
