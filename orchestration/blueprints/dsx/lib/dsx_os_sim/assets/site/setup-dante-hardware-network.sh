#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

readonly vm=${VM_BIN:?VM_BIN is required}
readonly state_dir=${VM_STATE_DIR:?VM_STATE_DIR is required}
readonly hardware_dir=${DSX_DANTE_HARDWARE_DIR:?DSX_DANTE_HARDWARE_DIR is required}
readonly network_manifest=${DSX_SITE_NETWORK_MANIFEST:?DSX_SITE_NETWORK_MANIFEST is required}
readonly pxe_root=/var/lib/dsx-pxe

# Create the site networks under the final stack's ownership before DHCP is
# attached. The full stack can then reuse them without adopting unmanaged
# resources, and its guests have DHCP available during readiness checks.
"$vm" --state-dir "$state_dir" stack up --force -f "$network_manifest" >/dev/null

seed_ssh_host_keys() {
  local host_arch=${DSX_SITE_HOST_ARCH:?DSX_SITE_HOST_ARCH is required}
  local node_dir=node-arm64
  [[ $host_arch == arm64 ]] || node_dir=node
  local node_key_file="$hardware_dir/nico-local/$node_dir/${node_dir}-ssh_host_ed25519_key.pub"
  local bmc_key_file="$hardware_dir/nico-local/bmc/bmc-ssh_host_ed25519_key.pub"
  local known_hosts="$state_dir/ssh/identity.known_hosts"
  local pending node_key bmc_key
  [[ -f $node_key_file && ! -L $node_key_file ]] || {
    echo "missing authoritative host guest SSH host key: $node_key_file" >&2
    exit 1
  }
  [[ -f $bmc_key_file && ! -L $bmc_key_file ]] || {
    echo "missing authoritative BMC guest SSH host key: $bmc_key_file" >&2
    exit 1
  }
  node_key=$(<"$node_key_file")
  bmc_key=$(<"$bmc_key_file")
  [[ $node_key == ssh-ed25519\ * && $bmc_key == ssh-ed25519\ * ]]
  install -d -m 0700 "$(dirname "$known_hosts")"
  pending=$(mktemp "$state_dir/ssh/.known-hosts.XXXXXX")
  trap 'rm -f -- "$pending"' RETURN
  # vmctl addresses guests as vm-<machine UUID>. UUIDs are allocated only when
  # the full stack is resolved, after this pre-up hook. Trust only the baked
  # image keys during first boot; the post-up rotation replaces these wildcard
  # entries with one unique UUID-bound key per guest.
  # A resumed deployment already has UUID-bound keys from post-up rotation.
  # Exclude those guests from the bootstrap wildcard.
  local pattern='vm-*' alias rest
  if [[ -f $known_hosts ]]; then
    while read -r alias rest; do
      if [[ $alias =~ ^vm-[0-9a-f-]{36}$ ]]; then
        printf '%s %s\n' "$alias" "$rest" >>"$pending"
        pattern="!$alias,$pattern"
      fi
    done <"$known_hosts"
  fi
  printf '%s %s\n' "$pattern" "$node_key" >>"$pending"
  printf '%s %s\n' "$pattern" "$bmc_key" >>"$pending"
  # The DANTE-topology DPU image (the fabric router). The DPF DPUs start blank.
  if [[ $host_arch == arm64 ]]; then
    local key_file key
    key_file="$hardware_dir/nico-local/dpu-arm64/dpu-arm64-ssh_host_ed25519_key.pub"
    [[ -f $key_file && ! -L $key_file ]] || { echo "missing authoritative dpu-arm64 guest SSH host key: $key_file" >&2; exit 1; }
    key=$(<"$key_file")
    [[ $key == ssh-ed25519\ * ]]
    printf '%s %s\n' "$pattern" "$key" >>"$pending"
  fi
  # csc-host's NVKE node image (csc_host_os: nvke); import-vmctl-images.sh writes its key only for that site.
  local nvke_key_file="$hardware_dir/nico-local/nvke-node-arm64/nvke-node-arm64-ssh_host_ed25519_key.pub"
  if [[ -f $nvke_key_file && ! -L $nvke_key_file ]]; then
    local nvke_key
    nvke_key=$(<"$nvke_key_file")
    [[ $nvke_key == ssh-ed25519\ * ]] || { echo "invalid NVKE node image SSH host key: $nvke_key_file" >&2; exit 1; }
    printf '%s %s\n' "$pattern" "$nvke_key" >>"$pending"
  fi
  chmod 0600 "$pending"
  mv -f -- "$pending" "$known_hosts"
  trap - RETURN
}

ensure_network() {
  local name=$1 mtu=$2
  if ! "$vm" --state-dir "$state_dir" network inspect "$name" >/dev/null 2>&1; then
    "$vm" --state-dir "$state_dir" network create --mtu "$mtu" "$name" >/dev/null
  fi
}

export_network() {
  local name=$1 address=$2 result interface
  result=$(sudo -n "$vm" --state-dir "$state_dir" network export --format json "$name")
  interface=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["host_interface"])' <<<"$result")
  sudo -n ip address replace "$address" dev "$interface"
  sudo -n ip link set "$interface" up
}

ensure_network site-admin 1500
ensure_network site-oob 1500
ensure_network dh-admin 1500
ensure_network dh-oob 1500
ensure_network csc-host-link 9000
ensure_network dhs-host-link 9000
ensure_network dh-host-link 9000
ensure_network dh2-host-link 9000
ensure_network dh3-host-link 9000
ensure_network dh-fabric 9216
ensure_network site-fabric 9216

seed_ssh_host_keys

export_network site-admin 10.44.0.1/24
export_network site-oob 10.44.1.1/24
export_network dh-admin 10.45.0.1/24
export_network dh-oob 10.45.1.1/24
sudo -n install -d -m 0755 "$pxe_root"
sudo -n install -m 0644 /usr/lib/ipxe/undionly.kpxe "$pxe_root/undionly.kpxe"
printf '%s\n' '#!ipxe' 'echo DSX PXE fixture consumed' 'exit' | \
  sudo -n tee "$pxe_root/boot.ipxe" >/dev/null
# ARM UEFI firmware has no iPXE option ROM, so chainload an arm64 iPXE like DANTE's
# nico-local, and hand back with `exit 1` so the firmware falls through to the disk.
printf '%s\n' '#!ipxe' 'echo DSX PXE fixture consumed' 'exit 1' | \
  sudo -n tee "$pxe_root/boot-arm64.ipxe" >/dev/null
if [[ ${DSX_SITE_HOST_ARCH:?DSX_SITE_HOST_ARCH is required} == arm64 ]]; then
  # Debian's ipxe package (architecture all) carries the arm64 EFI build; Ubuntu 24.04's does not.
  ipxe_work=$(mktemp -d)
  curl --fail --silent --show-error --location --retry 3 --output "$ipxe_work/ipxe.deb" \
    "${DSX_SITE_DEBIAN_URL:-http://deb.debian.org/debian}/pool/main/i/ipxe/ipxe_1.21.1+git20250501.dad20602+dfsg-1_all.deb"
  printf '%s  %s\n' eeaca79dbde0fb86c102bf1d362c6f6a67ed0ddab38b3dd12e1b332339f5dd99 \
    "$ipxe_work/ipxe.deb" | sha256sum --check --status
  dpkg-deb --fsys-tarfile "$ipxe_work/ipxe.deb" |
    tar -xf - -C "$ipxe_work" ./usr/lib/ipxe/ipxe-arm64.efi
  printf '%s  %s\n' 5369815eee98bf98b28a18af9a57207f9096a3b4e542ed3df1eb3f5b28d3d9a9 \
    "$ipxe_work/usr/lib/ipxe/ipxe-arm64.efi" | sha256sum --check --status
  sudo -n install -m 0644 "$ipxe_work/usr/lib/ipxe/ipxe-arm64.efi" "$pxe_root/ipxe-arm64.efi"
  rm -rf -- "$ipxe_work"
fi

"$(dirname "${BASH_SOURCE[0]}")/configure-dsx-site-dhcp.sh"
