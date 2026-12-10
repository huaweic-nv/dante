#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail
export PATH="${HOME}/.local/bin:${HOME}/bin:/usr/local/bin:/snap/bin:${PATH}"
working=${DANTE_DPF_WORKING_DIRECTORY:?}
runtime=$working/dpf/runtime
[[ ! -L $working/dpf && ! -L $runtime ]] || { echo 'DPF ownership paths must not be symlinks' >&2; exit 1; }
install -d -m 0700 "$working/dpf"
exec 9>"$working/dpf/lifecycle.lock"
flock -n 9 || { echo 'another DPF lifecycle operation is running' >&2; exit 1; }
[[ -f $runtime/.dante-owned && $(<"$runtime/.dante-owned") == "$runtime" ]] || { echo 'DPF runtime ownership mismatch' >&2; exit 1; }
# shellcheck source=/dev/null
source "$runtime/environment"
[[ ! -f $runtime/destroyed ]] || { echo 'prepare-nico-dpf must run again after destruction' >&2; exit 1; }
adapter=$runtime/source/dante
example=$runtime/source/examples/nico-local-dpf
export DANTE_DPF_RUNTIME=$runtime
test -f "$runtime/prepared"
reconcile_api() {
  sudo -n python3 "${DANTE_DPF_ASSET_DIRECTORY:?}/dante/api_endpoint.py" "$runtime" "$KUBECTL_BIN" "$KUBECONFIG"
}
if [[ ${DANTE_DPF_CONTROL_PLANE_ONLY:-false} == true ]]; then
  test -f "$runtime/activated"
  test -f "$runtime/stack-owned"
  reconcile_api
  exit 0
fi
python3 "${DANTE_DPF_ASSET_DIRECTORY:?}/dante/runtime_artifacts.py" check "$runtime"
[[ -s $example/deploy-vm.yaml ]] || { echo 'prepared deployment stack missing; run the VM artifact build before deploying' >&2; exit 1; }
python3 "${DANTE_DPF_ASSET_DIRECTORY:?}/dante/deployment_stack.py" check "$example/vm.yaml" "$example/deploy-vm.yaml"
python3 "$DANTE_DPF_ASSET_DIRECTORY/dante/deployment_stack.py" launch "$example/deploy-vm.yaml" "$runtime/launch-vm.yaml" "${DANTE_DPF_HOST_MEMORY_MIB:-0}"
bash "${DANTE_DPF_ASSET_DIRECTORY:?}/dante/networks.sh" verify
if [[ ! -f $runtime/stack-owned ]]; then
  existing=$("$VM_BIN" --state-dir "$VM_STATE_DIR" ps --format json)
  python3 - "$example/vm.yaml" "$existing" <<'PY'
import json,sys,yaml
names = set(yaml.safe_load(open(sys.argv[1]))['vms'])
def walk(value):
    if isinstance(value,dict):
        if value.get('name') in names:
            raise SystemExit('refusing an existing unowned VM: '+value['name'])
        for item in value.values(): walk(item)
    elif isinstance(value,list):
        for item in value: walk(item)
walk(json.loads(sys.argv[2]))
PY
  touch "$runtime/stack-owned"
fi
# Imported attachment calls this adapter from the prepared source tree.
# Refresh deployment-only readiness logic without rebuilding any artifacts.
install -m 0755 "$DANTE_DPF_ASSET_DIRECTORY/dante/pxe-ready.sh" "$adapter/pxe-ready.sh"
if [[ ! -f $runtime/activated ]]; then
  bash "$adapter/activate.sh"
  touch "$runtime/activated"
fi
reconcile_api
python3 "$DANTE_DPF_ASSET_DIRECTORY/dante/pxe_artifacts.py" </dev/null
python3 "$DANTE_DPF_ASSET_DIRECTORY/dante/dns.py" </dev/null
if [[ ${DANTE_DPF_DISCOVERY_RETRY_SECONDS:-0} != 0 ]]; then
  python3 "$DANTE_DPF_ASSET_DIRECTORY/dante/discovery_retry.py" "$runtime" "$DANTE_DPF_DISCOVERY_RETRY_SECONDS" </dev/null
fi
# The compatibility service runs only with the DPU BMC proxy; activation starts
# none without it. With the proxy, reconcile the topology count for existing
# transient units as well as fresh deployments: systemd-run does not inherit
# the caller's exported environment. Without it, the service is not required,
# and a setting that an earlier deployment of this runtime left for it is removed.
reconcile_compatibility_topology() {
  local unit=$DANTE_DPF_UNIT_PREFIX-compatibility.service
  local directory=/run/systemd/system/$unit.d
  local dropin=$directory/20-dante-topology.conf
  local fragment
  [[ $NICO_LOCAL_HOST_COUNT == 3 ]] || { echo 'unexpected modeled DPF topology size' >&2; exit 1; }
  if [[ ${DANTE_DPF_ENABLE_PROXY:-true} != true ]]; then
    if sudo -n test -e "$dropin"; then
      fragment=$(sudo -n systemctl show "$unit" --property=FragmentPath --value)
      [[ -z $fragment || $fragment == "/run/systemd/transient/$unit" ]] || {
        echo 'refusing to update an unowned compatibility service' >&2; exit 1;
      }
      sudo -n rm -f "$dropin"
      sudo -n rmdir "$directory" 2>/dev/null || true
      sudo -n systemctl daemon-reload
    fi
    return 0
  fi
  if ! sudo -n test -f "$dropin" || ! sudo -n grep -qx 'Environment=NICO_LOCAL_HOST_COUNT=3' "$dropin"; then
    fragment=$(sudo -n systemctl show "$unit" --property=FragmentPath --value)
    [[ $fragment == "/run/systemd/transient/$unit" ]] || {
      echo 'refusing to update an unowned compatibility service' >&2; exit 1;
    }
    sudo -n install -d -m 0755 "$directory"
    printf '[Service]\nEnvironment=NICO_LOCAL_HOST_COUNT=3\n' | sudo -n tee "$dropin" >/dev/null
    sudo -n systemctl daemon-reload
    sudo -n systemctl restart "$unit"
  fi
}
reconcile_compatibility_topology
enrolled=$("$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" get dpus -n dpf-operator-system -o json </dev/null)
if [[ $(jq '.items | length' <<<"$enrolled") -gt 0 ]]; then
  # Installation changes disks and boot state. Never restore the blank stack
  # or restart guests after provisioning ownership has passed to NICo/DPF.
  jq -e 'all(.items[]; .spec.dpuDeviceName | test("^device-02-00-00-0[123]-00-01$"))' <<<"$enrolled" >/dev/null || {
    echo 'refusing to resume a stack with unrelated enrolled DPUs' >&2; exit 1;
  }
  echo 'Enrolled DPUs detected; preserving controller-owned guest disks, boot state, and power'
else
  # Remove the initial cloud-init drives before the official BFB boots, so
  # their user-data cannot override DPF's configuration. On resume, the launch
  # manifest still describes those original drives. Reapplying it would request
  # guest restarts and undo preparation; retain the owned prepared stack instead.
  if [[ ! -f $runtime/stock-targets-prepared ]]; then
    "$VM_BIN" --state-dir "$VM_STATE_DIR" stack up -f "$runtime/launch-vm.yaml" </dev/null
    "$example/start-power-controller.sh" </dev/null
    VM_BIN="$VM_BIN" bash "$DANTE_DPF_SOURCE/stock/examples/nico-local/rshim/prepare-targets.sh" 1 2 3 </dev/null
    touch "$runtime/stock-targets-prepared"
  else
    echo 'Retaining the owned prepared VM stack with cloud-init drives detached'
    "$example/start-power-controller.sh" </dev/null
  fi
  # Use current lifecycle validation with the recorded image/configuration inputs.
  bash "${DANTE_DPF_ASSET_DIRECTORY:?}/dante/setup.sh" </dev/null
  python3 "$DANTE_DPF_ASSET_DIRECTORY/dante/verify-vms.py" "$example/verify.sh" </dev/null
fi
# Once enrolled, NICo/DPF may intentionally power down hosts and their links.
# exercise-nico-machine-flow verifies the complete stack after provisioning.
touch "$runtime/deployed"
