#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
# Publish DPF's BFB registry on the OOB bridge and print the address DPF hands out for it.
set -euo pipefail
lab=$DANTE_DPF_SOURCE/library/nico/lab
kube() { "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"; }
kube apply -f "$lab/k8s/dpf-bfb-registry-service.yaml" >&2
scheme=http
if [[ ${DANTE_DPF_ENABLE_PROXY:-true} != true ]]; then
  # Without the proxy a stock DPU BMC fetches the BFB itself, over HTTPS. The
  # registry answers that on its HTTPS port only.
  kube patch service/nico-local-dpf-bfb-registry -n dpf-operator-system --type=json \
    -p '[{"op":"replace","path":"/spec/ports/0/targetPort","value":8443}]' >&2
  # The installed DPU uses the same address as the package source for its
  # DPF agent, so the address has to name the scheme that port speaks.
  scheme=https
fi
printf '%s://192.168.50.250:%s\n' "$scheme" "$DANTE_DPF_BFB_NODE_PORT"
