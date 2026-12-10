#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Put the virtual-board bf.cfg suffix (make-bfcfg-suffix.py) into NICo's site config as [dpf] extra_bfcfg_parameters.

NICo appends extra_bfcfg_parameters to the bfcfgParameters of every DPUFlavor it writes, and DPF puts those lines at
the start of each DPU's bf.cfg. A stock DPU BMC installs the BFB that DPF's registry serves with that bf.cfg as is, so
this is the only place the suffix can come from for such a unit. The DPU BMC proxy, which appends the suffix for the
units it still fronts, skips a bf.cfg that already carries it.

The suffix holds the public SSH keys of this deployment's vmctl stacks, so it exists only after the site's hardware is
up: it goes into the site config NICo starts with, not into a config written beforehand.

usage: site-config-bfcfg.py fragment SUFFIX OUTPUT       write the TOML assignment
       site-config-bfcfg.py apply SITE_CONFIG SUFFIX      set it in the [dpf] table of a carbide-api site config
"""
from pathlib import Path
import re
import sys

MARKER = "# dsx-site: the virtual board"
COMMENT = ("# dsx-site: the virtual board for the DPF DPUs (site-config-bfcfg.py). A stock DPU BMC installs DPF's bf.cfg "
           "as is.")
KEY = "extra_bfcfg_parameters"
# NICo's flavor carries the parameter twice into a DPU's bf.cfg on some DPF versions (the lines and the flavor's
# cloud-init copy); the BFB installer takes 128 KiB. Keep one copy well under half of that.
MAX_SUFFIX_BYTES = 48 << 10
TABLE = re.compile(r"^\s*\[\[?[^\]]+\]\]?\s*(#.*)?$")
DPF_TABLE = re.compile(r"^\s*\[dpf\]\s*(#.*)?$")
ASSIGNMENT = re.compile(r"^\s*" + KEY + r"\s*=")


def read_suffix(path):
    text = Path(path).read_text(encoding="utf-8")
    if not text.lstrip("\n").startswith(MARKER):
        raise ValueError(f"{path} is not the virtual-board suffix: it does not start with {MARKER!r}")
    if "{{" in text:
        # NICo refuses the Go template delimiter in a parameter (a DPUFlavorTemplate body is rendered as one).
        raise ValueError("the suffix contains '{{', which NICo refuses in a bf.cfg parameter")
    if len(text.encode()) > MAX_SUFFIX_BYTES:
        raise ValueError(f"the suffix is {len(text.encode())} bytes, over {MAX_SUFFIX_BYTES}")
    return text


def basic_string(text):
    """A TOML basic string: every character outside printable ASCII, and the two it reserves, as an escape."""
    out = ['"']
    for char in text:
        code = ord(char)
        if char == "\\":
            out.append("\\\\")
        elif char == '"':
            out.append('\\"')
        elif char == "\n":
            out.append("\\n")
        elif char == "\t":
            out.append("\\t")
        elif 0x20 <= code < 0x7F:
            out.append(char)
        elif code <= 0xFFFF:
            out.append(f"\\u{code:04X}")
        else:
            out.append(f"\\U{code:08X}")
    out.append('"')
    return "".join(out)


def assignment(suffix):
    return f"{COMMENT}\n{KEY} = [{basic_string(suffix)}]\n"


def check(document, suffix):
    """Parse the result where Python has a TOML reader (3.11 and later) and compare the value NICo will read."""
    try:
        import tomllib
    except ImportError:
        return
    parsed = tomllib.loads(document)
    value = parsed.get("dpf", parsed).get(KEY)
    if value != [suffix]:
        raise ValueError(f"the written {KEY} does not read back as the suffix")


def apply(config, suffix):
    """Return config with [dpf] extra_bfcfg_parameters set to the suffix. An assignment this script wrote before is
    replaced; any other one is left for a person to merge, because NICo reads one list."""
    lines = config.splitlines(keepends=True)
    tables = [index for index, line in enumerate(lines) if DPF_TABLE.match(line)]
    if len(tables) != 1:
        raise ValueError(f"expected one [dpf] table in the site config, found {len(tables)}")
    start = tables[0] + 1
    end = next((index for index in range(start, len(lines)) if TABLE.match(lines[index])), len(lines))
    existing = [index for index in range(start, end) if ASSIGNMENT.match(lines[index])]
    if len(existing) > 1:
        raise ValueError(f"[dpf] sets {KEY} more than once")
    if existing:
        index = existing[0]
        if index == start or lines[index - 1].rstrip("\n") != COMMENT:
            raise ValueError(f"[dpf] already sets {KEY}; merge the virtual-board suffix into it by hand")
        if not lines[index].rstrip().endswith("]") or lines[index].count('"""') or lines[index].count("'''"):
            raise ValueError(f"the {KEY} this script wrote is no longer on one line")
        del lines[index - 1:index + 1]
        start_insert = index - 1
    else:
        start_insert = start
    if start_insert > 0 and not lines[start_insert - 1].endswith("\n"):
        lines[start_insert - 1] += "\n"
    lines[start_insert:start_insert] = assignment(suffix).splitlines(keepends=True)
    document = "".join(lines)
    check(document, suffix)
    return document


def write(path, text, mode):
    path = Path(path)
    pending = path.with_name(path.name + ".pending")
    pending.write_text(text, encoding="utf-8")
    pending.chmod(mode)
    pending.replace(path)


def main():
    try:
        if len(sys.argv) == 4 and sys.argv[1] == "fragment":
            suffix = read_suffix(sys.argv[2])
            text = assignment(suffix)
            check(text, suffix)
            write(sys.argv[3], text, 0o644)
        elif len(sys.argv) == 4 and sys.argv[1] == "apply":
            config = Path(sys.argv[2])
            write(config, apply(config.read_text(encoding="utf-8"), read_suffix(sys.argv[3])),
                  config.stat().st_mode & 0o777)
        else:
            sys.exit("\n".join(__doc__.strip().splitlines()[-2:]))
    except (OSError, ValueError) as error:
        sys.exit(f"site-config-bfcfg: {error}")


if __name__ == "__main__":
    main()
