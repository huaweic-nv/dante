#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
source "$DANTE_DPF_SOURCE/dante/image-cache.sh"
source "$DANTE_DPF_SOURCE/dante/helper-cache.sh"
runtime=$DANTE_DPF_RUNTIME
source_root=$DANTE_DPF_SOURCE
example=$source_root/examples/nico-local-dpf
source "$example/host-platform.sh"
nico_local_select_host_platform
native_accelerator=kvm
if [[ ${DANTE_DPF_VM_IMAGES_ONLY:-false} == true ]]; then
 native_accelerator=$(python3 "$source_root/dante/image-build-accelerator.py" "${DANTE_VM_IMAGE_ACCELERATOR:-auto}")
fi
native_cpu=host
if [[ $native_accelerator == tcg ]]; then
  if [[ $NICO_LOCAL_IMAGE_ARCH == arm64 ]]; then native_cpu=cortex-a72
  else native_cpu=qemu64; fi
fi
printf 'VM image build accelerator: %s (%s)\n' "$native_accelerator" "$native_cpu"
if [[ $native_accelerator == kvm ]]; then "$source_root/scripts/require-library-kvm.sh"; fi
cd "$source_root"
export GOFLAGS=-buildvcs=false
bash "$source_root/devices/mlx5/cmd/mlx5-device-uefi/build-rom.sh"
install -d "$example/host/output"
test -r "$NICO_LOCAL_HOST_FIRMWARE"
ln -sfn "$NICO_LOCAL_HOST_FIRMWARE" "$example/host/output/host-firmware.fd"
bash "$source_root/dante/build-bmc.sh"
python3 "$source_root/dante/stock_dpu_bmc.py" "$runtime"
# Restored disks still require locally compiled native device firmware. Build
# the proxy too so restore can verify the BMC's exact RShim build inputs.
bash "$source_root/devices/rshim/bootmedia/loader/build.sh"
dante_vm_build_helper "$NICO_LOCAL_IMAGE_ARCH" "$source_root/examples/nico-local/bmc/dante-rshim-bmc-proxy" \
  "$source_root/stock/examples/nico-local/src/bmc-proxy"
if [[ -n ${DANTE_VM_IMAGES_JSON:-} && $DANTE_VM_IMAGES_JSON != '{}' ]]; then
  python3 "$source_root/dante/restore-vm-images.py" "$source_root" "$runtime"
  python3 "$source_root/dante/stock_bfb.py" authorize "$runtime"
  if [[ ${DANTE_DPF_VM_IMAGES_ONLY:-false} != true ]]; then
    bash "$source_root/dante/build-runtime.sh"
  fi
  exit 0
fi
build_binary() {
  local architecture=$1 name=$2
  dante_vm_build_helper "$architecture" "$runtime/inputs/$name" "$example/src/$name"
  export "PKR_VAR_nico_local_${name//-/_}_binary=$runtime/inputs/$name"
}
native_vm() {
  # Stack builds revisit native image recipes; preserve their cache inputs
  # without applying a native x86 CPU model to the separate ARM DPU builds.
  PKR_VAR_vm_accelerator="$native_accelerator" PKR_VAR_vm_cpu_model="$native_cpu" \
    PKR_VAR_nico_local_x86_accelerator="$native_accelerator" "$VM_BIN" "$@"
}
native_image() {
  local -a rebuild=()
  local image_started=$SECONDS
  [[ ${DANTE_VM_IMAGE_REBUILD:-false} != true ]] || rebuild=(--no-cache)
  printf 'Starting VM image: %s\n' "$*"
  native_vm --state-dir "$VM_STATE_DIR" image build "${rebuild[@]}" "$@"
  printf 'Completed VM image in %s seconds: %s\n' "$((SECONDS - image_started))" "$*"
}
arm_image() { native_image "$@"; }
native_image -t "library/ubuntu-26.04-$NICO_LOCAL_IMAGE_ARCH:latest" "$source_root/library/roots/ubuntu-26.04-$NICO_LOCAL_IMAGE_ARCH/build"
native_image -t "library/tor-$NICO_LOCAL_IMAGE_ARCH:latest" "$source_root/library/network/tor/$NICO_LOCAL_IMAGE_ARCH/build"
PKR_VAR_nico_fabric_arch="$NICO_LOCAL_HOST_ARCH" native_image -t nico-local-dpf/fabric:latest "$example/fabric"
build_binary "$NICO_LOCAL_IMAGE_ARCH" tenant-bgp
python3 "$source_root/dante/tenant-time.py" "$runtime"
PKR_VAR_nico_host_arch="$NICO_LOCAL_HOST_ARCH" native_image -t nico-local-dpf/host-os "$example/host-os"
export PKR_VAR_nico_scout_binary=$DANTE_DPF_SCOUT
# DPUs are ARM64 even when the managed hosts use x86 images. Rebuild shared
# helpers after host-os has consumed the native binaries.
for binary in host-firmware-installer; do
  build_binary arm64 "$binary"
done
dante_vm_build_helper "$NICO_LOCAL_IMAGE_ARCH" "$source_root/library/bmc/output/shims/vm-bmc-virsh" \
  "$source_root/library/bmc/shims/virsh/cmd/vm-bmc-virsh" '-ldflags=-s -w'
bmc_build=$source_root/examples/nico-local/bmc
install -m 0755 "$source_root/library/bmc/output/shims/vm-bmc-virsh" "$bmc_build/dante-vm-bmc-virsh"
PKR_VAR_nico_bmc_arch="$NICO_LOCAL_HOST_ARCH" \
PKR_VAR_nico_bmc_virsh_binary="$bmc_build/dante-vm-bmc-virsh" \
  native_image -t "nico-local/bmc-$NICO_LOCAL_HOST_ARCH" "$bmc_build"
arm_image -t nico-local-dpf/dpu-target "$source_root/stock/examples/dpf/images/target"
python3 "$source_root/dante/stock_bfb.py" authorize "$runtime"
for name in host; do
  output=$runtime/inputs/$name-image.vmi
  rm -f -- "$output"
  "$VM_BIN" --state-dir "$VM_STATE_DIR" image export --flatten "nico-local-dpf/$name-os" --output "$output"
done
if [[ ${DANTE_DPF_VM_IMAGES_ONLY:-false} == true ]]; then
  PKR_VAR_nico_host_arch="$NICO_LOCAL_HOST_ARCH" PKR_VAR_nico_bmc_arch="$NICO_LOCAL_HOST_ARCH" \
    native_vm --state-dir "$VM_STATE_DIR" stack build -f "$example/vm.yaml"
  python3 "$source_root/dante/deployment_stack.py" "$example/vm.yaml" "$example/deploy-vm.yaml"
  exit 0
fi
bash "$source_root/dante/build-runtime.sh"
PKR_VAR_nico_host_arch="$NICO_LOCAL_HOST_ARCH" PKR_VAR_nico_bmc_arch="$NICO_LOCAL_HOST_ARCH" \
  native_vm --state-dir "$VM_STATE_DIR" stack build -f "$example/vm.yaml"
python3 "$source_root/dante/deployment_stack.py" "$example/vm.yaml" "$example/deploy-vm.yaml"
