#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# WORKAROUND for the VM daemon; remove this script, replay-dsx-pending-boot.py and the one call in dsx-site.sh when
# the site's vmctl carries out an accepted BMC power-on by itself.
#
# Installs a timer that runs replay-dsx-pending-boot.py for the site's hosts and DPUs as the operator: a machine that
# stays stopped with an accepted boot intent gets one `vm start`, which replays that boot. Only a vmctl with
# request-scoped recovery needs it (there a BMC guest's power-state reads keep cancelling the daemon's background
# launch); with any other vmctl, and with `remove`, the timer is removed and nothing else changes. Rerunning is safe.
#
#   configure-dsx-pending-boot-replay.sh install|remove
set -Eeuo pipefail

readonly action=${1:?usage: configure-dsx-pending-boot-replay.sh install|remove}
readonly root=${DSX_SITE_ROOT:?DSX_SITE_ROOT is required}
assets=$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)
readonly assets
readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
readonly source=${DSX_SITE_VM_SOURCE:-$root/source/dante-vm}
readonly units=${DSX_SITE_PENDING_BOOT_UNIT_DIR:-/etc/systemd/system}
readonly service=dsx-site-pending-boot-replay.service timer=dsx-site-pending-boot-replay.timer
# One inspect per pass. The pass is a foreground request too, so it must stay rarer than the launch it rescues is
# long; a boot is replayed between one and two periods after the BMC asked for it, well inside the BMC's five minutes.
readonly period=20s

fail() { echo "configure-dsx-pending-boot-replay: $*" >&2; exit 1; }

remove() {
  if [[ -e $units/$timer || -e $units/$service ]]; then
    sudo -n systemctl disable --quiet --now "$timer" 2>/dev/null || true
    sudo -n rm -f -- "$units/$timer" "$units/$service"
    sudo -n systemctl daemon-reload
  fi
}

case $action in
  remove) remove; echo 'PASS no pending boot replay'; exit 0 ;;
  install) ;;
  *) fail "unknown action: $action (install or remove)" ;;
esac

if [[ ! -f $source/internal/app/request_reconciliation.go ]]; then
  remove
  echo 'PASS this vmctl replays an accepted boot itself: no pending boot replay'
  exit 0
fi
[[ -x $vm ]] || fail "no vm binary at $vm"
# The site's hosts and DPUs, as the VM daemon knows them. BMCs, the router and the rack are never powered by a BMC.
mapfile -t machines < <("$vm" ps --all --format json | python3 -c '
import json, re, sys
for machine in json.load(sys.stdin).get("machines", []):
    if re.fullmatch(r"(csc|dhs|dh|dh[0-9]+)-(host|dpu)", machine.get("name", "")):
        print(machine["name"])' | sort)
((${#machines[@]} > 0)) || fail "the VM daemon lists no site host or DPU"

sudo -n tee "$units/$service" >/dev/null <<UNIT
[Unit]
Description=Carry out BMC power-ons that the DSX site's VM daemon accepted but has not executed (workaround)

[Service]
Type=oneshot
User=$(id -un)
Environment=XDG_RUNTIME_DIR=/run/user/$(id -u)
ExecStart=/usr/bin/env python3 -B $assets/replay-dsx-pending-boot.py --vm $vm --state /run/user/$(id -u)/dsx-site-pending-boot.json ${machines[*]}
UNIT
sudo -n tee "$units/$timer" >/dev/null <<UNIT
[Unit]
Description=Carry out BMC power-ons that the DSX site's VM daemon accepted but has not executed (workaround)

[Timer]
OnActiveSec=$period
OnUnitInactiveSec=$period
AccuracySec=1s

[Install]
WantedBy=timers.target
UNIT
sudo -n systemctl daemon-reload
sudo -n systemctl enable --quiet --now "$timer"
echo "PASS pending boot replay every $period for: ${machines[*]}"
