#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
# Start the NICo BMC service on every BMC guest, then wait for its self-signed certificate.
#
# DANTE's BMC first boot enables vm-nico-bmc.service only after it finds exactly one egress interface beside the BMC
# NIC, which DANTE's lab BMCs have. dsx-site's BMCs have only their OOB NIC (configure-dsx-site-network.sh addresses
# it), so first boot stops before enabling the service. Enable and start it here, so it also starts after a BMC
# reboot. run-bmc.sh writes the BMC's certificate (BMC_TLS_CERTIFICATE=self-signed) before it starts bmc-mock, and
# capture-dsx-bmc-certificates.sh reads it next. Rerunning is safe.
#
# A stock DPU BMC (stock_dpu_bmc.units) starts its own Redfish service and takes its bootstrap address from the
# site's DHCP (configure-dsx-site-dhcp.sh), so this only waits for its TLS endpoint. The firmware is 32-bit ARM under
# emulation and boots slowly: DSX_SITE_STOCK_DPU_BMC_BOOT_SECONDS (default 1200) bounds the wait.
set -euo pipefail

readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
readonly bmcs=(
  csc-host-bmc csc-dpu-bmc
  dhs-host-bmc dhs-dpu-bmc
  dh-host-bmc dh-dpu-bmc
  dh2-host-bmc dh2-dpu-bmc
  dh3-host-bmc dh3-dpu-bmc
)
# DSX_SITE_ROLES limits a rerun to some units (e.g. "dhs" after recreating it).
readonly roles=" ${DSX_SITE_ROLES:-csc dhs dh dh2 dh3} "
selected() { [[ $roles == *" ${1%%-*} "* ]]; }
# stock_dpu_bmc.units: these units' DPU BMCs run stock BlueField-3 BMC firmware, which no vm shell reaches.
readonly stock_units=" ${DSX_SITE_STOCK_DPU_BMC_UNITS:-} "
stock_bmc() { [[ $1 == *-dpu-bmc && $stock_units == *" ${1%-dpu-bmc} "* ]]; }
readonly stock_address="$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/dsx-stock-dpu-bmc-address.sh"
readonly stock_boot_seconds=${DSX_SITE_STOCK_DPU_BMC_BOOT_SECONDS:-1200}
[[ $stock_boot_seconds =~ ^[1-9][0-9]*$ ]] || { echo "invalid DSX_SITE_STOCK_DPU_BMC_BOOT_SECONDS" >&2; exit 2; }

for bmc in "${bmcs[@]}"; do
  selected "$bmc" || continue
  stock_bmc "$bmc" && continue
  "$vm" shell "$bmc" -- sudo systemctl enable --now --quiet vm-nico-bmc.service
done
for bmc in "${bmcs[@]}"; do
  selected "$bmc" || continue
  if stock_bmc "$bmc"; then
    deadline=$((SECONDS + stock_boot_seconds))
    until address=$("$stock_address" "$bmc" 2>/dev/null) &&
        timeout 5s openssl s_client -connect "$address:443" </dev/null >/dev/null 2>&1; do
      ((SECONDS < deadline)) || {
        echo "stock DPU BMC did not answer TLS within ${stock_boot_seconds}s: $bmc" >&2
        exit 1
      }
      sleep 5
    done
    printf 'PASS %s stock firmware answers TLS at %s\n' "$bmc" "$address"
    continue
  fi
  ready=0
  for attempt in {1..60}; do
    if "$vm" shell "$bmc" -- sudo test -s /var/lib/nico-bmc/tls/tls.crt; then
      ready=1
      break
    fi
    sleep 2
  done
  [[ $ready == 1 ]] || {
    echo "BMC certificate was not written: $bmc" >&2
    "$vm" shell "$bmc" -- sudo journalctl -u vm-nico-bmc.service --no-pager -n 40 >&2 || true
    exit 1
  }
  printf 'PASS %s vm-nico-bmc started\n' "$bmc"
done
