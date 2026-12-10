#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Tests for dpu-power-follow.py: the slot power of the DPUs whose BMC runs stock firmware."""

import importlib.util
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

# The script under test is a staged site asset; the tests stay out of the staged archive.
HERE = Path(__file__).resolve().parent.parent / "assets" / "site"
SCRIPT = HERE / "dpu-power-follow.py"
SPEC = importlib.util.spec_from_file_location("dpu_power_follow", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class Clock:
    def __init__(self):
        self.now = 1000.0

    def monotonic(self):
        return self.now

    def wall(self):
        return 1_800_000_000.0 + self.now


class FakeVM:
    """Machines by name; a kill or start changes the state the next inspect reports."""

    def __init__(self, clock, **machines):
        self.clock, self.machines, self.calls, self.fail = clock, machines, [], set()

    def inspect(self, names):
        self.calls.append(("inspect", tuple(names)))
        return {name: dict(self.machines[name]) for name in names}

    def kill(self, name):
        self.calls.append(("kill", name))
        if "kill" in self.fail:
            raise RuntimeError(f"vm kill {name}: exit 1: busy")
        self.machines[name]["state"] = "stopped"

    def start(self, name):
        self.calls.append(("start", name))
        if "start" in self.fail:
            raise RuntimeError(f"vm start {name}: exit 1: busy")
        self.machines[name].update(state="running", started=self.clock.wall())

    def power(self):
        return [call for call in self.calls if call[0] != "inspect"]


def machine(state, boot_pending=False, started=None):
    return {"state": state, "boot_pending": boot_pending, "started": started}


class FollowerTest(unittest.TestCase):
    def setUp(self):
        self.clock = Clock()
        # The DPU started long before the test's clock, outside the install grace.
        self.vm = FakeVM(self.clock, **{"dh3-host": machine("running"),
                                        "dh3-dpu": machine("running", started=self.clock.wall() - 7200)})
        self.lines = []

    def follower(self, **overrides):
        options = dict(enforce=True, off_debounce=5.0, min_off=5.0, restore="with-host", install_grace=1200.0)
        options.update(overrides)
        return MODULE.Follower(self.vm, [MODULE.Unit("dh3-host", "dh3-dpu")], monotonic=self.clock.monotonic,
                               wall=self.clock.wall, say=self.lines.append, **options)

    def passes(self, follower, seconds, step=2.0):
        for _ in range(int(seconds / step)):
            follower.poll()
            self.clock.now += step

    def host(self, state, boot_pending=False):
        self.vm.machines["dh3-host"].update(state=state, boot_pending=boot_pending)

    def test_running_host_changes_nothing(self):
        follower = self.follower()
        self.passes(follower, 60)
        self.assertEqual(self.vm.power(), [])
        self.assertEqual(self.lines, [])

    def test_one_pass_inspects_only_the_units_machines(self):
        self.follower().poll()
        self.assertEqual(self.vm.calls, [("inspect", ("dh3-host", "dh3-dpu"))])

    def test_restart_with_a_boot_pending_is_not_a_power_off(self):
        # A BMC restart: the host is stopped for 20 s, with the accepted boot recorded the whole time.
        follower = self.follower()
        self.passes(follower, 6)
        self.host("stopped", boot_pending=True)
        self.passes(follower, 20)
        self.host("running")
        self.passes(follower, 10)
        self.assertEqual(self.vm.power(), [])

    def test_power_off_shorter_than_the_debounce_is_ignored_and_logged(self):
        follower = self.follower()
        self.passes(follower, 4)
        self.host("stopped")
        self.passes(follower, 4)  # readings at 0 s and 2 s of the off time
        self.host("running")
        self.passes(follower, 6)
        self.assertEqual(self.vm.power(), [])
        self.assertEqual(len(self.lines), 1)
        self.assertIn("under the 5 s debounce", self.lines[0])

    def test_power_off_stops_the_dpu_after_the_debounce_and_host_start_restores_it(self):
        follower = self.follower()
        self.passes(follower, 4)
        self.host("stopped")
        self.passes(follower, 4)
        self.assertEqual(self.vm.power(), [])
        self.passes(follower, 4)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu")])
        self.passes(follower, 30)  # the host stays off: the DPU stays off, and it is stopped only once
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu")])
        self.host("running")
        self.passes(follower, 2)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu"), ("start", "dh3-dpu")])
        self.passes(follower, 20)
        self.assertEqual(len(self.vm.power()), 2)
        self.assertIn("no boot pending; stopped dh3-dpu", self.lines[0])
        self.assertIn("dh3-host is running; started dh3-dpu", self.lines[1])

    def test_pending_boot_of_a_powered_off_host_restores_the_dpu_before_the_host_runs(self):
        follower = self.follower()
        self.host("stopped")
        self.passes(follower, 8)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu")])
        self.host("stopped", boot_pending=True)  # power-on accepted, QEMU not started yet
        self.passes(follower, 2)
        self.assertEqual(self.vm.power()[-1], ("start", "dh3-dpu"))
        self.assertIn("dh3-host is stopped with a boot pending; started dh3-dpu", self.lines[-1])

    def test_early_restore_starts_the_dpu_while_the_host_is_still_off(self):
        follower = self.follower(restore="early", min_off=6.0, install_grace=0.0)
        self.host("stopped")
        self.passes(follower, 8)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu")])
        self.passes(follower, 4)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu")])
        self.passes(follower, 4)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu"), ("start", "dh3-dpu")])
        # The host is still off and the DPU runs again: it is not stopped a second time in the same power-off.
        self.passes(follower, 30)
        self.assertEqual(len(self.vm.power()), 2)

    def test_second_power_off_stops_the_dpu_again(self):
        follower = self.follower(install_grace=0.0)
        for _ in range(2):
            self.host("stopped")
            self.passes(follower, 8)
            self.host("running")
            self.passes(follower, 4)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu"), ("start", "dh3-dpu")] * 2)

    def test_dpu_restarted_by_the_follower_is_inside_the_grace_at_the_next_power_off(self):
        follower = self.follower()
        self.host("stopped")
        self.passes(follower, 8)
        self.host("running")
        self.passes(follower, 4)
        self.host("stopped")
        self.passes(follower, 12)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu"), ("start", "dh3-dpu")])
        self.assertIn("install grace", self.lines[-1])

    def test_dpu_inside_the_install_grace_keeps_running(self):
        self.vm.machines["dh3-dpu"]["started"] = self.clock.wall() - 60
        follower = self.follower()
        self.host("stopped")
        self.passes(follower, 30)
        self.assertEqual(self.vm.power(), [])
        self.assertEqual(len(self.lines), 1)
        self.assertIn("inside the 1200 s install grace", self.lines[0])

    def test_dpu_the_follower_did_not_stop_is_left_alone(self):
        self.vm.machines["dh3-dpu"]["state"] = "stopped"
        follower = self.follower()
        self.host("stopped")
        self.passes(follower, 12)
        self.host("running")
        self.passes(follower, 6)
        self.assertEqual(self.vm.power(), [])
        self.assertIn("already stopped, left alone", self.lines[0])

    def test_observe_mode_logs_and_changes_nothing(self):
        follower = self.follower(enforce=False)
        self.host("stopped")
        self.passes(follower, 30)
        self.host("running")
        self.passes(follower, 6)
        self.assertEqual(self.vm.power(), [])
        self.assertEqual(len(self.lines), 1)
        self.assertIn("observe:", self.lines[0])
        self.assertIn("would stop dh3-dpu", self.lines[0])

    def test_failed_kill_and_failed_start_are_retried_after_the_interval(self):
        follower = self.follower()
        self.vm.fail = {"kill"}
        self.host("stopped")
        self.passes(follower, 8)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu")])
        self.passes(follower, 20)
        self.assertEqual(len(self.vm.power()), 1)  # not hammered every pass
        self.vm.fail = {"start"}
        self.passes(follower, 14)
        self.assertEqual(self.vm.power(), [("kill", "dh3-dpu")] * 2)
        self.assertEqual(self.vm.machines["dh3-dpu"]["state"], "stopped")
        self.host("running")
        self.passes(follower, 2)
        self.assertEqual(self.vm.power()[-1], ("start", "dh3-dpu"))
        self.passes(follower, 20)
        self.assertEqual(len(self.vm.power()), 3)
        self.vm.fail = set()
        self.passes(follower, 14)
        self.assertEqual(self.vm.power()[-1], ("start", "dh3-dpu"))
        self.assertEqual(self.vm.machines["dh3-dpu"]["state"], "running")

    def test_failed_inspect_skips_the_pass(self):
        follower = self.follower()

        def broken(names):
            raise RuntimeError("vm inspect: exit 1: daemon is unavailable")

        self.vm.inspect = broken
        follower.poll()
        self.assertEqual(self.vm.power(), [])
        self.assertIn("no reading this pass", self.lines[0])

    def test_a_unit_missing_from_the_reading_is_skipped(self):
        follower = self.follower()
        self.vm.inspect = lambda names: {"dh3-host": machine("stopped")}
        self.passes(follower, 12)
        self.assertEqual(self.vm.power(), [])


class ReadingTest(unittest.TestCase):
    def test_reading_takes_state_boot_intent_and_start_time(self):
        value = MODULE.reading({"name": "dh3-host", "state": "stopped", "boot_intent": {"id": "b1", "force": True},
                                "qemu": {"started_at": "2026-12-04T12:33:56.721234567Z"}})
        self.assertEqual(value["state"], "stopped")
        self.assertTrue(value["boot_pending"])
        self.assertAlmostEqual(value["started"], 1796387636.721234, places=3)

    def test_reading_without_runtime_or_intent(self):
        value = MODULE.reading({"name": "dh3-dpu", "state": "running"})
        self.assertEqual(value, {"state": "running", "boot_pending": False, "started": None})

    def test_reading_accepts_whole_seconds_and_offsets(self):
        self.assertAlmostEqual(MODULE.reading({"qemu": {"started_at": "2026-12-04T12:33:56Z"}})["started"],
                               1796387636.0, places=3)
        self.assertAlmostEqual(MODULE.reading({"qemu": {"started_at": "2026-12-04T13:33:56.5+01:00"}})["started"],
                               1796387636.5, places=3)

    def test_unit_argument(self):
        unit = MODULE.parse_unit("dh3-host:dh3-dpu")
        self.assertEqual((unit.host, unit.dpu), ("dh3-host", "dh3-dpu"))
        for bad in ("dh3-host", ":dh3-dpu", "dh3-host:", "dh3:dh3"):
            with self.assertRaises(Exception):
                MODULE.parse_unit(bad)


class CommandLineTest(unittest.TestCase):
    """One pass through the real command line against a stand-in vm binary."""

    def run_once(self, machines, *extra):
        with tempfile.TemporaryDirectory() as directory:
            record = Path(directory) / "calls"
            fake = Path(directory) / "vm"
            fake.write_text("#!/bin/sh\n"
                            f'echo "$@" >>"{record}"\n'
                            f"[ \"$1\" = inspect ] && cat <<'JSON'\n{json.dumps(machines)}\nJSON\n"
                            "exit 0\n")
            fake.chmod(fake.stat().st_mode | stat.S_IXUSR)
            result = subprocess.run([sys.executable, "-B", str(SCRIPT), "--vm", str(fake), "--once", *extra],
                                    capture_output=True, text=True, check=False,
                                    env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"})
            calls = record.read_text().splitlines() if record.exists() else []
        return result, calls

    def test_one_pass_queries_the_units_machines_as_json(self):
        machines = [{"name": "dh3-host", "state": "running"}, {"name": "dh3-dpu", "state": "running"}]
        result, calls = self.run_once(machines, "--unit", "dh3-host:dh3-dpu")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(calls, ["inspect dh3-host dh3-dpu --format json"])
        self.assertIn("mode enforce, restore with-host", result.stdout)

    def test_zero_debounce_stops_the_dpu_in_the_first_pass(self):
        machines = [{"name": "dh3-host", "state": "stopped"}, {"name": "dh3-dpu", "state": "running"}]
        result, calls = self.run_once(machines, "--unit", "dh3-host:dh3-dpu", "--off-debounce", "0")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(calls, ["inspect dh3-host dh3-dpu --format json", "kill dh3-dpu"])

    def test_a_machine_named_twice_is_refused(self):
        result, calls = self.run_once([], "--unit", "dh3-host:dh3-dpu", "--unit", "dh2-host:dh3-dpu")
        self.assertEqual(result.returncode, 2)
        self.assertEqual(calls, [])


class ConfigureTest(unittest.TestCase):
    """configure-dsx-dpu-power-follow.sh with stand-ins for vm, sudo and systemctl."""

    def configure(self, *arguments, existing=False):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "home").mkdir()
            (root / "bin").mkdir()
            (root / "systemd").mkdir()
            record = root / "calls"
            machines = [{"name": f"{unit}-{role}", "state": "running"} for unit in ("dh3", "dh2")
                        for role in ("host", "dpu")]
            scripts = {
                root / "home" / "vm": "#!/bin/sh\n" f'echo "vm $@" >>"{record}"\n'
                                      "for name in \"$@\"; do [ \"$name\" = nosuch-host ] && exit 1; done\n"
                                      f"cat <<'JSON'\n{json.dumps(machines)}\nJSON\n",
                root / "bin" / "sudo": '#!/bin/sh\nexec "$@"\n',
                root / "bin" / "systemctl": f'#!/bin/sh\necho "systemctl $@" >>"{record}"\n',
            }
            for path, text in scripts.items():
                path.write_text(text)
                path.chmod(0o755)
            unit_file = root / "systemd" / "dsx-dpu-power-follow.service"
            if existing:
                unit_file.write_text("old\n")
            environment = {**os.environ, "PATH": f"{root / 'bin'}:{os.environ['PATH']}", "DSX_SITE_ROOT": str(root),
                           "DSX_SITE_OPERATOR_HOME": str(root / "home"), "DSX_SITE_SYSTEMD_DIR": str(root / "systemd"),
                           "PYTHONDONTWRITEBYTECODE": "1"}
            result = subprocess.run(["bash", str(HERE / "configure-dsx-dpu-power-follow.sh"), *arguments],
                                    capture_output=True, text=True, check=False, env=environment)
            calls = record.read_text().splitlines() if record.exists() else []
            unit = unit_file.read_text() if unit_file.exists() else None
        return result, calls, unit

    def test_enforce_installs_and_starts_the_service_for_the_units(self):
        result, calls, unit = self.configure("enforce", "dh3", "dh2")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("vm inspect dh3-host dh3-dpu dh2-host dh2-dpu --format json", calls)
        self.assertEqual(calls[-3:], ["systemctl daemon-reload", "systemctl enable dsx-dpu-power-follow.service",
                                      "systemctl restart dsx-dpu-power-follow.service"])
        self.assertIn("--mode enforce --unit dh3-host:dh3-dpu --unit dh2-host:dh2-dpu", unit)
        self.assertIn("dpu-power-follow.py --vm ", unit)
        self.assertNotIn("kill", " ".join(calls))

    def test_observe_is_passed_through(self):
        result, _, unit = self.configure("observe", "dh3")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("--mode observe --unit dh3-host:dh3-dpu", unit)

    def test_off_and_no_unit_remove_the_service(self):
        for arguments in (("off", "dh3"), ("enforce",)):
            result, calls, unit = self.configure(*arguments, existing=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIsNone(unit)
            self.assertIn("systemctl disable --now dsx-dpu-power-follow.service", calls)

    def test_off_without_a_service_does_nothing(self):
        result, calls, unit = self.configure("off")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((calls, unit), ([], None))

    def test_a_deploy_without_a_stock_unit_removes_an_earlier_follower_and_nothing_else(self):
        # The deploy passes its mode (observe by default) and no unit when the site has no stock DPU BMC.
        result, calls, unit = self.configure("observe", existing=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIsNone(unit)
        self.assertEqual(calls, ["systemctl disable --now dsx-dpu-power-follow.service", "systemctl daemon-reload"])
        result, calls, unit = self.configure("observe")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((calls, unit), ([], None))

    def test_bad_arguments_install_nothing(self):
        for arguments in ((), ("sometimes", "dh3"), ("enforce", "DH3"), ("enforce", "dh3", "dh3"),
                          ("enforce", "nosuch")):
            result, calls, unit = self.configure(*arguments)
            self.assertNotEqual(result.returncode, 0, arguments)
            self.assertIsNone(unit, arguments)
            self.assertNotIn("systemctl restart dsx-dpu-power-follow.service", calls)


if __name__ == "__main__":
    unittest.main()
