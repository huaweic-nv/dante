#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Slot power for the DPUs whose BMC runs stock BlueField-3 BMC firmware.

A BlueField-3 in DPU mode draws its power from the host's PCIe slot: when the host loses power the DPU does too, and
it starts again with the host. NICo relies on that (its last resort for a DPU that does not come back is to power the
host off and on). In vm the host and the DPU are separate machines. For a simulated DPU BMC the DPU BMC proxy couples
them (dpu-bmc-proxy/power.go). A stock BMC is not behind the proxy, and its firmware has no way to power the DPU: it
reports the DPU as always on and resets it through GPIO lines that nothing in vm observes. This follower provides the
slot power for those units and nothing else.

What it does, per unit (HOST:DPU):

- Cut. The host is powered off when vm reports it stopped with no boot pending. A restart (the host BMC's
  GracefulRestart or ForceRestart, or vm restart) also passes through "stopped", but with a boot intent, and it is
  not a power-off: the DPU keeps running, as on hardware. The host has to stay powered off for --off-debounce seconds
  before the DPU is stopped, and the decision is made on a reading taken in that same pass, never on an older one.
- Restore. A DPU this follower stopped starts again as soon as the host has a boot pending or runs (--restore
  with-host, the default), or --min-off seconds after the cut whatever the host does (--restore early). A DPU it did
  not stop is left alone: the stack's board power device starts a stopped DPU when its host starts.
- A DPU that started less than --install-grace seconds ago is not cut: its BMC may be installing a BFB, and nothing
  outside the BMC can tell.

What it does not do:

- It does not carry out resets the stock BMC issues to its DPU (Redfish ComputerSystem.Reset on the BMC, which the
  firmware turns into pulses on its bf3_nsrst_arm, bf3_soc_hard_rst and bf3_arm_soft_reset GPIO lines). Those are
  accepted by the BMC and have no effect until the BMC board forwards them.
- It does not make the DPU ready before the host's first network boot after a power cycle. The DPU needs minutes to
  forward traffic and the host's firmware tries the network once.

Every pass is one `vm inspect` of the units' machines, which is a single query and not a listing of the whole site.
--mode observe logs what it would do and changes nothing.
"""
import argparse
import datetime
import json
import subprocess
import sys
import time

INSPECT_TIMEOUT = 30
POWER_TIMEOUT = 120
RETRY_INTERVAL = 30
SLOW_INSPECT = 2.0


def log(message):
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
    print(f"{stamp} dpu power follow: {message}", flush=True)


class VM:
    """The three vm commands the follower needs."""

    def __init__(self, binary):
        self.binary = binary

    def inspect(self, names):
        """Each machine's state, whether a boot is pending, and when its QEMU started (epoch seconds or None)."""
        result = subprocess.run([self.binary, "inspect", *names, "--format", "json"], capture_output=True, text=True,
                                timeout=INSPECT_TIMEOUT, check=False)
        if result.returncode != 0:
            raise RuntimeError(f"vm inspect: exit {result.returncode}: {result.stderr.strip()[:300]}")
        document = json.loads(result.stdout)
        machines = document if isinstance(document, list) else [document]
        return {machine["name"]: reading(machine) for machine in machines}

    def kill(self, name):
        self._power("kill", name)

    def start(self, name):
        self._power("start", name)

    def _power(self, verb, name):
        result = subprocess.run([self.binary, verb, name], capture_output=True, text=True, timeout=POWER_TIMEOUT,
                                check=False)
        if result.returncode != 0:
            raise RuntimeError(f"vm {verb} {name}: exit {result.returncode}: {result.stderr.strip()[:300]}")


def reading(machine):
    started = None
    stamp = (machine.get("qemu") or {}).get("started_at")
    if stamp:
        try:
            # vm prints RFC 3339 with nanoseconds; fromisoformat takes at most microseconds.
            head, _, rest = stamp.partition(".")
            zone = "+00:00"
            if rest:
                digits = rest.rstrip("Z")
                for mark in ("+", "-"):
                    if mark in digits:
                        digits, _, offset = digits.partition(mark)
                        zone = mark + offset
                        break
                stamp = f"{head}.{digits[:6]}{zone}"
            else:
                stamp = head.replace("Z", "+00:00")
            started = datetime.datetime.fromisoformat(stamp).timestamp()
        except ValueError:
            started = None
    return {"state": machine.get("state", ""), "boot_pending": bool(machine.get("boot_intent")), "started": started}


class Unit:
    def __init__(self, host, dpu):
        self.host, self.dpu = host, dpu
        self.off_since = None  # monotonic time of the first reading of the current run of "powered off"
        self.cut_at = None  # monotonic time this follower stopped the DPU; None when it has not
        self.cut_done = False  # the DPU was stopped in the current run of "powered off": one cut per power-off
        self.retry_at = 0.0  # monotonic time before which a failed vm kill or vm start is not tried again
        self.noted = None  # the kind of decision last logged for the current run of "powered off"


class Follower:
    def __init__(self, vm, units, *, enforce, off_debounce, min_off, restore, install_grace, monotonic=time.monotonic,
                 wall=time.time, say=log):
        self.vm, self.units, self.enforce = vm, units, enforce
        self.off_debounce, self.min_off = off_debounce, min_off
        self.restore, self.install_grace = restore, install_grace
        self.monotonic, self.wall, self.say = monotonic, wall, say

    def names(self):
        return [name for unit in self.units for name in (unit.host, unit.dpu)]

    def poll(self):
        began = self.monotonic()
        try:
            readings = self.vm.inspect(self.names())
        except (RuntimeError, ValueError, KeyError, subprocess.TimeoutExpired, OSError) as error:
            self.say(f"no reading this pass: {error}")
            return
        took = self.monotonic() - began
        if took > SLOW_INSPECT:
            self.say(f"vm inspect took {took:.1f} s; decisions below use that reading")
        for unit in self.units:
            host, dpu = readings.get(unit.host), readings.get(unit.dpu)
            if host is None or dpu is None:
                continue
            self.follow(unit, host, dpu)

    def follow(self, unit, host, dpu):
        now = self.monotonic()
        powered_off = host["state"] == "stopped" and not host["boot_pending"]
        if powered_off:
            if unit.off_since is None:
                unit.off_since, unit.noted, unit.cut_done = now, None, False
            if not unit.cut_done and now - unit.off_since >= self.off_debounce and now >= unit.retry_at:
                self.cut(unit, dpu, now)
        else:
            if unit.off_since is not None and not unit.cut_done and unit.noted is None and \
                    now - unit.off_since < self.off_debounce:
                self.say(f"{unit.host} was off for {now - unit.off_since:.1f} s, under the {self.off_debounce:g} s "
                         f"debounce; {unit.dpu} was not stopped")
            unit.off_since, unit.noted = None, None
        if unit.cut_at is not None:
            host_returns = host["state"] in ("running", "frozen") or host["boot_pending"]
            due = host_returns if self.restore == "with-host" else now - unit.cut_at >= self.min_off
            if due and now >= unit.retry_at:
                self.restore_dpu(unit, host, dpu, now)

    def cut(self, unit, dpu, now):
        off_for = now - unit.off_since
        if dpu["state"] == "stopped":
            self.note(unit, "stopped", f"{unit.host} has been off for {off_for:.1f} s; {unit.dpu} is already stopped, "
                                       "left alone")
            return
        age = None if dpu["started"] is None else self.wall() - dpu["started"]
        if age is not None and age < self.install_grace:
            self.note(unit, "grace", f"{unit.host} has been off for {off_for:.1f} s; {unit.dpu} started {age:.0f} s "
                                     f"ago, inside the {self.install_grace:g} s install grace, so it keeps running")
            return
        if not self.enforce:
            self.note(unit, "observe", f"observe: {unit.host} has been off for {off_for:.1f} s with no boot pending; "
                                       f"would stop {unit.dpu}")
            return
        began = self.monotonic()
        try:
            self.vm.kill(unit.dpu)
        except (RuntimeError, subprocess.TimeoutExpired, OSError) as error:
            unit.retry_at = self.monotonic() + RETRY_INTERVAL
            self.say(f"{unit.host} has been off for {off_for:.1f} s, but {error} (retrying in {RETRY_INTERVAL} s)")
            return
        unit.cut_at, unit.retry_at, unit.cut_done = self.monotonic(), 0.0, True
        self.say(f"{unit.host} has been off for {off_for:.1f} s with no boot pending; stopped {unit.dpu} "
                 f"(vm kill took {unit.cut_at - began:.1f} s)")

    def restore_dpu(self, unit, host, dpu, now):
        why = (f"{unit.host} is {host['state']}" + (" with a boot pending" if host["boot_pending"] else "")
               if self.restore == "with-host" else f"{now - unit.cut_at:.1f} s after the cut")
        if dpu["state"] != "stopped":
            self.say(f"{why}; {unit.dpu} is already {dpu['state']}")
            unit.cut_at = None
            return
        began = self.monotonic()
        try:
            self.vm.start(unit.dpu)
        except (RuntimeError, subprocess.TimeoutExpired, OSError) as error:
            unit.retry_at = self.monotonic() + RETRY_INTERVAL
            self.say(f"{why}, but {error} (retrying in {RETRY_INTERVAL} s)")
            return
        self.say(f"{why}; started {unit.dpu} {self.monotonic() - unit.cut_at:.1f} s after stopping it "
                 f"(vm start took {self.monotonic() - began:.1f} s)")
        unit.cut_at = None

    def note(self, unit, kind, message):
        """Log a decision that repeats every pass only once per run of "powered off"."""
        if unit.noted != kind:
            self.say(message)
            unit.noted = kind


def parse_unit(text):
    host, sep, dpu = text.partition(":")
    if not sep or not host or not dpu or host == dpu:
        raise argparse.ArgumentTypeError(f"{text!r} is not HOST:DPU")
    return Unit(host, dpu)


def positive(text):
    value = float(text)
    if value < 0:
        raise argparse.ArgumentTypeError("must not be negative")
    return value


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--vm", required=True, help="the vm binary")
    parser.add_argument("--unit", action="append", type=parse_unit, required=True, metavar="HOST:DPU")
    parser.add_argument("--mode", choices=("enforce", "observe"), default="enforce")
    parser.add_argument("--poll", type=positive, default=15.0,
                        help="seconds between passes; each pass is a foreground vm request, which cancels the VM "
                             "daemon's background work (a BMC's accepted power-on), so leave it longer than a launch")
    parser.add_argument("--off-debounce", type=positive, default=5.0,
                        help="seconds the host must stay powered off before its DPU is stopped")
    parser.add_argument("--restore", choices=("with-host", "early"), default="with-host")
    parser.add_argument("--min-off", type=positive, default=5.0, help="with --restore early: seconds the DPU stays off")
    parser.add_argument("--install-grace", type=positive, default=1200.0,
                        help="a DPU that started less than this many seconds ago is not stopped")
    parser.add_argument("--once", action="store_true", help="one pass, for checks")
    args = parser.parse_args(argv)
    if len({name for unit in args.unit for name in (unit.host, unit.dpu)}) != 2 * len(args.unit):
        parser.error("a machine is named more than once")
    follower = Follower(VM(args.vm), args.unit, enforce=args.mode == "enforce", off_debounce=args.off_debounce,
                        min_off=args.min_off, restore=args.restore, install_grace=args.install_grace)
    log(f"mode {args.mode}, restore {args.restore}, off debounce {args.off_debounce:g} s, install grace "
        f"{args.install_grace:g} s, units " + " ".join(f"{unit.host}:{unit.dpu}" for unit in args.unit))
    while True:
        follower.poll()
        if args.once:
            return 0
        time.sleep(args.poll)


if __name__ == "__main__":
    sys.exit(main())
