#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
runtime=${DANTE_DPF_RUNTIME:?}
source_root=${DANTE_DPF_SOURCE:?}
example=$source_root/examples/nico-local-dpf
lab=$source_root/library/nico/lab
source "$source_root/dante/image-cache.sh"
source "$source_root/dante/helper-cache.sh"
source "$source_root/dante/pxe-cache.sh"
source "$example/host-platform.sh"
nico_local_select_host_platform
export GOFLAGS=-buildvcs=false
cd "$source_root"
test -s "$runtime/inputs/host-image.vmi"
bash "$example/src/dpu-hardware-chart/tools/publish.sh" "oci://$DANTE_DPF_REGISTRY/$DANTE_DPF_REPOSITORY" --plain-http
for binary in bmc-proxy dhcp-relay registry-proxy; do
  dante_vm_build_helper "$NICO_LOCAL_IMAGE_ARCH" "$runtime/bin/$binary" "$example/src/$binary"
done
for binary in host-firmware-installer; do
  dante_vm_build_helper arm64 "$runtime/boot-artifacts/$binary" "$example/src/$binary"
done
dante_vm_build_helper "$NICO_LOCAL_IMAGE_ARCH" "$runtime/boot-artifacts/nico-local-tftpd" "$lab/cmd/nico-local-tftpd/main.go"
dante_vm_build_helper "$NICO_LOCAL_IMAGE_ARCH" "$runtime/bin/oci-append" "$lab/cmd/nico-local-oci-append/main.go"
if [[ $NICO_LOCAL_IMAGE_ARCH == amd64 ]]; then
  install -d "$runtime/boot-artifacts/x86_64"
  container=$(docker create "$DANTE_DPF_HOST_PXE_IMAGE")
  trap 'docker rm "$container" >/dev/null' EXIT
  for artifact in ipxe.efi scout.efi scout.squashfs; do
    docker cp "$container:/x86_64/$artifact" "$runtime/boot-artifacts/x86_64/$artifact"
  done
  docker rm "$container" >/dev/null
  trap - EXIT
fi
"$lab/build-pxe-artifacts.sh"
bfb=$(python3 "$source_root/stock/examples/rshim/stock-bfb.py" --cache "$DANTE_DPF_CACHE/stock-bfb")
python3 "$(dirname "${BASH_SOURCE[0]}")/stock_bfb.py" publish "$runtime" "$bfb"
if [[ -n ${DANTE_DPF_PXE_FINAL_CACHE_IMAGE:-} && ${DANTE_DPF_RUNTIME_CACHE_PUBLISH:-false} == true ]]; then
  base_id=$(docker image inspect --format '{{.Id}}' "$NICO_LOCAL_PXE_STATIC_ARTIFACT_IMAGE")
  digest=$(dante_dpf_input_digest final "$base_id" stock-bfb "$bfb" "$runtime/inputs/host-image.vmi")
  DANTE_DPF_FINAL_CACHE_REFERENCE=${DANTE_DPF_PXE_FINAL_CACHE_IMAGE}-inputs$digest
  dante_dpf_publish_final "$NICO_LOCAL_PXE_ARTIFACT_IMAGE"
fi


# Reuse a supplied validated CNI package, or export the unchanged vendor image.
cni_cache=$DANTE_DPF_ARTIFACTS/cni
if [[ ! -f $runtime/cni/.complete ]]; then
  cni_output=$(mktemp -d "$DANTE_DPF_ARTIFACTS/cni-build.XXXXXXXX")
  if [[ -n $DANTE_DPF_CNI_INPUT ]]; then
    for file in cni-image.id cni-image.ref cni-image.tar.gz; do
      test -s "$DANTE_DPF_CNI_INPUT/$file"
      cp "$DANTE_DPF_CNI_INPUT/$file" "$cni_output/$file"
    done
  elif dante_dpf_restore_cni "$cni_output"; then
    :
  else
    cache_status=$?
    [[ $cache_status == 3 ]] || exit "$cache_status"
    dante_dpf_export_stock_cni "$cni_output"
    dante_dpf_publish_cni "$cni_output"
  fi
  "$example/cni-image/publish.sh" "$cni_output"
  touch "$cni_output/.complete"
  test ! -e "$cni_cache" || { echo 'incomplete CNI package exists; retain it for inspection' >&2; exit 1; }
  mv "$cni_output" "$cni_cache"
else
  "$example/cni-image/publish.sh" "$runtime/cni"
fi
