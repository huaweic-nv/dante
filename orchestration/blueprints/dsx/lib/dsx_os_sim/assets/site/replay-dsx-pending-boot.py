#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Carry out a BMC power-on that the VM daemon accepted but has not executed (WORKAROUND, see below).

A BMC guest's power-on of its host or DPU is accepted by the VM daemon as a boot intent on the stopped machine and
carried out by a background job. On vmctl with request-scoped recovery, every foreground request to the daemon cancels
that background work, and the BMC guests' own power-state reads arrive about every five seconds: the launch, which
takes about three, never completes, and the BMC reports a boot timeout after five minutes.

One pass of this script reads the named machines with a single `vm inspect`, which does not replay anything. A machine
that is stopped and carries the same boot intent as on the pass before gets one `vm start`, which replays the accepted
boot in the foreground with the intent's own boot source. A machine that is stopped without an intent was powered off
on purpose and is never started. Each intent gets at most MAX_ATTEMPTS starts.

It is a workaround for the VM daemon and goes away with it: configure-dsx-pending-boot-replay.sh installs and removes
it, and nothing else refers to it.

  replay-dsx-pending-boot.py --vm <vm> --state <file> <machine> [<machine>...]
"""

import argparse
import json
import os
import subprocess
import sys
import time
from pathlib import Path

INSPECT_TIMEOUT = 60
START_TIMEOUT = 120
MAX_ATTEMPTS = 3


def pending(machine):
    """The id of the machine's accepted, unexecuted boot intent, or None when it runs or has none."""
    if machine.get("state") != "stopped":
        return None
    intent = machine.get("boot_intent")
    if not isinstance(intent, dict):
        return None
    identifier = intent.get("id")
    return identifier if isinstance(identifier, str) and identifier else None


def decide(readings, seen):
    """What one pass does.

    readings: machine name -> pending intent id or None, from this pass.
    seen: machine name -> {"intent": id, "attempts": n}, from the pass before.
    Returns (machines to start, the record for the next pass, machines given up on in this pass).
    """
    starts, record, abandoned = [], {}, []
    for name in sorted(readings):
        intent = readings[name]
        if intent is None:
            continue
        before = seen.get(name)
        if not isinstance(before, dict) or before.get("intent") != intent:
            # First sight of this intent: the daemon's own job gets until the next pass.
            record[name] = {"intent": intent, "attempts": 0}
            continue
        attempts = int(before.get("attempts", 0))
        if attempts >= MAX_ATTEMPTS:
            record[name] = {"intent": intent, "attempts": attempts}
            if attempts == MAX_ATTEMPTS:
                abandoned.append(name)
                record[name]["attempts"] = attempts + 1
            continue
        starts.append(name)
        record[name] = {"intent": intent, "attempts": attempts + 1}
    return starts, record, abandoned


def load(path):
    try:
        record = json.loads(Path(path).read_text())
    except (OSError, ValueError):
        return {}
    return record if isinstance(record, dict) else {}


def save(path, record):
    temporary = f"{path}.{os.getpid()}"
    Path(temporary).write_text(json.dumps(record, sort_keys=True))
    os.replace(temporary, path)


def inspect(vm, names):
    result = subprocess.run([vm, "inspect", *names, "--format", "json"], capture_output=True, text=True,
                            timeout=INSPECT_TIMEOUT, check=False)
    if result.returncode != 0:
        raise RuntimeError(f"vm inspect: exit {result.returncode}: {result.stderr.strip()[:300]}")
    document = json.loads(result.stdout)
    machines = document if isinstance(document, list) else [document]
    return {machine["name"]: machine for machine in machines}


def now():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def main(arguments=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--vm", required=True)
    parser.add_argument("--state", required=True, help="file that carries the intents seen to the next pass")
    parser.add_argument("machines", nargs="+")
    options = parser.parse_args(arguments)

    machines = inspect(options.vm, options.machines)
    readings = {name: pending(machine) for name, machine in machines.items()}
    starts, record, abandoned = decide(readings, load(options.state))
    # The record is saved before any start, so a start that hangs or fails still counts as an attempt.
    save(options.state, record)
    for name in abandoned:
        print(f"{now()} {name}: boot intent {readings[name]} is still pending after {MAX_ATTEMPTS} starts; "
              "leaving it to the VM daemon", flush=True)
    for name in starts:
        intent, attempt = readings[name], record[name]["attempts"]
        began = time.monotonic()
        print(f"{now()} {name}: stopped with boot intent {intent} on two passes; vm start "
              f"(attempt {attempt} of {MAX_ATTEMPTS})", flush=True)
        try:
            # vm start replays the accepted boot first and may then report that the machine already runs, so its
            # exit code says nothing here: the state afterwards does.
            subprocess.run([options.vm, "start", name], capture_output=True, text=True, timeout=START_TIMEOUT,
                           check=False)
            after = pending(inspect(options.vm, [name])[name])
        except (RuntimeError, subprocess.TimeoutExpired, ValueError, KeyError) as error:
            print(f"{now()} {name}: boot intent {intent}: the start could not be checked: {error}", flush=True)
            continue
        took = time.monotonic() - began
        if after is None:
            print(f"{now()} {name}: boot intent {intent} carried out in {took:.1f} s", flush=True)
        else:
            print(f"{now()} {name}: boot intent {after} is still pending {took:.1f} s after vm start", flush=True)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (RuntimeError, subprocess.TimeoutExpired, ValueError) as error:
        print(f"replay-dsx-pending-boot: {error}", file=sys.stderr)
        sys.exit(1)
