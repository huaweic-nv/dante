#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Build the vmctl images used by the DSX site topology without Packer: node, bmc and the fabric router's image (dpu),
# for dsx-site.sh's artifact catalog, or the blank disks (blank: the blank host and, on arm64, the DPF DPUs' blank
# target, which DPF installs the stock BFB onto over RShim).
# With a resolved image list (DSX_SITE_VMCTL_IMAGE_LOCK) and DSX_SITE_IMAGE_KIND=all, it imports the catalog's images
# instead (import-vmctl-images.sh).
set -Eeuo pipefail

# A catalog build sets DSX_SITE_IMAGE_EXPORT_DIR: the image archive and host key go there instead of into vmctl.
readonly export_dir=${DSX_SITE_IMAGE_EXPORT_DIR:-}
readonly vm=${VM_BIN:-}
readonly state_dir=${VM_STATE_DIR:?VM_STATE_DIR is required}
readonly hardware_dir=${DSX_DANTE_HARDWARE_DIR:?DSX_DANTE_HARDWARE_DIR is required}
readonly host_arch=${DSX_SITE_HOST_ARCH:?DSX_SITE_HOST_ARCH is required}
readonly image_kind=${DSX_SITE_IMAGE_KIND:-all}
readonly bmc_virsh=${NICO_BMC_VIRSH_BINARY:-}
readonly bmc_image_archive=${NICO_BMC_IMAGE_ARCHIVE:-}
# The BMC's RShim tools for the stock BFB path (DANTE's stock-rshim profile): the released DOCA 3.4.0 rshim package
# for Ubuntu 24.04 from NVIDIA's public DOCA repository, pinned by digest. The noble BMC runs it on its own libraries.
readonly rshim_deb_sha256=b796cf5ec6b665acfb957f83df5a6a6be5b505bf5c3e67aaa10fa913e8f31cbb
readonly rshim_deb_url=${DSX_SITE_RSHIM_DEB_URL:-https://linux.mellanox.com/public/repo/doca/3.4.0/ubuntu24.04/arm64-sbsa/pool/rshim_2.7.3-0.g17aaf11.2604086_arm64.deb}
# The BMC image upgrades to noble in place from this dated Ubuntu snapshot, like DANTE's BMC image (Ubuntu 24.04).
# ubuntu-bmc.packages pins that snapshot's versions; move both together.
readonly ubuntu_noble_snapshot=20261022T000000Z
readonly ubuntu_snapshot_url=${DSX_SITE_UBUNTU_SNAPSHOT_URL:-https://snapshot.ubuntu.com/ubuntu}
# The router image is Debian trixie from this dated Debian snapshot, not the live archive: a point release can no
# longer replace a version that debian-router.packages pins. Move both together.
readonly debian_trixie_snapshot=20261120T000000Z
readonly debian_snapshot_url=${DSX_SITE_DEBIAN_SNAPSHOT_URL:-https://snapshot.debian.org/archive/debian}
# Package mirrors for the guests: Ubuntu (amd64 guests) and Ubuntu ports (arm64 guests).
readonly ubuntu_archive_url=${DSX_SITE_UBUNTU_ARCHIVE_URL:-http://archive.ubuntu.com/ubuntu}
readonly ubuntu_ports_url=${DSX_SITE_UBUNTU_PORTS_URL:-http://ports.ubuntu.com/ubuntu-ports}
readonly script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly build_root="$state_dir/image-build"
readonly base_root="$state_dir/base-images"

log() { printf '[vmctl-image-builder] %s\n' "$*" >&2; }
fail() { log "ERROR: $*"; exit 1; }

active_qemu_pid=
cleanup_active_qemu() {
  if [[ -n $active_qemu_pid ]]; then
    kill -KILL -- "-$active_qemu_pid" 2>/dev/null || true
  fi
}
trap cleanup_active_qemu EXIT

qemu_has_exited() {
  local pid=$1 state

  ! kill -0 "$pid" 2>/dev/null && return 0
  [[ -r /proc/$pid/stat ]] || return 1
  read -r _ _ state _ <"/proc/$pid/stat"
  [[ $state == Z ]]
}

wait_for_qemu_exit() {
  local pid=$1 attempts=$2
  local _

  for _ in $(seq 1 "$attempts"); do
    qemu_has_exited "$pid" && return 0
    sleep 1
  done
  return 1
}

stop_builder_qemu() {
  local pid=$1 qmp_socket=$2 console=$3

  if wait_for_qemu_exit "$pid" 10; then
    return 0
  fi

  # QMP gives us a deterministic hypervisor shutdown path even when the guest
  # firmware does not complete an ACPI poweroff.
  log "guest poweroff did not stop QEMU; requesting QMP quit"
  printf '%s\n' '{"execute":"qmp_capabilities"}' '{"execute":"quit"}' |
    timeout 5s socat - "UNIX-CONNECT:$qmp_socket" >/dev/null 2>&1 || true
  if wait_for_qemu_exit "$pid" 10; then
    return 0
  fi

  log "QMP quit did not stop QEMU; terminating its process group"
  kill -TERM -- "-$pid" 2>/dev/null || true
  if wait_for_qemu_exit "$pid" 10; then
    return 0
  fi
  log "builder QEMU process group ignored SIGTERM; sending SIGKILL"
  kill -KILL -- "-$pid" 2>/dev/null || true
  wait_for_qemu_exit "$pid" 10 || fail "builder QEMU could not be stopped; see $console"
}

case "$host_arch" in
  arm64) readonly node_guest_arch=aarch64; readonly node_base_arch=arm64; readonly node_dir=node-arm64 ;;
  *) fail "unsupported host architecture: $host_arch" ;;
esac
[[ -n $vm || -n $export_dir ]] || fail "VM_BIN is required"
[[ -z $export_dir || ( -d $export_dir && ! -L $export_dir ) ]] || fail "export directory is missing: $export_dir"
case "$image_kind" in all|node|bmc|dpu|blank) ;; *) fail "DSX_SITE_IMAGE_KIND must be all, node, bmc, dpu or blank" ;; esac
builds() { [[ $image_kind == "$1" || ( $image_kind == all && ( $1 == node || $1 == bmc ) ) ]]; }

# The catalog provides the node, BMC and DPU images; blank-host images are always built here.
if [[ -n ${DSX_SITE_VMCTL_IMAGE_LOCK:-} && -z $export_dir ]] && { builds node || builds bmc; }; then
  exec env \
    VM_BIN="$vm" \
    VM_STATE_DIR="$state_dir" \
    DSX_SITE_HOST_ARCH="$host_arch" \
    DSX_SITE_VMCTL_IMAGE_LOCK="$DSX_SITE_VMCTL_IMAGE_LOCK" \
    bash "$script_dir/import-vmctl-images.sh"
fi
if builds bmc; then
  [[ -x $bmc_virsh && ! -L $bmc_virsh ]] || fail "vm-bmc-virsh is missing"
  [[ -f $bmc_image_archive && ! -L $bmc_image_archive ]] || fail "BMC OCI image archive is missing"
  sha256sum --check --status "$bmc_image_archive.sha256" || fail "BMC OCI image archive checksum mismatch"
fi
if builds dpu; then
  [[ $host_arch == arm64 ]] || fail "the DPU image is built for arm64 only"
fi
for mirror in "$ubuntu_archive_url" "$ubuntu_ports_url" "$debian_snapshot_url" "$ubuntu_snapshot_url" "$rshim_deb_url"; do
  [[ $mirror =~ ^https?://[A-Za-z0-9._:@%+~/-]+$ ]] || fail "invalid package mirror URL: $mirror"
done
mkdir -p "$build_root" "$base_root"
chmod 0700 "$build_root" "$base_root"

# The builder guests start from Ubuntu's jammy cloud image: a pinned release that cloud-images.ubuntu.com keeps
# (the daily serials it removes are not reproducible).
readonly cloud_image_url=${DSX_SITE_CLOUD_IMAGE_URL:-https://cloud-images.ubuntu.com/releases/jammy/release-20261020/ubuntu-22.04-server-cloudimg-arm64.img}
readonly cloud_image_sha256=${DSX_SITE_CLOUD_IMAGE_SHA256:-e720ae083f93baae47ac9b76a096243fe1027f60998cf1127a47a74c880f64ed}

download_base() {
  local arch=$1 image="$base_root/$1.qcow2" pending actual
  [[ $arch == arm64 ]] || fail "unsupported base-image architecture: $arch"
  [[ $cloud_image_sha256 =~ ^[0-9a-f]{64}$ ]] || fail "invalid base-image SHA-256: $cloud_image_sha256"
  if [[ -s $image ]] && [[ $(sha256sum "$image" | awk '{print $1}') == "$cloud_image_sha256" ]]; then
    printf '%s\n' "$image"
    return
  fi
  pending="$image.pending"
  rm -f -- "$pending"
  curl --fail --silent --show-error --location --retry 3 -o "$pending" "$cloud_image_url"
  actual=$(sha256sum "$pending" | awk '{print $1}')
  [[ $actual == "$cloud_image_sha256" ]] || fail "base-image checksum mismatch: $cloud_image_url is $actual, not $cloud_image_sha256"
  qemu-img info --output=json "$pending" | python3 -c 'import json,sys; sys.exit(json.load(sys.stdin)["format"] != "qcow2")' ||
    fail "the base image is not qcow2: $cloud_image_url"
  chmod 0600 "$pending"
  mv -f -- "$pending" "$image"
  printf '%s\n' "$image"
}

download_rshim_deb() {
  local deb="$base_root/rshim.deb" pending
  if [[ -s $deb ]] && [[ $(sha256sum "$deb" | awk '{print $1}') == "$rshim_deb_sha256" ]]; then
    printf '%s\n' "$deb"
    return
  fi
  pending="$deb.pending"
  rm -f -- "$pending"
  curl --fail --silent --show-error --location --retry 3 -o "$pending" "$rshim_deb_url"
  [[ $(sha256sum "$pending" | awk '{print $1}') == "$rshim_deb_sha256" ]] || fail "rshim package checksum mismatch: $rshim_deb_url"
  chmod 0600 "$pending"
  mv -f -- "$pending" "$deb"
  printf '%s\n' "$deb"
}

# The builder guest is ephemeral and reached only on 127.0.0.1 through QEMU's host forward. Its build can regenerate the
# guest's SSH host keys (the DPF DPU build does), so the builder does not pin them; the exported image gets its pinned
# host key during sanitizing.
ssh_guest() {
  local key=$1 port=$2 known_hosts=$3; shift 3
  timeout --kill-after=15s 15m ssh -i "$key" -p "$port" -o BatchMode=yes -o IdentitiesOnly=yes \
    -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=4 \
    -o HostKeyAlias=dsx-site-image-builder -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null -o GlobalKnownHostsFile=/dev/null \
    -o LogLevel=ERROR ubuntu@127.0.0.1 "$@"
}

copy_guest() {
  local key=$1 port=$2 known_hosts=$3 source=$4 destination=$5
  timeout --kill-after=15s 15m scp -q -i "$key" -P "$port" -o BatchMode=yes -o IdentitiesOnly=yes \
    -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=4 \
    -o HostKeyAlias=dsx-site-image-builder -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null \
    -o GlobalKnownHostsFile=/dev/null "$source" "ubuntu@127.0.0.1:$destination"
}

# Runs a guest build script as a unit that is polled, not waited on: the noble upgrade restarts sshd and D-Bus.
run_guest_build() {
  local key=$1 port=$2 known_hosts=$3 unit=$4 script=$5 minutes=$6 state=activating
  ssh_guest "$key" "$port" "$known_hosts" \
    "sudo systemd-run --no-block --quiet --unit=$unit --property=Type=oneshot --property=RemainAfterExit=yes --property=TimeoutStartSec=${minutes}min /bin/sh $script"
  for _ in $(seq 1 $((minutes * 6))); do
    state=$(ssh_guest "$key" "$port" "$known_hosts" "systemctl is-active $unit" 2>/dev/null) || true
    [[ $state == activating || -z $state ]] || break
    sleep 10
  done
  [[ $state != active ]] || return 0
  ssh_guest "$key" "$port" "$known_hosts" "sudo journalctl -u $unit --no-pager -n 80" |
    LC_ALL=C tr -cd '\11\12\40-\176' >&2 || true
  fail "$unit did not complete (state: ${state:-unknown})"
}

guest_ubuntu_mirror() {
  if [[ $1 == x86_64 ]]; then printf '%s' "$ubuntu_archive_url"; else printf '%s' "$ubuntu_ports_url"; fi
}

# The mirrors and the Debian snapshot for a guest build script that runs as a systemd unit (no inherited
# environment); sourced by sh.
guest_mirrors() {
  printf "UBUNTU_PORTS_URL='%s'\nDEBIAN_SNAPSHOT_URL='%s'\nDEBIAN_TRIXIE_SNAPSHOT='%s'\n" \
    "$ubuntu_ports_url" "$debian_snapshot_url" "$debian_trixie_snapshot" >"$1"
}

validate_package_lock() {
  local lock=$1 package
  [[ -f $lock && ! -L $lock ]] || fail "package lock is missing: $lock"
  while IFS= read -r package; do
    [[ $package =~ ^[a-z0-9][a-z0-9+.-]*=[A-Za-z0-9][A-Za-z0-9.+:~_-]*$ ]] ||
      fail "invalid package lock entry in $lock: $package"
  done <"$lock"
  [[ -s $lock ]] || fail "package lock is empty: $lock"
}

build_image() {
  local kind=$1 guest_arch=$2 base_arch=$3 tag=$4
  local work="$build_root/$kind-$guest_arch" base base_size overlay flattened seed key host_key known_hosts console port qemu_pid
  local -a qemu_args
  rm -rf -- "$work"
  mkdir -m 0700 "$work"
  base=$(download_base "$base_arch")
  overlay="$work/disk.qcow2"
  flattened="$work/final.qcow2"
  seed="$work/seed.iso"
  key="$work/builder-key"
  host_key="$work/builder-host-key"
  known_hosts="$work/known_hosts"
  console="$work/console.log"
  qmp_socket="$work/qmp.sock"
  case "$kind" in node) port=22221 ;; bmc) port=22222 ;; *) port=22223 ;; esac
  ssh-keygen -q -t ed25519 -N '' -f "$key" -C dsx-site-ephemeral-builder
  ssh-keygen -q -t ed25519 -N '' -f "$host_key" -C dsx-site-ephemeral-host
  printf 'dsx-site-image-builder %s\n' "$(<"$host_key.pub")" >"$known_hosts"
  cat >"$work/user-data" <<EOF
#cloud-config
ssh_keys:
  ed25519_private: |
$(sed 's/^/    /' "$host_key")
  ed25519_public: $(<"$host_key.pub")
users:
  - default
  - name: vm
    groups: [adm, sudo]
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
ssh_authorized_keys:
  - $(<"$key.pub")
disable_root: true
ssh_pwauth: false
EOF
  printf 'instance-id: dsx-site-%s-%s\nlocal-hostname: dsx-site-image\n' "$kind" "$guest_arch" >"$work/meta-data"
  cloud-localds "$seed" "$work/user-data" "$work/meta-data"
  # The base image may carry newer packages than the locks pin, so the guests install the pins with --allow-downgrades.
  qemu-img create -q -f qcow2 -F qcow2 -b "$base" "$overlay"
  base_size=$(qemu-img info --output=json "$base" | python3 -c \
    'import json,sys; print(json.load(sys.stdin)["virtual-size"])')
  # The DPU and BMC images upgrade to noble in place; the DPU image also carries podman and the router image.
  local disk_gib=8 memory_mib=1536
  [[ $kind == dpu ]] && disk_gib=16 memory_mib=3072
  # The arm64 BMC image keeps the 1.5 GB stock BFB its DPU BMCs install over RShim.
  [[ $kind == bmc && $guest_arch == aarch64 ]] && disk_gib=12
  # The BMC's noble upgrade needs the DPU builder's memory.
  [[ $kind == bmc ]] && memory_mib=3072
  if (( base_size < disk_gib * 1024 * 1024 * 1024 )); then
    qemu-img resize -q "$overlay" "${disk_gib}G"
  fi
  qemu_args=(
    -m "$memory_mib" -smp 2
    -drive "file=$overlay,if=virtio,format=qcow2"
    -drive "file=$seed,if=virtio,format=raw,readonly=on"
    -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$port-:22"
    -device virtio-net-pci,netdev=net0
    -display none -monitor none -qmp "unix:$qmp_socket,server=on,wait=off"
    -serial "file:$console" -no-reboot
  )
  if [[ $guest_arch == x86_64 ]]; then
    if [[ $(uname -m) == x86_64 ]]; then
      qemu_args=(-machine q35,accel=kvm -cpu host "${qemu_args[@]}")
    else
      qemu_args=(-machine q35,accel=tcg -cpu max "${qemu_args[@]}")
    fi
    setsid qemu-system-x86_64 "${qemu_args[@]}" &
  else
    [[ -r /usr/share/AAVMF/AAVMF_CODE.fd && -r /usr/share/AAVMF/AAVMF_VARS.fd ]] || fail "AAVMF firmware is unavailable"
    cp /usr/share/AAVMF/AAVMF_VARS.fd "$work/AAVMF_VARS.fd"
    qemu_args=(
      -machine virt,accel=kvm -cpu host
      -drive if=pflash,format=raw,readonly=on,file=/usr/share/AAVMF/AAVMF_CODE.fd
      -drive "if=pflash,format=raw,file=$work/AAVMF_VARS.fd"
      "${qemu_args[@]}"
    )
    setsid qemu-system-aarch64 "${qemu_args[@]}" &
  fi
  qemu_pid=$!
  active_qemu_pid=$qemu_pid
  log "waiting for $kind/$guest_arch builder guest"
  for _ in $(seq 1 180); do
    if ssh_guest "$key" "$port" "$known_hosts" true 2>/dev/null; then break; fi
    kill -0 "$qemu_pid" 2>/dev/null || fail "builder guest exited; see $console"
    sleep 3
  done
  ssh_guest "$key" "$port" "$known_hosts" true 2>/dev/null || fail "builder guest SSH timeout; see $console"
  ssh_guest "$key" "$port" "$known_hosts" 'sudo cloud-init status --wait'
  log "customizing $kind/$guest_arch builder guest"
  if [[ $kind == node ]]; then
    copy_guest "$key" "$port" "$known_hosts" "$hardware_dir/nico-local/node/first-boot.sh" /tmp/vm-first-boot
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/vm-nico-node-bootstrap.service" /tmp/vm-nico-node-bootstrap.service
    validate_package_lock "$script_dir/ubuntu-node.packages"
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/ubuntu-node.packages" /tmp/ubuntu-packages.lock
    ssh_guest "$key" "$port" "$known_hosts" "sudo sh -s" <<EOF
set -eu
cat >/etc/apt/sources.list.d/ubuntu.sources <<'APT'
Types: deb
URIs: $(guest_ubuntu_mirror "$guest_arch")/
Suites: jammy jammy-updates jammy-security
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
APT
rm -f /etc/apt/sources.list
apt-get update -q
set --
while IFS= read -r package; do set -- "\$@" "\$package"; done </tmp/ubuntu-packages.lock
DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends --allow-downgrades "\$@"
printf 'network: {config: disabled}\n' >/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg
rm -f /etc/netplan/50-cloud-init.yaml
systemctl mask systemd-networkd-wait-online.service
install -d -m 0755 /usr/local/libexec
install -m 0755 /tmp/vm-first-boot /usr/local/libexec/vm-first-boot
install -m 0644 /tmp/vm-nico-node-bootstrap.service /etc/systemd/system/vm-nico-node-bootstrap.service
systemctl enable vm-nico-node-bootstrap.service
EOF
  elif [[ $kind == dpu ]]; then
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/dpu-first-boot.sh" /tmp/vm-first-boot
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/vm-nico-node-bootstrap.service" /tmp/vm-nico-node-bootstrap.service
    validate_package_lock "$script_dir/ubuntu-dpu.packages"
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/ubuntu-dpu.packages" /tmp/ubuntu-packages.lock
    validate_package_lock "$script_dir/debian-router.packages"
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/debian-router.packages" /tmp/router-packages.lock
    guest_mirrors "$work/mirrors.env"
    copy_guest "$key" "$port" "$known_hosts" "$work/mirrors.env" /tmp/dsx-site-mirrors.env
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/build-dpu-image-guest.sh" /tmp/build-dpu-image-guest.sh
    run_guest_build "$key" "$port" "$known_hosts" dsx-dpu-build /tmp/build-dpu-image-guest.sh 100
  else
    for file in run-bmc.sh first-boot.sh vm-nico-bmc.service; do
      copy_guest "$key" "$port" "$known_hosts" "$hardware_dir/nico-local/bmc/$file" "/tmp/$file"
    done
    # vmctl-library's factory reset network service and the drop-in that hangs it off vm-nico-bmc.service.
    for file in reset-network.sh vm-bmc-reset-network.service; do
      copy_guest "$key" "$port" "$known_hosts" "$hardware_dir/nico-local/bmc/$file" "/tmp/$file"
    done
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/vm-nico-bmc-reset-network.conf" /tmp/vm-nico-bmc-reset-network.conf
    copy_guest "$key" "$port" "$known_hosts" "$bmc_virsh" /tmp/vm-bmc-virsh
    copy_guest "$key" "$port" "$known_hosts" "$bmc_image_archive" /tmp/bmc-image.oci.tar
    validate_package_lock "$script_dir/ubuntu-bmc.packages"
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/ubuntu-bmc.packages" /tmp/ubuntu-packages.lock
    local rshim_deb= rshim_local
    if [[ $guest_arch == aarch64 ]]; then
      rshim_local=$(download_rshim_deb)
      rshim_deb=/tmp/rshim.deb
      copy_guest "$key" "$port" "$known_hosts" "$rshim_local" "$rshim_deb"
    fi
    copy_guest "$key" "$port" "$known_hosts" "$script_dir/build-bmc-image-guest.sh" /tmp/build-bmc-image-guest.sh
    ssh_guest "$key" "$port" "$known_hosts" "printf '%s\\n' UBUNTU_NOBLE_SNAPSHOT=$ubuntu_noble_snapshot \
      UBUNTU_SNAPSHOT_URL=$ubuntu_snapshot_url RSHIM_DEB=$rshim_deb RSHIM_DEB_SHA256=$rshim_deb_sha256 |
      sudo tee /tmp/dsx-bmc-build.env >/dev/null"
    run_guest_build "$key" "$port" "$known_hosts" dsx-bmc-build /tmp/build-bmc-image-guest.sh 60
  fi
  log "sanitizing $kind/$guest_arch builder guest"
  # noble socket-activates sshd, so the DPU and BMC images' bridge follows ssh.socket.
  local ssh_unit='After=ssh.service
Requires=ssh.service'
  [[ $kind == dpu || $kind == bmc ]] && ssh_unit='After=ssh.socket ssh.service
Wants=ssh.socket'
  ssh_guest "$key" "$port" "$known_hosts" "sudo sh -s" <<EOF
set -eu
cat >/etc/systemd/system/vm-vsock-ssh.service <<'UNIT'
[Unit]
Description=Bridge VM vsock to local SSH
$ssh_unit
[Service]
ExecStart=/usr/bin/socat VSOCK-LISTEN:22,reuseaddr,fork TCP:127.0.0.1:22
Restart=always
[Install]
WantedBy=multi-user.target
UNIT
systemctl enable vm-vsock-ssh.service
systemctl disable --now apt-daily.timer apt-daily-upgrade.timer unattended-upgrades.service 2>/dev/null || true
systemctl mask apt-daily.service apt-daily-upgrade.service apt-daily.timer apt-daily-upgrade.timer unattended-upgrades.service
chmod 0600 /etc/ssh/ssh_host_ed25519_key
chmod 0644 /etc/ssh/ssh_host_ed25519_key.pub
printf 'ssh_deletekeys: false\n' >/etc/cloud/cloud.cfg.d/99-preserve-ssh-host-keys.cfg
cloud-init clean --logs
rm -rf /home/ubuntu/.ssh /home/vm/.ssh
rm -f /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id
sync
# Delay the poweroff so this SSH session returns before sshd stops.
systemd-run --on-active=2 systemctl poweroff
EOF
  local key_dir=bmc
  case "$kind" in node) key_dir=$node_dir ;; dpu) key_dir=dpu-arm64 ;; esac
  install -d -m 0755 "$hardware_dir/nico-local/$key_dir"
  install -m 0644 "$host_key.pub" \
    "$hardware_dir/nico-local/$key_dir/$key_dir-ssh_host_ed25519_key.pub"
  log "waiting for $kind/$guest_arch builder guest shutdown"
  stop_builder_qemu "$qemu_pid" "$qmp_socket" "$console"
  active_qemu_pid=
  log "checking $kind/$guest_arch image integrity"
  timeout --kill-after=15s 10m qemu-img check -q "$overlay" ||
    fail "$kind/$guest_arch image failed integrity validation"
  log "flattening $kind/$guest_arch image"
  qemu-img convert -q -O qcow2 "$overlay" "$flattened"
  log "packaging $kind/$guest_arch image"
  if [[ $kind == node || $kind == dpu ]]; then
    python3 "$script_dir/create-vmctl-image-artifact.py" \
      --disk "$flattened" --output "$work/image.tar.gz" --name "$tag" \
      --arch "$guest_arch" --probe-interval 2s \
      --probe-command 'test -f /run/vm-nico-local-node-ready'
  else
    python3 "$script_dir/create-vmctl-image-artifact.py" \
      --disk "$flattened" --output "$work/image.tar.gz" --name "$tag" \
      --arch "$guest_arch" --probe-interval 4s --probe-command true
  fi
  if [[ -n $export_dir ]]; then
    install -m 0644 "$work/image.tar.gz" "$export_dir/$kind-$guest_arch-image.tar.gz"
    install -m 0644 "$host_key.pub" "$export_dir/$kind-$guest_arch-ssh_host_ed25519_key.pub"
    log "exported $tag to $export_dir"
    return
  fi
  "$vm" --state-dir "$state_dir" image import "$work/image.tar.gz" --tag "$tag" --replace
  log "imported $tag"
}

# DANTE's blank host: an empty sparse disk that network boots once; NICo installs its OS. On arm64 also the blank
# DPF DPU target (DANTE's dpu-target): a 32 GiB disk the stock BFB is installed onto over RShim.
build_blank_image() {
  local work="$build_root/blank-$node_guest_arch"
  rm -rf -- "$work"
  mkdir -m 0700 "$work"
  qemu-img create -q -f qcow2 "$work/disk.qcow2" 256G
  python3 "$script_dir/create-vmctl-image-artifact.py" \
    --disk "$work/disk.qcow2" --output "$work/image.tar.gz" --name nico-local/blank-host \
    --arch "$node_guest_arch" --boot-once-network
  "$vm" --state-dir "$state_dir" image import "$work/image.tar.gz" --tag nico-local/blank-host --replace
  log "imported nico-local/blank-host"
  if [[ $node_guest_arch == aarch64 ]]; then
    rm -f -- "$work/disk.qcow2" "$work/image.tar.gz"
    qemu-img create -q -f qcow2 "$work/disk.qcow2" 32G
    python3 "$script_dir/create-vmctl-image-artifact.py" \
      --disk "$work/disk.qcow2" --output "$work/image.tar.gz" --name nico-local/blank-dpu --arch "$node_guest_arch"
    "$vm" --state-dir "$state_dir" image import "$work/image.tar.gz" --tag nico-local/blank-dpu --replace
    log "imported nico-local/blank-dpu"
  fi
  rm -rf -- "$work"
}

if builds node; then
  build_image node "$node_guest_arch" "$node_base_arch" "nico-local/$node_dir"
fi
if builds bmc; then
  build_image bmc "$node_guest_arch" "$node_base_arch" nico-local/bmc
fi
if builds dpu; then
  build_image dpu "$node_guest_arch" "$node_base_arch" nico-local/dpu-arm64
fi
if builds blank; then
  build_blank_image
fi
