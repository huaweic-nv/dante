#!/bin/sh
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Customize the BMC image builder guest (runs as root, as a systemd unit): noble in place from the dated Ubuntu
# snapshot, the BMC packages, DANTE's BMC runtime (vm-bmc-virsh, run-bmc, first boot) and the bmc-mock image, and on
# arm64 the released RShim tools. DANTE's BMC image is Ubuntu 24.04 (nico-local/bmc/Image.pkr.hcl); so is this one.
set -eu
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1
# The builder writes the snapshot, its mirror and the RShim package's path and digest here (the unit has no
# environment).
# shellcheck disable=SC1091
. /tmp/dsx-bmc-build.env
: "${UBUNTU_NOBLE_SNAPSHOT:?}"
: "${UBUNTU_SNAPSHOT_URL:?}"
# The snapshot service serves amd64 and arm64 (ports) alike under ubuntu/<timestamp>/.
cat >/etc/apt/sources.list.d/ubuntu.sources <<APT
Types: deb
URIs: $UBUNTU_SNAPSHOT_URL/$UBUNTU_NOBLE_SNAPSHOT/
Suites: noble noble-updates noble-security
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
APT
rm -f /etc/apt/sources.list
# A stalled mirror transfer otherwise hangs the upgrade.
printf '%s\n' 'Acquire::Retries "5";' 'Acquire::http::Timeout "120";' 'Acquire::https::Timeout "120";' \
  'Acquire::Languages "none";' >/etc/apt/apt.conf.d/80-dsx-bounded-fetch
# A snapshot mirror can answer 404 for a pool file it has not cached yet; a retry finds it, and apt keeps what it
# already downloaded.
retry() { for attempt in 1 2 3; do "$@" && return 0; echo "apt attempt $attempt failed: $*" >&2; sleep 30; done; return 1; }
retry apt-get update -q
# The lock pins the noble kernel; hold the base's kernel metapackages so the upgrade does not pull another.
metas=$(dpkg-query -W -f '${db:Status-Abbrev} ${Package}\n' | awk '$1 == "ii" &&
  $2 ~ /^linux-(image-|headers-)?(generic|virtual)(-hwe-22\.04)?$/ { print $2 }')
# shellcheck disable=SC2086 # one package per word
[ -z "$metas" ] || apt-mark hold $metas
retry apt-get dist-upgrade -y -q -o Dpkg::Options::=--force-confold -o Dpkg::Options::=--force-confdef
set --
while IFS= read -r package; do set -- "$@" "$package"; done </tmp/ubuntu-packages.lock
retry apt-get install -y -q --no-install-recommends -o Dpkg::Options::=--force-confold \
  -o Dpkg::Options::=--force-confdef "$@"
apt-get autoremove -y -q --purge
# The pinned kernel must be the newest, which the firmware boots; cuse (RShim) is in its modules.
kernel=$(sed -n 's/^linux-image-\([^=]*\)=.*/\1/p' /tmp/ubuntu-packages.lock)
[ "$(find /lib/modules -mindepth 1 -maxdepth 1 -printf '%f\n' | sort -V | tail -n 1)" = "$kernel" ] || {
  echo "the pinned kernel $kernel is not the newest installed kernel" >&2
  exit 1
}
modinfo -k "$kernel" cuse >/dev/null
# shellcheck disable=SC1091
. /etc/os-release
[ "$VERSION_CODENAME" = noble ] || { echo "BMC image is $VERSION_CODENAME, not noble" >&2; exit 1; }

install -d -m 0755 /usr/local/libexec /etc/containers/registries.conf.d /etc/vm
cat >/etc/vm/nico-local-defaults <<'DEFAULTS'
BMC_HARDWARE_PROFILE=${BMC_HARDWARE_PROFILE:-hpe_proliant_dl380a_gen11}
BMC_DPU_COUNT=${BMC_DPU_COUNT:-1}
BMC_DPU_INDEX=${BMC_DPU_INDEX:-0}
BMC_DPU_BMC_FIRMWARE=${BMC_DPU_BMC_FIRMWARE:-BF-25.10-24}
BMC_DPU_UEFI_FIRMWARE=${BMC_DPU_UEFI_FIRMWARE:-4.13.2-12-g943a91640d}
BMC_DPU_CEC_FIRMWARE=${BMC_DPU_CEC_FIRMWARE:-00.02.0195.0000_n02}
BMC_DPU_NIC_FIRMWARE=${BMC_DPU_NIC_FIRMWARE:-32.47.3576}
DEFAULTS
install -m 0755 /tmp/vm-bmc-virsh /usr/local/libexec/vm-bmc-virsh
install -m 0755 /tmp/first-boot.sh /usr/local/libexec/vm-first-boot
install -m 0755 /tmp/run-bmc.sh /usr/local/libexec/vm-nico-run-bmc
install -m 0644 /tmp/vm-nico-bmc.service /etc/systemd/system/vm-nico-bmc.service
# vmctl-library's factory reset network service (DANTE's nico-local/bmc/reset-network.sh), unchanged. It reads its
# switch from the guest environment over these defaults, which the library's own BMC image also has;
# vm-nico-bmc.service brings it up and runs its baseline step first (the drop-in). Off unless a BMC's environment
# sets BMC_FACTORY_RESET_NETWORK=true.
install -m 0755 /tmp/reset-network.sh /usr/local/libexec/vm-bmc-reset-network
install -m 0644 /tmp/vm-bmc-reset-network.service /etc/systemd/system/vm-bmc-reset-network.service
install -D -m 0644 /tmp/vm-nico-bmc-reset-network.conf /etc/systemd/system/vm-nico-bmc.service.d/10-reset-network.conf
printf 'BMC_FACTORY_RESET_NETWORK=false\n' >/etc/vm/bmc-defaults
rm -f /tmp/reset-network.sh /tmp/vm-bmc-reset-network.service /tmp/vm-nico-bmc-reset-network.conf
podman load --input /tmp/bmc-image.oci.tar
rm -f /tmp/bmc-image.oci.tar
if [ -n "${RSHIM_DEB:-}" ]; then
  # The released rshim daemon and bfb-install for a DPU BMC with vmctl's RShim device (BlueField-3 15b3:c2d4). The
  # package is built for noble (the daemon needs libpci 3.8 and glibc 2.38) and runs on the BMC's own libraries.
  printf '%s  %s\n' "$RSHIM_DEB_SHA256" "$RSHIM_DEB" | sha256sum -c --status
  work=$(mktemp -d)
  dpkg-deb --extract "$RSHIM_DEB" "$work"
  install -m 0755 "$work"/usr/sbin/* /usr/local/sbin/
  install -D -m 0644 "$work/usr/share/doc/rshim/copyright" /usr/share/doc/dsx-site-rshim/copyright
  rm -rf -- "$work" "$RSHIM_DEB"
  # A negated pipeline never trips set -e, so fail explicitly.
  if ldd /usr/local/sbin/rshim | grep 'not found'; then
    echo 'rshim has unresolved libraries' >&2; exit 1
  fi
  cat >/usr/local/libexec/dsx-site-has-rshim <<'SCRIPT'
#!/bin/sh
# Exit 0 only when vmctl attached an RShim device to this BMC.
for device in /sys/bus/pci/devices/*; do
  [ "$(cat "$device/vendor")" = 0x15b3 ] && [ "$(cat "$device/device")" = 0xc2d4 ] && exit 0
done
exit 1
SCRIPT
  chmod 0755 /usr/local/libexec/dsx-site-has-rshim
  cat >/etc/systemd/system/dsx-site-rshim.service <<'UNIT'
[Unit]
Description=NVIDIA RShim for the virtual DPU BMC
After=systemd-modules-load.service
[Service]
ExecCondition=/usr/local/libexec/dsx-site-has-rshim
ExecStartPre=/sbin/modprobe cuse
ExecStartPre=/sbin/modprobe tun
ExecStart=/usr/local/sbin/rshim --force --foreground
Restart=on-failure
TimeoutStopSec=20
[Install]
WantedBy=multi-user.target
UNIT
  systemctl enable dsx-site-rshim.service
fi
