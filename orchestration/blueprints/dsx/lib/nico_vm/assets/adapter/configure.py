#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Configure the NICo DPF example for the selected host."""
import importlib.util
import ipaddress
import json
import os
from pathlib import Path
import platform
import hashlib
import re
import shlex
import shutil
import sys
import uuid
import yaml

NETWORK_READY_JQ = '''if (.network | type) == "object" then
  .network.name == $network and .network.namespace_pid > 0
else
  .network == $network and (.network_id | type) == "string" and
  (.network_id | length) > 0 and .desired_state == "visible" and
  .operation_state == "ready" and .runtime == "present"
end'''


def replace_checked(path, old, new, count=1):
    text = path.read_text()
    if text.count(old) != count:
        raise ValueError(f"DPF example contract changed in {path.name}: expected {count} occurrences of {old!r}")
    path.write_text(text.replace(old, new))


def configure_service_verifier(example):
    """Verify the published service tag and the optional DPU agent override."""
    replace_checked(example/"verify-dpf.sh", 'for image in $expected_images; do',
                    'for image in $expected_images; do\n  image_tag=$DANTE_DPF_IMAGE_TAG\n'
                    '  if [ "$image" = forge-dpu-agent ]; then image_tag=${NICO_LOCAL_DPU_AGENT_TAG:-$image_tag}; fi')
    replace_checked(example/"verify-dpf.sh", '"/$image:nico-local"', '"/$image:$image_tag"')



def configure_external_fmds_verifier(example, adapter):
    """Adapt only a copied verifier to the NICo external-update metric contract."""
    replace_checked(example/"verify-dpf.sh", '''  metrics=$("$VM_BIN" shell "nico-local-dpf-dpu-$number" -- \\
    curl --fail --silent --show-error --max-time 5 "http://$agent_ip:8888/metrics")
  printf '%s\\n' "$metrics" | awk -f "$example_dir/dpu/external-fmds.awk"''',
        '  python3 ' + shlex.quote(str(adapter/"external_fmds.py")) + ''' \\
    "$VM_BIN" "nico-local-dpf-dpu-$number" "http://$agent_ip:8888/metrics"''')
    replace_checked(example/"verify-dpf.sh", 'is not using external FMDS; pod readiness alone is insufficient',
                    'did not show fresh external FMDS activity; pod readiness alone is insufficient')
    replace_checked(example/"verify-dpf.sh", 'inspect the agent startup log and FMDS availability before restarting the affected agent',
                    'inspect the agent update logs and FMDS availability before retrying verification')


def configure_native_device_image(source, stack):
    """Require paired native hardware and cache the unchanged DPU provisioner."""
    if stack.get("version") != "0.6":
        raise ValueError("DPF native devices require stack version 0.6")
    for number in range(1, 4):
        nic = f"mlx5nic-{number}"
        power = f"board-power-{number}"
        for device in (nic, power):
            definition = stack.get("devices", {}).get(device, {})
            build = Path(definition.get("build", ""))
            if not build.is_dir() or not build.resolve().is_relative_to(source.resolve()):
                raise ValueError("missing native device build input: " + device)
        for role, port, lifecycle in [("host", "host", ["observe"]), ("dpu", "chip", ["ensure_on"])]:
            name = f"nico-local-dpf-{role}-{number}"
            vm = stack["vms"][name]
            if vm.get("devices", {}).get("board_power") != dict(source=power, port=port, lifecycle=lifecycle):
                raise ValueError("invalid board power attachment: " + name)
            if stack["vms"][f"nico-local-dpf-{role}-bmc-{number}"].get("power_target") != name:
                raise ValueError("invalid BMC power target: " + name)
        dpu = stack["vms"][f"nico-local-dpf-dpu-{number}"]["devices"]
        for name, port, address in [("nic-client", "dpu", "0000:03:00.0"),
                                    ("nic-fabric-b", "dpu-b", "0000:03:00.1")]:
            if dpu.get(name) != dict(source=nic, port=port, network=f"nico-local-dpf-uplink-{number}" + ("b" if port == "dpu-b" else ""), pci_address=address):
                raise ValueError("invalid native DPU PCI attachment: " + name)
        if stack["vms"][f"nico-local-dpf-host-{number}"]["devices"].get("nic") != dict(source=nic, port="host"):
            raise ValueError("invalid native host NIC attachment")


def configure_device_modules(source):
    """Match device imports to the SDK embedded in DANTE's vm executable."""
    bundled = b"github.com/nvidia/dante/src/vm"
    oss = b"github.com/NVIDIA/vmctl"
    oss_devices = os.environ.get("DANTE_VM_SDK_MODULE") == oss.decode()
    for path in source.rglob("*"):
        if path.is_file() and (path.suffix == ".go" or path.name == "go.mod"):
            content = path.read_bytes()
            rewritten = content.replace(b"github.com/nvidia-dev/vmctl", bundled)
            if oss_devices and path.is_relative_to(source / "devices"):
                rewritten = rewritten.replace(bundled, oss)
            if rewritten != content:
                path.write_bytes(rewritten)


def configure_image_build_acceleration(source):
    """Parameterize verified copied recipes while preserving deployment defaults."""
    recipes = ["library/network/tor/" + arch + "/build" for arch in ("amd64", "arm64")]
    recipes += ["examples/nico-local-dpf/" + name for name in ("fabric", "host-os")]
    variables = '''
variable "vm_accelerator" {
  type = string
  default = "kvm"
  validation {
    condition = contains(["kvm", "tcg"], var.vm_accelerator)
    error_message = "VM accelerator must be kvm or tcg."
  }
}
variable "vm_cpu_model" {
  type = string
  default = "host"
}
'''
    for directory in recipes:
        recipe = source / directory / "Image.pkr.hcl"
        text = recipe.read_text()
        for key, literal, variable in (("accelerator", "kvm", "vm_accelerator"),
                                       ("cpu_model", "host", "vm_cpu_model")):
            text, count = re.subn(r'(?m)^([ \t]*' + key + r'[ \t]*=[ \t]*)"' + literal + r'"[ \t]*$',
                                 r'\g<1>var.' + variable, text)
            if count != 1 or re.search(r'variable\s+"' + variable + '"', text):
                raise ValueError("VM image accelerator recipe contract changed: " + str(recipe))
        recipe.write_text(text + variables)
    recipes += ["library/roots/" + name + "/build" for name in ("ubuntu-24.04-arm64", "ubuntu-26.04-arm64", "ubuntu-26.04-amd64")]
    recipes += ["examples/nico-local/bmc"]
    for directory in recipes:
        recipe = source / directory / "Image.pkr.hcl"
        text = recipe.read_text()
        accelerator = "nico_local_x86_accelerator" if directory == "examples/nico-local/bmc" else "vm_accelerator"
        condition = 'var.' + accelerator + ' == "tcg"'
        text, count = re.subn(r'(?m)^([ \t]*ssh_timeout[ \t]*=[ \t]*)("[0-9]+m")([ \t]*)$',
                             r'\g<1>' + condition + r' ? "60m" : \g<2>\g<3>\n  shutdown_timeout = ' + condition + ' ? "20m" : "5m"', text)
        if count != 1:
            raise ValueError("VM image SSH timeout recipe contract changed: " + str(recipe))
        recipe.write_text(text)


def write_phase_helpers(example, adapter):
    """Separate pre-enrollment setup from observation of controller-owned work."""
    source = (example / "provision-dpf.sh").read_text()

    def function(name):
        matches = re.findall(r"^" + re.escape(name) + r"\(\) \{.*?^\}", source, re.M | re.S)
        if len(matches) != 1:
            raise ValueError(f"DPF example contract changed: expected one {name} function")
        return matches[0] + "\n"

    header = '''# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
# Functions used by this DANTE lifecycle phase.
example_dir=$DANTE_DPF_SOURCE/examples/nico-local-dpf
namespace=${NICO_LOCAL_DPF_NAMESPACE:-dpf-operator-system}
cluster=${NICO_LOCAL_DPF_CLUSTER:-carbide-dpf-cluster}
wait_seconds=${NICO_LOCAL_DPF_WAIT_SECONDS:-2700}
[[ $wait_seconds =~ ^[1-9][0-9]*$ ]] || {
  echo 'NICO_LOCAL_DPF_WAIT_SECONDS must be positive decimal seconds' >&2
  exit 1
}
host_kubectl=$example_dir/guest-kubectl.sh
dpu_kubectl=$example_dir/guest-dpu-kubectl.sh
'''
    header += function("host_kube") + function("dpu_kube")
    setup = ["verify_runtime_cluster_artifacts", "wait_for_application_idle",
             "ensure_multus_crd", "configure_flannel_interface"]
    (adapter / "setup-functions.sh").write_text(header + "\n".join(map(function, setup)))

    observations = ["wait_for_dpu_daemonset", "configure_virtual_network_attachments",
                    "configure_virtual_host_interface", "wait_for_hbn_hardware",
                    "wait_for_virtual_hardware_consumers", "wait_for_object_name", "dpf_enrollment_query", "wait_for_dpu_node"]
    # Fresh deployments use the chart's native NVUE settings. Keep its Service
    # readiness checks, then assert the live environment instead of repairing
    # older DaemonSet overrides after machines have already been enrolled.
    agent = function("configure_dpu_agent_networking")
    boundary = "  # Restore the chart's arguments, not the live template's previous example"
    if agent.count(boundary) != 1:
        raise ValueError("DPF example contract changed: expected the DPU-agent restoration boundary")
    agent = agent.split(boundary, 1)[0].replace("configure_dpu_agent_networking()", "verify_dpu_agent_networking()", 1)
    agent += '''  jq -e --argjson expected "$native_nvue_env" '
    [.spec.template.spec.containers[] | select(.name == "nico-dpu-agent") |
      .env[] | select(.name | startswith("NVUE_")) | {value:null,valueFrom:null} + .] |
    sort_by(.name) == ($expected | sort_by(.name))
  ' <<<"$daemonset_json" >/dev/null || {
    echo 'NICo DPU agent must retain its chart-owned native NVUE environment' >&2
    return 1
  }
}
'''
    (adapter / "wait-functions.sh").write_text(header + "\n".join(map(function, observations)) + agent)


CACHED_DIRECTORIES = ("bin", "inputs", "boot-artifacts", "install-images", "cni")


def owned_cache(runtime):
    cache = runtime.parent / "cache"
    if runtime.is_symlink() or runtime.parent.is_symlink() or cache.is_symlink():
        raise ValueError("DPF cache ownership paths must not be symlinks")
    marker = cache / ".dante-owned"
    if cache.exists():
        if marker.is_symlink() or not marker.is_file() or marker.read_text().strip() != str(cache):
            raise ValueError("refusing an unowned DPF cache directory")
    else:
        cache.mkdir(mode=0o700)
        marker.write_text(str(cache) + "\n")
    return cache


def real_directory(path):
    if path.is_symlink() or (path.exists() and not path.is_dir()):
        raise ValueError("DPF cache entry must be a directory: " + str(path))
    path.mkdir(exist_ok=True, mode=0o700)
    return path


def bind_artifact_cache(runtime, snapshot, config):
    cache = owned_cache(runtime)
    digest = hashlib.sha256(json.dumps(config, sort_keys=True).encode())
    digest.update(platform.machine().encode())
    # A completed local package must not hide a newer input-derived OCI CNI.
    digest.update(b"\0linked-cni-cache\0" + os.environ.get("DANTE_DPF_CNI_CACHE_IMAGE", "").encode())
    # Keep package downloads across recipe changes. Generated artifacts and the
    # reusable CNI package belong to exact snapshot/configuration inputs.
    for name in ["dante-source-manifest.json", "dante/configure.py", "dante/build.sh",
                 "dante/build-bmc.sh", "dante/build-runtime.sh", "dante/stock_bfb.py",
                 "dante/stock_dpu_bmc.py", "dante/patch-bf3-usb.py", "dante/bf3-bfb-writer.go",
                 "dante/stock-dpu-bmc.pkr.hcl",
                 "dante/install-udev-capture.sh", "dante/install-sysroot-requeue.sh",
                 "examples/nico-local/build-bmc-mock.sh"]:
        digest.update(name.encode() + b"\0" + (snapshot/name).read_bytes())
    for shared in sorted((snapshot / "examples/nico-local").rglob("*")):
        if shared.is_file():
            digest.update(str(shared.relative_to(snapshot)).encode() + b"\0" + shared.read_bytes())
    if config["cni_artifacts_directory"]:
        for name in ["cni-image.id", "cni-image.ref", "cni-image.tar.gz"]:
            artifact_digest = hashlib.sha256()
            with (Path(config["cni_artifacts_directory"])/name).open("rb") as artifact:
                for block in iter(lambda: artifact.read(1024*1024), b""):
                    artifact_digest.update(block)
            digest.update(name.encode() + b"\0" + artifact_digest.digest())
    artifacts = real_directory(real_directory(cache/"artifacts")/digest.hexdigest())
    targets = {name: artifacts/name for name in CACHED_DIRECTORIES}
    targets["mkosi-cache"] = real_directory(cache/"mkosi")
    for name, target in targets.items():
        link = runtime/name
        if target.is_symlink() or (target.exists() and not target.is_dir()):
            raise ValueError("DPF cache entry must be a directory: " + str(target))
        if link.is_symlink():
            if link.readlink() != target:
                raise ValueError("DPF runtime cache link changed: " + str(link))
        elif link.exists():
            raise ValueError("DPF runtime artifacts need cleanup before relocation: " + str(link))
        else:
            link.symlink_to(target, target_is_directory=True)
        # CNI is installed atomically after a successful build and publication.
        if name != "cni":
            real_directory(target)
    return cache, artifacts


def preserve_legacy_cache(runtime):
    marker = runtime/".dante-owned"
    if runtime.is_symlink() or marker.is_symlink() or marker.read_text().strip() != str(runtime) or not (runtime/"destroyed").is_file():
        raise ValueError("DPF runtime must be owned and destroyed before preserving its cache")
    cache = owned_cache(runtime)
    mkosi = cache/"mkosi"
    if mkosi.is_symlink() or (mkosi.exists() and not mkosi.is_dir()):
        raise ValueError("DPF mkosi cache must be a directory, not a symlink")
    legacy = None
    for name in ("mkosi-cache",) + CACHED_DIRECTORIES:
        source = runtime/name
        if source.is_symlink() or not source.exists():
            continue
        if not source.is_dir():
            raise ValueError("DPF build artifact must be a directory: " + str(source))
        if name == "mkosi-cache" and not mkosi.exists():
            destination = mkosi
        else:
            if legacy is None:
                legacy = real_directory(real_directory(cache/"legacy")/uuid.uuid4().hex)
            destination = legacy/name
        # Same-filesystem rename preserves root-owned builder files without
        # reading their contents. Never retain credentials or VM disks here.
        source.rename(destination)


def configure_pxe_startup(source):
    attach = source / "library/nico/lab/attach-nico.sh"
    readiness = ('sh "$DANTE_DPF_SOURCE/dante/pxe-ready.sh" '
                 '"$ARM_PXE_BOOT_URL" "$X86_PXE_BOOT_URL"\n')
    # The imported lab starts API while PXE is deliberately at zero replicas.
    # NICo immediately creates its BFB, so a healthy deployment then waits for
    # DPF's ten-minute download retry. Keep the reference snapshot pristine.
    replace_checked(attach,
                    '# Start API and REST only after their runtime network attachments are final.\n',
                    '# Serve the selected boot artifacts before NICo creates its BFB.\n' +
                    readiness +
                    '# Start API and REST only after their runtime network attachments are final.\n')
    replace_checked(attach,
                    '  # A repeated activation first removes any stale stateless pod, then creates\n'
                    '  # exactly one replacement for each discovery service.\n',
                    '  # Preserve the prepared PXE pod: BFB downloads may already be active.\n'
                    '  # Verify its real boot URLs before enabling the other discovery services.\n'
                    '  ' + readiness)
    replace_checked(attach,
                    'for deployment in nico-pxe nico-dhcp nico-bmc-proxy nico-local-dhcp-relay; do',
                    'for deployment in nico-dhcp nico-bmc-proxy nico-local-dhcp-relay; do', 2)


def configure_tor_ports(source, stack):
    """Reserve an admin NIC and a spare slot within vmctl's 33-slot capacity."""
    tor = stack["vms"]["nico-local-dpf-tor"]
    retired = {
        "nico-local-dpf-uplink-16": "52:54:00:30:00:10",
        "nico-local-dpf-uplink-16b": "52:54:00:30:00:20",
    }
    for network, mac in retired.items():
        matches = [nic for nic in tor["nics"] if nic.get("network") == network]
        if matches != [{"network": network, "mac": mac}]:
            raise ValueError("unexpected ToR port to retire: " + network)
    def uses_retired_network(value):
        if isinstance(value, dict):
            return value.get("network") in retired or any(uses_retired_network(v) for v in value.values())
        if isinstance(value, list):
            return any(uses_retired_network(v) for v in value)
        return False
    consumers = [vm for name, vm in stack["vms"].items() if name != "nico-local-dpf-tor"]
    if uses_retired_network(consumers) or uses_retired_network(stack.get("devices", {})):
        raise ValueError("cannot retire a connected ToR DPU port")
    tor["nics"] = [nic for nic in tor["nics"] if nic["network"] not in retired]
    tor["nics"].append({"network": "nico-local-dpf-admin", "mac": "52:54:00:30:00:fd"})
    if len(tor["nics"]) != 32 or tor.get("max_nic_slots") != 33:
        raise ValueError("DANTE ToR requires 32 NICs and one spare slot")
    for network in retired:
        del stack["networks"][network]
    # Adapt the copied guest recipe and verifier, preserving raw upstream inputs.
    example = source / "examples/nico-local-dpf"
    replace_checked(example / "fabric/first-boot.sh", "seq 1 16", "seq 1 15")
    replace_checked(example / "fabric/first-boot.sh", "awk -v count=16", "awk -v count=15")
    replace_checked(example / "dpu/native-stack.jq",
                    "($ARGS.named.tor_uplink_pairs // 16)",
                    "($ARGS.named.tor_uplink_pairs // 15)")


def prepare(runtime, snapshot, config):
    ipaddress.IPv4Network(config["pod_cidr"], strict=True)
    # Both BMC roles run on the host CPU; only the DPU OS remains ARM64.
    # macOS names the same ARM64 architecture arm64; Linux artifacts use aarch64.
    arch = {"x86_64":"x86_64", "aarch64":"aarch64", "arm64":"aarch64"}[platform.machine()]
    if (runtime / "config.json").exists():
        if json.loads((runtime / "config.json").read_text()) != config or (runtime / "snapshot").read_text() != str(snapshot):
            raise ValueError("DPF inputs changed; destroy the existing DPF VM workspace before preparing the new snapshot/configuration")
    cache, artifacts = bind_artifact_cache(runtime, snapshot, config)
    source = runtime / "source"
    shutil.copytree(snapshot, source, dirs_exist_ok=True)
    configure_device_modules(source)
    example = source / "examples/nico-local-dpf"
    lab = source / "library/nico/lab"
    configure_pxe_startup(source)
    stack_file = example / "vm.yaml"
    spec = importlib.util.spec_from_file_location("dpf_stack_renderer", example / "render-stack.py")
    renderer = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(renderer)
    stack = renderer.render(3)
    configure_native_device_image(source, stack)
    configure_tor_ports(source, stack)
    # DANTE's DPF enrollment profile does not deploy nested VMaaS guests.
    # Keep ordinary host KVM and the workflow-owned firmware, rather than
    # importing the standalone example's optional EL2/VMaaS prerequisites.
    for number in range(1, 4):
        host = stack["vms"][f"nico-local-dpf-host-{number}"]
        host.pop("machine_type", None)
        host["cpu_model"] = "host"
        host["firmware"] = str(example / "host/output/host-firmware.fd")
    bmc_tag = "nico-local"
    _, repository = config["registry"].split("/", 1)
    control_plane = stack["vms"].pop("nico-local-dpf-nico")
    if len(stack["vms"]) != 13:
        raise ValueError("the DPF adapter expects three managed hosts and one fabric switch")
    # Preparation owns these exports before the VM stack exists.
    for suffix in ["admin", "oob-underlay", "fabric"]:
        name = "nico-local-dpf-" + suffix
        if stack["networks"][name] != {"mtu": 1500}:
            raise ValueError("unexpected DPF host-facing network: " + name)
        stack["networks"][name] = {"name": name, "external": True}
    for vm in stack["vms"].values():
        if "depends_on" in vm:
            vm["depends_on"] = [name for name in vm["depends_on"] if name != "nico-local-dpf-nico"]
        if "BMC_MOCK_IMAGE" in vm.get("env", {}):
            vm["env"]["BMC_MOCK_IMAGE"] = {"value": "192.168.50.250:32000/" + repository + "/bmc-mock:" + bmc_tag}
    shared_bmc = source / "examples/nico-local/bmc"
    for number in range(1, 4):
        for role in ("host", "dpu"):
            vm = stack["vms"][f"nico-local-dpf-{role}-bmc-{number}"]
            bmc_arch = arch
            vm["image"] = {"tag": "nico-local/bmc-" + bmc_arch,
                           "build": {"path": str(shared_bmc), "args": {
                               "nico_bmc_arch": bmc_arch,
                               "nico_bmc_virsh_binary": str(shared_bmc / "dante-vm-bmc-virsh")}}}
            env = vm["env"]
            env["NICO_BMC_IMAGE"] = env.pop("BMC_MOCK_IMAGE")
            env.update({key: {"value": value} for key, value in {
                "BMC_MAC": vm["nics"][0]["mac"], "BMC_MACHINE_ROLE": role,
                "BMC_INSTANCE_INDEX": str(number), "BMC_PORT": "443", "BMC_NTP_SERVER": "",
                # NICo drives Dell host BMCs with standard Redfish; see bmc/Image.pkr.hcl.
                "BMC_HARDWARE_PROFILE": "dell_poweredge_r750",
                "BMC_DPU_BMC_FIRMWARE": "BF-25.10-20", "BMC_DPU_BSP_FIRMWARE": "4.13.2",
                "BMC_DPU_NIC_FIRMWARE": "32.47.2682",
                "NICO_REDFISH_HOST_MAC": f"02:00:00:{number:02x}:00:02",
            }.items()})
    stack_file.write_text(yaml.safe_dump(stack, sort_keys=False))
    native_spec = runtime / "native-doca-spec.json"
    native_spec.write_text(json.dumps(yaml.safe_load((example/"flavors/doca-on-v1.yaml").read_text())["spec"]))
    stock_helper = importlib.util.spec_from_file_location("stock_bfb", source/"dante/stock_bfb.py")
    stock_module = importlib.util.module_from_spec(stock_helper)
    stock_helper.loader.exec_module(stock_module)
    stock_module.prepare(source, runtime, stack, config, native_spec)
    stack_file.write_text(yaml.safe_dump(stack, sort_keys=False))
    registry, repository = config["registry"].split("/", 1)
    bfb_service = yaml.safe_load((lab/"k8s/dpf-bfb-registry-service.yaml").read_text())
    bfb_ports = [port["nodePort"] for port in bfb_service["spec"]["ports"] if port["name"] == "http"]
    if len(bfb_ports) != 1 or type(bfb_ports[0]) is not int or not 1 <= bfb_ports[0] <= 65535:
        raise ValueError("DPF BFB service must declare one HTTP NodePort")
    environment = {name:str(value["value"]) for name,value in control_plane["env"].items() if "value" in value}
    pxe_repository = config["pxe_artifact_base_image"].split("@", 1)[0]
    if pxe_repository.rfind(":") > pxe_repository.rfind("/"):
        pxe_repository = pxe_repository.rsplit(":", 1)[0]
    bmc = config.get("bmc", {})
    stock_bmc = config.get("dpu_bmc")
    enable_proxy = True if stock_bmc is None else stock_bmc.get("enable_proxy", False)
    if type(enable_proxy) is not bool:
        raise ValueError("dpu_bmc.enable_proxy must be a boolean")
    environment.update({
        "DANTE_DPF_ENABLE_PROXY": "true" if enable_proxy else "false",
        "NICO_BMC_SOURCE_PATH":bmc.get("source_path", ""),
        "NICO_BMC_SOURCE_REPOSITORY":bmc.get("repository", ""),
        "NICO_BMC_SOURCE_REVISION":bmc.get("revision", ""),
        "DANTE_DPF_RUNTIME":str(runtime), "DANTE_DPF_SOURCE":str(source),
        "DANTE_DPF_CACHE":str(cache), "DANTE_DPF_ARTIFACTS":str(artifacts),
        "DANTE_DPF_REGISTRY":registry, "DANTE_DPF_REPOSITORY":repository,
        "DANTE_DPF_IMAGE_TAG":config["image_tag"], "DANTE_DPF_POD_CIDR":config["pod_cidr"],
        "DANTE_DPF_UNIT_PREFIX":"dante-nico-dpf-"+hashlib.sha256(str(runtime).encode()).hexdigest()[:10],
        "DANTE_DPF_REDFISH_CHAIN":"DANTE_DPF_"+hashlib.sha256(str(runtime).encode()).hexdigest()[:10].upper(),
        "DANTE_DPF_SCOUT":config["scout_binary_path"], "DANTE_DPF_NICO_SOURCE":config["source_path"],
        "DANTE_DPF_HOST_PXE_IMAGE":config["host_pxe_artifact_image"],
        "DANTE_DPF_CNI_INPUT":config["cni_artifacts_directory"],
        "DANTE_DPF_BFB_NODE_PORT":str(bfb_ports[0]),
        "VM_BIN":config["working_directory"]+"/bin/vm", "VM_STATE_DIR":config["working_directory"]+"/state",
        "KUBECTL_BIN":config["kubectl_path"], "KUBECONFIG":config["kubeconfig_path"],
        "NICO_LOCAL_KUBECTL_BIN":config["kubectl_path"], "NICO_LOCAL_KUBECONFIG":config["kubeconfig_path"],
        "NICO_LOCAL_HOST_ARCH":arch, "NICO_LOCAL_HOST_COUNT":"3",
        "NICO_LOCAL_REGISTRY_ENDPOINT":registry, "NICO_LOCAL_NICO_TAG":config["image_tag"],
        "VM_NICO_ENVIRONMENT_FILE":str(runtime/"environment"),
        "NICO_LOCAL_PROVISIONING_MODE_FILE":str(runtime/"provisioning-mode"),
        "NICO_LOCAL_PREPARED_MARKER":str(runtime/"attached-prepared"),
        "NICO_LOCAL_RENDER_TEMPLATE":str(lab/"render-template.py"),
        "NICO_LOCAL_PXE_ARTIFACT_BASE_IMAGE":config["pxe_artifact_base_image"],
        "NICO_LOCAL_PXE_STATIC_ARTIFACT_IMAGE":pxe_repository+":"+config["image_tag"]+"-dpf-pxe-static",
        "NICO_LOCAL_PXE_ARTIFACT_IMAGE":pxe_repository+":"+config["image_tag"]+"-dpf-pxe",
        "NICO_LOCAL_OCI_APPEND":str(runtime/"bin/oci-append"),
        "NICO_LOCAL_NATIVE_DOCA_SPEC":str(native_spec),
        "NICO_LOCAL_INSTALL_IMAGE_METADATA_ROOT":str(runtime/"install-images"),
        "NICO_LOCAL_DPU_IMAGE_METADATA_DIR":str(runtime/"install-images/dpu"),
        "NICO_LOCAL_HOST_IMAGE_METADATA_DIR":str(runtime/"install-images/host"),
        "NICO_LOCAL_RUNTIME_DIR":str(runtime/"dpu-kubeconfig"),
        "NICO_DPF_HELM_REPOSITORY":"oci://192.168.49.250:32443/"+repository,
        "NICO_DPF_SERVICE_REGISTRY":"192.168.50.250:32000/"+repository,
        "GOFLAGS":"-buildvcs=false", "BUILDX_GIT_INFO":"false", "BUILDX_GIT_LABELS":"false",
    })
    (runtime/"environment").write_text("".join(f"export {key}={shlex.quote(value)}\n" for key,value in sorted(environment.items())))
    (runtime/"config.json").write_text(json.dumps(config, sort_keys=True))
    (runtime/"snapshot").write_text(str(snapshot))
    (runtime/"provisioning-mode").write_text("dpf\n")
    for directory in ["bin", "boot-artifacts", "install-images", "inputs", "networks", "backups", "dpu-kubeconfig"]:
        (runtime/directory).mkdir(exist_ok=True)
    shutil.copytree(lab/"boot-artifacts", runtime/"boot-artifacts", dirs_exist_ok=True)
    shutil.copyfile(lab/"k8s/pxe-dpf-patch.json", lab/"k8s/pxe-patch.json")
    shutil.copyfile(lab/"k8s/dhcp-relay-dpf.yaml", lab/"k8s/dhcp-relay.yaml")
    replace_checked(lab/"k8s/dhcp-relay.yaml", "/usr/local/libexec/nico-local-dhcp-relay", str(runtime/"bin/dhcp-relay"))
    compatibility = lab/"enable-dpf-compatibility.sh"
    replace_checked(compatibility, "create_certificate redfish 192.168.50.250",
                    '[ "${1:-}" != --registry-only ] || exit 0\ncreate_certificate redfish 192.168.50.250')
    replace_checked(compatibility,"state_dir=/var/lib/nico-local/dpf-compatibility","state_dir="+shlex.quote(str(runtime/"dpf-compatibility")))
    replace_checked(compatibility,"redfish_chain=NICO_LOCAL_DPF_REDFISH","redfish_chain="+environment["DANTE_DPF_REDFISH_CHAIN"])
    replace_checked(compatibility,"10.1.0.0/16",config["pod_cidr"],2)
    replace_checked(compatibility, '  openssl req -x509', '  if [ -s "$certificate" ] && [ -s "$key" ] && openssl x509 -checkend 86400 -noout -in "$certificate" >/dev/null; then return; fi\n  openssl req -x509')
    # Publish through the same explicit HTTP transport as the CNI image;
    # do not require changing the existing Docker daemon's registry settings.
    # Only host-side executables need path adaptations; guest paths stay intact.
    pxe = lab/"build-pxe-artifacts.sh"
    replace_checked(pxe,"source_root=/usr/share/nico-local/source", "source_root="+shlex.quote(config["source_path"]))
    replace_checked(pxe,"asset_root=/usr/share/nico-local/boot-artifacts", "asset_root="+shlex.quote(str(runtime/"boot-artifacts")))
    replace_checked(pxe,"mkosi_cache=/var/cache/nico-local-mkosi", "mkosi_cache="+shlex.quote(str(cache/"mkosi")))
    replace_checked(pxe,"/usr/share/nico/forge-scout",shlex.quote(config["scout_binary_path"]),2)
    replace_checked(pxe,"/usr/local/libexec/nico-local-oci-append",shlex.quote(str(runtime/"bin/oci-append")),2)
    replace_checked(pxe,'rm -rf "$mkosi_cache"\nsync\nfstrim --all --verbose', '# Guest image disk reclamation is intentionally omitted on the existing host.')
    replace_checked(pxe,'fstrim --all --verbose', '# No host filesystem trim.')
    # Privileged builder containers leave root-owned files in this exact mktemp
    # directory. Keep the path guard while elevating cleanup.
    replace_checked(pxe, 'rm -rf -- "$work_dir"', 'sudo -n rm -rf -- "$work_dir"')
    replace_checked(pxe, 'rm -rf "$work_dir"', 'sudo -n rm -rf -- "$work_dir"')
    pxe_cache_spec = importlib.util.spec_from_file_location("dpf_pxe_cache", source / "dante/configure-pxe-cache.py")
    pxe_cache = importlib.util.module_from_spec(pxe_cache_spec)
    pxe_cache_spec.loader.exec_module(pxe_cache)
    pxe_cache.wire(source)
    # Runtime paths are service settings, so the same verified proxy binary
    # can be used by separate deployments and the artifact publication harness.
    helper_spec = importlib.util.spec_from_file_location("helpers", source/"dante/configure-helpers.py")
    helper_module = importlib.util.module_from_spec(helper_spec)
    # Keep generated bytecode out of the staged source/archive inputs.
    helper_path = source/"dante/configure-helpers.py"
    exec(compile(helper_path.read_bytes(), str(helper_path), "exec"), helper_module.__dict__)
    helper_module.configure(source)
    # Preserve verification and provisioning logic, replacing only CP transport.
    for name, command in [("guest-kubectl.sh",'exec "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG" "$@"'),
                          ("guest-dpu-kubectl.sh",'exec '+shlex.quote(str(lab/"dpu-kubectl.sh"))+' "$@"')]:
        (example/name).write_text('#!/bin/sh\nset -eu\n. '+shlex.quote(str(runtime/"environment"))+'\nif [ "${1:-}" = --kubeconfig ]; then shift 2; fi\n'+command+'\n')
    # Argo can create the agent DaemonSet before its referenced HBN Service.
    # Wait only for absence and retain the node-local routing checks.
    replace_checked(example/"provision-dpf.sh",
        '  native_service_json=$(dpu_kube get "service/$native_hbn_service" -n "$namespace" -o json)',
        '''  native_service_json=
  for _attempt in {1..300}; do
    native_service_json=$(dpu_kube get "service/$native_hbn_service" \\
      -n "$namespace" --ignore-not-found -o json) || return
    [[ -z "$native_service_json" ]] || break
    sleep 1
  done
  [[ -n "$native_service_json" ]] || {
    echo "timed out waiting for native HBN Service $namespace/$native_hbn_service" >&2
    return 1
  }''')
    write_phase_helpers(example, source / "dante")
    # NICo renders both standard and GB200 owners. Validate every HBN owner
    # and its referenced configuration/template with the topology predicates.
    topology = example/"configure-dpf-topology.sh"
    replace_checked(topology,
        'owner=$(jq -er \'[.items[] | select(.spec.services["doca-hbn"] != null)] |\n'
        '  if length == 1 then .[0] else error("expected one HBN deployment") end\' <<<"$deployments")',
        'owners=$(jq -ec \'[.items[] | select(.spec.services["doca-hbn"] != null)] |\n'
        '  if length > 0 then . else error("expected at least one HBN deployment") end\' <<<"$deployments")\n'
        'while IFS= read -r owner; do')
    replace_checked(topology,
        'echo "Validated NICo\'s native dual-uplink/intercept topology: $name"',
        'echo "Validated NICo\'s native dual-uplink/intercept topology: $name"\n'
        'done < <(jq -c \'.[]\' <<<"$owners")')
    # Retain the publisher's archive/config/manifest digest checks.
    publisher = example/"cni-image/publish.sh"
    replace_checked(publisher,"repository=nico/nico-local-ovs-cni", "repository="+shlex.quote(repository+"/nico-local-ovs-cni"))
    replace_checked(publisher, 'docker_cmd load --input "$artifacts/cni-image.tar.gz"\ndocker_cmd tag "$source_image" "localhost:32000/$repository:$tag"\ndocker_cmd push "localhost:32000/$repository:$tag"',
        'gzip -dc "$artifacts/cni-image.tar.gz" >"$work/image.tar"\n'
        'skopeo copy --dest-tls-verify=false --authfile "$work/docker-config/config.json" '
        '"docker-archive:$work/image.tar" "docker://'+registry+'/$repository:$tag"')
    replace_checked(publisher, 'mkdir "$work/docker-config"', 'mkdir "$work/docker-config"\nprintf \'%s\\n\' \'{"auths":{}}\' >"$work/docker-config/config.json"')
    replace_checked(publisher,"localhost:32000",registry)
    verifier = example/"verify.sh"
    replace_checked(verifier, '.network.name == $network and .network.namespace_pid > 0', NETWORK_READY_JQ)
    replace_checked(verifier, "expected_count=$((2 + 4 * NICO_LOCAL_HOST_COUNT))", "expected_count=$((1 + 4 * NICO_LOCAL_HOST_COUNT))")
    configure_service_verifier(example)
    configure_external_fmds_verifier(example, source/"dante")
    configure_image_build_acceleration(source)
    cache_spec = importlib.util.spec_from_file_location("vm_cache", source/"dante/configure-vm-cache.py")
    cache_module = importlib.util.module_from_spec(cache_spec)
    cache_spec.loader.exec_module(cache_module)
    cache_module.configure(source, Path(config["working_directory"])/"state")
    replace_checked(lab/"seed-credentials.sh",'image: "$registry/nico/nvmetal-carbide:$tag"','image: "$DANTE_DPF_REGISTRY/$DANTE_DPF_REPOSITORY/nico:$tag"')


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "preserve-cache":
        preserve_legacy_cache(Path(sys.argv[2]))
    else:
        prepare(Path(sys.argv[1]), Path(sys.argv[2]), json.loads(os.environ["DANTE_DPF_CONFIG"]))
