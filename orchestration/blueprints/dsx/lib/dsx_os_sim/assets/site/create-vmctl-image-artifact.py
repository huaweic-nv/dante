#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Create a vm image artifact from a flattened QCOW2 disk.

Without --board-flash the artifact is a vm.image/v1 archive. With it the disk must be a 128 MiB QCOW2 (checked with
qemu-img) and the artifact is a one-layer vm.image/v2 archive, which records the disk's virtual size: vm checks that
size for images it attaches as a board's writable flash.
"""

from __future__ import annotations

import argparse
import gzip
import hashlib
import io
import json
from pathlib import Path
import shlex
import subprocess
import tarfile


def compact_json(value: object) -> bytes:
    return json.dumps(value, separators=(",", ":"), ensure_ascii=True).encode()


def sha256_file(path: Path) -> tuple[int, str]:
    digest = hashlib.sha256()
    size = 0
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            size += len(chunk)
            digest.update(chunk)
    return size, "sha256:" + digest.hexdigest()


def build_manifest(args: argparse.Namespace) -> dict[str, object]:
    disk = Path(args.disk)
    size, content_digest = sha256_file(disk)
    probes = None
    if args.probe_command is not None:
        probes = {
            "version": 1,
            "readiness": {
                "provider": "ssh",
                "timeout": "3s",
                "interval": args.probe_interval,
                "attempts": 100,
                "user": "vm",
                "command": shlex.split(args.probe_command),
            },
        }
    identity = {
        "version": 2,
        "contentDigest": content_digest,
        "format": "qcow2",
        "arch": args.arch,
        "cpus": args.cpus,
        "memoryMiB": args.memory_mib,
        "bootOnceNetwork": args.boot_once_network,
        "sshUser": "vm",
    }
    if args.board_flash:
        info = json.loads(subprocess.check_output(["qemu-img", "info", "--output=json", disk]))
        if info["format"] != "qcow2" or info["virtual-size"] != 128 << 20:
            raise ValueError("BlueField writable flash must be a 128 MiB QCOW2 disk")
        identity = {"version": 3, "contentDigest": content_digest, "virtualSizeBytes": info["virtual-size"],
                    **{key: value for key, value in identity.items() if key not in ("version", "contentDigest")}}
    # vmctl omits absent probes from the identity it hashes (omitempty).
    if probes is not None:
        identity["probes"] = probes
    image_hash = "sha256:" + hashlib.sha256(compact_json(identity)).hexdigest()
    manifest = {
        "schema": "vm.image/v1",
        "identityVersion": 2,
        "hash": image_hash,
        "source": {
            "name": args.name,
            "version": 1,
            "createdAt": "1970-01-01T00:00:01Z",
        },
        "disk": {
            "name": "disk.qcow2",
            "format": "qcow2",
            "sizeBytes": size,
            "contentDigest": content_digest,
        },
        "hardware": {
            "arch": args.arch,
            "cpus": args.cpus,
            "memoryMiB": args.memory_mib,
            "bootOnceNetwork": args.boot_once_network,
        },
        "sshUser": "vm",
    }
    if probes is not None:
        manifest["probes"] = probes
    if args.board_flash:
        layer = {key: manifest[key] for key in ("hash", "hardware", "disk", "sshUser")}
        layer.update(identityVersion=3, virtualSizeBytes=identity["virtualSizeBytes"])
        if probes is not None:
            layer["probes"] = probes
        layer["disk"]["name"] = f"layers/{image_hash.removeprefix('sha256:')}/disk.qcow2"
        return {"schema": "vm.image/v2", "source": manifest["source"], "topHash": image_hash, "layers": [layer]}
    return manifest


def write_artifact(disk: Path, output: Path, manifest: dict[str, object]) -> None:
    encoded = compact_json(manifest)
    with output.open("wb") as raw:
        with gzip.GzipFile(fileobj=raw, mode="wb", mtime=0) as compressed:
            with tarfile.open(fileobj=compressed, mode="w") as archive:
                manifest_info = tarfile.TarInfo("manifest.json")
                manifest_info.size = len(encoded)
                manifest_info.mode = 0o600
                manifest_info.mtime = 0
                archive.addfile(manifest_info, io.BytesIO(encoded))
                # A layered manifest names its disk by the layer.
                disk_name = manifest["layers"][0]["disk"]["name"] if "layers" in manifest else "disk.qcow2"
                disk_info = archive.gettarinfo(str(disk), arcname=disk_name)
                disk_info.uid = disk_info.gid = 0
                disk_info.uname = disk_info.gname = "root"
                disk_info.mode = 0o600
                disk_info.mtime = 0
                with disk.open("rb") as source:
                    archive.addfile(disk_info, source)


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser()
    parser.add_argument("--board-flash", action="store_true")
    parser.add_argument("--disk", required=True)
    parser.add_argument("--output", required=True)
    parser.add_argument("--name", required=True)
    parser.add_argument("--arch", choices=("x86_64", "aarch64"), required=True)
    parser.add_argument("--cpus", type=int, default=1)
    parser.add_argument("--memory-mib", type=int, default=1024)
    parser.add_argument("--probe-interval", default="2s")
    # Omitted for images without an OS to probe, such as a blank host disk.
    parser.add_argument("--probe-command")
    parser.add_argument("--boot-once-network", action="store_true")
    return parser.parse_args()


def main() -> None:
    args = parse_args()
    disk = Path(args.disk)
    output = Path(args.output)
    if not disk.is_file() or disk.is_symlink():
        raise SystemExit(f"disk must be a regular non-symlink file: {disk}")
    output.parent.mkdir(parents=True, exist_ok=True)
    write_artifact(disk, output, build_manifest(args))

if __name__ == "__main__":
    main()
