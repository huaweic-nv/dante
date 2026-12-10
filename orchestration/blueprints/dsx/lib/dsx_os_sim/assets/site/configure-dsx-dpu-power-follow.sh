#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
# Slot power for the DPF units whose DPU BMC runs stock BlueField-3 BMC firmware (dpu-power-follow.py, run as the
# operator's system service). Those BMCs are not behind the DPU BMC proxy, whose power follower couples a simulated
# BMC's DPU to its host, and the stock firmware cannot power the DPU itself. Usage:
#   configure-dsx-dpu-power-follow.sh MODE UNIT...
# MODE is enforce (stop a unit's DPU when its host is powered off, start it again with the host), observe (log what
# enforce would do and change nothing) or off (remove the service). UNIT is a DPF unit name such as dh3: its machines
# are UNIT-host and UNIT-dpu. With no unit the service is removed.
set -Eeuo pipefail

readonly root=${DSX_SITE_ROOT:?DSX_SITE_ROOT is required}
readonly assets=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
readonly service=dsx-dpu-power-follow.service
readonly unit_file=${DSX_SITE_SYSTEMD_DIR:-/etc/systemd/system}/$service

fail() { echo "configure-dsx-dpu-power-follow: $*" >&2; exit 1; }

(($# >= 1)) || fail "usage: configure-dsx-dpu-power-follow.sh enforce|observe|off UNIT..."
readonly mode=$1
shift
[[ $mode == enforce || $mode == observe || $mode == off ]] || fail "mode must be enforce, observe or off, not '$mode'"

if [[ $mode == off || $# -eq 0 ]]; then
  if [[ -e $unit_file ]]; then
    sudo systemctl disable --now "$service" >/dev/null 2>&1 || true
    sudo rm -f -- "$unit_file"
    sudo systemctl daemon-reload
  fi
  exit 0
fi

units=() machines=()
for unit in "$@"; do
  [[ $unit =~ ^[a-z][a-z0-9]*$ ]] || fail "'$unit' is not a DPF unit name"
  [[ " ${machines[*]} " != *" $unit-host "* ]] || fail "unit $unit is named twice"
  units+=(--unit "$unit-host:$unit-dpu")
  machines+=("$unit-host" "$unit-dpu")
done
[[ -x $vm ]] || fail "no vm binary at $vm"
# The machines must exist: a misspelled unit would otherwise follow nothing, silently.
"$vm" inspect "${machines[@]}" --format json >/dev/null || fail "vm does not know the machines of: $*"
python3 -B "$assets/dpu-power-follow.py" --vm "$vm" --mode "$mode" "${units[@]}" --once >/dev/null ||
  fail "a first pass of the follower failed"

sudo tee "$unit_file" >/dev/null <<EOF
[Unit]
Description=DSX site slot power for DPUs whose BMC runs stock firmware ($mode)
After=network-online.target

[Service]
User=$(id -un)
Environment=XDG_RUNTIME_DIR=/run/user/$(id -u)
Environment=PYTHONDONTWRITEBYTECODE=1
ExecStart=/usr/bin/env python3 -B $assets/dpu-power-follow.py --vm $vm --mode $mode ${units[*]}
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
sudo systemctl daemon-reload
sudo systemctl enable "$service" >/dev/null
sudo systemctl restart "$service"
echo "configure-dsx-dpu-power-follow: $mode for $* (journalctl -u $service)"
