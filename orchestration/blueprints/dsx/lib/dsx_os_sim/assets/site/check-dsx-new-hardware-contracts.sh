#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

readonly vm=${DSX_SITE_OPERATOR_HOME:-$HOME}/vm
readonly redfish_curl=${DSX_SITE_OPERATOR_HOME:-$HOME}/dsx-redfish-curl.sh
readonly roles=(csc dhs dh dh2 dh3)
declare -A host_bmc_ip=([csc]=10.44.1.14 [dhs]=10.44.1.24 [dh]=10.45.1.34 [dh2]=10.45.1.44 [dh3]=10.45.1.54)
declare -A dpu_bmc_ip=([csc]=10.44.1.11 [dhs]=10.44.1.21 [dh]=10.45.1.31 [dh2]=10.45.1.41 [dh3]=10.45.1.51)
# The host system NIC's Redfish interface: bmc-mock's HPE profile (the DHS and data hall hosts) names it DA000000,
# its Supermicro profile (csc-host) 1.
declare -A host_system_nic_id=([csc]=1 [dhs]=DA000000 [dh]=DA000000 [dh2]=DA000000 [dh3]=DA000000)
declare -A host_system_nic_mac=([csc]=02:00:00:01:00:02 [dhs]=02:00:00:02:00:02 [dh]=02:00:00:03:00:02 [dh2]=02:00:00:04:00:02 [dh3]=02:00:00:05:00:02)
declare -A host_bmc_mac=([csc]=02:00:00:01:00:04 [dhs]=02:00:00:02:00:04 [dh]=02:00:00:03:00:04 [dh2]=02:00:00:04:00:04 [dh3]=02:00:00:05:00:04)
declare -A dpu_system_nic_mac=([csc]=02:00:00:01:00:03 [dhs]=02:00:00:02:00:03 [dh]=02:00:00:03:00:03 [dh2]=02:00:00:04:00:03 [dh3]=02:00:00:05:00:03)
declare -A dpu_bmc_mac=([csc]=02:00:00:01:00:01 [dhs]=02:00:00:02:00:01 [dh]=02:00:00:03:00:01 [dh2]=02:00:00:04:00:01 [dh3]=02:00:00:05:00:01)

# A DPF unit in stock_dpu_bmc.units has a real BMC (stock-dpu-bmc-units.sh): its checks need no credential.
# shellcheck source=stock-dpu-bmc-units.sh
. "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/stock-dpu-bmc-units.sh"

json_value() {
  python3 -c 'import json,sys; print(json.load(sys.stdin)[sys.argv[1]])' "$1"
}

redfish_value() {
  "$redfish_curl" "$1" "$2" "$3" --fail --silent --show-error | json_value "$4"
}

dpu_config=
trap 'rm -f -- "${dpu_config:-}"' EXIT
# The DPU BMC's credential for these checks. A DHS or DH DPU BMC still on its factory password (NICo has not ingested
# it) serves only AccountService, as BlueField does: give it a one-time password for these reads. The ResetToDefaults
# check below restores its factory account, so NICo's ingest still finds a factory BMC.
dpu_curl() {
  if [[ -n $dpu_config ]]; then
    DSX_REDFISH_CONFIG="$dpu_config" "$redfish_curl" "$@"
  else
    "$redfish_curl" "$@"
  fi
}
dpu_value() {
  dpu_curl "$1" "$2" "$3" --fail --silent --show-error | json_value "$4"
}
factory_state() {
  [[ $("$redfish_curl" "$1" "$2" /redfish/v1/Systems/Bluefield --silent --output /dev/null --write-out '%{http_code}') == 403 ]] &&
    [[ $("$redfish_curl" "$1" "$2" /redfish/v1/AccountService/Accounts --silent --output /dev/null \
      --write-out '%{http_code}') == 200 ]]
}

for role in "${roles[@]}"; do
  hip=${host_bmc_ip[$role]}
  dip=${dpu_bmc_ip[$role]}
  rm -f -- "${dpu_config:-}"
  dpu_config=
  if stock_dpu_bmc_unit "$role"; then
    # Stock firmware keeps its factory account until NICo's ingest: the site must not log in, set a password or reset
    # it (a factory reset restarts the BMC and wipes what the site wrote to its flash). The host BMC's contracts hold
    # as for any unit; for the DPU BMC the site checks that a Redfish service answers at the BMC's address and MAC.
    test "$(redfish_value "$role-host-bmc" "$hip" "/redfish/v1/Systems/1/EthernetInterfaces/${host_system_nic_id[$role]}" MACAddress)" = "${host_system_nic_mac[$role]}"
    test "$(redfish_value "$role-host-bmc" "$hip" /redfish/v1/Managers/1/EthernetInterfaces/1 MACAddress)" = "${host_bmc_mac[$role]}"
    stock_dpu_bmc_service_root "$role-dpu-bmc" "$dip" "${dpu_bmc_mac[$role]}"
    printf 'PASS %s NIC discovery (host BMC; the DPU BMC answers Redfish at its MAC on stock firmware)\n' "$role"
    printf 'SKIP %s BF3 identity/firmware/DpuMode/HostRshim and DPU-BMC ResetToDefaults: stock firmware, no site credential\n' "$role"
    continue
  fi
  if [[ $role != csc ]] && factory_state "$role-dpu-bmc" "$dip"; then
    dpu_config=$(mktemp)
    chmod 0600 "$dpu_config"
    one_time=$(openssl rand -hex 32)
    printf 'user = "root:%s"\n' "$one_time" >"$dpu_config"
    account=$("$redfish_curl" "$role-dpu-bmc" "$dip" /redfish/v1/AccountService/Accounts --fail --silent --show-error |
      python3 -c 'import json,sys; m=json.load(sys.stdin).get("Members", []); print(m[0]["@odata.id"] if len(m) == 1 else "")')
    [[ $account =~ ^/redfish/v1/AccountService/Accounts/[A-Za-z0-9._-]+$ ]]
    # The body goes in a file, not on stdin: on a factory BMC dsx-redfish-curl.sh feeds the factory credential to curl
    # on stdin (--config -), so a body read from stdin would be empty.
    password_body=$(mktemp)
    chmod 0600 "$password_body"
    printf '{"Password":"%s"}\n' "$one_time" >"$password_body"
    unset one_time
    code=$("$redfish_curl" "$role-dpu-bmc" "$dip" "$account" \
      --request PATCH --header 'Content-Type: application/json' --data-binary "@$password_body" \
      --silent --show-error --output /dev/null --write-out '%{http_code}')
    rm -f -- "$password_body"
    [[ $code == 200 || $code == 204 ]] || { echo "FAIL $role-dpu-bmc one-time password: HTTP $code" >&2; exit 1; }
  fi

  test "$(redfish_value "$role-host-bmc" "$hip" "/redfish/v1/Systems/1/EthernetInterfaces/${host_system_nic_id[$role]}" MACAddress)" = "${host_system_nic_mac[$role]}"
  test "$(redfish_value "$role-host-bmc" "$hip" /redfish/v1/Managers/1/EthernetInterfaces/1 MACAddress)" = "${host_bmc_mac[$role]}"
  test "$(dpu_value "$role-dpu-bmc" "$dip" /redfish/v1/Systems/Bluefield/EthernetInterfaces/oob_net0 MACAddress)" = "${dpu_system_nic_mac[$role]}"
  test "$(dpu_value "$role-dpu-bmc" "$dip" /redfish/v1/Managers/Bluefield_BMC/EthernetInterfaces/eth0 MACAddress)" = "${dpu_bmc_mac[$role]}"
  printf 'PASS %s NIC discovery\n' "$role"

  system=$(dpu_curl "$role-dpu-bmc" "$dip" /redfish/v1/Systems/Bluefield --fail --silent --show-error)
  oem=$(dpu_curl "$role-dpu-bmc" "$dip" /redfish/v1/Systems/Bluefield/Oem/Nvidia --fail --silent --show-error)
  firmware=$(dpu_curl "$role-dpu-bmc" "$dip" \
    /redfish/v1/UpdateService/FirmwareInventory/BMC_Firmware \
    --fail --silent --show-error)
  grep -q 'BlueField-3' <<<"$system"
  grep -q '"DpuMode"' <<<"$oem"
  grep -q 'BF-25.10-24' <<<"$firmware"
  code=$(dpu_curl "$role-dpu-bmc" "$dip" \
    /redfish/v1/Systems/Bluefield/Oem/Nvidia/Actions/HostRshim.Set \
    --silent --show-error --output /dev/null --write-out '%{http_code}' \
    --request POST --header 'Content-Type: application/json' --data '{}')
  test "$code" = 200
  dpu_curl "$role-dpu-bmc" "$dip" /redfish/v1/UpdateService/FirmwareInventory \
    --fail --silent --show-error >/dev/null
  printf 'PASS %s BF3 identity/firmware/DpuMode/HostRshim\n' "$role"

  code=$(dpu_curl "$role-dpu-bmc" "$dip" \
    /redfish/v1/Managers/Bluefield_BMC/Actions/Manager.ResetToDefaults \
    --silent --show-error \
    --output /dev/null --write-out '%{http_code}' --request POST \
    --header 'Content-Type: application/json' \
    --data '{"ResetToDefaultsType":"ResetAll"}')
  test "$code" = 200 || test "$code" = 204
  # A factory reset brings back the factory account (a DHS or DH DPU BMC is then as NICo's ingest expects it).
  if [[ $role != csc ]]; then
    restored=0
    for attempt in {1..60}; do
      if factory_state "$role-dpu-bmc" "$dip"; then
        restored=1
        break
      fi
      sleep 2
    done
    [[ $restored == 1 ]]
  fi
  printf 'PASS %s DPU-BMC ResetToDefaults\n' "$role"
done

sudo grep -q 'DHCPOFFER.*10\.45\.1\..*02:00:00:03:fe:03' /var/log/dsx-pxe.log
sudo grep -q 'DHCPACK.*10\.45\.1\..*02:00:00:03:fe:03' /var/log/dsx-pxe.log
sudo grep -q 'sent /var/lib/dsx-pxe/boot.ipxe' /var/log/dsx-pxe.log
printf 'PASS DH firmware DHCP/PXE/TFTP consumption\n'
