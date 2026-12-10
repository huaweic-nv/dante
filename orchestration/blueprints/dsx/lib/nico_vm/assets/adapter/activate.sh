#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
runtime=$DANTE_DPF_RUNTIME
example=$DANTE_DPF_SOURCE/examples/nico-local-dpf
lab=$DANTE_DPF_SOURCE/library/nico/lab
adapter=$DANTE_DPF_SOURCE/dante
kube() { "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"; }
kube get crd network-attachment-definitions.k8s.cni.cncf.io >/dev/null
kube get dpfoperatorconfig/dpfoperatorconfig -n dpf-operator-system >/dev/null
kube get dpudevices -n dpf-operator-system -o json | jq -e \
  'all(.items[]; .spec.serialNumber as $serial | ["MT020000010003","MT020000020003","MT020000030003"] | index($serial) != null)' >/dev/null || {
    echo 'the modeled DPF example requires an isolated NICo site with no other DPU devices' >&2; exit 1;
  }
kube get dpucluster/carbide-dpf-cluster -n dpf-operator-system -o json | \
  jq -e '.spec.clusterEndpoint.keepalived.vip == "192.168.50.232"' >/dev/null || {
    echo 'deploy-nico-prerequisites must use the prepared DPF interface and DPU cluster VIP' >&2; exit 1;
  }
python3 "$adapter/k8s_state.py" "$runtime" before
record_applied() {
  local status=$?
  trap - EXIT
  if ! python3 "$adapter/k8s_state.py" "$runtime" after; then
    echo 'could not record the applied DPF attachment; retain the runtime directory for recovery' >&2
    exit 1
  fi
  exit "$status"
}
trap record_applied EXIT
start_unit() {
  local suffix=$1
  shift
  local unit=$DANTE_DPF_UNIT_PREFIX-$suffix.service
  printf '%s\n' "$unit" >>"$runtime/units"
  if ! sudo -n systemctl is-active --quiet "$unit"; then
    sudo -n systemd-run --unit "$unit" --collect --property=Restart=on-failure \
      --property=RestartSec=2s "$@"
  fi
}
enable_proxy=${DANTE_DPF_ENABLE_PROXY:-true}
if [[ $enable_proxy == true ]]; then
  start_unit compatibility /usr/bin/env "NICO_LOCAL_HOST_COUNT=$NICO_LOCAL_HOST_COUNT" "$lab/enable-dpf-compatibility.sh"
  for attempt in {1..60}; do
    if sudo -n test -s "$runtime/dpf-compatibility/registry.crt" && \
       sudo -n test -s "$runtime/dpf-compatibility/redfish.crt"; then break; fi
    sleep 1
  done
else
  for suffix in compatibility redfish-{1..3}; do
    unit=$DANTE_DPF_UNIT_PREFIX-$suffix.service
    if sudo -n systemctl is-active --quiet "$unit"; then
      sudo -n systemctl stop "$unit"
    fi
  done
  if sudo -n iptables -w -t nat -S "$DANTE_DPF_REDFISH_CHAIN" >/dev/null 2>&1; then
    sudo -n iptables -w -t nat -F "$DANTE_DPF_REDFISH_CHAIN"
  fi
  sudo -n env "NICO_LOCAL_HOST_COUNT=$NICO_LOCAL_HOST_COUNT" "$lab/enable-dpf-compatibility.sh" --registry-only
fi
sudo -n test -s "$runtime/dpf-compatibility/registry.crt"
start_unit registry-tls "$runtime/bin/registry-proxy" 192.168.49.250:32443 "http://$DANTE_DPF_REGISTRY" \
  "$runtime/dpf-compatibility/registry.crt" "$runtime/dpf-compatibility/registry.key"
start_unit registry-http "$runtime/bin/registry-proxy" 192.168.50.250:32000 "http://$DANTE_DPF_REGISTRY" - -
if [[ $enable_proxy == true ]]; then
  for number in 1 2 3; do
    start_unit "redfish-$number" \
      "$runtime/bin/bmc-proxy" "$number" \
      "$runtime/dpf-compatibility/redfish.crt" "$runtime/dpf-compatibility/redfish.key"
  done
fi
curl --retry 30 --retry-all-errors --retry-delay 1 --connect-timeout 5 \
  --fail --silent --show-error --insecure --noproxy '*' https://192.168.49.250:32443/v2/ >/dev/null
kube apply -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: nico-local-oci-helm
  namespace: dpf-operator-system
  labels:
    argocd.argoproj.io/secret-type: repository
stringData:
  name: dante-nico-dpf
  url: 192.168.49.250:32443/$DANTE_DPF_REPOSITORY
  type: helm
  enableOCI: "true"
  insecure: "true"
EOF
"$lab/publish-site-root.sh" --dpf-only
bfb_registry=$("$adapter/bfb-registry.sh")
node_ip=$(<"$runtime/kubernetes-api-address")
operator_patch=$(jq -nc --arg ip "$node_ip" --arg bfb "$bfb_registry" '{spec:{overrides:{kubernetesAPIServerVIP:$ip,kubernetesAPIServerPort:16443},provisioningController:{registry:{loadBalancerAddress:$bfb}}}}')
kube patch dpfoperatorconfig/dpfoperatorconfig -n dpf-operator-system --type=merge -p "$operator_patch"
KUBECTL_BIN="$example/guest-kubectl.sh" "$example/configure-ovs-cni.sh" "$(<"$runtime/cni/cni-cluster.ref")"

# DPF controllers use the proxy certificate in addition to the system roots.
cat /etc/ssl/certs/ca-certificates.crt >"$runtime/registry-ca.pem"
sudo -n cat "$runtime/dpf-compatibility/registry.crt" >>"$runtime/registry-ca.pem"
kube create configmap nico-local-dpf-registry-ca -n dpf-operator-system \
  --from-file="ca-certificates.crt=$runtime/registry-ca.pem" --dry-run=client -o yaml | kube apply -f -
controller_patch=$(jq -nc --arg digest "$(sha256sum "$runtime/registry-ca.pem" | cut -d ' ' -f1)" '{spec:{template:{metadata:{annotations:{"nico-local.nvidia.com/registry-ca-sha256":$digest}},spec:{containers:[{name:"manager",env:[{name:"SSL_CERT_FILE",value:"/etc/nico-local/ca-certificates.crt"}],volumeMounts:[{name:"nico-local-registry-ca",mountPath:"/etc/nico-local/ca-certificates.crt",subPath:"ca-certificates.crt",readOnly:true}]}],volumes:[{name:"nico-local-registry-ca",configMap:{name:"nico-local-dpf-registry-ca"}}]}}}}')
kube patch deployment/dpuservice-controller-manager -n dpf-operator-system --type=strategic -p "$controller_patch"
kube rollout status deployment/dpuservice-controller-manager -n dpf-operator-system --timeout=5m
kube rollout status deployment/dpf-provisioning-controller-manager -n dpf-operator-system --timeout=5m

"$lab/attach-nico.sh" --prepare-control-plane
python3 "$adapter/dns.py"
kube rollout status deployment/nico-local-dpf-dns -n nico-system --timeout=3m
"$lab/configure-dpf-bfb.sh"
bash "$example/hbn/configure-site.sh"
bash "$example/src/dpu-hardware-chart/tools/configure.sh" "$NICO_DPF_HELM_REPOSITORY"
# The existing control plane already ran NICo's startup initialization. Before
# starting modeled hardware, use the guarded initialization path:
# it requires no enrolled hardware, stops NICo, releases only NICo-owned future
# deployment references, replaces the flavor, and lets NICo recreate its owners.
"$lab/configure-static-dpf.sh" --image-build
"$lab/attach-nico.sh"
"$lab/publish-site-root.sh" --pxe-only
"$lab/seed-credentials.sh"
