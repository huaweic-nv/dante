#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -Eeuo pipefail

# The operator owns the endpoint inventory; root keeps the copy with the Redfish password.
readonly operator=${DSX_SITE_OPERATOR:?DSX_SITE_OPERATOR is required}
readonly operator_home=${DSX_SITE_OPERATOR_HOME:?DSX_SITE_OPERATOR_HOME is required}
operator_group=$(id -gn "$operator")
readonly operator_group
readonly destination=$operator_home/dsx-site-endpoints
readonly credentials=/root/.simulator-creds
readonly root=${DSX_SITE_ROOT:?DSX_SITE_ROOT is required}
readonly certificates="$root/certificates"
readonly secrets=${DSX_SITE_SECRETS_DIR:?DSX_SITE_SECRETS_DIR is required}
readonly redfish_password="$secrets/redfish-password"
readonly host_arch=${DSX_SITE_HOST_ARCH:?DSX_SITE_HOST_ARCH is required}

pending=$(mktemp "$operator_home/.dsx-site-endpoints.XXXXXX")
credentials_pending=$(mktemp /root/.simulator-creds.XXXXXX)
trap 'rm -f -- "$pending" "$credentials_pending"' EXIT
chmod 0600 "$pending"
cat >"$pending" <<EOF
SITE_REDFISH_USERNAME=root
CSC_HOST_IP=10.44.0.13
CSC_HOST_BMC_IP=10.44.1.14
CSC_HOST_BMC_CA_CERT=$certificates/csc-host-bmc.pem
CSC_DPU_IP=10.44.1.12
CSC_DPU_BMC_IP=10.44.1.11
CSC_DPU_BMC_CA_CERT=$certificates/csc-dpu-bmc.pem
DHS_HOST_BMC_IP=10.44.1.24
DHS_HOST_BMC_CA_CERT=$certificates/dhs-host-bmc.pem
DHS_DPU_IP=10.44.1.22
DHS_DPU_BMC_IP=10.44.1.21
DHS_DPU_BMC_CA_CERT=$certificates/dhs-dpu-bmc.pem
DH_HOST_BMC_IP=10.45.1.34
DH_HOST_BMC_CA_CERT=$certificates/dh-host-bmc.pem
DH_DPU_IP=10.45.1.32
DH_DPU_BMC_IP=10.45.1.31
DH_DPU_BMC_CA_CERT=$certificates/dh-dpu-bmc.pem
DH2_HOST_BMC_IP=10.45.1.44
DH2_HOST_BMC_CA_CERT=$certificates/dh2-host-bmc.pem
DH2_DPU_IP=10.45.1.42
DH2_DPU_BMC_IP=10.45.1.41
DH2_DPU_BMC_CA_CERT=$certificates/dh2-dpu-bmc.pem
DH3_HOST_BMC_IP=10.45.1.54
DH3_HOST_BMC_CA_CERT=$certificates/dh3-host-bmc.pem
DH3_DPU_IP=10.45.1.52
DH3_DPU_BMC_IP=10.45.1.51
DH3_DPU_BMC_CA_CERT=$certificates/dh3-dpu-bmc.pem
# The VMaaS tenant worker: dh-host, behind its DPF-managed DPU, by the product serial its SMBIOS reports.
VMAAS_WORKER_SERIAL=DSX-DH-0001
EOF
# The ARM type puts the DHS and DH hosts behind their DPUs (DANTE topology): NICo assigns
# their addresses, and the fabric router's services leg sits on site-admin.
if [[ $host_arch == arm64 ]]; then
  printf '%s\n' FABRIC_ROUTER_IP=10.44.0.254 >>"$pending"
else
  printf '%s\n' DHS_HOST_IP=10.44.0.23 DH_HOST_IP=10.45.0.33 DH2_HOST_IP=10.45.0.43 DH3_HOST_IP=10.45.0.53 >>"$pending"
fi
# site_teleport: the proxy and the operator's CI credentials (configure-dsx-site-teleport.sh).
teleport=$operator_home/dsx-site-teleport
if [[ -s $teleport/identity ]]; then
  printf '%s\n' TELEPORT_PROXY=10.44.0.1:443 "TELEPORT_CA_CERT=$teleport/ca.pem" \
    "TELEPORT_IDENTITY_FILE=$teleport/identity" "TELEPORT_SSH_KEY=$teleport/id_ecdsa" "TELEPORT_TSH=$teleport/tsh" \
    >>"$pending"
fi
chown "$operator:$operator_group" "$pending"
mv -f -- "$pending" "$destination"

[[ -s "$redfish_password" && ! -L "$redfish_password" ]]
password=$(<"$redfish_password")
[[ $password =~ ^[0-9A-Fa-f]{64}$ ]]
chmod 0600 "$credentials_pending"
cat "$destination" >"$credentials_pending"
printf 'SITE_REDFISH_PASSWORD=%s\n' "$password" >>"$credentials_pending"
chown root:root "$credentials_pending"
mv -f -- "$credentials_pending" "$credentials"
unset password
trap - EXIT

[[ $(stat -c '%U:%G %a' "$destination") == "$operator:$operator_group 600" ]]
[[ $(stat -c '%U:%G %a' "$credentials") == 'root:root 600' ]]
echo 'PASS published DSX site endpoint and access inventory'
