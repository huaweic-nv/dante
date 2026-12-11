#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Hand DHCP on one area's simulated networks to NICo, as a site's switches do with a
# DHCP relay, or give it back to the simulator's bootstrap dnsmasq.
# DSX_DHCP_AREA selects the area: site (CSC and DHS networks, the default) or dh
# (data hall networks); each area is switched without touching the other.
# In relay mode the area's gateways also answer DNS, standing in for the site resolver
# (unbound has no arm64 image): NAME=IP records are answered locally, ZONE/IP
# zones are forwarded to that server, everything else goes to the host's upstream.
# The data hall's records are also answered to tenant VPCs (dsx-site-dh-tenant-dns.service).
# Relay also moves the area's DHS/DH BMCs to DHCP (NICo leases BMC addresses, as on a real site) and, for the
# site area, stops csc-host taking a second admin lease from NICo; local restores both.
# A stock DPU BMC (stock_dpu_bmc.units) is not touched: its firmware only ever uses DHCP, and its short bootstrap
# lease (configure-dsx-site-dhcp.sh) makes it ask NICo within minutes of a relay. After "local" it keeps its NICo
# address until that lease's renewal, when the bootstrap DHCP refuses it and leases the bootstrap address again.
# Usage: [DSX_DHCP_AREA=site|dh] handoff-dsx-dhcp.sh relay NICO_DHCP_IP [NAME=IP|ZONE/IP ...]
#        [DSX_DHCP_AREA=site|dh] handoff-dsx-dhcp.sh local
set -euo pipefail

readonly service=dsx-site-dante-dhcp.service
readonly area=${DSX_DHCP_AREA:-site}
readonly ipv4='[0-9]+(\.[0-9]+){3}'
readonly name='[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?'

readonly vm=${VM_BIN:-${DSX_SITE_OPERATOR_HOME:-$HOME}/vm}
# The setting, or what the deploy recorded when a hook calls this script by itself (stock-dpu-bmc-units.sh).
# shellcheck source=stock-dpu-bmc-units.sh
. "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/stock-dpu-bmc-units.sh"
readonly stock_units=" ${DSX_SITE_STOCK_DPU_BMC_UNITS:-} "
stock_bmc() { [[ $1 == *-dpu-bmc && $stock_units == *" ${1%-dpu-bmc} "* ]]; }
case $area in
  site) gateways=(10.44.0.1 10.44.1.1) dns_service=dsx-site-dns.service
    bmcs=(dhs-host-bmc:02:00:00:02:00:04:host dhs-dpu-bmc:02:00:00:02:00:01:dpu) ;;
  dh) gateways=(10.45.0.1 10.45.1.1) dns_service=dsx-site-dh-dns.service tenant_dns_service=dsx-site-dh-tenant-dns.service
    bmcs=(dh-host-bmc:02:00:00:03:00:04:host dh-dpu-bmc:02:00:00:03:00:01:dpu)
    bmcs+=(dh2-host-bmc:02:00:00:04:00:04:host dh2-dpu-bmc:02:00:00:04:00:01:dpu)
    bmcs+=(dh3-host-bmc:02:00:00:05:00:04:host dh3-dpu-bmc:02:00:00:05:00:01:dpu)
    ;;
  *) echo "invalid DSX_DHCP_AREA (want site or dh): $area" >&2; exit 2 ;;
esac
readonly fragment=/etc/dsx-site-dhcp-$area.conf
readonly backup=$fragment.local
readonly dns_config=/etc/${dns_service%.service}.conf

dns=()
case ${1:-} in
  relay)
    server=${2:?usage: $0 relay NICO_DHCP_IP [NAME=IP|ZONE/IP ...]}
    [[ $server =~ ^$ipv4$ ]] || { echo "invalid NICo DHCP address: $server" >&2; exit 2; }
    for entry in "${@:3}"; do
      if [[ $entry =~ ^($name)=($ipv4)$ ]]; then
        dns+=("address=/${BASH_REMATCH[1]}/${BASH_REMATCH[3]}")
      elif [[ $entry =~ ^($name)/($ipv4)$ ]]; then
        dns+=("server=/${BASH_REMATCH[1]}/${BASH_REMATCH[3]}")
      else
        echo "invalid DNS entry (want NAME=IP or ZONE/IP): $entry" >&2
        exit 2
      fi
    done
    upstream_interface=$(ip route show default | awk 'NR == 1 { print $5 }')
    # The BareMetal container runs no systemd-resolved: its resolver is the Pod's, the cluster DNS.
    upstream=$(awk '$1 == "nameserver" { print $2; exit }' /etc/resolv.conf)
    [[ $upstream =~ ^$ipv4$ ]] || { echo "no upstream DNS server on $upstream_interface" >&2; exit 1; }
    [[ -f $backup ]] || sudo -n cp -p "$fragment" "$backup"
    # Keep the area's interface bindings; relay every request instead of serving leases or PXE.
    temporary=$(mktemp)
    trap 'rm -f "$temporary"' EXIT
    {
      grep -E '^interface=' "$backup"
      for gateway in "${gateways[@]}"; do echo "dhcp-relay=$gateway,$server"; done
    } >"$temporary"
    sudo -n install -m 0644 "$temporary" "$fragment"
    if ((${#dns[@]})); then
      {
        grep -E '^interface=' "$backup"
        echo "except-interface=lo"
        echo "bind-dynamic"
        echo "no-resolv"
        echo "server=$upstream"
        printf '%s\n' "${dns[@]}"
      } >"$temporary"
      sudo -n install -m 0644 "$temporary" "$dns_config"
      if [[ -n ${tenant_dns_service:-} ]]; then
        {
          echo "listen-address=${gateways[0]}"
          echo "port=5353"
          echo "bind-interfaces"
          echo "no-resolv"
          echo "server=$upstream"
          printf '%s\n' "${dns[@]}"
        } >"$temporary"
        sudo -n install -m 0644 "$temporary" "/etc/${tenant_dns_service%.service}.conf"
      fi
    fi
    ;;
  local)
    [[ -f $backup ]] || { echo "no saved local configuration at $backup" >&2; exit 1; }
    sudo -n install -m 0644 "$backup" "$fragment"
    ;;
  *)
    echo "usage: [DSX_DHCP_AREA=site|dh] $0 relay NICO_DHCP_IP [NAME=IP|ZONE/IP ...] | $0 local" >&2
    exit 2
    ;;
esac
sudo -n systemctl restart "$service"
sudo -n systemctl is-active --quiet "$service"
for unit in "$dns_service" ${tenant_dns_service:-}; do
  if ((${#dns[@]})); then
    sudo -n systemctl enable --quiet "$unit"
    sudo -n systemctl restart "$unit"
    sudo -n systemctl is-active --quiet "$unit"
  else
    sudo -n systemctl disable --quiet --now "$unit"
  fi
done

# BMC NICs: DHCP while relayed (a DPU BMC sends NVIDIA's vendor class), the bootstrap static file otherwise.
for entry in "${bmcs[@]}"; do
  bmc=${entry%%:*} rest=${entry#*:} kind=${entry##*:}
  mac=${rest%:*}
  if stock_bmc "$bmc"; then
    echo "$bmc: stock firmware leases its own address; nothing to switch for $1"
    continue
  fi
  if ! printf '%s %s %s\n' "$1" "$mac" "$kind" | "$vm" shell "$bmc" -- sudo sh -c '
    set -eu
    read -r mode mac kind
    file=$(grep -l "MACAddress=$mac" /etc/systemd/network/05-dsx-*.network | head -1)
    [ -n "$file" ]
    saved=/root/dsx-dhcp-backup/$(basename "$file")
    if [ "$mode" = relay ]; then
      grep -q "^DHCP=ipv4" "$file" && exit 0
      mkdir -p /root/dsx-dhcp-backup
      [ -f "$saved" ] || cp -a "$file" "$saved"
      { printf "[Match]\nMACAddress=%s\n\n[Network]\nDHCP=ipv4\nLinkLocalAddressing=ipv6\nIPv6AcceptRA=no\n" "$mac"
        [ "$kind" = dpu ] && printf "\n[DHCPv4]\nVendorClassIdentifier=NVIDIA/BF/BMC\n"; true; } >"$file"
    else
      [ -f "$saved" ] || exit 0
      cp -a "$saved" "$file"
    fi
    iface=$(ip -o link | awk -v m="$mac" "\$0 ~ m {sub(\":\", \"\", \$2); print \$2; exit}")
    networkctl reload
    ip address flush dev "$iface" scope global
    networkctl reconfigure "$iface"' 2>&1 | LC_ALL=C tr -cd '\11\12\40-\176'; then
    echo "could not switch $bmc to $1 addressing" >&2
    exit 1
  fi
done
# csc-host is not ingested: once relayed, its admin0 must not take a NICo lease next to its static address.
if [[ $area == site ]]; then
  if ! echo "$1" | "$vm" shell csc-host -- sudo sh -c '
    set -eu
    read -r mode
    # A csc-host reimaged with the CSC OS (reimage-dsx-csc-host.sh) has only its static address and no vmctl DHCP.
    [ -f /etc/vm/environment ] || exit 0
    saved=/root/vm-environment.before-relay
    if [ "$mode" = relay ]; then
      [ -f "$saved" ] || cp -p /etc/vm/environment "$saved"
      sed -i -e "/^ENDPOINT_MANAGEMENT_MAC=/d" -e "/^ENDPOINT_MANAGEMENT_DHCP=/d" /etc/vm/environment
      pkill -f "[d]hclient -4 -nw admin0" || true
    elif [ -f "$saved" ]; then
      cp -p "$saved" /etc/vm/environment
    fi' 2>&1 | LC_ALL=C tr -cd '\11\12\40-\176'; then
    echo "could not update csc-host for $1" >&2
    exit 1
  fi
fi
echo "DHCP on the simulated $area networks: $1${2:+ -> $2}"
