#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Keep vm's managed known_hosts in step with the DPUs whose BMC runs stock BlueField-3 BMC firmware
# (stock_dpu_bmc.units). The firmware installs the stock BFB itself, so nothing on this host sees the install end:
# a timer runs capture-dsx-dpu-host-key.sh for those DPUs. With no stock unit the timer is removed and nothing else
# changes. Rerunning is safe.
set -Eeuo pipefail

readonly root=${DSX_SITE_ROOT:?DSX_SITE_ROOT is required}
readonly assets=$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)
readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
readonly known_hosts="$root/state/ssh/identity.known_hosts"
readonly service=dsx-site-dpu-host-key.service timer=dsx-site-dpu-host-key.timer

dpus=()
for unit in ${DSX_SITE_STOCK_DPU_BMC_UNITS:-}; do
  case $unit in
    dhs|dh|dh2|dh3) dpus+=("$unit-dpu") ;;
    *) echo "configure-dsx-dpu-host-key-follow: $unit is not a DPF unit (dhs, dh, dh2, dh3)" >&2; exit 2 ;;
  esac
done

if ((${#dpus[@]} == 0)); then
  if [[ -e /etc/systemd/system/$timer || -e /etc/systemd/system/$service ]]; then
    sudo -n systemctl disable --quiet --now "$timer" 2>/dev/null || true
    sudo -n rm -f -- "/etc/systemd/system/$timer" "/etc/systemd/system/$service"
    sudo -n systemctl daemon-reload
  fi
  echo 'PASS no stock DPU BMC: no DPU host key follower'
  exit 0
fi

sudo -n tee "/etc/systemd/system/$service" >/dev/null <<UNIT
[Unit]
Description=Trust the installed SSH host keys of the DSX site DPUs behind stock DPU BMC firmware

[Service]
Type=oneshot
User=$(id -un)
Environment=XDG_RUNTIME_DIR=/run/user/$(id -u)
ExecStart=/usr/bin/env bash $assets/capture-dsx-dpu-host-key.sh $vm $known_hosts ${dpus[*]}
UNIT
sudo -n tee "/etc/systemd/system/$timer" >/dev/null <<'UNIT'
[Unit]
Description=Trust the installed SSH host keys of the DSX site DPUs behind stock DPU BMC firmware

[Timer]
OnActiveSec=2min
OnUnitInactiveSec=2min

[Install]
WantedBy=timers.target
UNIT
sudo -n systemctl daemon-reload
sudo -n systemctl enable --quiet --now "$timer"
echo "PASS DPU host key follower for: ${dpus[*]}"
