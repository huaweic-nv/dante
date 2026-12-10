#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Tests for build-stock-dpu-bmc-flash.py: the site layout and its checks, around DANTE's stock_dpu_bmc.py."""

import hashlib
import importlib.util
import struct
import shutil
import tempfile
import types
import unittest
import zlib
from pathlib import Path

# The scripts under test are staged site assets; the tests stay out of the staged archive.
HERE = Path(__file__).resolve().parent.parent / "assets" / "site"
SPEC = importlib.util.spec_from_file_location("build_stock_dpu_bmc_flash", HERE / "build-stock-dpu-bmc-flash.py")
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)
# DANTE's adapter in the source tree; on a host it is staged as dante/stock-dpu-bmc.
ADAPTER = HERE.parents[2] / "nico_vm" / "assets" / "adapter"


class FakeAdapter(types.SimpleNamespace):
    """Stands in for stock_dpu_bmc.py: records what the site asks it to build."""

    def __init__(self, accepted: bytes):
        super().__init__(prepared=[], overlays={})
        self.accepted = accepted

    def payload(self, path):
        if Path(path).read_bytes() != self.accepted:
            raise ValueError("expected the BF-26.04-8 .fwpkg or its verified 64 MiB flash image")
        return b"flash:" + self.accepted

    def prepare(self, directory, firmware, large_writes, mac, overlay=None):
        self.prepared.append((directory.name, firmware.read_bytes(), large_writes, mac))
        # What the build put into the writable flash for this unit: path -> (mode, content).
        self.overlays[directory.name] = {
            str(path.relative_to(overlay)): (path.stat().st_mode & 0o777, path.read_bytes())
            for path in sorted(overlay.rglob("*")) if path.is_file()}


class BuildStockDpuBmcFlash(unittest.TestCase):
    def setUp(self):
        staging = tempfile.TemporaryDirectory()
        self.addCleanup(staging.cleanup)
        self.work = Path(staging.name)
        self.firmware = self.work / "bf3-bmc-fw.fwpkg"
        self.firmware.write_bytes(b"vendor package")
        self.sha256 = hashlib.sha256(b"vendor package").hexdigest()
        self.fake = FakeAdapter(b"vendor package")

    def build(self, units, sha256=None, large=False):
        MODULE.build(self.fake, self.firmware, sha256 or self.sha256, self.work / "out", units, large)

    def test_writes_the_shared_boot_flash_and_one_writable_flash_per_unit(self):
        self.build({"dh3": "02:00:00:05:00:01", "dhs": "02:00:00:02:00:01"}, large=True)
        self.assertEqual((self.work / "out/firmware.mtd").read_bytes(), b"flash:vendor package")
        self.assertEqual(self.fake.prepared, [("dh3", b"flash:vendor package", True, "02:00:00:05:00:01"),
                                              ("dhs", b"flash:vendor package", True, "02:00:00:02:00:01")])
        # Beside the boot flash, one directory per unit (its identity; the fake adapter writes no flash), and no
        # staging left behind.
        self.assertEqual(sorted(path.name for path in (self.work / "out").iterdir()), ["dh3", "dhs", "firmware.mtd"])
        self.assertEqual(sorted(path.name for path in (self.work / "out/dh3").iterdir()),
                         ["certificate.pem", "identity.pem"])

    @unittest.skipUnless(shutil.which("openssl"), "openssl is unavailable")
    def test_each_unit_gets_its_own_https_identity_in_the_flash_and_keeps_it(self):
        directory = self.work / "out"
        self.build({"dh3": "02:00:00:05:00:01", "dh": "02:00:00:03:00:01"}, large=True)
        identities = {}
        for unit in ("dh3", "dh"):
            mode, server = self.fake.overlays[unit]["etc/ssl/certs/https/server.pem"]
            self.assertEqual(mode, 0o600)
            self.assertEqual(list(self.fake.overlays[unit]), ["etc/ssl/certs/https/server.pem"])
            combined = (directory / unit / "identity.pem").read_bytes()
            self.assertEqual(server, combined)
            self.assertEqual((directory / unit / "identity.pem").stat().st_mode & 0o777, 0o600)
            self.assertIn(b"BEGIN CERTIFICATE", combined)
            self.assertIn(b"PRIVATE KEY", combined)
            certificate = (directory / unit / "certificate.pem").read_bytes()
            self.assertIn(b"BEGIN CERTIFICATE", certificate)
            self.assertNotIn(b"PRIVATE KEY", certificate)
            self.assertTrue(combined.startswith(certificate.strip()[:64]))
            identities[unit] = combined
        self.assertNotEqual(identities["dh3"], identities["dh"])
        # A rebuild keeps each unit's identity: the BMC's key does not change under a topology that exists.
        self.build({"dh3": "02:00:00:05:00:01"}, large=True)
        self.assertEqual((directory / "dh3/identity.pem").read_bytes(), identities["dh3"])
        self.assertEqual(self.fake.overlays["dh3"]["etc/ssl/certs/https/server.pem"][1], identities["dh3"])

    def test_a_firmware_other_than_the_pinned_one_builds_nothing(self):
        with self.assertRaises(SystemExit) as raised:
            self.build({"dh3": "02:00:00:05:00:01"}, sha256="0" * 64)
        self.assertIn("the site pins", str(raised.exception))
        self.assertFalse((self.work / "out").exists())
        self.assertEqual(self.fake.prepared, [])

    def test_a_firmware_the_adapter_does_not_know_builds_nothing(self):
        self.firmware.write_bytes(b"another release")
        with self.assertRaises(SystemExit) as raised:
            self.build({"dh3": "02:00:00:05:00:01"}, sha256=hashlib.sha256(b"another release").hexdigest())
        self.assertIn("BF-26.04-8", str(raised.exception))
        self.assertEqual(self.fake.prepared, [])

    def test_bad_units_are_refused(self):
        for units in ({}, {"csc": "02:00:00:01:00:01"}, {"dh3": "02:00:00:05:00:0G"}, {"dh3": "02:00:00:05:00:01:02"},
                      {"dh": "02:00:00:05:00:01", "dh3": "02:00:00:05:00:01"}):
            with self.assertRaises(SystemExit):
                self.build(units)
        with self.assertRaises(SystemExit):
            self.build({"dh3": "02:00:00:05:00:01"}, sha256="ABC")
        self.assertEqual(self.fake.prepared, [])

    def test_the_real_adapter_loads_and_keeps_its_contract(self):
        # The site depends on these names and behaviors of DANTE's stock_dpu_bmc.py.
        adapter = MODULE.adapter(ADAPTER)
        self.assertRegex(adapter.FLASH_SHA, "^[0-9a-f]{64}$")
        self.assertRegex(adapter.PACKAGE_SHA, "^[0-9a-f]{64}$")
        with self.assertRaises(ValueError):
            adapter.payload(self.firmware)
        environment = adapter.boot_environment("02:00:00:05:00:01")
        self.assertEqual(len(environment), 0x40000)
        self.assertEqual(struct.unpack("<I", environment[:4])[0], zlib.crc32(environment[4:]))
        self.assertIn(b"\0eth2addr=02:00:00:05:00:01\0\0", environment)
        with self.assertRaises(SystemExit):
            MODULE.adapter(self.work)


if __name__ == "__main__":
    unittest.main()
