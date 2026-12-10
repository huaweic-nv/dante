#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Build the flash pair of each DSX site DPU BMC that runs stock BlueField-3 BMC firmware.

The build itself is DANTE's stock_dpu_bmc.py (the nico-local-dpf stack's adapter, staged under dante/stock-dpu-bmc):
it verifies the vendor firmware by its pinned digests, writes the shared 64 MiB boot flash, and for each BMC a
128 MiB writable flash with that BMC's management MAC in the U-Boot environment and the vendor RShim service enabled.
This script gives it the site's layout and each BMC's TLS identity:

  <directory>/firmware.mtd                the verified boot flash, shared by every stock BMC
  <directory>/<unit>/inputs/flash.qcow2   the unit's writable flash
  <directory>/<unit>/Image.pkr.hcl        its vmctl image build
  <directory>/<unit>/identity.pem         the BMC's HTTPS certificate and private key (0600), made once per unit
  <directory>/<unit>/certificate.pem      that certificate alone, which the site's Redfish clients verify

The identity goes into the writable flash as the firmware's HTTPS certificate. Left to itself the firmware issues
itself a new certificate and key when its host name changes, which happens when the BMC is reset after it has leased
an address; a certificate it was given, under another name, it keeps. So the site knows the BMC's certificate before
the BMC first boots and it stays valid.

stock-dpu-bmc-roles.py points the units' BMCs at these paths. The firmware file must also match --sha256, the
digest the site configuration pins, so a wrong or changed download fails here and not in a guest.
"""

from __future__ import annotations

import argparse
import hashlib
import importlib.util
import os
import re
import subprocess
import sys
import tempfile
import types
from pathlib import Path

UNITS = ("dhs", "dh", "dh2", "dh3")
MAC = re.compile(r"[0-9a-f]{2}(?::[0-9a-f]{2}){5}")
SHA256 = re.compile(r"[0-9a-f]{64}")


def fail(message: str) -> None:
    raise SystemExit(f"build-stock-dpu-bmc-flash: {message}")


def adapter(directory: Path) -> types.ModuleType:
    """DANTE's stock_dpu_bmc.py. It imports PyYAML for its own stack edit, which this script never calls."""
    path = directory / "stock_dpu_bmc.py"
    if not path.is_file():
        fail(f"{path} is missing")
    try:
        import yaml  # noqa: F401
    except ImportError:
        sys.modules.setdefault("yaml", types.ModuleType("yaml"))
    spec = importlib.util.spec_from_file_location("stock_dpu_bmc", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def identity(directory: Path) -> Path:
    """The unit's HTTPS identity (certificate, then key) under directory, made on first use. Returns its path."""
    combined, certificate = directory / "identity.pem", directory / "certificate.pem"
    directory.mkdir(parents=True, exist_ok=True)
    if not combined.is_file():
        with tempfile.TemporaryDirectory(dir=directory) as staging:
            key, cert, pending = Path(staging) / "key", Path(staging) / "cert", Path(staging) / "identity"
            # The name is the one the site's simulated BMCs carry: every Redfish client of the site verifies a BMC's
            # certificate under it, at the address the BMC holds.
            subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "3650",
                            "-subj", "/CN=library-bmc", "-addext", "subjectAltName=DNS:library-bmc",
                            "-keyout", str(key), "-out", str(cert)], check=True, capture_output=True)
            descriptor = os.open(pending, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(descriptor, "wb") as output:
                output.write(cert.read_bytes() + key.read_bytes())
            pending.replace(combined)
    subprocess.run(["openssl", "x509", "-in", str(combined), "-out", str(certificate)], check=True,
                   capture_output=True)
    certificate.chmod(0o644)
    return combined


def build(module: types.ModuleType, firmware: Path, sha256: str, directory: Path, units: dict[str, str],
          large_writes: bool) -> None:
    if not SHA256.fullmatch(sha256):
        fail("--sha256 must be 64 lowercase hexadecimal characters")
    for unit, mac in units.items():
        if unit not in UNITS:
            fail(f"{unit} is not a DPF unit ({', '.join(UNITS)})")
        if not MAC.fullmatch(mac):
            fail(f"{unit}: {mac!r} is not a lowercase MAC address")
    if not units:
        fail("no unit to build")
    if len(set(units.values())) != len(units):
        fail("two units have the same management MAC")
    data = firmware.read_bytes()
    found = hashlib.sha256(data).hexdigest()
    if found != sha256:
        fail(f"{firmware.name} has SHA-256 {found}, the site pins {sha256}")
    try:
        flash = module.payload(firmware)
    except ValueError as error:
        fail(str(error))
    directory.mkdir(parents=True, exist_ok=True)
    boot = directory / "firmware.mtd"
    with tempfile.TemporaryDirectory(dir=directory) as staging:
        staged = Path(staging) / boot.name
        staged.write_bytes(flash)
        staged.replace(boot)
    for unit, mac in units.items():
        combined = identity(directory / unit)
        with tempfile.TemporaryDirectory(dir=directory) as staging:
            # Where the firmware's web server reads its certificate and key.
            server = Path(staging) / "etc/ssl/certs/https/server.pem"
            server.parent.mkdir(parents=True)
            descriptor = os.open(server, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(descriptor, "wb") as output:
                output.write(combined.read_bytes())
            module.prepare(directory / unit, boot, large_writes, mac, Path(staging))


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--adapter", required=True, type=Path, help="directory with DANTE's stock_dpu_bmc.py")
    parser.add_argument("--firmware", required=True, type=Path, help="the vendor .fwpkg or its 64 MiB flash image")
    parser.add_argument("--sha256", required=True, help="SHA-256 the site pins for --firmware")
    parser.add_argument("--directory", required=True, type=Path, help="output directory")
    parser.add_argument("--unit", action="append", default=[], metavar="UNIT=MAC",
                        help="a DPF unit and its DPU BMC's management MAC; repeat for more")
    parser.add_argument("--large-writes", action="store_true",
                        help="install the patched vendor RShim daemon (128 KiB USB boot FIFO)")
    arguments = parser.parse_args()
    units: dict[str, str] = {}
    for item in arguments.unit:
        unit, separator, mac = item.partition("=")
        if not separator or unit in units:
            fail(f"--unit wants UNIT=MAC once for each unit, got {item!r}")
        units[unit] = mac
    build(adapter(arguments.adapter), arguments.firmware, arguments.sha256, arguments.directory, units,
          arguments.large_writes)


if __name__ == "__main__":
    main()
