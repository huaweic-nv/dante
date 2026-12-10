#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Restore a complete host-specific NICo disk bundle without running its Packer recipes."""
import copy
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

import yaml


TAGS = {
    "host-blank": "nico-local-dpf/host",
    "host-os": "nico-local-dpf/host-os",
    "dpu-target": "nico-local-dpf/dpu-target",
    "fabric": "nico-local-dpf/fabric:latest",
    "bmc-arm64": "nico-local/bmc-aarch64",
}


def tags_for(architecture):
    if architecture != "arm64":
        raise ValueError("official BFB VM catalogs require stock-rshim on ARM64")
    return dict(TAGS)


def selection(raw, architecture):
    images = json.loads(raw)
    tags = tags_for(architecture)
    if not isinstance(images, dict) or set(images) != set(tags):
        raise ValueError("published NICo VM images must contain the complete catalog of five images")
    for reference in images.values():
        if not isinstance(reference, str) or not re.fullmatch(
                r"nvcr\.io/[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)+@sha256:[0-9a-f]{64}", reference):
            raise ValueError("published NICo VM images must use immutable NGC digest references")
    return images


def prepared_stack(stack, architecture="arm64"):
    result = copy.deepcopy(stack)
    if result.get("version") != "0.6" or not result.get("name") or not result.get("vms"):
        raise ValueError("published NICo VM images require a native stack version 0.6")
    for machine in result["vms"].values():
        image = machine.get("image")
        tag = image.get("tag") if isinstance(image, dict) else image
        if (machine.get("board", {}).get("type") == "bluefield3-bmc"
                and isinstance(tag, str) and tag.startswith("nico-local/bf3-rw-flash:")):
            continue  # The vendor flash recipe is built locally with the stack.
        if tag not in tags_for(architecture).values():
            raise ValueError("stack image is outside the published NICo VM catalog: " + str(tag))
        machine["image"] = tag
    return result


def verify_rshim_bmc(image, recipe):
    """Reject legacy BMC disks, even if manually placed into a five-image map."""
    inputs = image.get("build_input", {}).get("manifest", {}).get("inputs", [])
    recorded = {(item.get("path"), item.get("hash")) for item in inputs if item.get("kind") == "file"}
    for name in ("dante-rshim-bmc-proxy", "run-rshim-proxy.sh",
                 "vm-nico-rshim-proxy.service", "first-boot.sh",
                 "rshim/install-bmc-rshim.sh", "rshim/stock-bfb.json"):
        digest = "sha256:" + hashlib.sha256((recipe / name).read_bytes()).hexdigest()
        if (name, digest) not in recorded:
            raise ValueError("published BMC does not match the selected RShim installation inputs: "
                             + name + "; rebuild and republish the stock-rshim BMC")


def restore(source, runtime, images, architecture="arm64"):
    stack_path = source / "examples/nico-local-dpf/vm.yaml"
    tags = tags_for(architecture)
    stack = prepared_stack(yaml.safe_load(stack_path.read_text()), architecture)
    vm = [os.environ["VM_BIN"], "--state-dir", os.environ["VM_STATE_DIR"]]
    for name, tag in tags.items():
        subprocess.run(vm + ["image", "pull", images[name], "--tag", tag], check=True)
    catalog = json.loads(subprocess.check_output(vm + ["image", "list", "--json"], text=True))
    current = {image["tag"]: image for image in catalog if image.get("current")}
    for name, tag in tags.items():
        image = current.get(tag, {})
        expected = "aarch64" if name == "dpu-target" or architecture == "arm64" else "x86_64"
        if image.get("arch") != expected or not image.get("managed"):
            raise ValueError("published NICo image has the wrong guest architecture: " + tag)
    verify_rshim_bmc(current[tags["bmc-arm64"]], source / "examples/nico-local/bmc")
    # Keep the original stack name and native devices. Only remove disk recipes,
    # so vm stack build prepares device/firmware packages without rebuilding VMs.
    with tempfile.NamedTemporaryFile(mode="w", prefix=".bundle-vm-", suffix=".yaml",
                                     dir=stack_path.parent, delete=False) as output:
        temporary = Path(output.name)
        yaml.safe_dump(stack, output, sort_keys=False)
    try:
        subprocess.run(vm + ["stack", "build", "-f", str(temporary)], check=True)
    finally:
        temporary.unlink(missing_ok=True)
    for name in ("host",):
        output = runtime / "inputs" / (name + "-image.vmi")
        output.unlink(missing_ok=True)
        subprocess.run(vm + ["image", "export", "--flatten", "nico-local-dpf/" + name + "-os",
                             "--output", str(output)], check=True)
    subprocess.run([sys.executable, str(source / "dante/deployment_stack.py"),
                    str(stack_path), str(stack_path.with_name("deploy-vm.yaml"))], check=True)


if __name__ == "__main__":
    selected = selection(os.environ["DANTE_VM_IMAGES_JSON"], os.environ["NICO_LOCAL_IMAGE_ARCH"])
    restore(Path(sys.argv[1]), Path(sys.argv[2]), selected, os.environ["NICO_LOCAL_IMAGE_ARCH"])
