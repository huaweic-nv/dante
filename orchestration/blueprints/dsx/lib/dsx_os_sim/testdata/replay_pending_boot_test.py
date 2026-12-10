#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Tests for replay-dsx-pending-boot.py: which stopped machines get a vm start, and how often."""

import contextlib
import importlib.util
import io
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path

# The script under test is a staged site asset; the tests stay out of the staged archive.
SCRIPT = Path(__file__).resolve().parent.parent / "assets" / "site" / "replay-dsx-pending-boot.py"
SPEC = importlib.util.spec_from_file_location("replay_pending_boot", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)

INTENT = {"id": "8bk9Xx4k2yBSdiM1RI-Nag", "power_operation_id": "b008fa29", "option": {"source": "network"}}

# A vm that answers inspect from a JSON file and records every call. `start` clears the machine's intent and marks
# it running unless the file STUCK exists, and exits 1 either way, as vm does when the replay already started it.
FAKE_VM = """#!/usr/bin/env python3
import json, os, sys
here = os.path.dirname(os.path.abspath(__file__))
with open(os.path.join(here, "calls"), "a") as calls:
    calls.write(" ".join(sys.argv[1:]) + "\\n")
path = os.path.join(here, "machines.json")
machines = json.load(open(path))
if sys.argv[1] == "inspect":
    names = [a for a in sys.argv[2:] if not a.startswith("--") and a != "json"]
    print(json.dumps([dict(machines[name], name=name) for name in names]))
elif sys.argv[1] == "start":
    if not os.path.exists(os.path.join(here, "STUCK")):
        machines[sys.argv[2]] = {"state": "running"}
        json.dump(machines, open(path, "w"))
    sys.exit(1)
"""


class Pending(unittest.TestCase):
    def test_only_a_stopped_machine_with_an_intent_is_pending(self):
        self.assertEqual(MODULE.pending({"state": "stopped", "boot_intent": INTENT}), INTENT["id"])
        self.assertIsNone(MODULE.pending({"state": "stopped"}))
        self.assertIsNone(MODULE.pending({"state": "stopped", "boot_intent": None}))
        self.assertIsNone(MODULE.pending({"state": "stopped", "boot_intent": {}}))
        self.assertIsNone(MODULE.pending({"state": "running", "boot_intent": INTENT}))
        self.assertIsNone(MODULE.pending({"state": "frozen", "boot_intent": INTENT}))


class Decide(unittest.TestCase):
    def test_a_machine_powered_off_without_an_intent_is_never_started(self):
        seen = {}
        for _ in range(5):
            starts, seen, abandoned = MODULE.decide({"dhs-host": None, "dhs-dpu": None}, seen)
            self.assertEqual((starts, seen, abandoned), ([], {}, []))

    def test_an_intent_is_left_to_the_daemon_for_one_pass_and_started_on_the_second(self):
        starts, seen, _ = MODULE.decide({"dhs-host": "a"}, {})
        self.assertEqual(starts, [])
        self.assertEqual(seen, {"dhs-host": {"intent": "a", "attempts": 0}})
        starts, seen, _ = MODULE.decide({"dhs-host": "a"}, seen)
        self.assertEqual(starts, ["dhs-host"])
        self.assertEqual(seen, {"dhs-host": {"intent": "a", "attempts": 1}})

    def test_an_intent_the_daemon_carried_out_in_time_gets_no_start(self):
        _, seen, _ = MODULE.decide({"dhs-host": "a"}, {})
        starts, seen, _ = MODULE.decide({"dhs-host": None}, seen)
        self.assertEqual((starts, seen), ([], {}))

    def test_a_new_intent_starts_its_own_count(self):
        _, seen, _ = MODULE.decide({"dhs-host": "a"}, {})
        _, seen, _ = MODULE.decide({"dhs-host": "a"}, seen)
        starts, seen, _ = MODULE.decide({"dhs-host": "b"}, seen)
        self.assertEqual(starts, [])
        self.assertEqual(seen, {"dhs-host": {"intent": "b", "attempts": 0}})

    def test_starts_per_intent_are_bounded_and_the_end_is_reported_once(self):
        seen, started, reported = {}, 0, 0
        for _ in range(12):
            starts, seen, abandoned = MODULE.decide({"dhs-host": "a"}, seen)
            started += len(starts)
            reported += len(abandoned)
        self.assertEqual(started, MODULE.MAX_ATTEMPTS)
        self.assertEqual(reported, 1)

    def test_machines_are_independent(self):
        _, seen, _ = MODULE.decide({"dhs-host": "a", "dhs-dpu": None, "dh-host": "c"}, {})
        starts, _, _ = MODULE.decide({"dhs-host": "a", "dhs-dpu": "b", "dh-host": None}, seen)
        self.assertEqual(starts, ["dhs-host"])

    def test_a_damaged_record_is_treated_as_nothing_seen(self):
        starts, seen, _ = MODULE.decide({"dhs-host": "a"}, {"dhs-host": "a"})
        self.assertEqual(starts, [])
        self.assertEqual(seen, {"dhs-host": {"intent": "a", "attempts": 0}})


class Pass(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)
        self.vm = self.root / "vm"
        self.vm.write_text(FAKE_VM)
        self.vm.chmod(self.vm.stat().st_mode | stat.S_IXUSR)
        self.state = self.root / "state.json"

    def machines(self, **machines):
        (self.root / "machines.json").write_text(json.dumps(machines))

    def run_pass(self, *names):
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            code = MODULE.main(["--vm", str(self.vm), "--state", str(self.state), *names])
        self.assertEqual(code, 0)
        return output.getvalue()

    def calls(self):
        path = self.root / "calls"
        return path.read_text().splitlines() if path.exists() else []

    def test_one_inspect_per_quiet_pass_and_no_start(self):
        self.machines(**{"dhs-host": {"state": "running"}, "dhs-dpu": {"state": "stopped"}})
        for _ in range(3):
            self.assertEqual(self.run_pass("dhs-host", "dhs-dpu"), "")
        self.assertEqual(self.calls(), ["inspect dhs-host dhs-dpu --format json"] * 3)

    def test_a_pending_boot_is_started_once_on_the_second_pass_and_logged_with_its_intent(self):
        self.machines(**{"dhs-host": {"state": "stopped", "boot_intent": INTENT}, "dhs-dpu": {"state": "stopped"}})
        self.assertEqual(self.run_pass("dhs-host", "dhs-dpu"), "")
        output = self.run_pass("dhs-host", "dhs-dpu")
        self.assertIn(f"dhs-host: stopped with boot intent {INTENT['id']} on two passes; vm start (attempt 1 of 3)",
                      output)
        self.assertIn(f"dhs-host: boot intent {INTENT['id']} carried out in ", output)
        self.assertRegex(output, r"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ dhs-host: ")
        self.assertEqual(self.run_pass("dhs-host", "dhs-dpu"), "")
        self.assertEqual([call for call in self.calls() if call.startswith("start")], ["start dhs-host"])
        self.assertNotIn("start dhs-dpu", self.calls())

    def test_a_boot_that_stays_pending_gets_three_starts_and_then_none(self):
        self.machines(**{"dhs-host": {"state": "stopped", "boot_intent": INTENT}})
        (self.root / "STUCK").write_text("")
        outputs = [self.run_pass("dhs-host") for _ in range(8)]
        self.assertEqual(len([call for call in self.calls() if call == "start dhs-host"]), 3)
        self.assertIn("is still pending", outputs[1])
        self.assertEqual(sum("leaving it to the VM daemon" in output for output in outputs), 1)

    def test_a_failing_inspect_starts_nothing(self):
        self.machines(**{"dhs-host": {"state": "stopped", "boot_intent": INTENT}})
        with self.assertRaises((RuntimeError, KeyError)):
            self.run_pass("no-such-machine")
        self.assertEqual([call for call in self.calls() if call.startswith("start")], [])


if __name__ == "__main__":
    os.environ.setdefault("PYTHONDONTWRITEBYTECODE", "1")
    unittest.main()
