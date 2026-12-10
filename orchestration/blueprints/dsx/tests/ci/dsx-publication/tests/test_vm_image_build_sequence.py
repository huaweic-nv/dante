# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""The final stack build must reuse the explicit BMC image's build inputs."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[3]
ADAPTER = ROOT / "src/dante/pkg/dsx/nico_vm/assets/adapter"
BUILD_SCRIPT = ADAPTER / "build.sh"

VM = r'''
import json, os, pathlib, sys
root = pathlib.Path(os.environ["TEST_ROOT"])
args = sys.argv[1:]
assert args[:2] == ["--state-dir", str(root / "state")], args
args = args[2:]
environment = {key.removeprefix("PKR_VAR_"): value for key, value in os.environ.items()
               if key.startswith("PKR_VAR_")}
with (root / "commands.jsonl").open("a") as output:
    output.write(json.dumps({"args": args, "environment": environment}) + "\n")

def bmc_inputs(values):
    # These are declared inputs of the real BMC recipe. The stack supplies the
    # helper path explicitly, while the standalone image call inherits it.
    return {"accelerator": values.get("nico_local_x86_accelerator", "kvm"),
            "architecture": values.get("nico_bmc_arch", "x86_64"),
            "helper": pathlib.Path(values["nico_bmc_virsh_binary"]).read_bytes().hex()}

if args[:2] == ["image", "build"]:
    tag = args[args.index("-t") + 1]
    if tag.startswith("nico-local/bmc-"):
        (root / "bmc-inputs.json").write_text(json.dumps(bmc_inputs(environment)))
elif args[:2] == ["stack", "build"]:
    stack = json.loads(pathlib.Path(args[args.index("-f") + 1]).read_text())
    build = stack["vms"]["bmc"]["image"]["build"]
    effective = {**environment, **build["args"]}
    first = json.loads((root / "bmc-inputs.json").read_text())
    current = bmc_inputs(effective)
    assert current == first, f"BMC stack cache inputs changed: {first} -> {current}"
    (root / "stack-cache-hit.json").write_text(json.dumps(current))
'''


class ImageBuildSequenceTests(unittest.TestCase):
    def test_explicit_images_and_stack_share_resolved_build_settings(self):
        cases = [("packer", True, "arm64", "tcg", "cortex-a72"),
                 ("packer", False, "arm64", "kvm", "host")]
        for builder, images_only, architecture, accelerator, cpu in cases:
            with self.subTest(builder=builder, images_only=images_only, architecture=architecture), tempfile.TemporaryDirectory() as directory:
                root = Path(directory).resolve()
                host_arch = "aarch64" if architecture == "arm64" else "x86_64"
                source = root / "source"
                example = source / "examples/nico-local-dpf"
                bmc = source / "examples/nico-local/bmc"
                for path in (source / "dante", example, bmc, source / "library/bmc/output/shims", source / "devices/mlx5/cmd/mlx5-device-uefi", source / "devices/rshim/bootmedia/loader", source / "scripts"):
                    path.mkdir(parents=True)
                rom = source / "devices/mlx5/cmd/mlx5-device-uefi/build-rom.sh"
                rom.parent.mkdir(parents=True, exist_ok=True)
                rom.write_text('touch "$TEST_ROOT/build-rom.called"\n')
                (root / "firmware.fd").touch()
                (root / "inputs").mkdir()
                (source / "devices/rshim/bootmedia/loader/build.sh").write_text("")
                (source / "dante/stock_bfb.py").write_text("")
                (source / "dante/stock_dpu_bmc.py").write_text("")
                shutil.copyfile(ADAPTER / "tenant-time.py", source / "dante/tenant-time.py")
                (root / "config.json").write_text(json.dumps({"source_path": str(source)}))
                values = source / "helm-prereqs/values/nico-core.yaml"
                values.parent.mkdir(parents=True)
                values.write_text(json.dumps({"nico-dhcp": {"config": {"kea": {
                    "hookParameters": {"ntpServer": "192.0.2.10,192.0.2.11"}}}}}))
                host_os = example / "host-os"
                host_os.mkdir()
                shutil.copyfile(ADAPTER.parent / "reference/examples/nico-local-dpf/host-os/Image.pkr.hcl",
                                host_os / "Image.pkr.hcl")
                (source / "dante/image-cache.sh").write_text("")
                (source / "dante/helper-cache.sh").write_text(
                    'dante_vm_build_helper() { mkdir -p "$(dirname "$2")"; printf helper > "$2"; }\n')
                (example / "host-platform.sh").write_text('''nico_local_select_host_platform() {
  export NICO_LOCAL_HOST_ARCH="$TEST_HOST_ARCH" NICO_LOCAL_IMAGE_ARCH="$TEST_IMAGE_ARCH"
  export NICO_LOCAL_HOST_FIRMWARE="$TEST_ROOT/firmware.fd"
}
''')
                stack = {"vms": {"bmc": {"image": {"tag": "nico-local/bmc-" + host_arch, "build": {
                    "path": str(bmc), "args": {"nico_bmc_arch": host_arch,
                                               "nico_bmc_virsh_binary": str(bmc / "dante-vm-bmc-virsh")}}}}}}
                (example / "vm.yaml").write_text(json.dumps(stack))
                for name in ("build-bmc.sh", "build-runtime.sh"):
                    (source / "dante" / name).write_text('touch "$TEST_ROOT/' + name + '.called"\n')
                (source / "dante/deployment_stack.py").write_text("")
                shutil.copyfile(ADAPTER / "image-build-accelerator.py", source / "dante/image-build-accelerator.py")
                guard = source / "scripts/require-library-kvm.sh"
                guard.write_text('#!/bin/sh\ntouch "$TEST_ROOT/kvm-required"\n')
                guard.chmod(0o755)
                vm = root / "vm"
                vm.write_text("#!" + sys.executable + "\n" + VM)
                vm.chmod(0o755)
                environment = {key: value for key, value in os.environ.items() if not key.startswith("PKR_VAR_")}
                environment.update(TEST_ROOT=str(root), DANTE_DPF_SOURCE=str(source), DANTE_DPF_RUNTIME=str(root),
                                   TEST_HOST_ARCH=host_arch, TEST_IMAGE_ARCH=architecture,
                                   VM_BIN=str(vm), VM_STATE_DIR=str(root / "state"), DANTE_DPF_SCOUT=str(root / "scout"),
                                   DANTE_DPF_VM_IMAGES_ONLY=str(images_only).lower(),
                                   DANTE_VM_IMAGE_ACCELERATOR="tcg", DANTE_VM_IMAGES_JSON="", DANTE_VM_IMAGE_REBUILD="false")
                result = subprocess.run(["bash", str(BUILD_SCRIPT)], env=environment,
                                        capture_output=True, text=True, timeout=30)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual((host_os / "90-nico-local.sources").read_text(),
                                 "server 192.0.2.10 iburst\nserver 192.0.2.11 iburst\n")
                self.assertIn("/etc/chrony/sources.d/90-nico-local.sources",
                              (host_os / "Image.pkr.hcl").read_text())
                calls = [json.loads(line) for line in (root / "commands.jsonl").read_text().splitlines()]
                image_builds = [call for call in calls if call["args"][:2] == ["image", "build"]]
                stack_builds = [call for call in calls if call["args"][:2] == ["stack", "build"]]
                self.assertEqual(len(image_builds), 6)
                self.assertEqual(len(stack_builds), 1)
                self.assertEqual(stack_builds[0]["args"], ["stack", "build", "-f", str(example / "vm.yaml")])
                self.assertEqual(calls[-1], stack_builds[0])
                self.assertEqual(sum(call["args"][:2] == ["image", "export"] for call in calls), 1)
                arm_tags = {"library/ubuntu-24.04-arm64:latest", "library/dpu:latest",
                            "nico-local-dpf/dpu-os", "nico-local-dpf/dpu-target"}
                cross_arch_calls = 0
                for call in image_builds + stack_builds:
                    tag = call["args"][call["args"].index("-t") + 1] if "-t" in call["args"] else None
                    cross_arch = architecture == "amd64" and tag in arm_tags
                    cross_arch_calls += cross_arch
                    self.assertEqual(call["environment"].get("vm_accelerator"), None if cross_arch else accelerator)
                    self.assertEqual(call["environment"].get("vm_cpu_model"), None if cross_arch else cpu)
                    self.assertEqual(call["environment"].get("nico_local_x86_accelerator"), None if cross_arch else accelerator)
                    self.assertNotIn("--no-cache", call["args"])
                self.assertEqual(cross_arch_calls, 4 if architecture == "amd64" else 0)
                self.assertEqual(json.loads((root / "stack-cache-hit.json").read_text()), {
                    "accelerator": accelerator, "architecture": host_arch, "helper": b"helper".hex()})
                self.assertTrue((root / "build-rom.called").exists())
                self.assertEqual((root / "kvm-required").exists(), builder == "packer" and not images_only)
                self.assertEqual((root / "build-runtime.sh.called").exists(), not images_only)


if __name__ == "__main__":
    unittest.main()
