#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# dsx-site: a simulated DSX site (Common Services, Data Hall Services and two data hall units with DPF-managed
# BlueField-3s, the VMaaS worker, one InfraSim rack and the DS9 racks) on one arm64 Ubuntu 24.04 host.
# DANTE's deploy-dsx-site task stages this directory on the host and runs it as root, one stage at a time:
#   dsx-site.sh STAGE [STAGE...]      dsx-site.sh all
# Inputs come from the environment (DSX_SITE_*); nothing here assumes how the host was provisioned.
set -Eeuo pipefail

readonly TYPE_NAME=dsx-site
readonly OUTER_ARCH=arm64
# The outer host's packages come from one dated Ubuntu snapshot, not the live archive: a security push can no longer
# move an unpinned dependency out from under the exact pins in the package locks (ubuntu-outer*-noble.packages). apt
# installs a lock only when the host has no package newer than the snapshot that a pinned package depends on exactly,
# so the snapshot must be newer than the host's packages. To take newer packages, move the snapshot and update the
# locks to that snapshot's versions.
readonly UBUNTU_NOBLE_SNAPSHOT=20261201T000000Z
readonly UBUNTU_SNAPSHOT_URL=${DSX_SITE_UBUNTU_SNAPSHOT_URL:-https://snapshot.ubuntu.com/ubuntu}
readonly GOPROXY_URL=${DSX_SITE_GOPROXY:-https://proxy.golang.org}
# Package and source mirrors; every one is a DSX_SITE_* setting with a public default.
readonly UBUNTU_ARCHIVE_URL=${DSX_SITE_UBUNTU_ARCHIVE_URL:-http://archive.ubuntu.com/ubuntu}
readonly UBUNTU_PORTS_URL=${DSX_SITE_UBUNTU_PORTS_URL:-http://ports.ubuntu.com/ubuntu-ports}
readonly DEBIAN_URL=${DSX_SITE_DEBIAN_URL:-http://deb.debian.org/debian}
readonly DEBIAN_SNAPSHOT_URL=${DSX_SITE_DEBIAN_SNAPSHOT_URL:-https://snapshot.debian.org/archive/debian}
readonly CLOUD_IMAGE_URL=${DSX_SITE_CLOUD_IMAGE_URL:-https://cloud-images.ubuntu.com/releases/jammy/release-20261020/ubuntu-22.04-server-cloudimg-arm64.img}
readonly CLOUD_IMAGE_SHA256=${DSX_SITE_CLOUD_IMAGE_SHA256:-e720ae083f93baae47ac9b76a096243fe1027f60998cf1127a47a74c880f64ed}
readonly INFRA_CONTROLLER_ARCHIVE_URL=${DSX_SITE_INFRA_CONTROLLER_ARCHIVE_URL:-https://github.com/dsx-ai-factory/infra-controller/archive}
# The VM layer: vmctl main with vmctl-library's device models (build-vm-source.sh).
readonly VMCTL_REPOSITORY=${DSX_SITE_VMCTL_REPOSITORY:-https://github.com/NVIDIA/vmctl.git}
readonly VMCTL_LIBRARY_REPOSITORY=${DSX_SITE_VMCTL_LIBRARY_REPOSITORY:-https://github.com/NVIDIA/vmctl-library.git}
# vmctl main (#350), which DANTE tracks, and vmctl-library #56: the device models on the NVIDIA module path, including
# the BlueField-3 RShim device and its reset-pending fix (#55). vmctl-library's own core pin (deps/vmctl) is older
# (#325); the three devices build against the vmctl pin unchanged.
# The vmctl_revision and vmctl_library_revision settings replace these pins.
readonly VMCTL_PIN=875e656b22c99690d3af74df815bdec0f24e05fd
readonly VMCTL_LIBRARY_PIN=37c96f48f6b4e17ce84c27d1e6f798f3f77f9533
# TEMPORARY second pair, for a site with a stock DPU BMC unit only: vmctl main with the BlueField-3 BMC board and its
# IPMB receive fix (#372), and vmctl-library main with the bluefield-fru device that serves content-sized areas
# (#81). The pins above have neither. The site builds from this pair when stock_dpu_bmc.units names a unit and
# neither vmctl_revision nor vmctl_library_revision is set; one of the two settings alone keeps the pins above for
# the other, since only the pair is qualified together. A site without a stock unit never reads these three lines.
# Retire them, native-devices-*-stock-dpu-bmc.lock.json and their UPSTREAM.md rows when the pins above move to
# commits that have the board and the device.
readonly STOCK_DPU_BMC_VMCTL_PIN=a11c65ef77ebe772c8d44b0099852aa7f6eec8da
readonly STOCK_DPU_BMC_VMCTL_LIBRARY_PIN=26b623dda122ff8298502df5f36c9d456ddc2333
readonly STOCK_DPU_BMC_VM_SOURCE_SHA256=0f71352f8be9830540fe347e4378247a19754b754fd24325f320b7cbe591837b
PIN_SET=default PINNED_VMCTL=$VMCTL_PIN PINNED_VMCTL_LIBRARY=$VMCTL_LIBRARY_PIN
if [[ -n ${DSX_SITE_STOCK_DPU_BMC_UNITS:-} && -z ${DSX_SITE_VMCTL_REVISION:-} && -z ${DSX_SITE_VMCTL_LIBRARY_REVISION:-} ]]; then
  PIN_SET=stock-dpu-bmc PINNED_VMCTL=$STOCK_DPU_BMC_VMCTL_PIN PINNED_VMCTL_LIBRARY=$STOCK_DPU_BMC_VMCTL_LIBRARY_PIN
fi
readonly PIN_SET PINNED_VMCTL PINNED_VMCTL_LIBRARY
readonly VMCTL_REVISION=${DSX_SITE_VMCTL_REVISION:-$PINNED_VMCTL}
readonly VMCTL_LIBRARY_REVISION=${DSX_SITE_VMCTL_LIBRARY_REVISION:-$PINNED_VMCTL_LIBRARY}
# Catalog tags name a pin by its first 12 characters, and another commit in full.
VMCTL_TAG=$VMCTL_REVISION VMCTL_LIBRARY_TAG=$VMCTL_LIBRARY_REVISION
[[ $VMCTL_TAG != "$PINNED_VMCTL" ]] || VMCTL_TAG=${PINNED_VMCTL:0:12}
[[ $VMCTL_LIBRARY_TAG != "$PINNED_VMCTL_LIBRARY" ]] || VMCTL_LIBRARY_TAG=${PINNED_VMCTL_LIBRARY:0:12}
readonly VMCTL_TAG VMCTL_LIBRARY_TAG
readonly VM_SOURCE_SHA256=bf5f7a9924900ae8a217d71349c1f2276777bb03a660e6020310a2ce9a61c3a0
# The reference digest of the pinned pair in use.
PINNED_VM_SOURCE_SHA256=$VM_SOURCE_SHA256
[[ $PIN_SET == default ]] || PINNED_VM_SOURCE_SHA256=$STOCK_DPU_BMC_VM_SOURCE_SHA256
readonly PINNED_VM_SOURCE_SHA256
# stock_dpu_bmc: the DPF units whose DPU BMC runs stock BlueField-3 BMC firmware. Empty, the default, keeps every
# DPU BMC simulated and none of the settings below is read.
readonly STOCK_DPU_BMC_UNITS=${DSX_SITE_STOCK_DPU_BMC_UNITS:-}
readonly STOCK_DPU_BMC_LARGE_WRITES=${DSX_SITE_STOCK_DPU_BMC_LARGE_WRITES:-true}
readonly STOCK_DPU_BMC_FIRMWARE_SHA256=${DSX_SITE_STOCK_DPU_BMC_FIRMWARE_SHA256:-}
readonly STOCK_DPU_BMC_FIRMWARE_URL=${DSX_SITE_STOCK_DPU_BMC_FIRMWARE_URL:-}
readonly STOCK_DPU_BMC_FIRMWARE_FILE=${DSX_SITE_STOCK_DPU_BMC_FIRMWARE_FILE:-}
# Slot power for those units (site/dpu-power-follow.py): observe logs when a unit's host is powered off and changes
# nothing, enforce stops the unit's DPU with its host and starts it again, off installs nothing.
readonly STOCK_DPU_BMC_POWER_FOLLOW=${DSX_SITE_STOCK_DPU_BMC_POWER_FOLLOW:-observe}
# What a stock DPU BMC reports for its DPU's firmware: the versions of the stock BFB the site installs
# (configure-dsx-dpu-bmc-proxy.sh pins the same bundle; DANTE's stock-bfb.json names its versions).
# stock_dpu_bmc.uefi_version and bsp_version replace the first two, for a BFB whose DPF expects other values.
readonly STOCK_DPU_BMC_UEFI_VERSION=${DSX_SITE_STOCK_DPU_BMC_UEFI_VERSION:-4.15.0-19-g37c6f5adb2}
readonly STOCK_DPU_BMC_BSP_VERSION=${DSX_SITE_STOCK_DPU_BMC_BSP_VERSION:-4.15.0.13977}
# stock_dpu_bmc.rshim_image: a digest-pinned RShim device package instead of the vmctl-library build.
readonly STOCK_DPU_BMC_RSHIM_IMAGE=${DSX_SITE_STOCK_DPU_BMC_RSHIM_IMAGE:-}
# The NIC version matches the modeled NIC inventory in the simulated BMC stack.
readonly STOCK_BFB_VERSIONS=("uefi=$STOCK_DPU_BMC_UEFI_VERSION" "bsp=$STOCK_DPU_BMC_BSP_VERSION" "atf=4.15.0-4-g419fbf393"
  "os=Ubuntu 24.04.4 LTS" "nic=32.47.3576")
readonly GO_VERSION=1.26.10
readonly GO_SHA256=195f18be92553fb272b9c4f9fca6e67b6a04d8831bf6c4b918ac70982fadb444
# vmctl's own QEMU build and device Go, which the emulated BlueFields (native mlx5 device) run on.
readonly VM_NATIVE_QEMU_ROOT=/usr/local/lib/vm/qemu
readonly VM_GO_ROOT=/usr/local/lib/vm/go
readonly WORK_DIR=${DSX_SITE_WORK_DIR:-/var/lib/dsx-site}
readonly INPUTS_DIR=${DSX_SITE_INPUTS_DIR:?DSX_SITE_INPUTS_DIR is required}
readonly ROOT="$WORK_DIR/$TYPE_NAME"
readonly ASSETS_ROOT=${DSX_SITE_ASSETS_DIR:?DSX_SITE_ASSETS_DIR is required}
# The simulator's own files, and DANTE's in-tree nico-local tree (its BMC runtime and bmc-mock adapter), which DANTE
# stages beside them.
readonly ASSETS="$ASSETS_ROOT/site"
readonly DANTE_ASSETS="$ASSETS_ROOT/dante"
# The native-device lock of the pinned pair in use.
NATIVE_DEVICES_LOCK="$ASSETS/native-devices-$OUTER_ARCH.lock.json"
[[ $PIN_SET == default ]] || NATIVE_DEVICES_LOCK="$ASSETS/native-devices-$OUTER_ARCH-$PIN_SET.lock.json"
readonly NATIVE_DEVICES_LOCK
readonly VMCTL_IMAGE_LOCK="$ASSETS/vmctl-images-$OUTER_ARCH.lock.json"
# csc-host's OS (the csc_host_os setting): nvke, the NVKE node OS image that stage_dante_topology_images builds from
# source (site/nvke), or ubuntu, the site's node image. The tasks set DSX_SITE_CSC_HOST_OS=nvke for the task default
# and leave it unset for csc_host_os: ubuntu.
readonly CSC_HOST_OS=${DSX_SITE_CSC_HOST_OS:-ubuntu}
readonly NVKE_LOCK="$ASSETS/nvke/nvke-node-$OUTER_ARCH.lock.json"
readonly NVKE_REPOSITORY=${DSX_SITE_NVKE_REPOSITORY:-}
readonly SOURCE="$ROOT/source/dante-vm"
readonly DANTE_HARDWARE="$ROOT/source/dante-nico-vm"
readonly STATE="$ROOT/state"
readonly MARKERS="$ROOT/markers"
readonly CATALOG="$ROOT/catalog"
readonly OUTPUTS="$ROOT/outputs"
# Runtime copies of the inputs, readable by the operator. The Redfish password is supplied or generated.
readonly RUNTIME_SECRETS="$ROOT/secrets"
readonly REDFISH_PASSWORD="$RUNTIME_SECRETS/redfish-password"
readonly REDFISH_CURL_CONFIG="$RUNTIME_SECRETS/redfish.curl"
readonly TPM_CA_KEY="$INPUTS_DIR/tpm-ca-key"
readonly TPM_CA_CERT="$INPUTS_DIR/tpm-ca-cert"
# Stage markers are keyed by the asset digest DANTE computed for this run.
readonly PAYLOAD_SHA256=${DSX_SITE_ASSETS_SHA256:?DSX_SITE_ASSETS_SHA256 is required}
readonly OPERATOR=${DSX_SITE_OPERATOR:-ubuntu}
readonly OPERATOR_HOME=$(getent passwd "$OPERATOR" | cut -d: -f6)
# The site scripts find the operator's vm wrapper and helpers here, also when they run as root.
export DSX_SITE_OPERATOR_HOME=$OPERATOR_HOME
readonly OPERATOR_UID=$(id -u "$OPERATOR")
# container: the host is a privileged systemd container whose large data lives on a separate work disk (bind mounts).
# host: an ordinary machine.
readonly HOST_KIND=${DSX_SITE_HOST_KIND:-host}
# host_ksm: true turns Linux KSM (kernel same-page merging) on for the host once the site is accepted, and keeps the
# guests with nested virtualization out of it (ksm_stack, enable_host_ksm). false, the default, changes neither the
# host's KSM settings nor the stack.
readonly HOST_KSM=${DSX_SITE_HOST_KSM:-false}
# site_ntp_server: true serves the host's clock over NTP on the site's admin and OOB gateways
# (configure-dsx-site-ntp.sh), for site machines without a clock of their own. false, the default, starts nothing.
readonly SITE_NTP_SERVER=${DSX_SITE_NTP_SERVER:-false}
# site_teleport: true runs Teleport on the site-admin gateway with an agent in csc-host
# (configure-dsx-site-teleport.sh), for tools that reach the CSC hosts through Teleport. false, the default, starts
# nothing.
readonly SITE_TELEPORT=${DSX_SITE_TELEPORT:-false}
readonly KSM_DIR=/sys/kernel/mm/ksm
readonly KSM_PROC=/proc
readonly KSM_PAGES_TO_SCAN=5000
readonly KSM_SLEEP_MILLISECS=20

log() { printf '[%s] %s\n' "$TYPE_NAME" "$*" >&2; }
fail() { log "ERROR: $*"; exit 1; }

# shellcheck source=catalog.sh
source "$(dirname "${BASH_SOURCE[0]}")/catalog.sh"

# Run a command as the operator. Its stdout and stderr go through pipes that the operator owns: vm reopens its output
# through /proc/self/fd, which fails on a pipe that root owns (this script's own output, for example under DANTE).
as_operator() {
  sudo -n -u "$OPERATOR" -H env \
    HOME="$OPERATOR_HOME" \
    DSX_SITE_OPERATOR="$OPERATOR" DSX_SITE_OPERATOR_HOME="$OPERATOR_HOME" \
    XDG_RUNTIME_DIR="/run/user/$OPERATOR_UID" \
    DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$OPERATOR_UID/bus" \
    DSX_SITE_WORK_DIR="$WORK_DIR" \
    DSX_SITE_SECRETS_DIR="$RUNTIME_SECRETS" \
    DSX_SITE_ROOT="$ROOT" \
    DSX_SITE_STOCK_DPU_BMC_UNITS="$STOCK_DPU_BMC_UNITS" \
    GOPROXY="$GOPROXY_URL" \
    DSX_SITE_GOPROXY="$GOPROXY_URL" \
    DSX_SITE_UBUNTU_ARCHIVE_URL="$UBUNTU_ARCHIVE_URL" \
    DSX_SITE_UBUNTU_PORTS_URL="$UBUNTU_PORTS_URL" \
    DSX_SITE_UBUNTU_SNAPSHOT_URL="$UBUNTU_SNAPSHOT_URL" \
    DSX_SITE_DEBIAN_URL="$DEBIAN_URL" \
    DSX_SITE_DEBIAN_SNAPSHOT_URL="$DEBIAN_SNAPSHOT_URL" \
    DSX_SITE_INFRA_CONTROLLER_ARCHIVE_URL="$INFRA_CONTROLLER_ARCHIVE_URL" \
    DSX_SITE_CLOUD_IMAGE_URL="$CLOUD_IMAGE_URL" \
    DSX_SITE_CLOUD_IMAGE_SHA256="$CLOUD_IMAGE_SHA256" \
    GOTOOLCHAIN=local \
    PATH="$OPERATOR_HOME/.local/go/bin:$OPERATOR_HOME/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
    bash -c 'set -o pipefail; "$@" 2> >(cat >&2) | cat' as_operator "$@"
}

# Build recipes for catalog artifacts (catalog.sh). Each writes the artifact to $1.

# A clone has the commits that its branches and tags reach. Fetch another commit, for example a pull request head, by
# its SHA.
fetch_commit() {
  local clone=$1 commit=$2
  [[ $(git -C "$clone" cat-file -t "$commit" 2>/dev/null) == commit ]] || catalog_git -C "$clone" fetch --quiet origin "$commit"
}

# The VM source: vmctl and vmctl-library at their pins, combined by build-vm-source.sh.
build_vm_source() {
  local output=$1 work vmctl_from=main library_from=main
  # VM-SOURCE.md names a commit other than the pin by its setting.
  [[ $VMCTL_REVISION == "$PINNED_VMCTL" ]] || vmctl_from=vmctl_revision
  [[ $VMCTL_LIBRARY_REVISION == "$PINNED_VMCTL_LIBRARY" ]] || library_from=vmctl_library_revision
  work=$(mktemp -d)
  catalog_git clone --quiet "$VMCTL_REPOSITORY" "$work/vmctl" || { rm -rf -- "$work"; return 1; }
  catalog_git clone --quiet "$VMCTL_LIBRARY_REPOSITORY" "$work/vmctl-library" || { rm -rf -- "$work"; return 1; }
  fetch_commit "$work/vmctl" "$VMCTL_REVISION" && fetch_commit "$work/vmctl-library" "$VMCTL_LIBRARY_REVISION" ||
    { rm -rf -- "$work"; return 1; }
  VM_SOURCE_VMCTL_FROM=$vmctl_from VM_SOURCE_LIBRARY_FROM=$library_from bash "$ASSETS/build-vm-source.sh" \
    "$work/vmctl" "$VMCTL_REVISION" "$work/vmctl-library" "$VMCTL_LIBRARY_REVISION" "$output.pending" >&2 ||
    { rm -rf -- "$work"; return 1; }
  mv -f -- "$output.pending" "$output"
  rm -rf -- "$work"
}

# vmctl's native QEMU: vmctl builds it from source for its own build ID; the artifact is that prefix as a tarball.
build_native_qemu() {
  local output=$1 build_id plan deps
  # vmctl prints its plan, including the native QEMU build dependencies; install those from the pinned snapshot, then
  # apply only the native-device step (--skip-deps keeps vmctl from changing package repositories).
  plan=$(as_operator sudo -n "$SOURCE/build/bin/vm" host setup --native-devices --user-id "$OPERATOR_UID") || return 1
  build_id=$(sed -n 's/^Native QEMU: .* (build \([0-9a-f]\{64\}\))$/\1/p' <<<"$plan")
  deps=$(sed -n 's/^Native QEMU build dependencies: //p' <<<"$plan")
  [[ -n $build_id && -n $deps ]] || return 1
  # A base image can carry newer runtime libraries than the pinned snapshot, whose -dev packages require their exact
  # runtime version (libglib2.0-dev needs libglib2.0-0 at its own version). Install those exact versions too.
  local dep
  local -a exact=()
  for dep in $deps; do
    mapfile -t -O "${#exact[@]}" exact < <(apt-cache show --no-all-versions "$dep" 2>/dev/null |
      sed -n 's/^Depends: //p' | tr ',' '\n' | sed -n 's/^ *\([a-z0-9][a-z0-9+.-]*\) (= \([^)]*\)).*/\1=\2/p')
  done
  # shellcheck disable=SC2086 # deps is a space-separated package list
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends --allow-downgrades $deps "${exact[@]}" >&2 ||
    return 1
  # The build installs QEMU, then vmctl reloads udev, which a container does not have (see stage_tools_and_runtime).
  # Judge the step by the installed build, not by that reload.
  as_operator sudo -n "$SOURCE/build/bin/vm" host setup --apply --native-devices --skip-deps --user-id "$OPERATOR_UID" >&2 ||
    log "vm host setup reported an error after the native QEMU build (udev reload); checking the build"
  [[ -n $build_id && -d $VM_NATIVE_QEMU_ROOT/$build_id ]] || return 1
  tar -C "$VM_NATIVE_QEMU_ROOT/$build_id" -czf "$output" .
  rm -rf -- "${VM_NATIVE_QEMU_ROOT:?}/$build_id"
}

# The mlx5 host function's UEFI option ROM: vmctl-library's own recipe (pinned iPXE source from GitHub, patched, built
# for arm64). It writes the ROM into the VM source tree; the artifact is that file.
build_mlx5_rom() {
  local output=$1 script="$SOURCE/devices/mlx5/cmd/mlx5-device-uefi/build-rom.sh"
  [[ -f $script ]] || return 1
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends build-essential perl liblzma-dev >&2 || return 1
  install -d -m 0755 -o "$OPERATOR" -g "$OPERATOR" "$CATALOG/ipxe-build"
  as_operator env IPXE_BUILD_DIR="$CATALOG/ipxe-build" IPXE_JOBS="$(nproc)" bash "$script" >&2 || return 1
  cp -f -- "$SOURCE/devices/mlx5/shared/optionrom/rom/15b3a2dc/15b3a2dc.efirom" "$output"
}

# The RShim device's ARM64 EFI loader, which the device embeds at build time: vmctl-library's own recipe (Clang, LLD).
build_rshim_loader() {
  local output=$1 script="$SOURCE/devices/rshim/bootmedia/loader/build.sh"
  [[ -f $script ]] || return 1
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends clang lld >&2 || return 1
  as_operator bash "$script" >&2 || return 1
  cp -f -- "$SOURCE/devices/rshim/bootmedia/loader/build/bootaa64.efi" "$output"
}

# edk2 for the EL2 VMaaS worker: Ubuntu's qemu-efi-aarch64 package (architecture all) at VERSION.
build_vmaas_edk2() {
  local output=$1 version=$2
  curl --fail --silent --show-error --location --retry 3 --output "$output" \
    "$UBUNTU_PORTS_URL/pool/main/e/edk2/qemu-efi-aarch64_${version}_all.deb"
}

# NICo's bmc-mock container (DANTE's vm-bmc-mock adapter in its pinned bmc-mock source), which the BMC image carries.
ensure_bmc_container() {
  local bmc_reference_file="$STATE/bmc-image-reference" bmc_archive="$STATE/bmc-image-reference.oci.tar"
  if [[ -f "$MARKERS/bmc-image-$PAYLOAD_SHA256" && -s "$bmc_archive" && -s "$bmc_archive.sha256" ]] &&
      sha256sum --check --status "$bmc_archive.sha256"; then
    return 0
  fi
  as_operator env DSX_SITE_HOST_ARCH="$OUTER_ARCH" \
    bash "$ASSETS/build-dante-bmc-image.sh" "$DANTE_HARDWARE/nico-local" "$bmc_reference_file" >&2 || return 1
  touch "$MARKERS/bmc-image-$PAYLOAD_SHA256"
}

# The catalog tag of a vmctl image: a digest of every input its build reads (the recipe, the package locks, the
# base image, the DANTE trees and pins it builds from). Paths are relative, so the tag does not depend on work_dir.
vmctl_image_tag() {
  local name=$1 file label
  local -a files values
  values=("schema=dsx-site-vmctl-image/v1" "name=$name" "arch=$OUTER_ARCH" "cloud-image=$CLOUD_IMAGE_SHA256")
  files=("$ASSETS/build-vmctl-images.sh" "$ASSETS/create-vmctl-image-artifact.py" "$ASSETS/vm-nico-node-bootstrap.service")
  case $name in
    node) files+=("$ASSETS/node-first-boot.sh" "$ASSETS/ubuntu-node.packages") ;;
    bmc)
      files+=("$DANTE_HARDWARE"/nico-local/bmc/{run-bmc.sh,first-boot.sh,vm-nico-bmc.service}
        "$DANTE_HARDWARE"/nico-local/bmc/{reset-network.sh,vm-bmc-reset-network.service}
        "$ASSETS/ubuntu-bmc.packages" "$ASSETS/build-dante-bmc-image.sh" "$ASSETS/build-bmc-image-guest.sh"
        "$ASSETS/vm-nico-bmc-reset-network.conf")
      mapfile -t -O "${#files[@]}" files < <(find "$DANTE_HARDWARE/nico-local/bmc-mock" -type f | LC_ALL=C sort)
      values+=("vmctl=$VMCTL_REVISION" "vmctl-library=$VMCTL_LIBRARY_REVISION")
      ;;
    dpu)
      files+=("$ASSETS/dpu-first-boot.sh" "$ASSETS/ubuntu-dpu.packages" "$ASSETS/debian-router.packages"
        "$ASSETS/build-dpu-image-guest.sh")
      ;;
    *) fail "unknown vmctl image: $name" ;;
  esac
  {
    printf '%s\n' "${values[@]}"
    for file in "${files[@]}"; do
      [[ -f $file ]] || fail "missing input for the $name image: $file"
      label=${file#"$ASSETS_ROOT"/}
      label=${label#"$DANTE_HARDWARE"/}
      printf '%s %s\n' "$label" "$(sha256sum <"$file" | cut -c1-64)"
    done
  } | sha256sum | cut -c1-32
}

# Build one vmctl image of the lock (node, bmc, dpu) with build-vmctl-images.sh's export mode. The artifact
# is a tar of the image archive and its SSH host public key, which import-vmctl-images.sh imports.
build_vmctl_image() {
  local output=$1 name=$2 kind work
  local -a inputs=()
  kind=$name
  # On the work disk: the image archives are gigabytes.
  work=$(as_operator mktemp -d -p "$STATE" .image-build.XXXXXX)
  case $name in
    bmc)
      ensure_bmc_container || { rm -rf -- "$work"; return 1; }
      inputs=(NICO_BMC_VIRSH_BINARY="$SOURCE/build/bin/vm-bmc-virsh" NICO_BMC_IMAGE_ARCHIVE="$STATE/bmc-image-reference.oci.tar")
      ;;
  esac
  as_operator env \
    VM_STATE_DIR="$STATE" \
    DSX_DANTE_HARDWARE_DIR="$DANTE_HARDWARE" \
    DSX_SITE_HOST_ARCH="$OUTER_ARCH" \
    DSX_SITE_IMAGE_KIND="$kind" \
    DSX_SITE_IMAGE_EXPORT_DIR="$work" \
    ${inputs[@]+"${inputs[@]}"} \
    bash "$ASSETS/build-vmctl-images.sh" >&2 || { rm -rf -- "$work"; return 1; }
  as_operator mv -- "$work/$kind-aarch64-image.tar.gz" "$work/image.tar.gz" &&
    as_operator mv -- "$work/$kind-aarch64-ssh_host_ed25519_key.pub" "$work/ssh_host_ed25519_key.pub" &&
    tar -cf "$output.pending" -C "$work" image.tar.gz ssh_host_ed25519_key.pub || { rm -rf -- "$work"; return 1; }
  rm -rf -- "$work"
  mv -f -- "$output.pending" "$output"
}

# The NVKE node OS image (csc_host_os: nvke) from its pinned source: the NVKE repository's Packer recipe
# (site/nvke/build-nvke-os-image.sh). The artifact is the installer-built qcow2.
build_nvke_os_image() {
  local output=$1 work repository commit
  # An interrupted build leaves its scratch (the clone, the installer ISO and the image) in the state directory; a new
  # build removes it first.
  find "$STATE" -mindepth 1 -maxdepth 1 -type d -name '.nvke-os-image.*' -exec rm -rf -- {} +
  repository=${NVKE_REPOSITORY:-$(python3 "$ASSETS/nvke/nvke-lock.py" "$NVKE_LOCK" "$OUTER_ARCH" field repository)}
  commit=$(python3 "$ASSETS/nvke/nvke-lock.py" "$NVKE_LOCK" "$OUTER_ARCH" field commit) || return 1
  [[ $repository == https://* ]] || { log "nvke_repository must be an HTTPS URL"; return 1; }
  # The image build's host tools, from the host's pinned snapshot: QEMU and AAVMF for the installer, the ISO tools,
  # cloud-localds, swtpm, and a C toolchain for the cgo agent build.
  local -a tools=(build-essential make git unzip curl ca-certificates python3 qemu-system-arm qemu-utils
    qemu-efi-aarch64 cloud-image-utils swtpm swtpm-tools xorriso p7zip-full dpkg-dev fakeroot socat openssh-client podman
    gnupg)
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends "${tools[@]}" >&2 ||
    { apt-get update -q >&2 && DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends "${tools[@]}" >&2; } ||
    return 1
  work=$(mktemp -d -p "$STATE" .nvke-os-image.XXXXXX) || return 1
  catalog_git clone --quiet "$repository" "$work/nvke" && fetch_commit "$work/nvke" "$commit" &&
    git -C "$work/nvke" checkout --quiet --detach "$commit" || { rm -rf -- "$work"; return 1; }
  DSX_SITE_GOPROXY="$GOPROXY_URL" DSX_SITE_GO_ROOT="$OPERATOR_HOME/.local/go" \
    bash "$ASSETS/nvke/build-nvke-os-image.sh" "$work/nvke" "$NVKE_LOCK" "$output" >&2 ||
    { rm -rf -- "$work"; return 1; }
  rm -rf -- "$work"
}

# The vmctl image nvke/node-arm64: the NVKE node OS image (from the catalog, or built from source) with the vmctl
# guest contract and the bootstrap tools (site/nvke/build-nvke-vmctl-image.sh). The artifact is a tar of the image
# archive and its SSH host public key, as build_vmctl_image writes for the other images.
build_nvke_vmctl_image() {
  local output=$1 os_tag=$2 base work
  base="$CATALOG/nvke-os-image-$os_tag.qcow2"
  catalog_get nvke-os-image "$os_tag" "$base" build_nvke_os_image
  chmod 0644 "$base"
  work=$(as_operator mktemp -d -p "$STATE" .image-build.XXXXXX) || return 1
  as_operator env \
    VM_STATE_DIR="$STATE" \
    DSX_SITE_HOST_ARCH="$OUTER_ARCH" \
    DSX_SITE_NVKE_BASE_IMAGE="$base" \
    DSX_SITE_NVKE_LOCK="$NVKE_LOCK" \
    DSX_SITE_IMAGE_EXPORT_DIR="$work" \
    bash "$ASSETS/nvke/build-nvke-vmctl-image.sh" >&2 || { rm -rf -- "$work"; return 1; }
  as_operator mv -- "$work/nvke-aarch64-image.tar.gz" "$work/image.tar.gz" &&
    as_operator mv -- "$work/nvke-aarch64-ssh_host_ed25519_key.pub" "$work/ssh_host_ed25519_key.pub" &&
    tar -cf "$output.pending" -C "$work" image.tar.gz ssh_host_ed25519_key.pub || { rm -rf -- "$work"; return 1; }
  rm -rf -- "$work"
  mv -f -- "$output.pending" "$output"
}

# Catalog tags of the two NVKE artifacts: digests of every input their builds read. The OS image's tag names the
# source pin, the build settings and the recipe; the vmctl image's tag adds the guest contract and the tools.
nvke_os_image_tag() {
  local key value
  local -a values=("schema=dsx-site-nvke-os-image/v1" "arch=$OUTER_ARCH" "repository=${NVKE_REPOSITORY:-default}")
  for key in commit variant ubuntu-release k8s-versions cpus guest-memory-mib packer-version packer-sha256; do
    value=$(python3 "$ASSETS/nvke/nvke-lock.py" "$NVKE_LOCK" "$OUTER_ARCH" field "$key") || fail "cannot read $key from the NVKE lock"
    values+=("$key=$value")
  done
  [[ -f $ASSETS/nvke/build-nvke-os-image.sh ]] || fail "missing input for the NVKE image: nvke/build-nvke-os-image.sh"
  values+=("build-nvke-os-image.sh $(sha256sum <"$ASSETS/nvke/build-nvke-os-image.sh" | cut -c1-64)")
  printf '%s\n' "${values[@]}" | sha256sum | cut -c1-32
}

nvke_vmctl_image_tag() {
  local os_tag=$1 file
  for file in nvke/nvke-node-$OUTER_ARCH.lock.json nvke/nvke-lock.py nvke/build-nvke-vmctl-image.sh \
    nvke/nvke-node-first-boot.sh vm-nico-node-bootstrap.service create-vmctl-image-artifact.py; do
    [[ -f $ASSETS/$file ]] || fail "missing input for the NVKE image: $file"
  done
  {
    printf '%s\n' "schema=dsx-site-nvke-vmctl-image/v1" "arch=$OUTER_ARCH" "os-image=$os_tag"
    for file in nvke/nvke-node-$OUTER_ARCH.lock.json nvke/nvke-lock.py nvke/build-nvke-vmctl-image.sh \
      nvke/nvke-node-first-boot.sh vm-nico-node-bootstrap.service create-vmctl-image-artifact.py; do
      printf '%s %s\n' "$file" "$(sha256sum <"$ASSETS/$file" | cut -c1-64)"
    done
  } | sha256sum | cut -c1-32
}

# The NVKE vmctl image for csc-host from the catalog, or built here. Sets NVKE_VMCTL_TAG and NVKE_VMCTL_ARTIFACT. It
# runs in the stage's own shell, so any failure stops the stage.
resolve_nvke_vmctl_image() {
  local os_tag vmctl_tag
  python3 "$ASSETS/nvke/nvke-lock.py" "$NVKE_LOCK" "$OUTER_ARCH" check || fail "invalid NVKE node image lock"
  os_tag=$(nvke_os_image_tag) || fail "could not compute the NVKE OS image tag"
  vmctl_tag=$(nvke_vmctl_image_tag "$os_tag") || fail "could not compute the NVKE vmctl image tag"
  [[ $os_tag =~ ^[0-9a-f]{32}$ && $vmctl_tag =~ ^[0-9a-f]{32}$ ]] || fail "invalid NVKE image catalog tags"
  NVKE_VMCTL_TAG=$vmctl_tag
  NVKE_VMCTL_ARTIFACT="$CATALOG/vmctl-image-nvke-$vmctl_tag.tar"
  catalog_get vmctl-image-nvke "$NVKE_VMCTL_TAG" "$NVKE_VMCTL_ARTIFACT" build_nvke_vmctl_image "$os_tag"
  chmod 0644 "$NVKE_VMCTL_ARTIFACT"
}

# The catalog name for an image archive pinned by a lock file.
lock_artifact_name() {
  case $1 in
    */rack-sim/*) echo stratumsim-rack ;;
    */ds9/*) echo stratumsim-ds9 ;;
    *) echo "image-$(basename "$1" .lock.json)" ;;
  esac
}

# The BareMetal host is a privileged Ubuntu 24.04 systemd container on its own metal node, not a VM. Its root file
# system counts against the Pod's ephemeral-storage limit, and going over it evicts the Pod, which deletes the
# simulator. So everything large goes on the work disk: the vmctl state already does, and these bind mounts take
# the Go and podman caches, the container images and apt's large temporary files. They last as long as the
# container, which is the simulator's whole life: a BareMetal simulator never reboots, resets or snapshots.
readonly BAREMETAL_HOST="$WORK_DIR/host"

bind_work_disk() {
  local target=$1 owner=$2 mode=$3 source="$BAREMETAL_HOST$1"
  mountpoint -q "$target" && return 0
  install -d -m "$mode" -o "$owner" -g "$owner" "$source"
  # Keep whatever the image or the platform already put there.
  [[ ! -d $target ]] || cp -a "$target/." "$source/"
  install -d -m "$mode" -o "$owner" -g "$owner" "$target"
  mount --bind "$source" "$target"
}

stage_baremetal_host() {
  local device gid name
  [[ -c /dev/kvm ]] || fail "/dev/kvm is unavailable"
  mkdir -p "$ROOT" "$MARKERS" "$CATALOG" "$OUTPUTS"
  if [[ $HOST_KIND == container ]]; then
    bind_work_disk "$OPERATOR_HOME/.local" "$OPERATOR" 0755
    bind_work_disk "$OPERATOR_HOME/.cache" "$OPERATOR" 0700
    bind_work_disk "$OPERATOR_HOME/go" "$OPERATOR" 0755
    bind_work_disk /var/lib/containers root 0700
    bind_work_disk /var/tmp root 1777
  fi
  # The node's devices are group-owned by the node's kvm group, which has no name in the image (gid 107 on
  # the metal nodes). Name it kvm before apt runs, so no package's system group takes that gid, and give the
  # operator the group: without udev in the container there is no uaccess ACL for vm host setup to keep.
  gid=$(stat -c %g /dev/kvm)
  [[ $gid =~ ^[1-9][0-9]*$ ]] || fail "/dev/kvm is not group-owned"
  for device in /dev/kvm /dev/vhost-net /dev/vhost-vsock; do
    [[ -c $device && $(stat -c %g "$device") == "$gid" ]] || fail "$device is not group $gid"
    (( (8#$(stat -c %a "$device") & 8#060) == 8#060 )) || fail "$device is not group read-write"
  done
  name=$(getent group "$gid" | cut -d: -f1) || name=
  if [[ -z $name ]]; then
    if getent group kvm >/dev/null; then groupmod -g "$gid" kvm; else groupadd --system -g "$gid" kvm; fi
  elif [[ $name != kvm ]]; then
    fail "/dev/kvm's group $gid is $name in the image, not kvm"
  fi
  id -nG "$OPERATOR" | tr ' ' '\n' | grep -qx kvm || usermod -a -G kvm "$OPERATOR"
  log "BareMetal host: work-disk bind mounts and the kvm group ($gid) for $OPERATOR"
}

# The node's kernel and modules are the host's (Amazon Linux 2023), shared with the node. Load only what vmctl
# opens directly; the rest (bridge, veth, macvlan, netfilter) loads on demand. The node runs br_netfilter for
# Kubernetes, which would pass this host's bridged guest traffic through iptables; the outer VM never did that,
# so turn it off in this host's own network namespace.
stage_baremetal_kernel() {
  local key
  local module
  # In a host container the host loads these (host-container.sh); the container's kmod may not read its index.
  # A module is present when it is loaded, built into the kernel (tun often is), or loadable here.
  for module in vhost_vsock vhost_net tun; do
    [[ -d /sys/module/$module ]] && continue
    grep -q "/$module.ko" "/lib/modules/$(uname -r)/modules.builtin" 2>/dev/null && continue
    modprobe "$module" || fail "could not load the VM device module $module"
  done
  for key in bridge-nf-call-iptables bridge-nf-call-ip6tables bridge-nf-call-arptables; do
    [[ ! -e /proc/sys/net/bridge/$key ]] || sysctl -qw "net.bridge.$key=0"
  done
}

operator_manager_ready() {
  local pid gid
  gid=$(getent group kvm | cut -d: -f3)
  pid=$(systemctl show --property MainPID --value "user@$OPERATOR_UID.service")
  [[ $pid =~ ^[1-9][0-9]*$ ]] || return 1
  grep -E '^Groups:' "/proc/$pid/status" | tr ' \t' '\n\n' | grep -qx "$gid" || return 1
  [[ -S /run/user/$OPERATOR_UID/bus ]]
}

# The operator's user manager starts the vm daemon and its QEMUs, so it must carry the kvm group, and
# systemctl --user needs its session bus (dbus-user-session). An earlier SSH login may have started it before
# either was in place: restart it then.
start_operator_manager() {
  local restarted=
  systemctl start "user@$OPERATOR_UID.service"
  for _ in {1..10}; do
    operator_manager_ready && return 0
    if [[ -z $restarted ]]; then
      systemctl restart "user@$OPERATOR_UID.service" || true
      restarted=1
    fi
    sleep 3
  done
  fail "the operator's user manager has no kvm group or session bus"
}

# True when every lock entry is installed at its version, directly or as a versioned virtual package.
outer_packages_installed() {
  local entry name version installed provides
  # ", name (= version), ..." per package: the leading ", " anchors whole names.
  provides=$(dpkg-query -W -f '${db:Status-Status} ${Provides}\n' 2>/dev/null | grep -E '^installed ' | sed 's/^installed /, /') || true
  for entry in "$@"; do
    name=${entry%%=*} version=${entry#*=}
    installed=$(dpkg-query -W -f '${db:Status-Status} ${Version}' "$name" 2>/dev/null) || installed=
    [[ $installed == "installed $version" ]] && continue
    grep -qF ", $name (= $version)" <<<"$provides" || return 1
  done
}

# Selects the outer host's snapshot and package locks from its os-release ID and VERSION_CODENAME: OUTER_SNAPSHOT,
# OUTER_PACKAGE_LOCK and OUTER_BAREMETAL_LOCK. dsx-site runs on Ubuntu 24.04 (noble) only. Only Ubuntu qualifies: a
# derivative can share Ubuntu's codename, but not its apt sources. The lock's apparmor provides the AppArmor 4.0 policy
# ABI that vm host setup requires while unprivileged user namespaces are restricted.
select_outer_release() {
  local id=$1 codename=$2
  [[ $id == ubuntu ]] || codename=
  case $codename in
    noble)
      OUTER_SNAPSHOT=$UBUNTU_NOBLE_SNAPSHOT
      OUTER_PACKAGE_LOCK="$ASSETS/ubuntu-outer-noble.packages"
      OUTER_BAREMETAL_LOCK="$ASSETS/ubuntu-outer-baremetal-noble.packages" ;;
    *) fail "the outer host runs '${id:-unknown} ${2:-unknown}'; dsx-site needs Ubuntu 24.04 (noble)" ;;
  esac
}

# The apt source for the release's snapshot. The snapshot service serves amd64 and arm64 (ports) alike under
# ubuntu/<timestamp>/. No backports suite: no pin comes from it, and apt never selects it unasked.
outer_apt_sources() {
  local codename=$1
  cat <<EOF
Types: deb
URIs: $UBUNTU_SNAPSHOT_URL/$OUTER_SNAPSHOT/
Suites: $codename $codename-updates $codename-security
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
EOF
}

stage_host_prerequisites() {
  local actual_arch codename id package
  local -a packages=()
  actual_arch=$(dpkg --print-architecture)
  [[ $actual_arch == "$OUTER_ARCH" ]] || fail "expected $OUTER_ARCH outer host, found $actual_arch"
  # shellcheck disable=SC1091 # the host's release file
  id=$(. /etc/os-release && printf '%s' "${ID:-}")
  # shellcheck disable=SC1091
  codename=$(. /etc/os-release && printf '%s' "${VERSION_CODENAME:-}")
  select_outer_release "$id" "$codename"
  export DEBIAN_FRONTEND=noninteractive
  outer_apt_sources "$codename" >/etc/apt/sources.list.d/ubuntu.sources
  rm -f /etc/apt/sources.list
  # Bound mirror fetches: a stalled transfer otherwise hangs apt until the bringup timeout.
  cat >/etc/apt/apt.conf.d/80-dsx-bounded-fetch <<'EOF'
Acquire::Retries "3";
Acquire::http::Timeout "20";
Acquire::https::Timeout "20";
Acquire::Languages "none";
Acquire::IndexTargets::deb::CNF::DefaultEnabled "false";
Acquire::IndexTargets::deb::DEP-11::DefaultEnabled "false";
EOF
  [[ -f $OUTER_PACKAGE_LOCK && ! -L $OUTER_PACKAGE_LOCK ]] || fail "outer package lock is missing"
  # What the BareMetal container image lacks of Ubuntu's cloud image: python3, ping, busybox, the D-Bus user session,
  # cpio, and the C toolchain the native devices build with.
  [[ -f $OUTER_BAREMETAL_LOCK && ! -L $OUTER_BAREMETAL_LOCK ]] || fail "BareMetal package lock is missing"
  while IFS= read -r package; do
    [[ $package =~ ^[a-z0-9][a-z0-9+.-]*=[A-Za-z0-9][A-Za-z0-9.+:~_-]*$ ]] || \
      fail "invalid outer package lock entry: $package"
    packages+=("$package")
  done < <(cat "$OUTER_PACKAGE_LOCK" "$OUTER_BAREMETAL_LOCK")
  ((${#packages[@]} > 0)) || fail "outer package lock is empty"
  # A host with the lock preinstalled skips apt; install only what a stock host lacks.
  if outer_packages_installed "${packages[@]}"; then
    log "outer host packages already installed at the locked versions"
  else
    apt-get update -q
    # The pins may be older than what a base image already carries: install them exactly.
    apt-get install -y -q --no-install-recommends --allow-downgrades "${packages[@]}"
  fi
  # The container has no AppArmor: swtpm and QEMU run unconfined.
  stage_baremetal_kernel
  command -v sudo >/dev/null || fail "sudo is required"
  [[ -c /dev/kvm ]] || fail "/dev/kvm is unavailable"
  loginctl enable-linger "$OPERATOR"
  start_operator_manager
}

stage_credentials() {
  local password previous_umask
  install -d -m 0700 -o "$OPERATOR" -g "$OPERATOR" "$RUNTIME_SECRETS"
  # Only the credential files need the owner-only umask. Later stages (the InfraSim build) must make files the
  # operator can read.
  previous_umask=$(umask)
  umask 077
  # The Redfish password: supplied as an input, or generated for this simulator.
  if [[ -s "$INPUTS_DIR/redfish-password" ]]; then
    password=$(<"$INPUTS_DIR/redfish-password")
  elif [[ -s "$REDFISH_PASSWORD" ]]; then
    password=$(<"$REDFISH_PASSWORD")
  else
    password=$(openssl rand -hex 32)
    log "no Redfish password input; generated one for this simulator"
  fi
  [[ $password =~ ^[0-9A-Fa-f]{64}$ ]] || fail "Redfish password must be 64 hexadecimal characters"
  printf '%s\n' "$password" >"$REDFISH_PASSWORD"
  printf 'user = "root:%s"\n' "$password" >"$REDFISH_CURL_CONFIG"
  chown "$OPERATOR:$OPERATOR" "$REDFISH_PASSWORD" "$REDFISH_CURL_CONFIG"
  chmod 0600 "$REDFISH_PASSWORD" "$REDFISH_CURL_CONFIG"
  unset password
  umask "$previous_umask"
}

cleanup_runtime_credentials() {
  remove_tpm_ca_key
}

# Print a failed VM's QEMU errors with the bring-up log: this host is gone once the simulator is replaced.
report_vm_start_logs() {
  local log
  while IFS= read -r -d '' log; do
    printf -- '--- %s\n' "$log" >&2
    tail -n 20 -- "$log" >&2
  done < <(find "/run/user/$OPERATOR_UID/vm" -name qemu.log -size +0 -print0 2>/dev/null)
  as_operator journalctl --user -u vm-daemon.service -n 60 --no-pager >&2 || true
}

stage_source() {
  # The local copy is named by its catalog tag, so a pin change never reuses another revision's archive.
  local tag="vmctl-$VMCTL_TAG-library-$VMCTL_LIBRARY_TAG"
  local vm_source_archive="$CATALOG/vm-source-$tag.tar.gz" vm_source="pinned VM source"
  # The pins are "pinned"; a build from the revision settings is named by them.
  if [[ $VMCTL_REVISION != "$PINNED_VMCTL" && $VMCTL_LIBRARY_REVISION != "$PINNED_VMCTL_LIBRARY" ]]; then
    vm_source="VM source of vmctl_revision and vmctl_library_revision"
  elif [[ $VMCTL_REVISION != "$PINNED_VMCTL" ]]; then
    vm_source="VM source of vmctl_revision"
  elif [[ $VMCTL_LIBRARY_REVISION != "$PINNED_VMCTL_LIBRARY" ]]; then
    vm_source="VM source of vmctl_library_revision"
  fi
  if [[ -f "$MARKERS/source-$PAYLOAD_SHA256" && -f "$SOURCE/go.mod" ]]; then
    log "using existing $vm_source"
  else
    catalog_get vm-source "$tag" "$vm_source_archive" build_vm_source
    # The reference digest is the one of the pins' VM source.
    if [[ $vm_source == "pinned VM source" ]] &&
      ! printf '%s  %s\n' "$PINNED_VM_SOURCE_SHA256" "$vm_source_archive" | sha256sum --check --status; then
      log "VM source archive digest differs from the dsx-site reference ($PINNED_VM_SOURCE_SHA256); continuing"
    fi
    rm -rf -- "$SOURCE"
    mkdir -p "$SOURCE"
    tar -xzf "$vm_source_archive" -C "$SOURCE" --no-same-owner
    grep -q 'module github.com/NVIDIA/vmctl' "$SOURCE/go.mod" || \
      fail "$vm_source is invalid"
    # The DPF DPUs get the stock BFB from their BMCs over vmctl-library's BlueField-3 RShim device.
    [[ -f "$SOURCE/devices/rshim/go.mod" ]] || fail "$vm_source has no RShim device"
    # The BMC shim accepts the virsh forms DANTE's vm-bmc-mock adapter sends (vmctl #330): live dumpxml, update-device.
    grep -q '"update-device"' "$SOURCE/library/bmc/shims/virsh/internal/client.go" || \
      fail "$vm_source predates vmctl #330"
    # Each stack has its own guest SSH key (vmctl #329); the DPF DPUs authorize their stacks' keys (vm stack identity).
    grep -q 'func (c \*CLI) stackIdentity' "$SOURCE/internal/cli/stack.go" || \
      fail "$vm_source predates vmctl #334"
    # The host BMCs force a GracefulRestart that their host ignores (vmctl #336, VM_BMC_GRACEFUL_RESTART_FORCE_AFTER).
    grep -q 'VM_BMC_GRACEFUL_RESTART_FORCE_AFTER' "$SOURCE/library/bmc/shims/virsh/internal/restart.go" 2>/dev/null || \
      fail "$vm_source predates vmctl #336"
    # The BMC shim arms a one-shot network boot (vmctl #308), which DPU and host reprovisioning need.
    grep -q 'boot-once-network' "$SOURCE/library/bmc/shims/virsh/internal/client.go" || \
      fail "$vm_source predates vmctl #308"
    # DPUs set netboot.protocols [http] (vmctl #309): UEFI HTTP boot only, as BlueField firmware does; hosts keep PXE.
    grep -q 'NetbootProtocolHTTP' "$SOURCE/internal/domain/machine.go" || \
      fail "$vm_source predates vmctl #309"
    # The hosts set tpm: {} (vmctl #310): a persistent swtpm TPM 2.0 signed by the CA in $STATE/tpm-ca.
    grep -q 'func manufactureTPM' "$SOURCE/internal/clients/qemu/tpm.go" 2>/dev/null || \
      fail "$vm_source predates vmctl #310"
    touch "$MARKERS/source-$PAYLOAD_SHA256"
    log "staged the $vm_source ($(sed -n 's/^- vmctl `\([0-9a-f]\{12\}\).*/vmctl \1/p' "$SOURCE/VM-SOURCE.md"))"
  fi

  if [[ -f "$MARKERS/dante-hardware-$PAYLOAD_SHA256" && -x "$DANTE_HARDWARE/nico-local/bmc/run-bmc.sh" ]]; then
    log "using existing DANTE hardware assets"
  else
    # DANTE's own nico-local tree (its BMC runtime: run-bmc.sh, first boot and unit, and the vm-bmc-mock adapter),
    # staged with this run's assets and used unpatched. The BMCs run in run-bmc.sh's standalone mode, which the stack
    # selects (BMC_REDFISH_AUTH, BMC_TLS_CERTIFICATE=self-signed). The site starts its own stacks
    # (start-dsx-site-stacks.sh); the node image's first boot hook is the site's (node-first-boot.sh).
    [[ -x "$DANTE_ASSETS/nico-local/bmc/run-bmc.sh" && ! -L "$DANTE_ASSETS/nico-local" ]] || \
      fail "the staged assets lack DANTE's nico-local tree"
    rm -rf -- "$DANTE_HARDWARE"
    mkdir -p "$DANTE_HARDWARE"
    cp -R --no-preserve=ownership -- "$DANTE_ASSETS/nico-local" "$DANTE_HARDWARE/nico-local"
    # Either form of run-bmc.sh works: Redfish authentication and the self-signed certificate selected by the
    # stack's BMC_REDFISH_AUTH and BMC_TLS_CERTIFICATE, or always on (the stack's settings are then unused).
    grep -q -- '--redfish-auth' "$DANTE_HARDWARE/nico-local/bmc/run-bmc.sh" &&
      grep -q -- '--cert-path' "$DANTE_HARDWARE/nico-local/bmc/run-bmc.sh" ||
      fail "DANTE's run-bmc.sh cannot run a BMC with Redfish authentication and its own certificate"
    install -D -m 0755 "$ASSETS/node-first-boot.sh" "$DANTE_HARDWARE/nico-local/node/first-boot.sh"
    rm -f -- "$DANTE_HARDWARE/nico-local/bmc/Image.pkr.hcl"
    sh -n "$DANTE_HARDWARE/nico-local/bmc/run-bmc.sh"
    touch "$MARKERS/dante-hardware-$PAYLOAD_SHA256"
    log "staged DANTE's nico-local hardware assets"
  fi

  chown -R "$OPERATOR:$OPERATOR" "$ROOT/source"
}

stage_tools_and_runtime() {
  local temporary
  if [[ ! -x "$OPERATOR_HOME/.local/go/bin/go" ]]; then
    temporary=$(mktemp -d)
    curl --fail --location --show-error --silent --retry 3 --output "$temporary/go.zip" \
      "$GOPROXY_URL/golang.org/toolchain/@v/v0.0.1-go${GO_VERSION}.linux-${OUTER_ARCH}.zip"
    printf '%s  %s\n' "$GO_SHA256" "$temporary/go.zip" | sha256sum --check --status || \
      fail "Go archive checksum mismatch"
    mkdir -p "$OPERATOR_HOME/.local"
    unzip -q "$temporary/go.zip" -d "$temporary/extracted"
    mv "$temporary/extracted/golang.org/toolchain@v0.0.1-go${GO_VERSION}.linux-${OUTER_ARCH}" \
      "$OPERATOR_HOME/.local/go"
    chown -R "$OPERATOR:$OPERATOR" "$OPERATOR_HOME/.local/go"
    rm -rf -- "$temporary"
  fi
  mkdir -p "$STATE" "$ROOT/bin" "$OPERATOR_HOME/src" "$OPERATOR_HOME/.local/state"
  chown -R "$OPERATOR:$OPERATOR" "$STATE" "$ROOT/bin" "$OPERATOR_HOME/src" "$OPERATOR_HOME/.local"
  # vm shell, vm cp and the daemon's SSH readiness probes verify guest host keys against the state directory's
  # ssh/identity.known_hosts, which setup-dante-hardware-network.sh and rotate-dsx-guest-host-keys.sh maintain.
  # vmctl turns this on only through .vm.cfg (found from --state-dir).
  # The DPU BMC guests can keep the vm daemon's state lock busy for longer than the 5 s default wait of a vm command,
  # which then fails with "state database is busy". The daemon reads the wait when it starts, so it is written here,
  # before vm setup starts the daemon and this stage restarts it.
  # A BMC inserts virtual media of up to 8 GiB (an OS installer of over 4 GiB, as a CSC host reimage mounts) and
  # gives one import 15 minutes: download, upload and insert (vmctl #377 and later).
  printf 'ssh:\n  strict-host-key-checking: true\nvirtual-media:\n  max-upload-mib: 8192\ntimeouts:\n  database-lock: 120s\n  virtual-media-import: 15m\n' |
    install -m 0644 -o "$OPERATOR" -g "$OPERATOR" /dev/stdin "$STATE/.vm.cfg"
  ln -sfn "$SOURCE" "$OPERATOR_HOME/src/dante-vm"
  ln -sfn "$DANTE_HARDWARE" "$OPERATOR_HOME/src/dante-nico-vm"
  for helper in configure-dsx-guest-network.sh configure-dsx-site-network.sh \
    configure-dsx-site-egress.sh exercise-dsx-pxe-fixture.sh dsx-site-health-check.sh \
    check-dsx-new-hardware-contracts.sh check-dsx-host-ssh-auth.sh \
    start-dsx-bmc-services.sh capture-dsx-bmc-certificates.sh configure-dsx-bmc-auth.sh dsx-redfish-curl.sh \
    setup-dante-hardware-network.sh rotate-dsx-guest-host-keys.sh \
    validate-dsx-redfish-restart.sh stitch-dsx-admin-vni.sh; do
    ln -sfn "$ASSETS/$helper" "$OPERATOR_HOME/$helper"
  done
  cat >"$ROOT/bin/vm" <<EOF
#!/usr/bin/env bash
exec '$SOURCE/build/bin/vm' --state-dir '$STATE' "\$@"
EOF
  chmod 0755 "$ROOT/bin/vm"
  ln -sfn "$ROOT/bin/vm" "$OPERATOR_HOME/vm"

  if [[ ! -f "$MARKERS/runtime-$PAYLOAD_SHA256" ]]; then
    as_operator bash -c "cd '$SOURCE' && mkdir -p build/bin && CGO_ENABLED=0 go build -trimpath -o build/bin/vm ./cmd/vm && GOOS=linux GOARCH=$OUTER_ARCH CGO_ENABLED=0 go build -trimpath -o build/bin/vm-bmc-virsh ./library/bmc/shims/virsh/cmd/vm-bmc-virsh"
    # BMC guests match the host architecture.
    file "$SOURCE/build/bin/vm-bmc-virsh" | grep -q 'ARM aarch64'
    # vm host setup reloads udev for its device ACL rule, which the container cannot (it has no udev); the
    # operator opens the devices through the kvm group instead (stage_baremetal_host), and the modules are loaded.
    as_operator test -r /dev/kvm -a -w /dev/kvm -a -r /dev/vhost-vsock -a -w /dev/vhost-vsock ||
      fail "the operator cannot open /dev/kvm and /dev/vhost-vsock"
    stage_native_devices
    as_operator "$ROOT/bin/vm" setup
    # vmctl's daemon builds the native devices' Go modules through the configured Go proxy.
    local dropin="$OPERATOR_HOME/.config/systemd/user/vm-daemon.service.d"
    install -d -m 0755 -o "$OPERATOR" -g "$OPERATOR" "$OPERATOR_HOME/.config" "$OPERATOR_HOME/.config/systemd" \
      "$OPERATOR_HOME/.config/systemd/user" "$dropin"
    printf '[Service]\nEnvironment=GOPROXY=%s\n' \
      "$GOPROXY_URL" | install -m 0644 -o "$OPERATOR" -g "$OPERATOR" /dev/stdin "$dropin/10-dsx-site-go.conf"
    as_operator systemctl --user daemon-reload
    as_operator systemctl --user restart vm-daemon.service
    # vmctl's generic doctor still requires Packer even when every image is
    # pre-imported and the stack has no build recipes. Validate the runtime
    # facilities that this hardware-only site uses instead.
    [[ -c /dev/kvm && -c /dev/vhost-vsock ]] || fail "required VM devices are unavailable"
    as_operator systemctl --user is-active --quiet vm-daemon.service
    as_operator test -S "/run/user/$OPERATOR_UID/vm/daemon.sock"
    for executable in qemu-system-aarch64 qemu-img ssh scp ip unshare nsenter; do
      command -v "$executable" >/dev/null || fail "required executable is unavailable: $executable"
    done
    touch "$MARKERS/runtime-$PAYLOAD_SHA256"
  fi
}

# One native-device input (dsx-site-native-devices/v2 lock) from the catalog, tagged by its inputs: the native QEMU by
# vmctl's build ID (BUILD_ID), the mlx5 option ROM by the vmctl-library revision whose mlx5 device embeds it. The
# lock's reference digest is checked, and a differing build is logged.
# fetch_native_input KEY OUTPUT [BUILD_ID]
fetch_native_input() {
  local key=$1 output=$2 want builder tag pinned
  want=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]]["sha256"])' "$NATIVE_DEVICES_LOCK" "$key")
  [[ $want =~ ^[0-9a-f]{64}$ ]] || fail "invalid $key SHA-256"
  case $key in
    nativeQemu)
      builder=build_native_qemu
      tag=$3 pinned=$PINNED_VMCTL
      [[ $VMCTL_REVISION == "$PINNED_VMCTL" ]] || pinned=""
      ;;
    mlx5OptionRom)
      builder=build_mlx5_rom
      tag="vmctl-library-$VMCTL_LIBRARY_TAG" pinned=$PINNED_VMCTL_LIBRARY
      [[ $VMCTL_LIBRARY_REVISION == "$PINNED_VMCTL_LIBRARY" ]] || pinned=""
      ;;
    rshimLoader)
      builder=build_rshim_loader
      tag="vmctl-library-$VMCTL_LIBRARY_TAG" pinned=$PINNED_VMCTL_LIBRARY
      [[ $VMCTL_LIBRARY_REVISION == "$PINNED_VMCTL_LIBRARY" ]] || pinned=""
      ;;
    *) fail "unknown native-device input: $key" ;;
  esac
  [[ $tag =~ ^[A-Za-z0-9_.-]+$ ]] || fail "invalid $key catalog tag"
  catalog_get "native-$key" "$tag" "$CATALOG/native-$key-$tag" "$builder"
  cp -f -- "$CATALOG/native-$key-$tag" "$output"
  # The reference digests are the ones of the pins' builds: a build from another commit has none to compare with.
  [[ -z $pinned ]] || printf '%s  %s\n' "$want" "$output" | sha256sum --check --status ||
    log "$key digest differs from the dsx-site reference ($want); continuing"
}

# vmctl's native QEMU, its device Go and the mlx5 host function's UEFI ROM, prebuilt so that a run does not fetch
# their upstream sources.
stage_native_devices() {
  local build_id want_build temporary
  [[ -f $NATIVE_DEVICES_LOCK ]] || fail "no native-device lock for $OUTER_ARCH"
  want_build=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["nativeQemu"]["buildId"])' "$NATIVE_DEVICES_LOCK")
  build_id=$(as_operator sudo -n "$SOURCE/build/bin/vm" host setup --native-devices --skip-deps --user-id "$OPERATOR_UID" |
    sed -n 's/^Native QEMU: .* (build \([0-9a-f]\{64\}\))$/\1/p')
  # vmctl derives the build ID from its QEMU source and names the installed QEMU by it, so the ID is the catalog tag.
  # The lock's build ID applies to the pinned vmctl only; another vmctl commit brings its own build.
  [[ -n $build_id && ( $VMCTL_REVISION != "$PINNED_VMCTL" || $build_id == "$want_build" ) ]] ||
    fail "the pinned native QEMU ($want_build) does not match this vmctl's build (${build_id:-unknown})"
  if [[ ! -d $VM_NATIVE_QEMU_ROOT/$build_id ]]; then
    temporary=$(mktemp -d)
    fetch_native_input nativeQemu "$temporary/native-qemu.tar.gz" "$build_id"
    install -d -m 0755 "$VM_NATIVE_QEMU_ROOT"
    rm -rf -- "$VM_NATIVE_QEMU_ROOT/.dsx-site-$build_id"
    mkdir -m 0755 "$VM_NATIVE_QEMU_ROOT/.dsx-site-$build_id"
    tar -xzf "$temporary/native-qemu.tar.gz" -C "$VM_NATIVE_QEMU_ROOT/.dsx-site-$build_id" --no-same-owner
    mv -- "$VM_NATIVE_QEMU_ROOT/.dsx-site-$build_id" "$VM_NATIVE_QEMU_ROOT/$build_id"
    rm -rf -- "$temporary"
  fi
  # The operator's vm daemon reads the runtime's manifest (vmctl-runtime.json) and runs its QEMU. Root built or
  # extracted it under the caller's umask, which can be restrictive.
  chmod -R u=rwX,go=rX -- "$VM_NATIVE_QEMU_ROOT/$build_id"
  # The same Go release dsx-site installs from the Go proxy; vmctl verifies its version.
  if [[ ! -d $VM_GO_ROOT/$GO_VERSION ]]; then
    # A staging copy an interrupted run left would make cp nest go/go.
    rm -rf -- "$VM_GO_ROOT/.dsx-site-$GO_VERSION"
    install -d -m 0755 "$VM_GO_ROOT/.dsx-site-$GO_VERSION"
    cp -a "$OPERATOR_HOME/.local/go" "$VM_GO_ROOT/.dsx-site-$GO_VERSION/go"
    chown -R root:root "$VM_GO_ROOT/.dsx-site-$GO_VERSION"
    mv -- "$VM_GO_ROOT/.dsx-site-$GO_VERSION" "$VM_GO_ROOT/$GO_VERSION"
  fi
  # The caller's umask can be restrictive; the operator builds devices with this Go.
  chmod -R u=rwX,go=rX -- "$VM_GO_ROOT/$GO_VERSION"
  # The mlx5 device embeds the host function's iPXE UEFI driver at build time.
  fetch_native_input mlx5OptionRom "$ROOT/15b3a2dc.efirom"
  install -D -m 0644 -o "$OPERATOR" -g "$OPERATOR" "$ROOT/15b3a2dc.efirom" \
    "$SOURCE/devices/mlx5/shared/optionrom/rom/15b3a2dc/15b3a2dc.efirom"
  # The RShim device embeds its ARM64 EFI loader at build time.
  fetch_native_input rshimLoader "$ROOT/bootaa64.efi"
  install -D -m 0644 -o "$OPERATOR" -g "$OPERATOR" "$ROOT/bootaa64.efi" \
    "$SOURCE/devices/rshim/bootmedia/loader/build/bootaa64.efi"
  # Activate them as vm host setup would (it cannot run here; see stage_tools_and_runtime).
  ln -sfn "$build_id" "$VM_NATIVE_QEMU_ROOT/current"
  ln -sfn "$GO_VERSION" "$VM_GO_ROOT/current"
  log "staged vmctl's native QEMU ($build_id), device Go toolchain, mlx5 option ROM and RShim loader"
}

# The BMC guests run NICo's bmc-mock container under this reference; the BMC image carries it (build_vmctl_image).
stage_images() {
  install -m 0644 -o "$OPERATOR" -g "$OPERATOR" /dev/stdin "$STATE/bmc-image-reference" <<<'localhost/nico/bmc-mock:dsx-site'
  log "BMC container reference: localhost/nico/bmc-mock:dsx-site"
}

# DANTE's topology: hosts behind their DPUs on blank disks, blank DPF DPUs (DPF installs the stock BFB over RShim)
# and a fabric router.
# Every image of the lock comes from the catalog, tagged by its build inputs, or is built and published here; the
# resolved list ($STATE/vmctl-images.json) is what import-vmctl-images.sh imports during the topology stage. The
# blank host and DPU disks are created here.
stage_dante_topology_images() {
  local resolved="$STATE/vmctl-images.json" name tag vmctl_tag artifact entry entries=""
  local -a lock_entries
  [[ -f $VMCTL_IMAGE_LOCK && ! -L $VMCTL_IMAGE_LOCK ]] || fail "vmctl image lock is missing"
  if [[ -f "$MARKERS/dante-topology-images-$PAYLOAD_SHA256" && -s $resolved ]]; then
    log "using existing DANTE-topology images"
    return
  fi
  # Read the lock first: the builds below run commands (ssh) that would consume a loop's standard input.
  mapfile -t lock_entries < <(python3 - "$VMCTL_IMAGE_LOCK" "$OUTER_ARCH" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
if data.get("schema") != "dsx-site-vmctl-images/v2" or data.get("architecture") != sys.argv[2]:
    raise SystemExit("vmctl image lock schema or architecture mismatch")
expected = {"node": "nico-local/node-arm64", "bmc": "nico-local/bmc", "dpu": "nico-local/dpu-arm64"}
images = data.get("images")
if not isinstance(images, dict) or set(images) != set(expected):
    raise SystemExit("vmctl image lock must name exactly node, bmc and dpu")
for name, tag in expected.items():
    if images[name].get("tag") != tag:
        raise SystemExit(f"unexpected {name} tag")
    print(name, tag, sep="\t")
PY
  )
  ((${#lock_entries[@]} == 3)) || fail "could not read the vmctl image lock"
  for entry in "${lock_entries[@]}"; do
    IFS=$'\t' read -r name vmctl_tag <<<"$entry"
    tag=$(vmctl_image_tag "$name")
    artifact="$CATALOG/vmctl-image-$name-$tag.tar"
    catalog_get "vmctl-image-$name" "$tag" "$artifact" build_vmctl_image "$name"
    chmod 0644 "$artifact"
    entries+="$name"$'\t'"$vmctl_tag"$'\t'"$tag"$'\t'"$artifact"$'\n'
  done
  # csc_host_os: nvke adds csc-host's NVKE node image.
  if [[ $CSC_HOST_OS == nvke ]]; then
    resolve_nvke_vmctl_image
    entries+="nvke"$'\t'"nvke/node-$OUTER_ARCH"$'\t'"$NVKE_VMCTL_TAG"$'\t'"$NVKE_VMCTL_ARTIFACT"$'\n'
  fi
  printf '%s' "$entries" | python3 -c '
import json, sys
images = {}
for line in sys.stdin.read().splitlines():
    name, tag, catalog_tag, artifact = line.split("\t")
    images[name] = {"tag": tag, "catalogTag": catalog_tag, "artifact": artifact}
print(json.dumps({"schema": "dsx-site-vmctl-images-resolved/v1", "architecture": sys.argv[1], "images": images},
                 indent=2, sort_keys=True))' "$OUTER_ARCH" | install -m 0644 -o "$OPERATOR" -g "$OPERATOR" /dev/stdin "$resolved"
  as_operator env \
    VM_BIN="$ROOT/bin/vm" \
    VM_STATE_DIR="$STATE" \
    DSX_DANTE_HARDWARE_DIR="$DANTE_HARDWARE" \
    DSX_SITE_HOST_ARCH="$OUTER_ARCH" \
    DSX_SITE_IMAGE_KIND=blank \
    bash "$ASSETS/build-vmctl-images.sh"
  touch "$MARKERS/dante-topology-images-$PAYLOAD_SHA256"
  log "prepared the DANTE-topology images (node, bmc, dpu from the catalog; blank host and DPU)"
}

# The TPM manufacturer: every simulator mints its own host TPMs (unique EKs and NICo machine IDs, as on real
# hardware), signed by the CA in $STATE/tpm-ca that vmctl's swtpm-localca uses. With both a tpm_ca_key_file and a
# tpm_ca_cert_file, that CA is the caller's, so site configs can trust one CA everywhere: its signing key stays only
# until the hosts have their TPMs. vmctl accepts only a regular signkey.pem file (not a symlink), so the key is a
# 0600 file of the operator's. Otherwise the simulator makes its own CA once and keeps it with its state. Either way
# the CA certificate is published to $OUTPUTS/tpm-ca.

# A supplied CA has no root certificate here (stage_tpm_ca removes it); the simulator's own CA keeps its key.
remove_tpm_ca_key() {
  local key="$STATE/tpm-ca/signkey.pem"
  if [[ -f $key && ! -e "$STATE/tpm-ca/swtpm-localca-rootca-cert.pem" ]]; then
    shred -u -- "$key" 2>/dev/null || rm -f -- "$key"
  fi
}

# A root CA and an issuing CA in swtpm-localca's layout. The root's private key is not kept.
make_tpm_ca() {
  local ca=$1 work
  work=$(mktemp -d)
  openssl genpkey -quiet -algorithm RSA -pkeyopt rsa_keygen_bits:3072 -out "$work/root.key"
  openssl req -x509 -new -key "$work/root.key" -subj "/CN=dsx-site TPM manufacturer root CA" -days 10950 \
    -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign \
    -out "$work/root.pem"
  openssl genpkey -quiet -algorithm RSA -pkeyopt rsa_keygen_bits:3072 -out "$work/signkey.pem"
  openssl req -new -key "$work/signkey.pem" -subj "/CN=dsx-site TPM manufacturer issuing CA" -out "$work/issuer.csr"
  printf 'basicConstraints=critical,CA:TRUE,pathlen:0\nkeyUsage=critical,keyCertSign,cRLSign\n' >"$work/issuer.ext"
  openssl x509 -req -in "$work/issuer.csr" -CA "$work/root.pem" -CAkey "$work/root.key" -CAcreateserial \
    -days 10950 -extfile "$work/issuer.ext" -out "$work/issuercert.pem" 2>/dev/null
  install -m 0644 -o "$OPERATOR" -g "$OPERATOR" "$work/root.pem" "$ca/swtpm-localca-rootca-cert.pem"
  install -m 0600 -o "$OPERATOR" -g "$OPERATOR" "$work/signkey.pem" "$ca/signkey.pem"
  install -m 0644 -o "$OPERATOR" -g "$OPERATOR" "$work/issuercert.pem" "$ca/issuercert.pem"
  rm -rf -- "$work"
}

publish_tpm_ca() {
  install -d -m 0755 "$OUTPUTS/tpm-ca"
  install -m 0644 "$STATE/tpm-ca/issuercert.pem" "$OUTPUTS/tpm-ca/issuercert.pem"
  if [[ -f "$STATE/tpm-ca/swtpm-localca-rootca-cert.pem" ]]; then
    install -m 0644 "$STATE/tpm-ca/swtpm-localca-rootca-cert.pem" "$OUTPUTS/tpm-ca/rootca-cert.pem"
  fi
}

stage_tpm_ca() {
  local cert_key key_pub input
  install -d -m 0700 -o "$OPERATOR" -g "$OPERATOR" "$STATE/tpm-ca"
  if [[ ! -e "$TPM_CA_KEY" || ! -e "$TPM_CA_CERT" ]]; then
    if [[ -e "$TPM_CA_KEY" || -e "$TPM_CA_CERT" ]]; then
      log "WARNING: a TPM CA needs both tpm_ca_key_file and tpm_ca_cert_file; ignoring the one supplied"
    fi
    if [[ -f "$STATE/tpm-ca/issuercert.pem" && ( -f "$STATE/tpm-ca/signkey.pem" ||
          -f "$MARKERS/topology-$PAYLOAD_SHA256" ) ]]; then
      log "using the simulator's TPM CA"
    else
      make_tpm_ca "$STATE/tpm-ca"
      log "made the simulator's own TPM CA"
    fi
    publish_tpm_ca
    return 0
  fi
  if [[ -f "$MARKERS/topology-$PAYLOAD_SHA256" ]]; then
    log "hosts already have their TPMs"
    return 0
  fi
  for input in "$TPM_CA_KEY" "$TPM_CA_CERT"; do
    [[ -f $input && ! -L $input ]] || fail "invalid TPM CA input $(basename "$input")"
    [[ $(stat -c %a "$input") == 400 ]] || fail "TPM CA input $(basename "$input") must have mode 0400"
  done
  cert_key=$(openssl x509 -in "$TPM_CA_CERT" -noout -pubkey) || fail "tpm_ca_cert_file is not a PEM certificate"
  key_pub=$(openssl pkey -in "$TPM_CA_KEY" -pubout) || fail "tpm_ca_key_file is not a private key"
  [[ $cert_key == "$key_pub" ]] || fail "tpm_ca_key_file does not match tpm_ca_cert_file"
  rm -f -- "$STATE/tpm-ca/swtpm-localca-rootca-cert.pem" "$STATE/tpm-ca/signkey.pem"
  openssl x509 -in "$TPM_CA_CERT" -out "$STATE/tpm-ca/issuercert.pem"
  chown "$OPERATOR:$OPERATOR" "$STATE/tpm-ca/issuercert.pem"
  chmod 0644 "$STATE/tpm-ca/issuercert.pem"
  install -m 0600 -o "$OPERATOR" -g "$OPERATOR" "$TPM_CA_KEY" "$STATE/tpm-ca/signkey.pem"
  publish_tpm_ca
  log "staged the supplied TPM CA"
}

# Prints the stack manifest $1 with mem-merge=off added to the machine type of every guest that asks for
# virtualization=on (dh-host, the VMaaS worker). QEMU marks a guest's memory mergeable by default; mem-merge=off keeps
# this guest's memory out of the host's KSM. Each page KSM merges in a guest with nested virtualization makes KVM unmap
# that guest's nested stage-2 tables, which stalls the scanner while it holds the KSM lock.
ksm_stack() {
  sed -E '/^[[:space:]]*machine_type:.*virtualization=on/{/mem-merge=/!s/^([[:space:]]*machine_type:[[:space:]]*"?[^"#[:space:]]+)/\1,mem-merge=off/;}' "$1"
}

# Installs the site's stack manifest $1 as $2 for the operator: unchanged, or through ksm_stack with host_ksm.
install_site_stack() {
  local stack=$1 target=$2 temporary
  if [[ $HOST_KSM != true ]]; then
    install -m 0644 -o "$OPERATOR" -g "$OPERATOR" "$stack" "$target"
    return
  fi
  temporary=$(mktemp)
  ksm_stack "$stack" >"$temporary" &&
    awk '/^[[:space:]]*#/ { next }
      /virtualization=on/ && ($0 !~ /^[[:space:]]*machine_type:[[:space:]]*"?[A-Za-z0-9.,=_-]+"?[[:space:]]*(#.*)?$/ ||
        $0 !~ /,mem-merge=off([,"[:space:]]|$)/) { bad = 1 }
      END { exit bad }' "$temporary" ||
    { rm -f -- "$temporary"; fail "host_ksm: could not set mem-merge=off on every guest with virtualization=on in $stack"; }
  install -m 0644 -o "$OPERATOR" -g "$OPERATOR" "$temporary" "$target"
  rm -f -- "$temporary"
  log "host_ksm: guests with virtualization=on start with mem-merge=off"
}

# Prepare stock BlueField-3 BMC firmware for the named units' DPU BMCs, whose simulated BMCs the site manifest $1
# names: verify the vendor firmware, build its boot flash and each unit's writable flash (DANTE's stock_dpu_bmc.py)
# and import the writable flashes as vm images. attach_stock_dpu_bmc then rewrites the units' role manifests. Runs
# only with stock_dpu_bmc.units set.
stage_stock_dpu_bmc() {
  local manifest=$1 directory="$STATE/stock-dpu-bmc" firmware="$STATE/stock-dpu-bmc/bf3-bmc-fw.fwpkg"
  local unit mac tool units=() unit_arguments=() large=()
  read -r -a units <<<"$STOCK_DPU_BMC_UNITS"
  [[ $STOCK_DPU_BMC_FIRMWARE_SHA256 =~ ^[0-9a-f]{64}$ ]] || fail "stock_dpu_bmc.firmware_sha256 is not a SHA-256"
  [[ $STOCK_DPU_BMC_LARGE_WRITES == true || $STOCK_DPU_BMC_LARGE_WRITES == false ]] ||
    fail "stock_dpu_bmc.large_writes must be true or false"
  # The VM source must have what the stock BMC runs on. The dsx-site pins predate all three; vmctl_revision and
  # vmctl_library_revision select newer commits.
  grep -q '"bluefield3-bmc"' "$SOURCE/internal/domain/platform.go" 2>/dev/null ||
    fail "stock_dpu_bmc.units: this vmctl has no bluefield3-bmc board; set vmctl_revision to a commit that has it"
  grep -rqs 'usb_only' "$SOURCE/devices/rshim" ||
    fail "stock_dpu_bmc.units: this vmctl-library has no USB RShim; set vmctl_library_revision to a commit that has it"
  # The FRU device behind the stock BMCs' inventory is vmctl-library's. The firmware reads its network inventory in
  # 25-byte requests and does not retry one that fails, so the device must serve areas sized to their text.
  [[ -f "$SOURCE/devices/bluefield-fru/go.mod" ]] ||
    fail "stock_dpu_bmc.units: this vmctl-library has no bluefield-fru device; set vmctl_library_revision to a commit that has it"
  ! grep -qs 'make(\[\]byte, 3200)' "$SOURCE/devices/bluefield-fru/ipmb.go" ||
    fail "stock_dpu_bmc.units: this vmctl-library's bluefield-fru device serves fixed 3200-byte network areas, which the stock firmware does not read reliably; set vmctl_library_revision to a commit whose device sizes them to their text"
  for tool in mkfs.jffs2 unsquashfs qemu-img; do
    command -v "$tool" >/dev/null || fail "stock_dpu_bmc.units: $tool is not installed (mtd-utils, squashfs-tools, qemu-utils)"
  done
  python3 -c 'import yaml' 2>/dev/null || fail "stock_dpu_bmc.units: PyYAML is not installed (python3-yaml)"
  # Large writes build DANTE's batching BFB writer for the BMC with the staged Go toolchain.
  [[ $STOCK_DPU_BMC_LARGE_WRITES == false || -f "$DANTE_ASSETS/stock-dpu-bmc/bf3-bfb-writer.go" ]] ||
    fail "stock_dpu_bmc.large_writes: DANTE's BFB writer is not staged"
  install -d -m 0755 -o "$OPERATOR" -g "$OPERATOR" "$directory"
  if ! printf '%s  %s\n' "$STOCK_DPU_BMC_FIRMWARE_SHA256" "$firmware" | sha256sum --check --status 2>/dev/null; then
    rm -f -- "$firmware" "$firmware.pending"
    if [[ -n $STOCK_DPU_BMC_FIRMWARE_FILE ]]; then
      [[ -f $STOCK_DPU_BMC_FIRMWARE_FILE && ! -L $STOCK_DPU_BMC_FIRMWARE_FILE ]] ||
        fail "invalid stock DPU BMC firmware input"
      install -m 0644 "$STOCK_DPU_BMC_FIRMWARE_FILE" "$firmware.pending"
    else
      [[ $STOCK_DPU_BMC_FIRMWARE_URL == https://* ]] || fail "stock_dpu_bmc.firmware_url is not an https URL"
      curl --fail --silent --show-error --location --retry 3 --output "$firmware.pending" \
        "$STOCK_DPU_BMC_FIRMWARE_URL" || fail "could not download the stock DPU BMC firmware"
    fi
    printf '%s  %s\n' "$STOCK_DPU_BMC_FIRMWARE_SHA256" "$firmware.pending" | sha256sum --check --status ||
      fail "the stock DPU BMC firmware does not have stock_dpu_bmc.firmware_sha256"
    chown "$OPERATOR:$OPERATOR" "$firmware.pending"
    mv -f -- "$firmware.pending" "$firmware"
  fi
  for unit in "${units[@]}"; do
    # The unit's BMC keeps the management MAC of the simulated BMC it replaces.
    mac=$(awk -v entry="  $unit-dpu-bmc:" '$0 == entry {found = 1; next} found && /^  [a-z0-9-]+:$/ {exit}
      found && match($0, /mac: "[0-9a-f:]+"/) {print substr($0, RSTART + 6, 17); exit}' "$manifest")
    [[ $mac =~ ^[0-9a-f]{2}(:[0-9a-f]{2}){5}$ ]] || fail "stock_dpu_bmc.units: the site manifest has no $unit-dpu-bmc NIC"
    unit_arguments+=(--unit "$unit=$mac")
  done
  [[ $STOCK_DPU_BMC_LARGE_WRITES == false ]] || large=(--large-writes)
  as_operator python3 "$ASSETS/build-stock-dpu-bmc-flash.py" --adapter "$DANTE_ASSETS/stock-dpu-bmc" \
    --firmware "$firmware" --sha256 "$STOCK_DPU_BMC_FIRMWARE_SHA256" --directory "$directory" \
    "${unit_arguments[@]}" "${large[@]}" || fail "could not build the stock DPU BMC flash images"
  # Each unit's writable flash becomes a vm image under the tag the unit's role manifest will name (DANTE's
  # attach_unit computes the same tag). The site imports its images as archives and has no image build tooling on the host, so the flash
  # is wrapped the way the site's other disks are (create-vmctl-image-artifact.py) and imported. vm accepts a board's
  # writable flash only at 128 MiB, which --board-flash checks and records.
  local fifo=128 tag
  [[ $STOCK_DPU_BMC_LARGE_WRITES == true ]] || fifo=8
  local argument
  for argument in "${unit_arguments[@]}"; do
    [[ $argument != --unit ]] || continue
    unit=${argument%%=*} mac=${argument#*=}
    tag="nico-local/bf3-rw-flash:${mac//:/-}-$fifo"
    [[ -f "$directory/$unit/inputs/flash.qcow2" ]] || fail "stock_dpu_bmc.units: no writable flash was built for $unit"
    as_operator python3 "$ASSETS/create-vmctl-image-artifact.py" --disk "$directory/$unit/inputs/flash.qcow2" \
      --output "$directory/$unit/image.tar.gz" --name "bf3-rw-flash-$unit" --arch aarch64 --cpus 2 --memory-mib 1024 --board-flash ||
      fail "could not wrap the writable flash of $unit as a vm image"
    as_operator "$ROOT/bin/vm" --state-dir "$STATE" image import "$directory/$unit/image.tar.gz" --tag "$tag" --replace \
      </dev/null >"$directory/$unit/import.log" 2>&1 ||
      { cat -- "$directory/$unit/import.log" >&2; fail "vm image import of the writable flash of $unit failed"; }
  done
}

# Put the named units' DPU BMCs on the stock firmware stage_stock_dpu_bmc prepared, in their role manifests
# $1/stack-<unit>.yaml: DANTE's attach_unit rewrites each unit's BMC, RShim and FRU entries (stock-dpu-bmc-roles.py).
attach_stock_dpu_bmc() {
  local role_dir=$1 directory="$STATE/stock-dpu-bmc" unit version arguments=()
  for unit in $STOCK_DPU_BMC_UNITS; do
    arguments+=(--unit "$unit")
  done
  for version in "${STOCK_BFB_VERSIONS[@]}"; do
    arguments+=(--version "$version")
  done
  [[ $STOCK_DPU_BMC_LARGE_WRITES == false ]] || arguments+=(--large-writes)
  [[ -z $STOCK_DPU_BMC_RSHIM_IMAGE ]] || arguments+=(--rshim-image "$STOCK_DPU_BMC_RSHIM_IMAGE")
  as_operator python3 "$ASSETS/stock-dpu-bmc-roles.py" attach --adapter "$DANTE_ASSETS/stock-dpu-bmc" \
    --state "$STATE" --role-dir "$role_dir" --vmctl-source "$SOURCE" \
    "${arguments[@]}" ||
    fail "could not put the DPU BMCs of $STOCK_DPU_BMC_UNITS on stock firmware in their role manifests"
  # For the site scripts that a bring-up hook runs by itself, without the deploy's settings (stock-dpu-bmc-units.sh).
  printf '%s\n' "$STOCK_DPU_BMC_UNITS" | as_operator tee "$directory/units" >/dev/null
  log "DPU BMCs on stock BlueField-3 BMC firmware: $STOCK_DPU_BMC_UNITS (large writes: $STOCK_DPU_BMC_LARGE_WRITES, FRU device: vmctl-library)"
}

stage_topology() {
  local image_lock stack node_image role_dir role_manifests bmc_image
  stack="$ASSETS/stack-$OUTER_ARCH.yaml"
  # The images stage_dante_topology_images resolved from the catalog; import-vmctl-images.sh imports them.
  image_lock="$STATE/vmctl-images.json"
  [[ -s $image_lock ]] || fail "no resolved vmctl images: run the dante_topology_images stage first"
  # A purge stops the VM daemon, and the runtime stage does not run again for the same assets: start it here.
  as_operator systemctl --user start vm-daemon.service
  as_operator test -S "/run/user/$OPERATOR_UID/vm/daemon.sock" || fail "the VM daemon did not start"
  node_image=nico-local/node-arm64
  role_dir="$DANTE_HARDWARE/nico-local/dsx-site-roles"
  if [[ ! -f "$MARKERS/topology-$PAYLOAD_SHA256" ]]; then
    if [[ $CSC_HOST_OS == nvke ]]; then
      # csc-host on the NVKE node image, with a static management address and its node name.
      python3 "$ASSETS/nvke/nvke-csc-stack.py" "$stack" "$ROOT/dsx-site-nvke.yaml" \
        "nvke/node-$OUTER_ARCH" "$(nvke_node_name)"
      stack="$ROOT/dsx-site-nvke.yaml"
    fi
    install_site_stack "$stack" "$DANTE_HARDWARE/nico-local/dsx-site.yaml"
    rm -f -- "$STATE/stock-dpu-bmc/units"
    [[ -z $STOCK_DPU_BMC_UNITS ]] || stage_stock_dpu_bmc "$DANTE_HARDWARE/nico-local/dsx-site.yaml"
    as_operator python3 "$ASSETS/split-dsx-site-stack.py" \
      "$DANTE_HARDWARE/nico-local/dsx-site.yaml" "$role_dir"
    [[ -z $STOCK_DPU_BMC_UNITS ]] || attach_stock_dpu_bmc "$role_dir"
    role_manifests="$role_dir/stack-csc.yaml:$role_dir/stack-dhs.yaml:$role_dir/stack-dh.yaml"
    if [[ -f "$role_dir/stack-dh2.yaml" ]]; then
      role_manifests+=":$role_dir/stack-dh2.yaml"
    fi
    if [[ -f "$role_dir/stack-dh3.yaml" ]]; then
      role_manifests+=":$role_dir/stack-dh3.yaml"
    fi
    if [[ -f "$role_dir/stack-fabric.yaml" ]]; then
      role_manifests+=":$role_dir/stack-fabric.yaml"
    fi
    bmc_image=$(<"$STATE/bmc-image-reference")
    as_operator env \
      VM_BIN="$ROOT/bin/vm" \
      VM_STATE_DIR="$STATE" \
      DSX_SITE_MACHINE_COUNT=4 \
      DSX_SITE_STACK_MANIFESTS="$role_manifests" \
      DSX_SITE_ASSETS_SHA256="$PAYLOAD_SHA256" \
      NICO_LOCAL_NODE_IMAGE="$node_image" \
      NICO_LOCAL_BMC_IMAGE="$bmc_image" \
      DSX_DANTE_HARDWARE_DIR="$DANTE_HARDWARE" \
      DSX_SITE_HOST_ARCH="$OUTER_ARCH" \
      DSX_SITE_VMCTL_IMAGE_LOCK="$image_lock" \
      DSX_SITE_PRE_UP_HOOK="$ASSETS/setup-dante-hardware-network.sh" \
      DSX_SITE_NETWORK_MANIFEST="$ASSETS/stack-networks.yaml" \
      DSX_SITE_IMAGE_BUILDER="$ASSETS/build-vmctl-images.sh" \
      bash "$ASSETS/start-dsx-site-stacks.sh" || { report_vm_start_logs; fail "the site's hardware stacks did not start"; }
    as_operator bash "$ASSETS/detach-dsx-host-config-drives.sh"
    as_operator env DSX_VMCTL_STATE_DIR="$STATE" \
      bash "$ASSETS/rotate-dsx-guest-host-keys.sh"
    touch "$MARKERS/topology-$PAYLOAD_SHA256"
  fi
  as_operator env DSX_VMCTL_STATE_DIR="$STATE" bash "$ASSETS/configure-dsx-site-network.sh"
  # site_ntp_server: the host now has its gateway addresses; serve its clock on them before the site's BMCs are
  # brought up. A site with stock DPU BMC firmware has the setting on (client.go): that firmware comes up at its
  # build date and needs a time source once NICo names it.
  [[ $SITE_NTP_SERVER != true ]] || bash "$ASSETS/configure-dsx-site-ntp.sh" install ||
    fail "the site NTP server did not start"
  # DANTE's BMC first boot does not start vm-nico-bmc on the site's single-NIC BMCs; start it and wait for the cert.
  as_operator bash "$ASSETS/start-dsx-bmc-services.sh"
  as_operator bash "$ASSETS/capture-dsx-bmc-certificates.sh"
  # Every BMC starts on its factory credentials; the CSC's get the site credential here, NICo's ingest rotates the rest.
  as_operator bash "$ASSETS/configure-dsx-bmc-auth.sh"
  as_operator bash "$ASSETS/configure-dsx-site-egress.sh"
  as_operator bash "$ASSETS/configure-dsx-fabric-router.sh"
  as_operator bash "$ASSETS/configure-dsx-dpu-bmc-proxy.sh"
  # The DPUs behind stock DPU BMC firmware are installed by that firmware; a timer trusts their new host keys.
  as_operator bash "$ASSETS/configure-dsx-dpu-host-key-follow.sh"
  # The units on stock DPU BMC firmware are outside the proxy's power follower. With no such unit the call removes a
  # follower that an earlier deploy left, and touches nothing on a host that has none.
  # shellcheck disable=SC2086 # the unit names are separate arguments
  as_operator bash "$ASSETS/configure-dsx-dpu-power-follow.sh" "$STOCK_DPU_BMC_POWER_FOLLOW" $STOCK_DPU_BMC_UNITS
  # WORKAROUND for the VM daemon (configure-dsx-pending-boot-replay.sh): carry out BMC power-ons it accepted but
  # has not executed. Installs nothing with a vmctl that does so itself.
  as_operator bash "$ASSETS/configure-dsx-pending-boot-replay.sh" install
  as_operator bash "$ASSETS/configure-dsx-dpf-dpu-ovs.sh"
  as_operator bash "$ASSETS/exercise-dsx-pxe-fixture.sh"
  as_operator bash "$ASSETS/configure-dsx-endpoint-bootstrap.sh"
}

# Build the InfraSim image from source, as DANTE's imagebuild.buildStratumSource does: clone the pinned commit, build
# the source's own rust-builder toolchain image, then run the release Bazel build of the arm64 OCI tarball in it
# as an unprivileged build user. The build files carry the source's name: stratumsim before InfraSim's rename,
# infrasim after it. The checkout's builder Dockerfile selects the names of the Dockerfile, its revision build
# argument and the Bazel targets. Git credentials come from a token file through a credential helper (the clone and
# Stratum's private Cargo git dependencies), never from argv or the image.
# build_stratumsim OUTPUT COMMIT IMAGE   (OUTPUT: gzip'd podman archive that provides IMAGE)
build_stratumsim() {
  local output=$1 commit=$2 image=$3 repository=${DSX_SITE_STRATUM_REPOSITORY:-} token=${DSX_SITE_STRATUM_GIT_TOKEN_FILE:-}
  local work source builder cache loaded uid gid helper name
  [[ -n $repository ]] || fail "InfraSim build: DSX_SITE_STRATUM_REPOSITORY is empty"
  [[ $repository == https://* ]] || fail "InfraSim build: stratum_repository must be an HTTPS URL"
  work=$(mktemp -d -p "$STATE" .stratumsim-build.XXXXXX)
  source="$work/source"
  cache="$STATE/stratumsim-bazel-cache"
  uid=$OPERATOR_UID gid=$(id -g "$OPERATOR")
  # The clone runs as root (git refuses a repository that another user owns); the build user gets the tree after it.
  install -d -m 0755 "$source"
  install -d -m 0700 -o "$uid" -g "$gid" "$cache"
  helper='!f() { echo username=oauth2; printf "password=%s\n" "$(cat /run/dsx-stratum/token)"; }; f'
  if [[ -n $token && -s $token ]]; then
    install -d -m 0700 -o "$uid" -g "$gid" "$work/credentials"
    install -m 0400 -o "$uid" -g "$gid" "$token" "$work/credentials/token"
  else
    log "InfraSim build: no stratum_git_token; the clone works only if the repository is public"
  fi
  log "InfraSim build: cloning $repository at $commit"
  # The tree that root writes here must be readable by the build user and in the builder image, whatever umask the
  # caller has. The subshells keep umask 022 out of the rest of the script.
  (
    umask 022
    cd "$source"
    git init -q . && git remote add origin "$repository"
    if [[ -s $work/credentials/token ]]; then
      GIT_TERMINAL_PROMPT=0 GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=credential.helper \
        GIT_CONFIG_VALUE_0="${helper//\/run\/dsx-stratum\/token/$work/credentials/token}" \
        git fetch -q --depth 1 origin "$commit"
    else
      GIT_TERMINAL_PROMPT=0 git fetch -q --depth 1 origin "$commit"
    fi
    git checkout -q --detach FETCH_HEAD
  ) || { rm -rf -- "$work"; fail "InfraSim build: could not fetch $commit from $repository"; }
  [[ $(git -C "$source" rev-parse HEAD) == "$commit" ]] || { rm -rf -- "$work"; fail "InfraSim build: checkout is not $commit"; }
  chown -R "$uid:$gid" "$source"
  if [[ -f $source/Dockerfile.infrasim-rust-builder ]]; then
    name=infrasim
  elif [[ -f $source/Dockerfile.stratumsim-rust-builder ]]; then
    name=stratumsim
  else
    rm -rf -- "$work"; fail "InfraSim build: $commit has no Dockerfile.infrasim-rust-builder or Dockerfile.stratumsim-rust-builder"
  fi
  # The lock's build names its builder by 12 characters, as its image by 8; an infrasim_commit build names both in full.
  builder="localhost/stratumsim-rust-builder:${commit:0:12}"
  [[ ${image##*:} != "$commit" ]] || builder="localhost/stratumsim-rust-builder:$commit"
  if ! podman image exists "$builder"; then
    log "InfraSim build: building $builder"
    # The builder seeds its Bazel repository cache from a checkout archive, made as the Dockerfile's header and
    # Stratum's own publisher make it.
    (
      umask 022
      mkdir -p "$source/rust-builder-publish"
      tar -cf "$source/rust-builder-publish/source.tar" -C "$source" --exclude=.git --exclude=rust-builder-publish .
    )
    podman build --quiet --platform linux/arm64 \
      --build-arg "${name^^}_BUILDER_REVISION=$commit" \
      -t "$builder" -f "$source/Dockerfile.$name-rust-builder" "$source" >"$STATE/stratumsim-builder.log" 2>&1 ||
      { tail -n 40 "$STATE/stratumsim-builder.log" >&2; rm -rf -- "$work"
        fail "InfraSim build: the builder image did not build (log: $STATE/stratumsim-builder.log)"; }
  fi
  log "InfraSim build: Bazel release build (this takes a while)"
  local -a mounts=(-v "$source:/workspace" -v "$cache:/bazel-cache")
  [[ -s $work/credentials/token ]] && mounts+=(-v "$work/credentials/token:/run/dsx-stratum/token:ro")
  # The same build-user wrapper as DANTE (stratumBuildUserScript): Bazel runs as the operator's UID and GID.
  podman run --rm --platform linux/arm64 --user 0:0 -w /workspace "${mounts[@]}" \
    -e GIT_TERMINAL_PROMPT=0 -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=credential.helper -e "GIT_CONFIG_VALUE_0=$helper" \
    "$builder" bash -c '
      set -e
      getent group "$1" >/dev/null || groupadd --gid "$1" dsx-stratum-build
      getent passwd "$2" >/dev/null || useradd --uid "$2" --gid "$1" --no-create-home --home-dir /tmp --shell /bin/bash dsx-stratum-build
      exec runuser -u "$(getent passwd "$2" | cut -d: -f1)" -g "$(getent group "$1" | cut -d: -f1)" -- bash -c "$3"' \
    dsx-stratum-build "$gid" "$uid" '
      set -e
      export DOCKER_CONFIG=$(mktemp -d); printf "{}\n" > "$DOCKER_CONFIG/config.json"
      bazel --output_user_root=/bazel-cache build --config=release --jobs="$(nproc)" //bazel/images:'"$name"'_image_oci_tarball_linux_arm64
      cp bazel-bin/bazel/images/'"$name"'_image_load_linux_arm64/tarball.tar /workspace/.stratumsim.tar' \
    >"$STATE/stratumsim-bazel.log" 2>&1 ||
    { tail -n 60 "$STATE/stratumsim-bazel.log" >&2; rm -rf -- "$work"
      fail "InfraSim build: the Bazel build failed (log: $STATE/stratumsim-bazel.log)"; }
  loaded=$(podman load --input "$source/.stratumsim.tar" | sed -n 's/^Loaded image[^:]*: //p' | tail -n 1)
  [[ -n $loaded ]] || { rm -rf -- "$work"; fail "InfraSim build: the Bazel tarball has no image"; }
  podman tag "$loaded" "$image"
  [[ $(podman image inspect --format '{{.Os}}/{{.Architecture}}' "$image") == linux/arm64 ]] ||
    { rm -rf -- "$work"; fail "InfraSim build: $image is not linux/arm64"; }
  podman save --quiet --output "$work/image.tar" "$image"
  gzip -n -c "$work/image.tar" >"$output.pending" && mv -f -- "$output.pending" "$output"
  rm -rf -- "$work"
  log "InfraSim build: built $image from $commit"
}

# Load the InfraSim image a lock names (rack-sim or ds9). Both locks pin the same build, so they share one catalog
# artifact, "stratumsim", tagged with InfraSim's source commit. The image ID in the lock is the dsx-site reference
# build; a build from the same commit can differ in its ID, so a different ID is reported, not refused.
# An infrasim_commit setting other than the lock's commit replaces it in the tag, the build and the image name (the full
# commit). That build has no reference archive or image ID to compare with.
# The catalog tag names the commit, not the image name: an archive of the same commit can name its image by the lock's
# short tag. The load gives the image that the archive provides the expected name.
load_stratumsim() {
  local lock=$1 label=$2 want image image_id tag temporary loaded
  want=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["archive_sha256"])' "$lock")
  image=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["image"])' "$lock")
  image_id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["image_id"])' "$lock")
  tag=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["source_commit"])' "$lock")
  [[ $want =~ ^[0-9a-f]{64}$ && $image_id =~ ^[0-9a-f]{64}$ && $tag =~ ^[0-9a-f]{40}$ ]] || fail "invalid $label lock"
  if [[ -n ${DSX_SITE_INFRASIM_COMMIT:-} && $DSX_SITE_INFRASIM_COMMIT != "$tag" ]]; then
    tag=$DSX_SITE_INFRASIM_COMMIT image="${image%:*}:$DSX_SITE_INFRASIM_COMMIT" want="" image_id=""
  fi
  if [[ ! -f "$MARKERS/stratumsim-$tag${image_id:+-$image_id}" ]] || ! podman image exists "$image"; then
    temporary=$(mktemp -d -p "$STATE" .stratumsim.XXXXXX)
    catalog_get stratumsim "$tag" "$CATALOG/stratumsim-$tag.tar.gz" build_stratumsim "$tag" "$image"
    cp -f -- "$CATALOG/stratumsim-$tag.tar.gz" "$temporary/image.tar.gz"
    [[ -z $want ]] || printf '%s  %s\n' "$want" "$temporary/image.tar.gz" | sha256sum --check --status ||
      log "$label archive differs from the dsx-site reference ($want); checking its image ID"
    loaded=$(podman load --quiet --input "$temporary/image.tar.gz" | sed -n 's/^Loaded image[^:]*: *//p' | tr ',' '\n')
    rm -rf -- "$temporary"
    if [[ -n $loaded ]] && ! grep -qxF -- "$image" <<<"$loaded"; then
      podman tag "$(head -n 1 <<<"$loaded")" "$image"
    fi
    podman image exists "$image" || fail "$label archive does not provide $image"
    [[ -z $image_id || $(podman image inspect --format '{{.Id}}' "$image") == "$image_id" ]] ||
      log "$label image ID differs from the dsx-site reference build ($image_id); using the build of the same commit"
    touch "$MARKERS/stratumsim-$tag${image_id:+-$image_id}"
  fi
  printf '%s\n' "$image"
}

# The checks that the rack and DS9 stages end with. stage_health repeats them for every stage that ran on this host.
# The data hall rack: its service is running and it has 16 devices, including dh3-host's compute tray (publish-rack.py).
check_rack() {
  systemctl is-active --quiet dsx-site-rack.service || fail "data hall rack service is not running"
  dsx-site-rack inventory --all | python3 -c 'import json,sys; d=json.load(sys.stdin)["racks"][0]["devices"]; assert len(d) == 16, len(d)' ||
    fail "data hall rack inventory is incomplete"
}

# The DS9 racks: the service is running, the manifest has every device and every device interface exists.
check_ds9() {
  systemctl is-active --quiet dsx-site-ds9.service || fail "DS9 rack service is not running"
  [[ $(dsx-site-ds9 devices | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["devices"]))') == 1302 ]] ||
    fail "DS9 rack manifest is incomplete"
  [[ $(dsx-site-ds9 status | wc -l) == 2436 ]] || fail "DS9 rack interfaces are incomplete"
}

# The data hall rack: InfraSim power shelves and NVLink switch trays on dh-oob (assets/rack-sim, dsx-site-rack).
stage_rack() {
  local lock="$ASSETS/rack-sim/stratumsim-$OUTER_ARCH.lock.json" image
  # InfraSim is published for arm64 only: other architectures run the site without the rack.
  if [[ ! -f $lock ]]; then
    log "no InfraSim build for $OUTER_ARCH: data hall rack skipped"
    return 0
  fi
  image=$(load_stratumsim "$lock" InfraSim)
  install -d -m 0755 /usr/local/lib/dsx-site-rack /var/lib/dsx-site-rack
  install -m 0644 "$ASSETS"/rack-sim/{rack.json,devices.json} /usr/local/lib/dsx-site-rack/
  install -m 0755 "$ASSETS"/rack-sim/{rack-sim-up.sh,rack-sim-down.sh,udhcpc-rack.sh,redfish-identity-proxy.py,publish-rack.py,dcim-plan.py,compat-inventory.py} \
    /usr/local/lib/dsx-site-rack/
  install -m 0755 "$ASSETS/rack-sim/dsx-site-rack" /usr/local/bin/dsx-site-rack
  printf '%s\n' "$image" > /var/lib/dsx-site-rack/image
  install -m 0644 "$ASSETS/rack-sim/dsx-site-rack.service" /etc/systemd/system/dsx-site-rack.service
  systemctl daemon-reload
  systemctl enable dsx-site-rack.service >/dev/null
  # InfraSim's container logs to the unit's journal too; show the rack's own output.
  systemctl restart dsx-site-rack.service || {
    journalctl -u dsx-site-rack.service -n 2000 --no-pager | grep -v ' conmon\[' | tail -n 60 >&2
    fail "data hall rack did not start"
  }
  check_rack
  touch "$MARKERS/rack-deployed"
  log "data hall rack ready: $(dsx-site-rack status | wc -l) interfaces (dsx-site-rack)"
}

# The DS9 racks: 42 Vera Rubin NVL72 racks of InfraSim compute trays, NVLink switch trays and power shelves on the
# data hall's ds9-oob and ds9-host segments (assets-stratum-ui/ds9, dsx-site-ds9). They come up without simulated
# Scout; the bring-up's DS9 ingest declares them to the data hall's NICo and turns Scout on (dsx-site-ds9 scout).
stage_ds9() {
  local lock="$ASSETS/ds9/stratumsim-$OUTER_ARCH.lock.json" image
  [[ -f $lock ]] || fail "no DS9 InfraSim build for $OUTER_ARCH"
  image=$(load_stratumsim "$lock" "DS9 InfraSim")
  install -d -m 0755 /usr/local/lib/dsx-site-ds9 /var/lib/dsx-site-ds9
  install -m 0644 "$ASSETS"/ds9/{ds9.yaml,devices.json} /usr/local/lib/dsx-site-ds9/
  install -m 0755 "$ASSETS"/ds9/{ds9-up.sh,gen-ds9-subset.py,ds9-addr.py,ds9-dcim.py,ds9-routes.py,ds9-bmc-router.py,ds9-router-manifests.py} \
    /usr/local/lib/dsx-site-ds9/
  install -m 0755 "$ASSETS/ds9/dsx-site-ds9" /usr/local/bin/dsx-site-ds9
  printf '%s\n' "$image" > /var/lib/dsx-site-ds9/image
  install -m 0644 "$ASSETS/ds9/dsx-site-ds9.service" /etc/systemd/system/dsx-site-ds9.service
  systemctl daemon-reload
  systemctl enable dsx-site-ds9.service >/dev/null
  systemctl restart dsx-site-ds9.service || {
    journalctl -u dsx-site-ds9.service -n 2000 --no-pager | grep -v ' conmon\[' | tail -n 60 >&2
    fail "DS9 racks did not start"
  }
  check_ds9
  touch "$MARKERS/ds9-deployed"
  log "DS9 racks ready: 42 racks, $(dsx-site-ds9 status | wc -l) interfaces (dsx-site-ds9)"
}

# csc-host on the NVKE node image: its node name, addressing, data volume and kubelet pod limit.
check_nvke_csc_host() {
  as_operator bash "$ASSETS/nvke/check-dsx-nvke-csc-host.sh" "$(nvke_node_name)"
}

stage_acceptance() {
  as_operator env DSX_SITE_HOST_ARCH="$OUTER_ARCH" \
    bash "$ASSETS/dsx-site-health-check.sh"
  [[ $CSC_HOST_OS != nvke ]] || check_nvke_csc_host
  as_operator bash "$ASSETS/check-dsx-new-hardware-contracts.sh"
  as_operator bash "$ASSETS/configure-dsx-bmc-auth.sh"
  as_operator bash "$ASSETS/check-dsx-host-ssh-auth.sh"
  DSX_SITE_ROOT="$ROOT" DSX_SITE_SECRETS_DIR="$RUNTIME_SECRETS" DSX_SITE_HOST_ARCH="$OUTER_ARCH" \
    DSX_SITE_OPERATOR="$OPERATOR" DSX_SITE_OPERATOR_HOME="$OPERATOR_HOME" \
    bash "$ASSETS/publish-dsx-site-access.sh"
  printf '%s\n' "$PAYLOAD_SHA256" >"$MARKERS/bringup-complete"
  # After acceptance: every guest is up and checked by then, so the check in enable_host_ksm sees them all.
  [[ $HOST_KSM != true ]] || enable_host_ksm || log "KSM not enabled: unexpected error"
}

# Prints "NAME (pid PID)" for each running QEMU whose -machine value asks for virtualization=on without mem-merge=off.
# Fails when it finds no QEMU at all.
ksm_unsafe_guests() {
  local cmdline pid name machine previous argument found=0
  local -a arguments
  for cmdline in "$KSM_PROC"/[0-9]*/cmdline; do
    # A process may exit between the glob and the read.
    arguments=()
    { mapfile -d '' -t arguments <"$cmdline"; } 2>/dev/null || continue
    name='' machine='' previous=''
    for argument in "${arguments[@]}"; do
      case $previous in
        -name) name=$argument ;;
        -machine | -M) machine=$argument ;;
      esac
      previous=$argument
    done
    [[ -n $machine ]] || continue
    found=1
    if [[ $machine == *virtualization=on* && ,$machine, != *,mem-merge=off,* ]]; then
      pid=${cmdline%/cmdline}
      printf '%s (pid %s)\n' "${name:-unnamed}" "${pid##*/}"
    fi
  done
  ((found))
}

# host_ksm: Linux KSM on the host, once the site's guests are up. The guests' memory is largely identical pages, and
# QEMU marks it mergeable by default, so KSM returns a large part of it to the host for some scanner CPU time. A guest
# with nested virtualization must stay out (ksm_stack): KSM stays off unless every running QEMU that asks for
# virtualization=on has mem-merge=off, because a stalled scanner also blocks every later write to "run". KSM is a
# setting of the whole host. Nothing here fails the deploy: a kernel without KSM, a guest that would stall the scanner
# and a failed write are reported, and KSM stays as it was.
enable_host_ksm() {
  local unsafe setting
  if [[ ! -d $KSM_DIR ]]; then
    log "KSM not enabled: this kernel has no KSM ($KSM_DIR is missing)"
    return 0
  fi
  unsafe=$(ksm_unsafe_guests) || {
    log "KSM not enabled: found no running QEMU to check for virtualization=on"
    return 0
  }
  if [[ -n $unsafe ]]; then
    log "KSM not enabled: a guest with virtualization=on runs without mem-merge=off and would stall the scanner:" \
      "${unsafe//$'\n'/, }. A guest takes the setting when its stack starts: run destroy-dsx-site, then deploy again"
    return 0
  fi
  # A rerun never writes to a running KSM.
  if [[ $(cat "$KSM_DIR/run" 2>/dev/null) == 1 ]]; then
    log "KSM already on: pages_to_scan=$(cat "$KSM_DIR/pages_to_scan" 2>/dev/null)" \
      "sleep_millisecs=$(cat "$KSM_DIR/sleep_millisecs" 2>/dev/null) run=1"
    return 0
  fi
  for setting in "pages_to_scan=$KSM_PAGES_TO_SCAN" "sleep_millisecs=$KSM_SLEEP_MILLISECS" run=1; do
    { printf '%s\n' "${setting#*=}" >"$KSM_DIR/${setting%%=*}"; } 2>/dev/null || {
      log "KSM not enabled: cannot write ${setting#*=} to $KSM_DIR/${setting%%=*}"
      return 0
    }
  done
  # destroy turns off the KSM that this simulator turned on.
  touch "$MARKERS/host-ksm"
  log "KSM enabled on the host: pages_to_scan=$(cat "$KSM_DIR/pages_to_scan" 2>/dev/null)" \
    "sleep_millisecs=$(cat "$KSM_DIR/sleep_millisecs" 2>/dev/null) run=$(cat "$KSM_DIR/run" 2>/dev/null)"
}

# Teardown of host_ksm: stop the scanner that enable_host_ksm started. The simulator's guests are gone by now. KSM
# stays on when another QEMU on the host would stall the scanner, because the write to "run" would block behind it.
disable_host_ksm() {
  local unsafe
  [[ -f "$MARKERS/host-ksm" ]] || return 0
  if [[ -d $KSM_DIR && $(cat "$KSM_DIR/run" 2>/dev/null) == 1 ]]; then
    unsafe=$(ksm_unsafe_guests) || unsafe=
    if [[ -n $unsafe ]]; then
      log "KSM left on: a guest with virtualization=on still runs without mem-merge=off: ${unsafe//$'\n'/, }"
    elif { printf '0\n' >"$KSM_DIR/run"; } 2>/dev/null; then
      log "KSM turned off on the host (this simulator had turned it on)"
    else
      log "KSM left on: cannot write 0 to $KSM_DIR/run"
    fi
  fi
  rm -f -- "$MARKERS/host-ksm"
}

# Nested KVM for the VMaaS tenant worker (dh-host, the only guest whose stack asks for virtualization=on): KVM on
# these nodes gives a guest only the VHE form of EL2, which needs QEMU >= 10.1 (stage_native_el2: the worker runs on
# vmctl's native QEMU) and edk2 >= stable202502. The host's edk2 (Ubuntu 24.04) is 2024.02, so the worker boots
# Ubuntu's edk2 2025.11 (vmaas-worker-kvm.lock.json) from /opt/dsx-vmaas-edk2; every other guest keeps the host's
# firmware.
stage_baremetal_el2() {
  local lock edk2_version edk2_sha firmware_sha temporary
  lock="$ASSETS/vmaas-worker-kvm.lock.json"
  [[ -f $lock && ! -L $lock ]] || fail "VMaaS worker KVM lock is missing"
  read -r edk2_version edk2_sha firmware_sha < <(python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))["edk2"]
print(d["version"], d["sha256"], d["firmware_sha256"])' "$lock")
  [[ $edk2_version =~ ^[0-9A-Za-z.+~-]+$ ]] || fail "invalid VMaaS worker edk2 version"
  [[ $edk2_sha =~ ^[0-9a-f]{64}$ && $firmware_sha =~ ^[0-9a-f]{64}$ ]] || fail "invalid VMaaS worker edk2 SHA-256"
  if [[ ! -f "$MARKERS/el2-edk2-$edk2_sha" ]]; then
    temporary=$(mktemp -d)
    catalog_get vmaas-worker-edk2 "$edk2_version" "$CATALOG/vmaas-worker-edk2-$edk2_version.deb" build_vmaas_edk2 \
      "$edk2_version"
    cp -f -- "$CATALOG/vmaas-worker-edk2-$edk2_version.deb" "$temporary/edk2.deb"
    printf '%s  %s\n' "$edk2_sha" "$temporary/edk2.deb" |
      sha256sum --check --status || { rm -rf -- "$temporary"; fail "VMaaS worker edk2 package SHA-256 mismatch"; }
    rm -rf -- /opt/dsx-vmaas-edk2
    dpkg-deb -x "$temporary/edk2.deb" /opt/dsx-vmaas-edk2
    rm -rf -- "$temporary"
    printf '%s  %s\n' "$firmware_sha" /opt/dsx-vmaas-edk2/usr/share/qemu-efi-aarch64/QEMU_EFI.fd |
      sha256sum --check --status || fail "VMaaS worker firmware SHA-256 mismatch"
    touch "$MARKERS/el2-edk2-$edk2_sha"
  fi
  log "BareMetal EL2: edk2 $edk2_version for guests with virtualization=on (the VMaaS worker)"
}

# DPF + VMaaS: the worker's NIC is the DPF DPU's host PF, a native device, and vmctl starts every guest with a native
# device on its own native QEMU (stage_native_devices). KVM gives a guest only the VHE form of EL2, which needs
# QEMU >= 10.1; the worker boots edk2 2025.11 from stage_baremetal_el2.
stage_native_el2() {
  local version
  version=$("$VM_NATIVE_QEMU_ROOT/current/bin/qemu-system-aarch64" --version |
    sed -n 's/^QEMU emulator version \([0-9]*\.[0-9]*\).*/\1/p')
  [[ $version =~ ^[0-9]+\.[0-9]+$ ]] || fail "could not read vmctl's native QEMU version"
  (( ${version%%.*} > 10 || ${version%%.*} == 10 && ${version#*.} >= 1 )) ||
    fail "vmctl's native QEMU $version cannot run the VMaaS worker at EL2 (needs QEMU >= 10.1)"
  log "DPF + VMaaS: the VMaaS worker runs at EL2 on vmctl's native QEMU $version with edk2 2025.11"
}

# Not part of "all": the health checks a scheduler can repeat, and teardown.
# Health covers every component that was deployed on this host: the VM topology, the hardware contracts, and the
# rack and DS9 services when their stages ran. A stage that did not run here is reported, not passed silently.
stage_health() {
  [[ -f "$MARKERS/bringup-complete" ]] || fail "dsx-site has not completed bring-up on this host"
  as_operator env DSX_SITE_HOST_ARCH="$OUTER_ARCH" bash "$ASSETS/dsx-site-health-check.sh"
  as_operator bash "$ASSETS/check-dsx-new-hardware-contracts.sh"
  as_operator bash "$ASSETS/check-dsx-host-ssh-auth.sh"
  # The csc-host OS the site was deployed with, not this run's setting.
  if [[ -f "$MARKERS/csc-host-os" && $(<"$MARKERS/csc-host-os") == nvke ]]; then
    check_nvke_csc_host
    log "csc-host (NVKE node image): healthy"
  fi
  if [[ -f "$MARKERS/rack-deployed" ]]; then
    check_rack
    log "data hall rack: healthy"
  else
    log "data hall rack: not deployed on this host (the rack stage did not run); not validated"
  fi
  if [[ -f "$MARKERS/ds9-deployed" ]]; then
    check_ds9
    log "DS9 racks: healthy"
  else
    log "DS9 racks: not deployed on this host (the ds9 stage did not run); not validated"
  fi
}

# The operator's QEMU processes, one PID per line. "site" prints the ones that belong to this simulator: vmctl gives
# every guest a disk or volume under its state directory, so their command lines name a file in $STATE. "other" prints
# the rest, which belong to another VM workload of the same operator and are never touched.
operator_qemu_pids() {
  local scope=$1 pid executable
  for pid in $(pgrep -u "$OPERATOR" -f qemu-system- || true); do
    IFS= read -r -d '' executable <"/proc/$pid/cmdline" 2>/dev/null || continue
    [[ ${executable##*/} == qemu-system-* ]] || continue
    if tr '\0' '\n' <"/proc/$pid/cmdline" 2>/dev/null | grep -qF -- "$STATE/"; then
      [[ $scope == site ]] && printf '%s\n' "$pid"
    else
      [[ $scope == other ]] && printf '%s\n' "$pid"
    fi
  done
  return 0
}

# Signal this simulator's remaining QEMU processes and wait for them to exit. True when none is left.
stop_site_qemus() {
  local signal=$1 wait=$2 pid
  for pid in $(operator_qemu_pids site); do
    kill "-$signal" "$pid" 2>/dev/null || true
  done
  for ((; wait > 0; wait--)); do
    [[ -z $(operator_qemu_pids site) ]] && return 0
    sleep 1
  done
  [[ -z $(operator_qemu_pids site) ]]
}

# Teardown stops only what this simulator owns: its rack and DS9 units, its stacks (the manifests it wrote, through
# its own state directory) and QEMU processes that run from that state directory. It returns success, removes the
# stage markers and purges state only after it has verified that all of them stopped. Otherwise it fails and keeps
# the markers and the state, so that the teardown can be repeated.
stage_destroy() {
  local manifest unit failed=0 purge=${DSX_SITE_PURGE:-false}
  local unit_dir=${DSX_SITE_SYSTEMD_DIR:-/etc/systemd/system} reload=false
  # The followers of the units on stock DPU BMC firmware and the pending boot replay run the operator's vm for this
  # simulator's machines, on a timer or all the time. Stop and remove them before the stacks go down; a timer goes
  # before its service. A host that never had one has no unit file and is not touched.
  for unit in dsx-dpu-power-follow.service dsx-site-dpu-host-key.timer dsx-site-dpu-host-key.service \
    dsx-site-pending-boot-replay.timer dsx-site-pending-boot-replay.service; do
    [[ -e $unit_dir/$unit ]] || continue
    systemctl disable --now "$unit" >/dev/null 2>&1 || log "could not disable $unit"
    if systemctl is-active --quiet "$unit" || ! rm -f -- "$unit_dir/$unit"; then
      log "ERROR: $unit was not removed; run destroy again once it can be stopped"
      failed=1
      continue
    fi
    reload=true
  done
  [[ $reload != true ]] || systemctl daemon-reload || log "could not reload the systemd units"
  for unit in dsx-site-ds9.service dsx-site-rack.service; do
    # A unit that this simulator never installed on the host has nothing to stop.
    [[ $(systemctl show --property LoadState --value "$unit") == not-found ]] && continue
    systemctl disable --now "$unit" >/dev/null || log "could not disable $unit"
    if systemctl is-active --quiet "$unit"; then
      log "ERROR: $unit is still running"
      failed=1
    fi
  done
  # The site NTP server exists only on a host that was deployed with site_ntp_server. Its unit, or configuration
  # that an interrupted removal left, marks such a host.
  if [[ -e ${DSX_SITE_NTP_UNIT_DIR:-/etc/systemd/system}/dsx-site-ntp@.service || -d ${DSX_SITE_NTP_ETC:-/etc/chrony/dsx-site} ]]; then
    if ! bash "$ASSETS/configure-dsx-site-ntp.sh" remove; then
      log "ERROR: the site NTP server was not removed; run destroy again once its services can be stopped"
      failed=1
    fi
  fi
  # The site Teleport exists only on a host that was deployed with site_teleport. Its unit or configuration marks it.
  if [[ -e ${DSX_SITE_TELEPORT_UNIT_DIR:-/etc/systemd/system}/dsx-site-teleport.service ||
    -d ${DSX_SITE_TELEPORT_ETC:-/etc/dsx-site-teleport} ]]; then
    if ! DSX_SITE_OPERATOR="$OPERATOR" bash "$ASSETS/configure-dsx-site-teleport.sh" remove; then
      log "ERROR: the site Teleport was not removed; run destroy again once its service can be stopped"
      failed=1
    fi
  fi
  if [[ -x "$ROOT/bin/vm" ]]; then
    for manifest in "$DANTE_HARDWARE"/nico-local/dsx-site-roles/stack-*.yaml; do
      [[ -f $manifest ]] || continue
      # A host on a blank disk has no OS to answer the shutdown request; force the stop after the graceful timeout.
      as_operator "$ROOT/bin/vm" stack down -f "$manifest" ||
        as_operator "$ROOT/bin/vm" stack down --force -f "$manifest" ||
        log "could not stop the stack in $manifest; checking its guests"
    done
  fi
  # A failed stop can leave a guest of this simulator running. Stop those processes, and only those.
  if [[ -n $(operator_qemu_pids site) ]]; then
    log "stopping this simulator's QEMU processes that the VM daemon did not stop"
    stop_site_qemus TERM 30 || stop_site_qemus KILL 10 || true
  fi
  if [[ -n $(operator_qemu_pids site) ]]; then
    log "ERROR: QEMU processes of this simulator are still running: $(operator_qemu_pids site | tr '\n' ' ')"
    failed=1
  fi
  # The operator's VM daemon is shared with any other VM workload of that user. It is stopped only to purge, because
  # it holds the state directory open, and only when it serves no other guest.
  if [[ $failed == 0 && $purge == true ]] && as_operator systemctl --user is-active --quiet vm-daemon.service; then
    if [[ -n $(operator_qemu_pids other) ]]; then
      log "ERROR: the VM daemon of $OPERATOR runs other guests, so it cannot be stopped to purge $ROOT"
      failed=1
    elif ! as_operator systemctl --user stop vm-daemon.service; then
      log "ERROR: could not stop the VM daemon of $OPERATOR"
      failed=1
    fi
  fi
  [[ $failed == 0 ]] || fail "teardown did not finish; the stage markers and $ROOT are kept, repeat destroy after fixing the cause"
  disable_host_ksm || log "could not turn off the host's KSM"
  rm -f -- "$MARKERS"/topology-* "$MARKERS/bringup-complete" "$MARKERS/rack-deployed" "$MARKERS/ds9-deployed"
  if [[ $purge == true ]]; then
    rm -rf -- "${WORK_DIR:?}/$TYPE_NAME"
    log "removed $WORK_DIR/$TYPE_NAME"
  fi
}

readonly ALL_STAGES=(baremetal_host host_prerequisites credentials source tools_and_runtime baremetal_el2 native_el2
  images dante_topology_images tpm_ca topology rack ds9 acceptance)

# The stages that write digest-keyed markers build from one VM source. A run with other vmctl and vmctl-library commits
# than the previous run (the pins, when there is no record) removes those markers, of every digest, and the bring-up
# completion, so the stages run again, also when a run returns to an earlier VM source or asset digest. The guests of
# the previous VM source must be stopped first (destroy).
select_vm_source() {
  local selected="vmctl=$VMCTL_REVISION vmctl-library=$VMCTL_LIBRARY_REVISION"
  local previous="vmctl=$PINNED_VMCTL vmctl-library=$PINNED_VMCTL_LIBRARY"
  [[ -f $MARKERS/vm-source ]] && previous=$(<"$MARKERS/vm-source")
  if [[ $previous != "$selected" ]]; then
    [[ -z $(operator_qemu_pids site) ]] ||
      fail "the simulator's guests run another VM source ($previous); run destroy-dsx-site before this deploy"
    rm -f -- "$MARKERS"/{source,dante-hardware,runtime,bmc-image,dante-topology-images,topology}-* "$MARKERS/bringup-complete"
  fi
  printf '%s\n' "$selected" >"$MARKERS/vm-source"
}

# csc_host_os selects csc-host's image, which the topology and image markers do not record. A run with another csc-host
# OS than the previous run (ubuntu, when there is no record) removes those markers and the bring-up completion, so
# the stages run again; the guests must be stopped first (destroy). Only csc_host_os: nvke writes a record.
select_csc_host_os() {
  local previous=ubuntu
  [[ -f $MARKERS/csc-host-os ]] && previous=$(<"$MARKERS/csc-host-os")
  if [[ $previous != "$CSC_HOST_OS" ]]; then
    [[ -z $(operator_qemu_pids site) ]] ||
      fail "the simulator's csc-host runs another OS ($previous); run destroy-dsx-site before this deploy"
    rm -f -- "$MARKERS"/{dante-topology-images,topology}-* "$MARKERS/bringup-complete"
  fi
  if [[ $CSC_HOST_OS == nvke ]]; then
    printf '%s\n' "$CSC_HOST_OS" >"$MARKERS/csc-host-os"
  else
    rm -f -- "$MARKERS/csc-host-os"
  fi
}

# stock_dpu_bmc selects the units whose DPU BMC runs stock firmware and what their flash is built from, which the
# topology marker does not record. A run with other stock DPU BMC settings than the previous run (none, when there is
# no record) removes that marker and the bring-up completion, so the stages run again; the guests must be stopped
# first (destroy). Only a site with a stock unit writes a record. The VM source that a stock unit selects is
# select_vm_source's to record.
select_stock_dpu_bmc() {
  local previous=none selected=none
  [[ -z $STOCK_DPU_BMC_UNITS ]] ||
    selected="units=${STOCK_DPU_BMC_UNITS// /,} large_writes=$STOCK_DPU_BMC_LARGE_WRITES firmware_sha256=$STOCK_DPU_BMC_FIRMWARE_SHA256 uefi_version=$STOCK_DPU_BMC_UEFI_VERSION bsp_version=$STOCK_DPU_BMC_BSP_VERSION"
  [[ -f $MARKERS/stock-dpu-bmc ]] && previous=$(<"$MARKERS/stock-dpu-bmc")
  if [[ $previous != "$selected" ]]; then
    [[ -z $(operator_qemu_pids site) ]] ||
      fail "the simulator's DPU BMCs run with other stock_dpu_bmc settings ($previous); run destroy-dsx-site before this deploy"
    rm -f -- "$MARKERS"/topology-* "$MARKERS/bringup-complete"
  fi
  if [[ $selected != none ]]; then
    printf '%s\n' "$selected" >"$MARKERS/stock-dpu-bmc"
  else
    rm -f -- "$MARKERS/stock-dpu-bmc"
  fi
}

nvke_node_name() {
  python3 "$ASSETS/nvke/nvke-lock.py" "$NVKE_LOCK" "$OUTER_ARCH" field node-name
}

stage_topology_finish() {
  remove_tpm_ca_key
  if [[ $CSC_HOST_OS == nvke ]]; then
    # The NVKE node image's root is an LVM volume; its data volume holds Kubernetes' data.
    as_operator env DSX_CSC_ROOT_LAYOUT=lvm bash "$ASSETS/grow-dsx-csc-root.sh"
    as_operator bash "$ASSETS/nvke/configure-nvke-csc-host.sh"
  else
    as_operator bash "$ASSETS/grow-dsx-csc-root.sh"
  fi
  # site_teleport: csc-host is up and has its gateway; start the site's Teleport and put its agent in csc-host.
  [[ $SITE_TELEPORT != true ]] ||
    DSX_SITE_ROOT="$ROOT" DSX_SITE_HOST_ARCH="$OUTER_ARCH" DSX_SITE_OPERATOR="$OPERATOR" VM_BIN="$ROOT/bin/vm" \
      bash "$ASSETS/configure-dsx-site-teleport.sh" install || fail "the site Teleport did not start"
}

main() {
  local stage
  [[ $(id -u) -eq 0 ]] || fail "dsx-site.sh must run as root"
  [[ $VMCTL_REVISION =~ ^[0-9a-f]{40}$ && $VMCTL_LIBRARY_REVISION =~ ^[0-9a-f]{40}$ &&
    ${DSX_SITE_INFRASIM_COMMIT:-} =~ ^([0-9a-f]{40})?$ ]] ||
    fail "vmctl_revision, vmctl_library_revision and infrasim_commit must be empty or a full 40-character commit SHA"
  [[ $HOST_KSM == true || $HOST_KSM == false ]] || fail "host_ksm must be true or false"
  [[ $CSC_HOST_OS == ubuntu || $CSC_HOST_OS == nvke ]] || fail "csc_host_os must be ubuntu or nvke, not '$CSC_HOST_OS'"
  [[ $CSC_HOST_OS == ubuntu || -f $NVKE_LOCK ]] || fail "no NVKE node image lock for $OUTER_ARCH"
  [[ -d "$ASSETS" && ! -L "$ASSETS" ]] || fail "invalid DSX_SITE_ASSETS_DIR"
  [[ -d "$INPUTS_DIR" && ! -L "$INPUTS_DIR" ]] || fail "invalid DSX_SITE_INPUTS_DIR"
  mkdir -p "$WORK_DIR" "$ROOT" "$MARKERS" "$CATALOG" "$OUTPUTS"
  # A stable path to this run's site scripts (the staged assets directory is named by its digest), for tools that
  # call them later, for example the DHCP handoff after machine ingest.
  ln -sfn "$ASSETS" "$ROOT/assets.pending" && mv -Tf "$ROOT/assets.pending" "$ROOT/assets"
  trap cleanup_runtime_credentials EXIT
  (($# > 0)) || set -- all
  [[ $1 == all ]] && set -- "${ALL_STAGES[@]}"
  for stage in "$@"; do
    declare -F "stage_$stage" >/dev/null || fail "unknown stage: $stage"
    # health and destroy act on what is deployed; the other stages build from the selected VM source.
    if [[ $stage != health && $stage != destroy ]]; then
      select_vm_source
      select_csc_host_os
      select_stock_dpu_bmc
    fi
    log "stage $stage: start"
    "stage_$stage"
    [[ $stage == topology ]] && stage_topology_finish
    log "stage $stage: done"
  done
}

main "$@"
