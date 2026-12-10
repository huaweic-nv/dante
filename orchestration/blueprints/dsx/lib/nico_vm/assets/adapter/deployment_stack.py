#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Resolve a built stack to device packages without invoking a compiler."""
import copy
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

import yaml


def render(stack, devices, registry):
    if stack.get("version") != "0.6":
        raise ValueError("deployment requires native stack version 0.6")
    result = copy.deepcopy(stack)
    available = {item["name"]: item for item in devices if item["stack"] == stack["name"]}
    for name, declaration in result.get("devices", {}).items():
        if "build" not in declaration and re.fullmatch(r"[^\s@]+@sha256:[0-9a-f]{64}", declaration.get("image", "")):
            continue
        built = available.get(stack["name"] + "/" + name)
        if not built or built.get("phase") != "ready":
            raise ValueError(f"device {name} is not prepared; run build-nico-vm-images first")
        if os.path.normpath(built.get("build", "")) != os.path.normpath(declaration.get("build", "")) or built.get("parameters", {}) != declaration.get("parameters", {}):
            raise ValueError(f"prepared device {name} does not match the stack")
        digest = built.get("image_digest", "")
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
            raise ValueError(f"prepared device {name} has no package digest")
        declaration.pop("build", None)
        declaration["image"] = f"{registry}/devices/{name}@{digest}"
    # Remove recipes as well as implicit device builds from the deployment input.
    for machine in result["vms"].values():
        image = machine.get("image")
        if isinstance(image, dict):
            machine["image"] = image["tag"]
    return result


def launch(stack, host_memory):
    if host_memory != 0 and host_memory < 4096:
        raise ValueError("host memory must be zero or at least 4096 MiB")
    result = copy.deepcopy(stack)
    normalize_images(result)
    # Older prepared bundles captured the adapter's incorrect backend port.
    # Correct only that legacy runtime value, preserving the artifact receipt.
    for machine in result["vms"].values():
        endpoint = machine.get("env", {}).get("NICO_CORE_API", {})
        if endpoint == {"value": "https://carbide-api.forge.:1079"}:
            machine["env"]["NICO_CORE_API"] = {"value": "https://carbide-api.forge."}
    if host_memory:
        for number in range(1, 4):
            result["vms"][f"nico-local-dpf-host-{number}"]["memory_mib"] = host_memory
    return result


def normalize_images(stack):
    # Older artifact receipts contain tag-only mappings. Keep the receipt
    # immutable while translating these to vm's existing-image syntax.
    for machine in stack["vms"].values():
        image = machine.get("image")
        if isinstance(image, dict):
            if set(image) != {"tag"} or not isinstance(image["tag"], str) or not image["tag"].strip():
                raise ValueError("deployment image must be a nonempty prepared tag without a build recipe")
            machine["image"] = image["tag"]


def main():
    if sys.argv[1] == "launch":
        source, destination = map(Path, sys.argv[2:4])
        stack = launch(yaml.safe_load(source.read_text()), int(sys.argv[4]))
        destination.write_text(yaml.safe_dump(stack, sort_keys=False))
        return
    check = sys.argv[1] == "check"
    source, destination = map(Path, sys.argv[2:] if check else sys.argv[1:])
    fingerprint = hashlib.sha256(source.read_bytes()).hexdigest()
    receipt = destination.with_suffix(".source.sha256")
    if check:
        if receipt.read_text().strip() != fingerprint:
            raise ValueError("VM stack changed since the artifact build; rebuild before deployment")
        prepared = yaml.safe_load(destination.read_text())
        original = yaml.safe_load(source.read_text())
        expected = copy.deepcopy(original)
        for name, declaration in expected.get("devices", {}).items():
            image = prepared["devices"][name].get("image", "")
            if not re.fullmatch(r"[^\s@]+@sha256:[0-9a-f]{64}", image):
                raise ValueError(f"device {name} is not pinned to a prepared package")
            if "image" in declaration and declaration["image"] != image:
                raise ValueError(f"prepared device {name} digest changed")
            declaration.pop("build", None)
            declaration["image"] = image
        for machine in expected["vms"].values():
            if isinstance(machine.get("image"), dict):
                machine["image"].pop("build", None)
        normalize_images(expected)
        normalize_images(prepared)
        if prepared != expected:
            raise ValueError("prepared deployment stack does not match the build input")
        return
    devices = json.loads(subprocess.check_output([
        os.environ["VM_BIN"], "--state-dir", os.environ["VM_STATE_DIR"], "device", "list"
    ], text=True))
    stack = render(yaml.safe_load(source.read_text()), devices,
                   os.environ["DANTE_DPF_REGISTRY"] + "/" + os.environ["DANTE_DPF_REPOSITORY"])
    temporary = destination.with_suffix(".tmp")
    temporary.write_text(yaml.safe_dump(stack, sort_keys=False))
    temporary.replace(destination)
    receipt.write_text(fingerprint + "\n")


if __name__ == "__main__":
    main()
