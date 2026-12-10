#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Tests for dpf-bfcfg/site-config-bfcfg.py: the virtual-board suffix as NICo's [dpf] extra_bfcfg_parameters."""

import importlib.util
import tempfile
import unittest
from pathlib import Path

try:
    import tomllib
except ImportError:  # Python before 3.11: the structural checks below still run.
    tomllib = None

# The script under test is a staged site asset; the tests stay out of the staged archive.
HERE = Path(__file__).resolve().parent.parent / "assets" / "site" / "dpf-bfcfg"
SPEC = importlib.util.spec_from_file_location("site_config_bfcfg", HERE / "site-config-bfcfg.py")
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)

SUFFIX = """
# dsx-site: the virtual board (appended by the DPU BMC proxy, or part of DPF's bf.cfg through NICo's flavor).
device=/dev/vda
ubuntu_PASSWORD='!'
for partition in 1 2 3 4 5; do
  ln -sfn "vda${partition}" "/dev/vdap${partition}"
done
bfb_custom_action1() {
  printf 'DSX-HOSTKEY %s\\n' "$DSX_SITE_INSTALL_NONCE" >/dev/ttyAMA0
\tsed -i 's/a\\/b/c/' /mnt/etc/default/grub
}
"""

# The [dpf] part of a site config, as the simulator's data hall config has it.
CONFIG = """[site_explorer]
enabled = true

# DPU provisioning through DPF.
[dpf]
enabled = true
docker_image_pull_secret = "dpf-image-pull-secret"

[dpf.proxy]
https_proxy = "socks5://192.0.2.17:1888"

[dpf.deployments.bf3]
bfb_url = "http://192.0.2.1:18600/bfb/00/stock.bfb"
flavor_name = "carbide-dpu-flavor"

[tracing]
enabled = false
"""


def write_suffix(directory, text=SUFFIX):
    path = Path(directory) / "suffix"
    path.write_text(text, encoding="utf-8")
    return path


class SiteConfigBfCfgTest(unittest.TestCase):
    def test_fragment_reads_back_as_the_suffix(self):
        text = MODULE.assignment(SUFFIX)
        self.assertEqual(text.count("\n"), 2, "a comment line and one assignment line")
        self.assertTrue(text.splitlines()[1].startswith("extra_bfcfg_parameters = [\""))
        self.assertTrue(text.isascii())
        if tomllib:
            self.assertEqual(tomllib.loads(text)["extra_bfcfg_parameters"], [SUFFIX])

    def test_escapes_cover_quotes_backslashes_controls_and_non_ascii(self):
        value = 'a"b\\c\td\ne\x01fég\U0001f600'
        encoded = MODULE.basic_string(value)
        self.assertEqual(encoded, '"a\\"b\\\\c\\td\\ne\\u0001f\\u00E9g\\U0001F600"')
        if tomllib:
            self.assertEqual(tomllib.loads("v = " + encoded)["v"], value)

    def test_apply_sets_the_parameter_in_the_dpf_table_only(self):
        result = MODULE.apply(CONFIG, SUFFIX)
        lines = result.splitlines()
        table = lines.index("[dpf]")
        self.assertEqual(lines[table + 1], MODULE.COMMENT)
        self.assertTrue(lines[table + 2].startswith("extra_bfcfg_parameters = "))
        # Everything else is unchanged, in order.
        self.assertEqual(lines[:table + 1] + lines[table + 3:], CONFIG.splitlines())
        if tomllib:
            parsed = tomllib.loads(result)
            self.assertEqual(parsed["dpf"]["extra_bfcfg_parameters"], [SUFFIX])
            self.assertEqual(parsed["dpf"]["deployments"]["bf3"]["flavor_name"], "carbide-dpu-flavor")
            self.assertNotIn("extra_bfcfg_parameters", parsed["dpf"]["proxy"])

    def test_apply_is_idempotent_and_replaces_its_own_value(self):
        once = MODULE.apply(CONFIG, SUFFIX)
        self.assertEqual(MODULE.apply(once, SUFFIX), once)
        other = SUFFIX + "UPDATE_BMC_FW=no\n"
        twice = MODULE.apply(once, other)
        self.assertEqual(twice.count("extra_bfcfg_parameters"), 1)
        self.assertEqual(twice, MODULE.apply(CONFIG, other))

    def test_apply_leaves_an_operators_parameters_for_a_person(self):
        config = CONFIG.replace('docker_image_pull_secret = "dpf-image-pull-secret"\n',
                                'docker_image_pull_secret = "dpf-image-pull-secret"\n'
                                "extra_bfcfg_parameters = [\"ubuntu_PASSWORD='x'\"]\n")
        with self.assertRaisesRegex(ValueError, "merge the virtual-board suffix"):
            MODULE.apply(config, SUFFIX)

    def test_apply_needs_exactly_one_dpf_table(self):
        with self.assertRaisesRegex(ValueError, r"one \[dpf\] table.*found 0"):
            MODULE.apply(CONFIG.replace("[dpf]\n", "[dpf.proxy_only]\n"), SUFFIX)
        with self.assertRaisesRegex(ValueError, r"one \[dpf\] table.*found 2"):
            MODULE.apply(CONFIG + "\n[dpf]\nenabled = true\n", SUFFIX)

    def test_apply_at_the_end_of_a_config_without_a_final_newline(self):
        result = MODULE.apply("[dpf]\nenabled = true", SUFFIX)
        self.assertTrue(result.startswith("[dpf]\n" + MODULE.COMMENT + "\nextra_bfcfg_parameters = "))
        self.assertTrue(result.endswith("\nenabled = true"))

    def test_suffix_checks(self):
        with tempfile.TemporaryDirectory() as directory:
            self.assertEqual(MODULE.read_suffix(write_suffix(directory)), SUFFIX)
            with self.assertRaisesRegex(ValueError, "not the virtual-board suffix"):
                MODULE.read_suffix(write_suffix(directory, "device=/dev/vda\n"))
            with self.assertRaisesRegex(ValueError, "NICo refuses"):
                MODULE.read_suffix(write_suffix(directory, SUFFIX + "echo {{ .Values }}\n"))
            with self.assertRaisesRegex(ValueError, "bytes, over"):
                MODULE.read_suffix(write_suffix(directory, SUFFIX + "#" * MODULE.MAX_SUFFIX_BYTES))

    def test_marker_is_the_first_line_of_the_generated_suffix(self):
        generator = (HERE / "make-bfcfg-suffix.py").read_text()
        self.assertIn('text = f"""\n' + MODULE.MARKER, generator)
        proxy = (HERE.parent / "dpu-bmc-proxy" / "install.go.txt").read_text()
        self.assertIn('const suffixMarker = "' + MODULE.MARKER + '"', proxy)

    def test_command_line(self):
        script = HERE / "site-config-bfcfg.py"
        import subprocess
        import sys
        with tempfile.TemporaryDirectory() as directory:
            suffix = write_suffix(directory)
            fragment = Path(directory) / "fragment.toml"
            config = Path(directory) / "carbide-api-site-config.toml"
            config.write_text(CONFIG)
            config.chmod(0o640)
            subprocess.run([sys.executable, "-B", str(script), "fragment", str(suffix), str(fragment)], check=True)
            self.assertEqual(fragment.read_text(), MODULE.assignment(SUFFIX))
            subprocess.run([sys.executable, "-B", str(script), "apply", str(config), str(suffix)], check=True)
            self.assertEqual(config.read_text(), MODULE.apply(CONFIG, SUFFIX))
            self.assertEqual(config.stat().st_mode & 0o777, 0o640)
            failed = subprocess.run([sys.executable, "-B", str(script), "apply", str(config)],
                                    capture_output=True, text=True)
            self.assertNotEqual(failed.returncode, 0)
            self.assertIn("usage: site-config-bfcfg.py fragment", failed.stderr)


if __name__ == "__main__":
    unittest.main()
