#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Prepare the BF-26.04-8 ARM daemon for the vmctl 128 KiB USB FIFO."""
import argparse
import hashlib
from pathlib import Path
import struct

VENDOR_SHA256 = "58c02b1046f151adef7e0ea377421522f8dc4165e7cdb6072ca442cb49afc70c"
VIRTUAL_SHA256 = "9f5add6399eff22cb6688ef34b7f0784da0ade29369bdb9143f662f71571122b"
# Two staging-buffer allocations and the corresponding cmp/movcs limit are in
# bytes. The BF3 USB free-space calculation uses eight-byte FIFO words.
REPLACEMENTS = (
    (0xA2D8, 0xE3A00901, 0xE3A00802),
    (0xA2F4, 0xE3A00901, 0xE3A00802),
    (0x6F4C, 0xE3540901, 0xE3540802),
    (0x6F54, 0x23A04901, 0x23A04802),
    (0xF9D0, 0xE2733B01, 0xE2733901),
)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("vendor_daemon", type=Path)
    parser.add_argument("output", type=Path, help="new executable for a virtual BMC image")
    args = parser.parse_args()
    data = bytearray(args.vendor_daemon.read_bytes())
    if hashlib.sha256(data).hexdigest() != VENDOR_SHA256:
        parser.error("expected the unmodified BF-26.04-8 /usr/sbin/rshim")
    for offset, original, replacement in REPLACEMENTS:
        if struct.unpack_from("<I", data, offset)[0] != original:
            parser.error(f"unexpected instruction at {offset:#x}")
        struct.pack_into("<I", data, offset, replacement)
    if hashlib.sha256(data).hexdigest() != VIRTUAL_SHA256:
        parser.error("unexpected output digest")
    with args.output.open("xb") as out:
        out.write(data)
    args.output.chmod(0o755)


if __name__ == "__main__":
    main()
