#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# One DNS-less dnsmasq serves DHCP/TFTP on every site gateway from per-area fragments
# that handoff-dsx-dhcp.sh switches independently; relay DNS runs in per-area units.
# Rerunning this resets both areas to local serving.
set -Eeuo pipefail

readonly vm=${VM_BIN:?VM_BIN is required}
readonly state_dir=${VM_STATE_DIR:?VM_STATE_DIR is required}
readonly config=/etc/dsx-site-dante-dhcp.conf
readonly site_fragment=/etc/dsx-site-dhcp-site.conf
readonly dh_fragment=/etc/dsx-site-dhcp-dh.conf
readonly leases=/var/lib/dsx-site-dante/dnsmasq.leases
readonly pxe_root=/var/lib/dsx-pxe

host_interface() {
  "$vm" --state-dir "$state_dir" network inspect --format json "$1" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["host_interface"])'
}

# A stock DPU BMC (stock_dpu_bmc.units) has no bootstrap address file: this DHCP gives its management MAC the unit's
# bootstrap address. Its lease is short, so that after handoff-dsx-dhcp.sh relays the network to NICo the firmware
# asks again within minutes and NICo's DHCP sees it, without anything reaching into the firmware.
readonly stock_units=" ${DSX_SITE_STOCK_DPU_BMC_UNITS:-} "
stock_lease() { [[ $stock_units != *" $1 "* ]] || printf ',5m'; }

temporary=$(mktemp)
trap 'rm -f -- "$temporary"' EXIT
install_config() {
  cat >"$temporary"
  sudo -n install -m 0644 "$temporary" "$1"
}

install_unit() {
  local name=$1 description=$2 conf=$3
  install_config "/etc/systemd/system/$name" <<EOF
[Unit]
Description=$description
After=network-online.target

[Service]
ExecStart=/usr/sbin/dnsmasq --keep-in-foreground --conf-file=$conf
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF
}

site_admin=$(host_interface site-admin)
site_oob=$(host_interface site-oob)
dh_admin=$(host_interface dh-admin)
dh_oob=$(host_interface dh-oob)
sudo -n install -d -m 0755 "$(dirname "$leases")"
install_config "$config" <<EOF
port=0
bind-dynamic
dhcp-authoritative
dhcp-leasefile=$leases
dhcp-userclass=set:ipxe,iPXE
dhcp-match=set:efi-arm64,option:client-arch,11
enable-tftp
tftp-root=$pxe_root
log-dhcp
log-facility=/var/log/dsx-pxe.log
conf-file=$site_fragment
conf-file=$dh_fragment
EOF

install_config "$site_fragment" <<EOF
interface=$site_admin
interface=$site_oob
dhcp-option=tag:admin,option:router,10.44.0.1
dhcp-option=tag:admin,option:dns-server,10.44.0.1
dhcp-range=set:admin,10.44.0.100,10.44.0.199,255.255.255.0,12h
dhcp-range=set:oob,10.44.1.100,10.44.1.199,255.255.255.0,12h
dhcp-boot=tag:!dh,tag:ipxe,tag:efi-arm64,boot-arm64.ipxe,dsx-pxe,10.44.0.1
dhcp-boot=tag:!dh,tag:ipxe,tag:!efi-arm64,boot.ipxe,dsx-pxe,10.44.0.1
dhcp-boot=tag:!dh,tag:!ipxe,tag:efi-arm64,ipxe-arm64.efi,dsx-pxe,10.44.0.1
dhcp-boot=tag:!dh,tag:!ipxe,tag:!efi-arm64,undionly.kpxe,dsx-pxe,10.44.0.1
dhcp-host=02:00:00:01:00:02,10.44.0.13
dhcp-host=02:00:00:02:00:02,10.44.0.23
dhcp-host=02:00:00:01:00:01,10.44.1.11
dhcp-host=02:00:00:01:00:03,10.44.1.12
dhcp-host=02:00:00:01:00:04,10.44.1.14
dhcp-host=02:00:00:02:00:01,10.44.1.21$(stock_lease dhs)
dhcp-host=02:00:00:02:00:03,10.44.1.22
dhcp-host=02:00:00:02:00:04,10.44.1.24
EOF

install_config "$dh_fragment" <<EOF
interface=$dh_admin
interface=$dh_oob
dhcp-option=tag:dhadmin,option:router,10.45.0.1
dhcp-option=tag:dhadmin,option:dns-server,10.45.0.1
dhcp-range=set:dhadmin,10.45.0.100,10.45.0.199,255.255.255.0,12h
dhcp-range=set:dhoob,10.45.1.100,10.45.1.199,255.255.255.0,12h
tag-if=set:dh,tag:dhadmin
tag-if=set:dh,tag:dhoob
dhcp-boot=tag:dh,tag:ipxe,tag:efi-arm64,boot-arm64.ipxe,dsx-pxe,10.45.0.1
dhcp-boot=tag:dh,tag:ipxe,tag:!efi-arm64,boot.ipxe,dsx-pxe,10.45.0.1
dhcp-boot=tag:dh,tag:!ipxe,tag:efi-arm64,ipxe-arm64.efi,dsx-pxe,10.45.0.1
dhcp-boot=tag:dh,tag:!ipxe,tag:!efi-arm64,undionly.kpxe,dsx-pxe,10.45.0.1
dhcp-host=02:00:00:03:00:02,10.45.0.33
dhcp-host=02:00:00:03:00:01,10.45.1.31$(stock_lease dh)
dhcp-host=02:00:00:03:00:03,10.45.1.32
dhcp-host=02:00:00:03:00:04,10.45.1.34
dhcp-host=02:00:00:04:00:02,10.45.0.43
dhcp-host=02:00:00:04:00:01,10.45.1.41$(stock_lease dh2)
dhcp-host=02:00:00:04:00:03,10.45.1.42
dhcp-host=02:00:00:04:00:04,10.45.1.44
dhcp-host=02:00:00:05:00:02,10.45.0.53
dhcp-host=02:00:00:05:00:01,10.45.1.51$(stock_lease dh3)
dhcp-host=02:00:00:05:00:03,10.45.1.52
dhcp-host=02:00:00:05:00:04,10.45.1.54
EOF
# Saved local fragments from an earlier handoff may name stale interfaces.
sudo -n rm -f -- "$site_fragment.local" "$dh_fragment.local"

install_unit dsx-site-dante-dhcp.service 'DSX site DANTE bootstrap DHCP' "$config"
install_unit dsx-site-dns.service 'DSX site relay DNS' /etc/dsx-site-dns.conf
install_unit dsx-site-dh-dns.service 'DSX data hall relay DNS' /etc/dsx-site-dh-dns.conf
# Hosts on tenant VPCs get the data hall gateway (10.45.0.1) as resolver but reach it through the fabric router's
# services VRF, so their queries arrive on site-admin, where the area unit does not listen: answer them on a port
# of their own, with the same records.
# The DPF data hall's resolver is 10.45.2.1 (outside NICo's admin and OOB networks), answered for every source.
install_config /etc/systemd/system/dsx-site-dh-tenant-dns.service <<'EOF'
[Unit]
Description=DSX data hall relay DNS for tenant VPCs
After=network-online.target

[Service]
ExecStartPre=/bin/sh -c 'for prefix in 10.46.0.0/16 10.200.0.0/15; do for proto in udp tcp; do iptables -t nat -C PREROUTING -s $$prefix -d 10.45.0.1 -p $$proto --dport 53 -j DNAT --to-destination 10.45.0.1:5353 2>/dev/null || iptables -t nat -A PREROUTING -s $$prefix -d 10.45.0.1 -p $$proto --dport 53 -j DNAT --to-destination 10.45.0.1:5353; done; done'
ExecStartPre=/bin/sh -c 'for proto in udp tcp; do iptables -t nat -C PREROUTING -d 10.45.2.1 -p $$proto --dport 53 -j DNAT --to-destination 10.45.0.1:5353 2>/dev/null || iptables -t nat -A PREROUTING -d 10.45.2.1 -p $$proto --dport 53 -j DNAT --to-destination 10.45.0.1:5353; done'
ExecStart=/usr/sbin/dnsmasq --keep-in-foreground --conf-file=/etc/dsx-site-dh-tenant-dns.conf
ExecStopPost=/bin/sh -c 'for prefix in 10.46.0.0/16 10.200.0.0/15; do for proto in udp tcp; do iptables -t nat -D PREROUTING -s $$prefix -d 10.45.0.1 -p $$proto --dport 53 -j DNAT --to-destination 10.45.0.1:5353 2>/dev/null || true; done; done'
ExecStopPost=/bin/sh -c 'for proto in udp tcp; do iptables -t nat -D PREROUTING -d 10.45.2.1 -p $$proto --dport 53 -j DNAT --to-destination 10.45.0.1:5353 2>/dev/null || true; done'
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF
# The DHS host's resolver is 10.44.2.1 (outside the CSC NICo's admin and OOB networks). Its queries arrive routed on
# site-admin, where the site area unit listens.
sudo -n install -d -m 0755 /etc/systemd/system/dsx-site-dns.service.d
install_config /etc/systemd/system/dsx-site-dns.service.d/10-dpf-resolver.conf <<'EOF'
[Service]
ExecStartPre=/bin/sh -c 'for proto in udp tcp; do iptables -t nat -C PREROUTING -d 10.44.2.1 -p $$proto --dport 53 -j DNAT --to-destination 10.44.0.1:53 2>/dev/null || iptables -t nat -A PREROUTING -d 10.44.2.1 -p $$proto --dport 53 -j DNAT --to-destination 10.44.0.1:53; done'
ExecStopPost=/bin/sh -c 'for proto in udp tcp; do iptables -t nat -D PREROUTING -d 10.44.2.1 -p $$proto --dport 53 -j DNAT --to-destination 10.44.0.1:53 2>/dev/null || true; done'
EOF
sudo -n systemctl daemon-reload
sudo -n systemctl disable --quiet --now dsx-site-dns.service dsx-site-dh-dns.service dsx-site-dh-tenant-dns.service
sudo -n systemctl enable --quiet dsx-site-dante-dhcp.service
sudo -n systemctl restart dsx-site-dante-dhcp.service
sudo -n systemctl is-active --quiet dsx-site-dante-dhcp.service
