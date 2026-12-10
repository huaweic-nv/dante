# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Exercise the real adapter on local fixtures; never contact a host or cluster."""
import base64
import copy
import gzip
import importlib.util
import http.server
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import shutil
import sys
import tempfile
import tarfile
import threading
try:
    import tomllib
except ModuleNotFoundError:  # Python 3.10 (Ubuntu 22.04): python3-tomli
    import tomli as tomllib
import unittest
from unittest import mock
import yaml

SNAPSHOT = Path(sys.argv.pop(1))
TASKS = Path(sys.argv.pop(1)).resolve()
DESTROY_TASKS = Path(sys.argv.pop(1)).resolve()


def module(name):
    spec = importlib.util.spec_from_file_location(name, SNAPSHOT / "dante" / (name + ".py"))
    result = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(result)
    return result


class AdapterTests(unittest.TestCase):
    def test_dns_advertises_only_published_ntp_addresses(self):
        state = module('k8s_state')
        with mock.patch.dict(sys.modules, {'k8s_state': state}):
            dns = module('dns')
        def service(name, addresses):
            return {'metadata': {'name': name}, 'status': {'loadBalancer': {
                'ingress': [{'ip': address} for address in addresses]}}}
        services = {'items': [service('nico-ntp', []), service('unrelated', ['192.0.2.9']),
                              service('nico-ntp-external-1', ['192.0.2.124']),
                              service('nico-ntp-external-0', ['192.0.2.123'])]}
        addresses = dns.routed_ntp_servers(services)
        self.assertEqual(addresses, ['192.0.2.123', '192.0.2.124'])
        manifest = dns.resources('dns:fixture', '192.0.2.53', '192.0.2.80', '192.0.2.44', addresses)
        corefile = manifest['items'][0]['data']['Corefile']
        for address in addresses:
            self.assertEqual(corefile.count(address + ' carbide-ntp.forge nico-ntp.forge'), 2)
        self.assertNotIn('192.0.2.9', corefile)
        for invalid in ([], ['not-an-address'], ['192.0.2.123', '192.0.2.124']):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                dns.routed_ntp_servers({'items': [service('nico-ntp-external-0', invalid)]})
        with self.assertRaisesRegex(ValueError, 'missing'):
            dns.routed_ntp_servers({'items': []})

    def test_tenant_time_uses_configured_servers_and_rejects_invalid_inputs(self):
        configure = module('tenant-time').configure
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = root / 'runtime'
            example = runtime / 'source/examples/nico-local-dpf/host-os'
            example.mkdir(parents=True)
            recipe = example / 'Image.pkr.hcl'
            original = (SNAPSHOT / 'examples/nico-local-dpf/host-os/Image.pkr.hcl').read_text()
            recipe.write_text(original)
            source = root / 'nico'
            values = source / 'helm-prereqs/values/nico-core.yaml'
            values.parent.mkdir(parents=True)
            (runtime / 'config.json').write_text(json.dumps({'source_path': str(source)}))
            def servers(value):
                values.write_text(yaml.safe_dump({'nico-dhcp': {'config': {'kea': {
                    'hookParameters': {'ntpServer': value}}}}}))
            for invalid in ('', '192.0.2.123,not-an-address', '0.0.0.0', '224.0.0.1'):
                servers(invalid)
                with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                    configure(runtime)
                self.assertEqual(recipe.read_text(), original)
                self.assertFalse((example / '90-nico-local.sources').exists())
            servers('192.0.2.123, 192.0.2.124')
            configure(runtime)
            adapted = recipe.read_text()
            configure(runtime)
            self.assertEqual(recipe.read_text(), adapted)
            self.assertEqual((example / '90-nico-local.sources').read_text(),
                             'server 192.0.2.123 iburst\nserver 192.0.2.124 iburst\n')
            self.assertIn('ethtool chrony', adapted)
            self.assertIn('/etc/chrony/sources.d/90-nico-local.sources', adapted)

    def test_admin_vrf_discovery_reloads_configuration_and_bounds_retries(self):
        routing = module("routed-services")
        missing = 'expected one HBN admin VRF exporting route-target :50400'
        for case, failures, expected_calls in [('immediate', 0, 1), ('late', 2, 3), ('exhausted', 3, 3), ('other', 1, 1)]:
            error = ValueError('HBN pods disagree on admin VNI or route targets' if case == 'other' else missing)
            settings = {'prefixes': ['192.168.49.5/32']}
            admin = mock.Mock()
            admin.combine.side_effect = [error] * failures + [settings]
            reads = []
            def run(*args):
                self.assertEqual(args[0], 'kube-fixture')
                if args[1:] == ('get', 'pods', '-o', 'json'):
                    name = f'hbn-{len(reads)}'
                    reads.append(name)
                    return json.dumps({'items': [{'metadata': {'name': name}, 'spec': {'nodeName': 'dpu-1'}, 'status': {'containerStatuses': [{'name': 'doca-hbn', 'ready': True}]}}]})
                self.assertEqual(args[1:], ('exec', reads[-1], '-c', 'doca-hbn', '--', 'vtysh', '-c', 'show running-config'))
                return 'config-' + reads[-1]
            with self.subTest(case=case), mock.patch.object(routing, 'run', side_effect=run), mock.patch.object(routing.time, 'sleep') as sleep:
                if case == 'exhausted':
                    with self.assertRaisesRegex(RuntimeError, 'discovery exhausted'):
                        routing.discover_admin_settings(admin, ['kube-fixture'], 1, attempts=3)
                elif case == 'other':
                    with self.assertRaises(ValueError) as raised:
                        routing.discover_admin_settings(admin, ['kube-fixture'], 1)
                    self.assertIs(raised.exception, error)
                else:
                    self.assertEqual(routing.discover_admin_settings(admin, ['kube-fixture'], 1), settings)
                self.assertEqual(len(reads), expected_calls)
                self.assertEqual(admin.combine.call_args_list, [mock.call(['config-' + name], 1) for name in reads])
                self.assertEqual(sleep.call_args_list, [mock.call(10)] * (expected_calls - 1))

    def test_admin_discovery_rejects_nonpositive_retry_budget(self):
        routing = module('routed-services')
        with mock.patch.object(routing, 'run') as run:
            for attempts in (0, -1):
                with self.subTest(attempts=attempts), self.assertRaisesRegex(ValueError, 'must be positive'):
                    routing.discover_admin_settings(mock.Mock(), ['kube'], 1, attempts=attempts)
            run.assert_not_called()

    def test_admin_discovery_bounds_kubelet_transport_retries_and_fails_closed(self):
        routing = module('routed-services')
        pods = json.dumps({'items': [{'metadata': {'name': 'hbn-1'},
            'spec': {'nodeName': 'dpu-1'}, 'status': {'containerStatuses': [
                {'name': 'doca-hbn', 'ready': True}]}}]})
        refused = ('error: Internal error occurred: error sending request: '
                   'Post "https://192.0.2.5:10250/exec/ns/hbn-1/doca-hbn": '
                   'dial tcp 192.0.2.5:10250: connect: connection refused')
        for case, message, failures, calls in [('recovered', refused, 1, 2),
                ('exhausted', refused, 3, 3), ('forbidden', 'pods "hbn-1" is forbidden', 1, 1),
                ('frr-error', 'invalid FRR configuration', 1, 1)]:
            error = subprocess.CalledProcessError(1, 'exec', stderr=message)
            responses = [value for _ in range(failures) for value in (pods, error)]
            responses += [pods, 'fresh-config']
            admin = mock.Mock()
            with self.subTest(case=case), mock.patch.object(routing, 'run', side_effect=responses) as run, \
                    mock.patch.object(routing.time, 'sleep') as sleep:
                if case == 'recovered':
                    self.assertEqual(routing.discover_admin_settings(admin, ['kube'], 1, attempts=3),
                                     admin.combine.return_value)
                    admin.combine.assert_called_once_with(['fresh-config'], 1)
                else:
                    with self.assertRaisesRegex(RuntimeError,
                            'discovery exhausted' if case == 'exhausted' else message):
                        routing.discover_admin_settings(admin, ['kube'], 1, attempts=3)
                    admin.combine.assert_not_called()
                self.assertEqual(run.call_count, calls * 2)
                self.assertEqual(sleep.call_args_list, [mock.call(10)] * (calls - 1))

    def test_admin_discovery_discards_partial_reads_after_pod_replacement(self):
        routing = module('routed-services')
        def pod(name, node, ready=True):
            return {'metadata': {'name': name}, 'spec': {'nodeName': node},
                    'status': {'containerStatuses': [{'name': 'doca-hbn', 'ready': ready}]}}
        first = pod('first', 'node-1')
        def listing(other):
            return json.dumps({'items': [first, other]})
        responses = [
            listing(pod('old', 'node-2')), 'stale-first',
            subprocess.CalledProcessError(1, 'exec', stderr='pods "old" not found'),
            listing(pod('new', 'node-2', ready=False)),
            listing(pod('new', 'node-2')), 'fresh-first', 'fresh-second',
        ]
        admin = mock.Mock()
        with mock.patch.object(routing, 'run', side_effect=responses), mock.patch.object(routing.time, 'sleep'):
            routing.discover_admin_settings(admin, ['kube'], 2, attempts=3)
        admin.combine.assert_called_once_with(['fresh-first', 'fresh-second'], 2)

    def test_metallb_asn_format_is_widened_only_where_int32_cannot_hold_the_bound(self):
        routing = module("routed-services")
        def crd(my, peer):
            return {'spec': {'versions': [{'schema': {'openAPIV3Schema': {'properties': {'spec': {'properties': {
                'myASN': my, 'peerASN': peer, 'peerPort': {'format': 'int32', 'maximum': 16384}}}}}}}]}}
        wide = {'format': 'int32', 'maximum': 4294967295}
        base = '/spec/versions/0/schema/openAPIV3Schema/properties/spec/properties/'
        for case, document, fields in [('legacy', crd(dict(wide), dict(wide)), ['myASN', 'peerASN']),
                                       ('fixed', crd({'format': 'int64', 'maximum': 4294967295}, {'format': 'int64', 'maximum': 4294967295}), [])]:
            calls = []
            def run(*args):
                calls.append(args)
                return json.dumps(document)
            with self.subTest(case=case), mock.patch.object(routing, 'run', side_effect=run):
                self.assertEqual(routing.widen_metallb_asn_format(['kube-fixture']), len(fields))
                self.assertEqual(calls[0], ('kube-fixture', 'get', 'crd', 'bgppeers.metallb.io', '-o', 'json'))
                if fields:
                    self.assertEqual(calls[1][:6], ('kube-fixture', 'patch', 'crd', 'bgppeers.metallb.io', '--type=json', '-p'))
                    self.assertEqual(json.loads(calls[1][6]), [{'op': 'replace', 'value': 'int64', 'path': base + f + '/format'} for f in fields])
                else:
                    self.assertEqual(len(calls), 1)

    def test_gateway_recovers_only_stale_frr_locks_and_restores_timer(self):
        routing = module("routed-services")
        for stale, retry_fails in [(False, False), (True, False), (True, True)]:
            with self.subTest(stale=stale, retry_fails=retry_fails):
                calls = []
                def run(*args):
                    command = args[6:]
                    calls.append(command)
                    if command[:2] == ("vtysh", "-c"):
                        return json.dumps({'as': 65000})
                    if command[:2] == ("tail", "-n"):
                        return "lock already taken on DS:running by session-id 2" if stale else "unrelated error"
                    if command == ("systemctl", "start", "nico-local-evpn-gateway.service"):
                        if len(calls) == 1 or retry_fails:
                            raise subprocess.CalledProcessError(1, args)
                    return ""
                with mock.patch.object(routing, "run", side_effect=run), mock.patch.object(routing.time, 'sleep'):
                    if not stale or retry_fails:
                        with self.assertRaises(subprocess.CalledProcessError):
                            routing.reconcile_gateway("/vm")
                    else:
                        routing.reconcile_gateway("/vm")
                self.assertEqual(calls.count(("systemctl", "restart", "frr.service")), int(stale))
                if stale:
                    self.assertEqual(calls[-1], ("systemctl", "start", "nico-local-evpn-gateway.timer"))

    def test_gateway_waits_for_bgpd_after_restart(self):
        routing = module('routed-services')
        calls = []
        summaries = iter(['{}', json.dumps({'as': 65000})])
        def run(*args):
            command = args[6:]
            calls.append(command)
            if len(calls) == 1:
                raise subprocess.CalledProcessError(1, args)
            if command[:2] == ('tail', '-n'):
                return 'lock already taken on DS:running'
            if command[:2] == ('vtysh', '-c'):
                return next(summaries)
            return ''
        with mock.patch.object(routing, 'run', side_effect=run), mock.patch.object(routing.time, 'sleep') as sleep:
            routing.reconcile_gateway('/vm')
        self.assertEqual(calls.count(('systemctl', 'restart', 'frr.service')), 1)
        self.assertEqual(calls.count(('systemctl', 'start', 'nico-local-evpn-gateway.service')), 2)
        self.assertEqual(sleep.call_args_list, [mock.call(2)])
        self.assertEqual(calls[-1], ('systemctl', 'start', 'nico-local-evpn-gateway.timer'))

    def test_initial_pxe_retry_fences_only_failed_firmware(self):
        recovery = module('initial-pxe')
        failed = 'UEFI firmware\nCould not retrieve NBP file size from HTTP server.\n\x1b[33mShell> \x1b[0m'
        for log, eligible in [(failed, True), (failed+'\nUEFI firmware\nShell> ', False),
                              (failed+'\nStarting Scout', False), ('UEFI firmware\nShell> ', False)]:
            self.assertEqual(recovery.failed_firmware(log), eligible)
        with tempfile.TemporaryDirectory() as directory:
            working = Path(directory)/'vm'
            runtime = working/'dpf/runtime'
            runtime.mkdir(parents=True)
            (runtime/'.dante-owned').write_text(str(runtime)+'\n')
            (runtime/'stack-owned').touch()
            (runtime/'provisioned').touch()
            identity = '3acaab24-2e0e-4c46-b654-4f3ec6d0d28e'
            machine = {'id': identity, 'name': 'nico-local-dpf-host-1', 'image': 'nico-local-dpf/host'}
            calls = []
            def run(*args):
                calls.append(args)
                return json.dumps({'machines': [machine]}) if 'ps' in args else failed
            self.assertTrue(recovery.reserve(working, machine['name'], 'core-host-1', run))
            self.assertFalse(recovery.reserve(working, machine['name'], 'core-host-1', run))
            receipt = runtime/'host-pxe-retries'/(identity+'.json')
            self.assertEqual(json.loads(receipt.read_text())['core_machine_id'], 'core-host-1')
            self.assertEqual(receipt.stat().st_mode & 0o777, 0o600)
            self.assertTrue(all('ps' in call or 'logs' in call for call in calls))
            with self.assertRaisesRegex(ValueError, 'exact modeled host'):
                recovery.reserve(working, 'nico-local-dpf-dpu-1', 'core-host-1', run)
            machine['image'] = 'foreign-image'
            with self.assertRaisesRegex(ValueError, 'modeled host image'):
                recovery.reserve(working, machine['name'], 'core-host-1', run)
            (runtime/'provisioned').unlink()
            with self.assertRaisesRegex(ValueError, 'owned, provisioned'):
                recovery.reserve(working, machine['name'], 'core-host-1', run)

    def test_routed_services_preserve_foreign_routes(self):
        routing = module("routed-services")
        for existing, succeeds in [([], True),
                ([{"dev":"nico-vm-fabric", "gateway":"10.125.0.1"}], True),
                ([{"dev":"eth0", "gateway":"10.125.0.1"}], False),
                ([{"dev":"nico-vm-fabric", "gateway":"10.125.0.3"}], False)]:
            with self.subTest(existing=existing), mock.patch.object(routing, "run", return_value=json.dumps(existing)) as run:
                if succeeds:
                    routing.route("192.168.49.5/32", "10.125.0.1")
                else:
                    with self.assertRaisesRegex(ValueError, "existing route conflicts"):
                        routing.route("192.168.49.5/32", "10.125.0.1")
                writes = [call for call in run.call_args_list if call.args[0] == "sudo"]
                self.assertEqual(len(writes), int(not existing))

    def test_routed_services_validate_before_host_mutation(self):
        routing = module("routed-services")
        environment = {"DANTE_DPF_SOURCE":str(SNAPSHOT), "DANTE_DPF_RUNTIME":"/owned/runtime",
                       "VM_BIN":"vm-fixture", "KUBECTL_BIN":"kube-fixture", "KUBECONFIG":"config",
                       "NICO_LOCAL_TENANT_IP_PREFIX":"10.123.0.8", "NICO_LOCAL_VPC_PREFIX_LENGTH":"29"}
        original_read_text = Path.read_text
        def read_text(path, *args, **kwargs):
            if path == Path("/proc/sys/net/ipv4/ip_forward"):
                return "1"
            return original_read_text(path, *args, **kwargs)
        for invalid in ("bridge", "dry-run", "transit", None):
            calls = []
            def run(*args, **kwargs):
                calls.append((args, kwargs))
                if args[:4] == ("ip", "-j", "link", "show"):
                    return json.dumps([{"ifalias":"foreign" if invalid == "bridge" else "dante-nico-dpf:/owned/runtime"}])
                if args[:3] == ("ip", "-j", "route"):
                    return json.dumps([{"dev":"eth0"}] if invalid == "transit" else [])
                if "nodes" in args:
                    return json.dumps({"items":[{"metadata":{"labels":{"kubernetes.io/hostname":"arm-host"}}}]})
                if "ipaddresspools" in args:
                    return json.dumps({"items":[{"metadata":{"name":name},"spec":{"addresses":["192.168.49.201/32"]}} for name in ("vip-pool-internal","vip-pool-external")]})
                if "--dry-run=server" in args and invalid == "dry-run":
                    raise subprocess.CalledProcessError(1, args)
                return ""
            with (self.subTest(invalid=invalid), mock.patch.dict(os.environ, environment),
                  mock.patch.object(routing, "run", side_effect=run),
                  mock.patch.object(Path, "read_text", read_text)):
                if invalid:
                    with self.assertRaises((ValueError, subprocess.CalledProcessError)):
                        routing.main("setup")
                    self.assertFalse(any(args[0] in ("sudo", "vm-fixture") for args, _ in calls))
                else:
                    routing.main("setup")
                    guest_calls = [args for args, _ in calls if args[0] == "vm-fixture"]
                    self.assertTrue(guest_calls)
                    self.assertTrue(all(args[2] == "nico-local-dpf-tor" for args in guest_calls))
                    prefix_write, = [args for args in guest_calls if any(
                        '/etc/nico-local-tenant-prefix' in arg for arg in args)]
                    self.assertEqual(prefix_write[-1], "10.123.0.8/29")
                    bgp_setup, = [args for args in guest_calls if '/usr/local/libexec/nico-local-service-bgp' in args]
                    self.assertLess(guest_calls.index(prefix_write), guest_calls.index(bgp_setup))
                    manifest = next(json.loads(kwargs["input"]) for args, kwargs in calls if args[0] == "kube-fixture" and "apply" in args and "--dry-run=server" not in args)
                    self.assertEqual(manifest["items"][0]["spec"]["sourceAddress"], "10.125.0.2")
                    self.assertEqual(manifest["items"][1]["spec"]["peers"], ["dante-nico-tor"])

    def test_external_fmds_counter_contract(self):
        counter = module("external_fmds").success_counter
        metric = 'carbide_dpu_agent_report_total'
        sample = metric + '{outcome="ok",report_loop="fmds_push"} '
        for value in ["0", "54", "54.0", "5.4e1"]:
            with self.subTest(value=value):
                self.assertEqual(counter(sample + value), int(float(value)))
        self.assertEqual(counter(metric + '{report_loop="fmds_push",outcome="ok"} 54'), 54)
        self.assertEqual(counter('# HELP metric documentation\n' +
            metric + '{outcome="error",report_loop="fmds_push"} 23\n' + sample + '54\n'), 54)
        for metrics in ["", 'carbide_dpu_agent_fmds_external_connected 1',
                metric + '{report_loop="fmds_push"} 54',
                metric + '{outcome="error",report_loop="fmds_push"} 54',
                metric + '{outcome="ok",report_loop="main_loop"} 54',
                sample + '54\n' + sample + '55',
                metric + '{outcome="ok",outcome="ok",report_loop="fmds_push"} 54',
                metric + '{outcome="ok",report_loop="fmds_push",} 54'] + [
                sample + value for value in ["NaN", "+Inf", "-1", "1.5", "bad", "1_0"]]:
            with self.subTest(metrics=metrics), self.assertRaises(ValueError):
                counter(metrics)

    def test_external_fmds_requires_fresh_success_without_reset(self):
        checker = module("external_fmds")
        sample = 'carbide_dpu_agent_report_total{outcome="ok",report_loop="fmds_push"} '
        for values, succeeds in [
                ([0, 1], True), ([54, 54, 55], True),
                ([0, 0, 0], False), ([54, 54, 54], False),
                ([54, 0, 1], False), ([54, None, 55], False)]:
            with self.subTest(values=values):
                now, calls = [0], []

                def fetch(timeout):
                    self.assertGreater(timeout, 0)
                    self.assertLessEqual(timeout, 10)
                    value = values[min(len(calls), len(values) - 1)]
                    calls.append(value)
                    return '' if value is None else sample + str(value)

                def sleep(seconds):
                    now[0] += seconds

                if succeeds:
                    checker.observe(fetch, timeout=15, interval=5, clock=lambda: now[0], sleep=sleep)
                else:
                    with self.assertRaises(ValueError):
                        checker.observe(fetch, timeout=15, interval=5, clock=lambda: now[0], sleep=sleep)
                self.assertLessEqual(now[0], 15)
                self.assertGreaterEqual(len(calls), 2)

        now, calls = [0], []

        def late_fetch(timeout):
            calls.append(timeout)
            if len(calls) > 1:
                now[0] += 20
            return sample + str(len(calls))

        with self.assertRaisesRegex(ValueError, 'for 15 seconds'):
            checker.observe(late_fetch, timeout=15, interval=5, clock=lambda: now[0],
                            sleep=lambda seconds: now.__setitem__(0, now[0]+seconds))

    def test_external_fmds_scrape_errors_fail_closed(self):
        checker = module("external_fmds")
        for failure in [subprocess.CompletedProcess([], 7, stdout='', stderr='unavailable'),
                        subprocess.TimeoutExpired('vm', 10)]:
            with self.subTest(failure=failure), mock.patch.object(sys, 'argv',
                    ['external_fmds.py', 'vm', 'guest', 'http://192.0.2.1:8888/metrics']):
                options = {'side_effect':failure} if isinstance(failure, Exception) else {'return_value':failure}
                with mock.patch.object(checker.subprocess, 'run', **options) as run:
                    with self.assertRaises((ValueError, subprocess.TimeoutExpired)):
                        checker.main()
                    self.assertEqual(run.call_count, 1)
                    self.assertEqual(run.call_args.kwargs['timeout'], 10)

    def test_runtime_verifier_observes_actual_fmds_metrics(self):
        reference = SNAPSHOT/'examples/nico-local-dpf'
        original = (reference/'verify-dpf.sh').read_bytes()
        legacy_parser = (reference/'dpu/external-fmds.awk').read_bytes()
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        example = self.runtime/'source/examples/nico-local-dpf'
        verifier = (example/'verify-dpf.sh').read_text()
        self.assertEqual((reference/'verify-dpf.sh').read_bytes(), original)
        self.assertEqual((reference/'dpu/external-fmds.awk').read_bytes(), legacy_parser)
        self.assertEqual((example/'dpu/external-fmds.awk').read_bytes(), legacy_parser)
        self.assertNotIn('awk -f "$example_dir/dpu/external-fmds.awk"', verifier)
        self.assertIn('wait_for_dpf_health\n', verifier)
        lines = verifier.splitlines()
        start = next(index for index, line in enumerate(lines) if 'external_fmds.py' in line)
        invocation = '\n'.join(lines[start:start+2]).removesuffix(' || {')
        vm = self.runtime/'fake-vm'
        vm.write_text('''#!/usr/bin/env python3
import json, os, pathlib, sys
state = pathlib.Path(os.environ['TEST_FMDS_CALLS'])
calls = json.loads(state.read_text()) if state.exists() else []
calls.append(sys.argv[1:])
state.write_text(json.dumps(calls))
print('carbide_dpu_agent_report_total{outcome="error",report_loop="fmds_push"} 3')
print('carbide_dpu_agent_report_total{outcome="ok",report_loop="fmds_push"} ' + str(53 + len(calls)))
''')
        vm.chmod(0o755)
        calls = self.runtime/'fmds-calls.json'
        result = subprocess.run(['sh', '-c', invocation], capture_output=True, text=True, timeout=15,
            env={**os.environ, 'DANTE_DPF_SOURCE':str(self.runtime/'source'),
                 'VM_BIN':str(vm), 'number':'1', 'agent_ip':'192.0.2.1', 'TEST_FMDS_CALLS':str(calls)})
        self.assertEqual(result.returncode, 0, result.stderr)
        expected = ['shell', 'nico-local-dpf-dpu-1', '--', 'curl', '--fail', '--silent',
                    '--show-error', '--max-time', '5', 'http://192.0.2.1:8888/metrics']
        self.assertEqual(json.loads(calls.read_text()), [expected, expected])
        # The imported check fails on the same telemetry emitted by NICo.
        old = subprocess.run(['awk', '-f', str(reference/'dpu/external-fmds.awk')],
            input='carbide_dpu_agent_report_total{outcome="ok",report_loop="fmds_push"} 55\n',
            capture_output=True, text=True, timeout=5)
        self.assertNotEqual(old.returncode, 0)

    def test_service_verifier_preserves_configured_tag_and_agent_override(self):
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        example = self.runtime/'source/examples/nico-local-dpf'
        verifier = (example/'verify-dpf.sh').read_text()
        checks = verifier[verifier.index('expected_images='):verifier.index('\nVM_BIN=')]
        for override in (None, 'agent-release'):
            with self.subTest(agent_tag=override):
                items = []
                for image in ('forge-dpu-agent', 'forge-dhcp-server', 'carbide-fmds', 'otelcol-contrib'):
                    tag = override if image == 'forge-dpu-agent' and override else 'configured-release'
                    for number in range(3):
                        items.append({'metadata': {}, 'spec': {'nodeName': f'node-{number}',
                            'containers': [{'name': image, 'image': f'registry.invalid/nico/{image}:{tag}'}]},
                            'status': {'phase': 'Running', 'conditions': [{'type': 'Ready', 'status': 'True'}],
                                       'containerStatuses': [{'name': image, 'ready': True}]}})
                fixture = self.runtime/'service-pods.json'
                fixture.write_text(json.dumps({'items': items}))
                env = {**os.environ, 'example_dir': str(example), 'FIXTURE': str(fixture),
                       'NICO_LOCAL_HOST_COUNT': '3', 'wait_seconds': '5',
                       'DANTE_DPF_IMAGE_TAG': 'configured-release'}
                env.pop('NICO_LOCAL_DPU_AGENT_TAG', None)
                if override:
                    env['NICO_LOCAL_DPU_AGENT_TAG'] = override
                result = subprocess.run(['sh', '-c', 'set -eu\ndpu_kube() { cat "$FIXTURE"; }\n'+checks],
                                        env=env, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)



    def test_setup_validates_prepared_tor_without_test_only_filter_changes(self):
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        stack = yaml.safe_load((self.runtime/'source/examples/nico-local-dpf/vm.yaml').read_text())
        machines = []
        for name, vm in stack['vms'].items():
            machine = {'name': name, 'nics': [
                {'network_name': nic['network']} for nic in vm.get('nics', [])], 'devices': []}
            for device, attachment in vm.get('devices', {}).items():
                if 'network' not in attachment:
                    continue
                port = attachment['port']
                machine['nics'].append({'network_name': attachment['network'], 'native_device': device})
                machine['devices'].append({'name': device, 'port': port,
                    'descriptor': {'ports': {port: {'network': True}}}})
            machines.append(machine)
        work = self.runtime/'topology-check'
        (work/'source/dante').mkdir(parents=True)
        (work/'source/dante/setup-functions.sh').write_text('')
        metadata = work/'machines.json'
        vm = work/'vm'
        vm.write_text('#!/bin/sh\ncat "'+str(metadata)+'"\n')
        vm.chmod(0o755)
        setup = (SNAPSHOT/'dante/setup.sh').read_text()
        boundary = '"$DANTE_DPF_SOURCE/library/nico/lab/publish-site-root.sh" --pxe-only'
        self.assertEqual(setup.count(boundary), 1)
        script = work/'setup-check.sh'
        script.write_text(setup.split(boundary)[0])
        for case in ('valid', 'missing-active-uplink', 'missing-unused-uplink', 'missing-fabric',
                     'extra-uplink', 'missing-admin', 'duplicate-admin',
                     'missing-dpu', 'invalid-native-binding'):
            with self.subTest(case=case):
                current = copy.deepcopy(machines)
                tor = next(m for m in current if m['name']=='nico-local-dpf-tor')
                if case.startswith('missing-') and case.endswith('uplink'):
                    missing = 'nico-local-dpf-uplink-'+('3b' if case=='missing-active-uplink' else '15b')
                    tor['nics'] = [nic for nic in tor['nics'] if nic['network_name']!=missing]
                elif case=='extra-uplink':
                    tor['nics'].append({'network_name':'nico-local-dpf-uplink-16'})
                elif case=='missing-admin':
                    tor['nics'] = [nic for nic in tor['nics'] if nic['network_name']!='nico-local-dpf-admin']
                elif case=='missing-fabric':
                    tor['nics'] = [nic for nic in tor['nics'] if nic['network_name']!='nico-local-dpf-fabric']
                elif case=='duplicate-admin':
                    tor['nics'].append({'network_name':'nico-local-dpf-admin'})
                elif case=='missing-dpu':
                    current = [m for m in current if m['name']!='nico-local-dpf-dpu-2']
                elif case=='invalid-native-binding':
                    dpu = next(m for m in current if m['name']=='nico-local-dpf-dpu-1')
                    dpu['devices'] = []
                metadata.write_text(json.dumps({'machines': current}))
                result = subprocess.run(['bash',str(script)],env={**os.environ,
                    'DANTE_DPF_SOURCE':str(work/'source'), 'DANTE_DPF_ASSET_DIRECTORY':str(SNAPSHOT),
                    'VM_BIN':str(vm), 'VM_STATE_DIR':str(work/'state'), 'NICO_LOCAL_HOST_COUNT':'3'},
                    capture_output=True,text=True,timeout=10)
                self.assertEqual(result.returncode==0,case=='valid',result.stderr)
                if case!='valid':
                    self.assertIn('DANTE native topology validation failed',result.stderr)
        # The shared validator still accepts the standalone 16-pair topology
        # when the DANTE-specific argument is absent.
        tor = next(m for m in machines if m['name']=='nico-local-dpf-tor')
        tor['nics'] = [nic for nic in tor['nics'] if nic['network_name']!='nico-local-dpf-admin']
        tor['nics'] += [{'network_name':'nico-local-dpf-uplink-16'+suffix} for suffix in ('','b')]
        result = subprocess.run(['jq','-e','--argjson','allow_empty','false','--argjson','count','3',
            '-f',str(SNAPSHOT/'examples/nico-local-dpf/dpu/native-stack.jq')],
            input=json.dumps({'machines':machines}),capture_output=True,text=True,timeout=10)
        self.assertEqual(result.returncode,0,result.stderr)

    def test_tor_port_reservation_rejects_connected_or_unexpected_ports(self):
        configure = module("configure")
        renderer = importlib.util.spec_from_file_location("renderer", SNAPSHOT / "examples/nico-local-dpf/render-stack.py")
        rendered = importlib.util.module_from_spec(renderer)
        renderer.loader.exec_module(rendered)
        for changed in ("connected", "wrong-mac"):
            with self.subTest(changed=changed):
                stack = rendered.render(3)
                if changed == "connected":
                    stack["vms"]["nico-local-dpf-dpu-1"]["nics"].append({"network": "nico-local-dpf-uplink-16"})
                else:
                    stack["vms"]["nico-local-dpf-tor"]["nics"][-2]["mac"] = "00:00:00:00:00:00"
                with self.assertRaisesRegex(ValueError, "connected|unexpected"):
                    configure.configure_tor_ports(SNAPSHOT, stack)

    def test_tor_boot_configures_retained_ports_and_rejects_missing_active_port(self):
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        fabric = self.runtime / "source/examples/nico-local-dpf/fabric"
        work = self.runtime / "boot-test"
        work.mkdir()
        binary = work / "bin"
        binary.mkdir()
        log = work / "calls"
        marker = work / "ready"
        config = work / "frr.conf"
        for name in ("ip", "systemctl", "vtysh", "install", "configure-port", "cluster-nat"):
            command = binary / name
            command.write_text('''#!/usr/bin/env python3
import os,sys,shutil
from pathlib import Path
name=Path(sys.argv[0]).name
with open(os.environ['CALLS'],'a') as f: f.write(name+' '+' '.join(sys.argv[1:])+'\\n')
if name=='configure-port' and sys.argv[1]==os.environ.get('FAIL_PORT'): sys.exit(19)
if name=='install': shutil.copyfile(sys.argv[-2],sys.argv[-1])
''')
            command.chmod(0o755)
        script = (fabric / "first-boot.sh").read_text()
        for old, new in {
            '/run/nico-fabric-ready': str(marker),
            '/usr/local/libexec/vm-tor-configure-port': str(binary / 'configure-port'),
            '/usr/local/libexec/nico-local-cluster-nat': str(binary / 'cluster-nat'),
            '/usr/local/libexec/nico-local-fabric-peers.awk': str(fabric / 'peers.awk'),
            '/etc/frr/frr.conf': str(config),
        }.items():
            script = script.replace(old, new)
        boot = work / 'boot.sh'
        boot.write_text(script)
        for fail in ('', 'dpu15b'):
            with self.subTest(fail=fail):
                config.write_text((fabric / 'frr.conf').read_text())
                log.write_text('')
                marker.touch()
                result = subprocess.run(['sh', str(boot)], env={**os.environ,
                    'PATH': str(binary)+os.pathsep+os.environ['PATH'], 'CALLS': str(log),
                    'FAIL_PORT': fail}, capture_output=True, text=True, timeout=10)
                calls = log.read_text().splitlines()
                if fail:
                    self.assertEqual(result.returncode, 19, result.stderr)
                    self.assertFalse(marker.exists())
                    self.assertNotIn('systemctl restart frr', calls)
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertTrue(marker.exists())
                    ports = [line.split()[1] for line in calls if line.startswith('configure-port ')]
                    self.assertEqual(ports, [f'dpu{n}{suffix}' for n in range(1,16)
                                            for suffix in ('','b')] + ['cp-uplink'])
                    self.assertIn(' neighbor dpu15b interface peer-group DPUS', config.read_text())
                    self.assertNotIn(' neighbor dpu16', config.read_text())


    def test_registry_only_activation_reuses_its_certificate(self):
        # With dpu_bmc.enable_proxy false, every activation runs the
        # compatibility script with --registry-only. DPF controllers trust the
        # registry certificate, so a valid one must survive a second activation.
        if not shutil.which("openssl"):
            self.skipTest("openssl is required for registry certificate tests")
        with mock.patch("platform.machine", return_value="aarch64"):
            module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        script = self.runtime / "source/library/nico/lab/enable-dpf-compatibility.sh"
        tools = self.runtime / "fixture-tools"
        tools.mkdir()
        (tools / "ip").write_text("#!/bin/sh\nexit 0\n")
        (tools / "ip").chmod(0o755)
        (tools / "iptables").write_text("#!/bin/sh\necho 'registry-only must not change iptables' >&2\nexit 1\n")
        (tools / "iptables").chmod(0o755)
        env = {**os.environ, "PATH": str(tools) + os.pathsep + os.environ["PATH"]}
        state = self.runtime / "dpf-compatibility"

        def activate():
            result = subprocess.run(["sh", str(script), "--registry-only"], env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            return (state / "registry.crt").read_bytes(), (state / "registry.key").read_bytes()

        first = activate()
        self.assertIn(b"BEGIN CERTIFICATE", first[0])
        self.assertEqual(activate(), first)
        self.assertFalse((state / "redfish.crt").exists())
        # A certificate that is missing its key is issued again.
        (state / "registry.key").write_bytes(b"")
        replaced = activate()
        self.assertNotEqual(replaced, first)
        self.assertEqual(activate(), replaced)

    def test_vendor_bmc_stack_variants(self):
        ref = 'registry.example/rshim@sha256:' + 'a' * 64
        helper = module("stock_dpu_bmc")
        for large, proxy in ((False, None), (False, False), (True, True)):
            runtime = self.runtime.parent / f'stock-{proxy}'
            runtime.mkdir()
            config = dict(self.config, dpu_bmc={'firmware': '/inputs/vendor.mtd',
                                               'rshim_image': ref, 'large_writes': large})
            if proxy is not None:
                config['dpu_bmc']['enable_proxy'] = proxy
            revision = "a" * 40 if large else helper.FRU_LIBRARY_REVISION
            if large:
                config['dpu_bmc']['vmctl_library_revision'] = revision
            with mock.patch("platform.machine", return_value="aarch64"):
                module("configure").prepare(runtime, SNAPSHOT, config)
            expected = "true" if proxy else "false"
            self.assertIn(f"export DANTE_DPF_ENABLE_PROXY={expected}\n", (runtime / "environment").read_text())
            stack = yaml.safe_load((runtime / 'source/examples/nico-local-dpf/vm.yaml').read_text())
            self.assertNotIn('max_nic_slots', stack['vms']['nico-local-dpf-tor'])
            for number in range(1, 4):
                name = f'rshim-{number}'
                bmc = stack['vms'][f'nico-local-dpf-dpu-bmc-{number}']
                host = stack['vms'][f'nico-local-dpf-host-bmc-{number}']
                dpu = stack['vms'][f'nico-local-dpf-dpu-{number}']
                self.assertEqual(bmc['board']['type'], 'bluefield3-bmc')
                self.assertNotIn('env', bmc)
                self.assertNotIn('board', host)
                self.assertEqual(bmc['firmware'], str(runtime / 'stock-dpu-bmc/firmware.mtd'))
                self.assertEqual(bmc['image']['build']['path'], str(runtime / 'stock-dpu-bmc' / str(number)))
                fru = f"bluefield-fru-{number}"
                self.assertEqual(bmc["devices"]["fru"], {"source": fru, "port": "fru"})
                self.assertEqual(bmc["devices"]["ipmb"], {"source": fru, "port": "ipmb"})
                declaration = stack["devices"][fru]
                self.assertEqual(declaration["parameters"]["pf0_mac"], stack["devices"][f"mlx5nic-{number}"]["parameters"]["mac"])
                versions = json.loads((runtime / "source" / "stock/examples/rshim/stock-bfb.json").read_text())["versions"]
                for field in ("uefi", "bsp", "atf", "os", "ofed"):
                    self.assertEqual(declaration["parameters"][field + "_version"], versions[field])
                self.assertEqual(declaration["parameters"]["management_mac"], bmc["nics"][0]["mac"])
                self.assertEqual(declaration["parameters"]["port0_mac"], f"02:00:00:{number:02x}:01:01")
                self.assertEqual(declaration["parameters"]["port1_mac"], f"02:00:00:{number:02x}:01:00")
                self.assertEqual(declaration["parameters"]["pf0_mac"], f"02:00:00:{number:02x}:00:02")
                self.assertEqual(declaration["parameters"]["system_image_guid"], f"0200:0003:00{number:02x}:0002")
                self.assertEqual(declaration["parameters"]["oob_mac"], f"02:00:00:{number:02x}:00:03")
                self.assertEqual([nic["mac"] for nic in dpu["nics"] if nic["network"] == bmc["nics"][0]["network"]],
                                 [declaration["parameters"]["oob_mac"]])
                self.assertEqual(declaration["parameters"]["serial_number"], dpu["smbios"]["serial"])
                self.assertEqual(Path(declaration["build"]), runtime / "stock-dpu-bmc" / f"bluefield-fru-{revision}")
                network = f'nico-local-dpf-tmfifo-{number}'
                self.assertEqual(bmc['devices']['rshim'],
                                 {'source': name, 'port': 'host', 'network': network})
                self.assertEqual(dpu['devices']['rshim'], {'source': name, 'port': 'chip'})
                params = {'usb_only': 'true'}
                if large:
                    params['usb_boot_fifo_kib'] = '128'
                self.assertEqual(stack['devices'][name], {'image': ref, 'parameters': params})

            restored = module('restore-vm-images').prepared_stack(stack)
            self.assertEqual(restored['vms']['nico-local-dpf-dpu-bmc-1']['image'],
                             stack['vms']['nico-local-dpf-dpu-bmc-1']['image'])

    def test_vendor_bmc_fetches_the_pinned_fru(self):
        helper = module("stock_dpu_bmc")
        revision = helper.FRU_LIBRARY_REVISION
        prefix = f"vmctl-library-{revision}/devices"
        archive = io.BytesIO()
        with tarfile.open(fileobj=archive, mode="w:gz") as bundle:
            for name, payload in (("bluefield-fru/go.mod", b"module fru\n"),
                                  ("bluefield-fru/LICENSE", b"license\n"),
                                  ("mlx5/go.mod", b"module mlx5\n")):
                entry = tarfile.TarInfo(f"{prefix}/{name}")
                entry.size = len(payload)
                bundle.addfile(entry, io.BytesIO(payload))
        destination = helper.fru_checkout(self.runtime)
        with mock.patch.object(helper, "urlopen", return_value=io.BytesIO(archive.getvalue())):
            with self.assertRaisesRegex(ValueError, "archive checksum"):
                helper.prepare_fru(self.runtime)
        self.assertFalse(destination.exists())
        digest = hashlib.sha256(archive.getvalue()).hexdigest()
        with mock.patch.object(helper, "FRU_LIBRARY_ARCHIVE_SHA256", digest), \
                mock.patch.object(helper, "urlopen", return_value=io.BytesIO(archive.getvalue())) as fetch:
            helper.prepare_fru(self.runtime)
            helper.prepare_fru(self.runtime)
        fetch.assert_called_once_with(f"https://codeload.github.com/dsx-ai-factory/vmctl-library/tar.gz/{revision}",
                                      timeout=60)
        self.assertEqual((destination / "go.mod").read_bytes(), b"module fru\n")
        self.assertEqual((destination / "LICENSE").read_bytes(), b"license\n")
        self.assertEqual(sorted(path.name for path in destination.iterdir()), ["LICENSE", "go.mod"])

    def test_vendor_firmware_package_padding(self):
        helper = module('stock_dpu_bmc')
        payload = b'firmware'
        package = bytes(1209) + payload
        padded = payload.ljust(4096, b'\xff')
        firmware = self.runtime / 'firmware'
        with mock.patch.multiple(helper, MIB=64, PACKAGE_SHA=hashlib.sha256(package).hexdigest(),
                                 FLASH_SHA=hashlib.sha256(padded).hexdigest()):
            for data in (package, padded):
                firmware.write_bytes(data)
                self.assertEqual(helper.payload(firmware), padded)
            firmware.write_bytes(package[:-1])
            with self.assertRaisesRegex(ValueError, 'BF-26.04-8'):
                helper.payload(firmware)

    def test_stock_bfb_uses_paired_guest_rshim_and_vendor_inventory(self):
        self.config['dpu_boot_diagnostics'] = True
        with mock.patch("platform.machine", return_value="aarch64"):
            module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        source = self.runtime/"source"
        stack = yaml.safe_load((source/"examples/nico-local-dpf/vm.yaml").read_text())
        pin = json.loads((source/"stock/examples/rshim/stock-bfb.json").read_text())
        self.assertEqual(len(stack['vms']), 13)
        for number in range(1, 4):
            bmc = stack['vms'][f'nico-local-dpf-dpu-bmc-{number}']
            dpu = stack['vms'][f'nico-local-dpf-dpu-{number}']
            self.assertEqual(bmc['devices']['rshim']['source'], f'rshim-{number}')
            self.assertEqual(bmc['devices']['rshim']['port'], 'host')
            self.assertEqual(bmc['machine_type'], 'virt,iommu=smmuv3')
            host_bmc = stack['vms'][f'nico-local-dpf-host-bmc-{number}']
            self.assertNotEqual(host_bmc.get('machine_type'), 'virt,iommu=smmuv3')
            self.assertEqual(dpu['devices']['rshim'], {'source': f'rshim-{number}', 'port': 'chip'})
            self.assertEqual(bmc['env']['BMC_DPU_UEFI_FIRMWARE']['value'], pin['versions']['uefi'])
            self.assertEqual(bmc['env']['BMC_DPU_BSP_FIRMWARE']['value'], pin['versions']['bsp'])
            self.assertEqual(dpu['memory_mib'], 12288)
        flavor = json.loads((self.runtime/'native-doca-spec.json').read_text())
        hook = '\n'.join(flavor['bfcfgParameters'])
        self.assertIn('rshim_install_platform', hook)
        self.assertIn('default_hugepagesz=2M', flavor['grub']['kernelParameters'])
        self.assertTrue({'rd.debug', 'systemd.log_level=debug',
                         'systemd.log_target=console', 'log_buf_len=16M',
                         'rd.systemd.debug_shell=ttyAMA0',
                         'rd.systemd.mask=dracut-cmdline-ask.service'}.issubset(
                             flavor['grub']['kernelParameters']))
        self.assertFalse(any(value.startswith('rd.break')
                             for value in flavor['grub']['kernelParameters']))
        recipe = (source/'examples/nico-local/bmc/Image.pkr.hcl').read_text()
        guest = source/'devices/rshim/guest'
        staged = source/'examples/nico-local/bmc/rshim/guest'
        for name in ('build.sh', 'source.env', 'rshim-vmctl-dma.patch',
                     'src/rshim_dma.c', 'src/rshim_dma.h',
                     'src/rshim_dma_vfio.c', 'src/rshim_dma_vfio.h'):
            self.assertEqual((staged/name).read_bytes(), (guest/name).read_bytes())
        installer = source/'examples/nico-local/bmc/rshim/install-bmc-rshim.sh'
        self.assertIn('bash /tmp/rshim-install/guest/build.sh', installer.read_text())
        proxy_install = recipe.index('sudo install -m 0755 /tmp/dante-rshim-bmc-proxy')
        self.assertLess(recipe.index('sudo cloud-init status --wait'), proxy_install)
        self.assertLess(recipe.index('sudo install -d -m 0755 /usr/local/libexec'), proxy_install)

    def test_stock_bfb_publisher_uses_staged_pin_and_dante_metadata_paths(self):
        with mock.patch("platform.machine", return_value="aarch64"):
            module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        source = self.runtime/'source'
        stock = module('stock_bfb')
        publisher = stock.load(source/'stock/examples/nico-local/rshim/publish-stock-bfb.py')
        payload = b'unchanged vendor BFB fixture'
        bfb = self.runtime/'fixture.bfb'
        bfb.write_bytes(payload)
        checksum = hashlib.sha256(payload).hexdigest()
        pin_path = source/'stock/examples/rshim/stock-bfb.json'
        pin = json.loads(pin_path.read_text())
        pin['sha256'] = checksum
        pin_path.write_text(json.dumps(pin))
        host_top = 'sha256:' + 'a'*64
        root = self.runtime/'host-export-fixture'
        disk = root/'layers'/host_top[7:]/'disk.qcow2'
        disk.parent.mkdir(parents=True)
        disk.write_bytes(b'host qcow fixture')
        (root/'manifest.json').write_text(json.dumps({'topHash': host_top}))
        archive = self.runtime/'inputs/host-image.vmi'
        with tarfile.open(archive, 'w:gz') as stream:
            for path in root.rglob('*'):
                if path.is_file():
                    stream.add(path, arcname=str(path.relative_to(root)))
        gzip_archive = archive.read_bytes()
        tar_bytes = gzip.decompress(gzip_archive)
        # Built before subprocess.run is replaced below; None where the host has no zstd program.
        zstd_archive = subprocess.check_output(["zstd", "-q", "-c"], input=tar_bytes) if shutil.which("zstd") else None
        real_popen = subprocess.Popen
        metadata = self.runtime/'install-images'
        def append(command, **kwargs):
            layer = Path(command[command.index('--layer-dir')+1])
            self.assertEqual((layer/'dpu-image/layers'/checksum/'disk.bfb').read_bytes(), payload)
            self.assertEqual((layer/'host-image/layers'/host_top[7:]/'disk.qcow2').read_bytes(), disk.read_bytes())
        with mock.patch.object(stock, 'load', return_value=publisher), \
             mock.patch.object(publisher.subprocess, 'run', side_effect=append) as run, \
             mock.patch.dict(os.environ, {'NICO_LOCAL_INSTALL_IMAGE_METADATA_ROOT': str(metadata)}):
            stock.publish(self.runtime, bfb)
            self.assertEqual(run.call_count, 1)
            self.assertEqual((metadata/'dpu/top-hash').read_text().strip(), 'sha256:'+checksum)
            self.assertEqual((metadata/'host/top-hash').read_text().strip(), host_top)
            # A newer vmctl exports the host image as a zstd tar archive.
            archive.write_bytes(bytes.fromhex('28 b5 2f fd') + b'zstd frame fixture')
            with mock.patch.object(stock.shutil, 'which', return_value=None), \
                 self.assertRaisesRegex(ValueError, 'install the zstd package'):
                stock.publish(self.runtime, bfb)
            self.assertEqual(run.call_count, 1)
            if zstd_archive is not None:
                archive.write_bytes(zstd_archive)
                stock.publish(self.runtime, bfb)
            else:
                # Without the zstd program, stand in for its decoder so the
                # conversion to the publisher's gzip archive is still checked.
                tar_fixture = self.runtime/'host-image.tar'
                tar_fixture.write_bytes(tar_bytes)
                def decoder(command, **kwargs):
                    self.assertEqual(command, ['zstd', '-dc', '--', str(archive)])
                    return real_popen(['cat', str(tar_fixture)], **kwargs)
                with mock.patch.object(stock.shutil, 'which', return_value='/usr/bin/zstd'), \
                     mock.patch.object(stock.subprocess, 'Popen', side_effect=decoder):
                    stock.publish(self.runtime, bfb)
                archive.write_bytes(gzip_archive)
            self.assertEqual(run.call_count, 2)
            bfb.write_bytes(b'tampered BFB')
            with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
                stock.publish(self.runtime, bfb)
            self.assertEqual(run.call_count, 2)

    def test_stock_bfb_uses_registered_stack_public_key(self):
        with mock.patch("platform.machine", return_value="aarch64"):
            module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        state = self.runtime / "state"
        (state / "ssh").mkdir(parents=True)
        (state / "ssh/identity.pub").write_text("wrong workspace identity")
        vm = self.runtime / "vm"
        registration = {"registration": {"name": "nico-local-dpf", "source": str(self.runtime / "launch-vm.yaml")}}
        stock = module("stock_bfb")
        with mock.patch.object(subprocess, "check_output", side_effect=[
                "   identity   print a stack key", json.dumps([registration]), "stack public key"]) as call:
            self.assertEqual(stock.installed_dpu_public_key(self.runtime, state, vm), "stack public key")
            self.assertEqual(call.call_args.args[0][-4:], ["stack", "identity", "--public", "nico-local-dpf"])
        registration["registration"]["source"] = "/another/workspace/launch-vm.yaml"
        with mock.patch.object(subprocess, "check_output", side_effect=[
                "   identity   print a stack key", json.dumps([registration])]):
            with self.assertRaisesRegex(ValueError, "unrelated stack"):
                stock.installed_dpu_public_key(self.runtime, state, vm)

    def test_stock_bfb_installed_os_access_requires_only_managed_public_key(self):
        self.config['dpu_boot_diagnostics'] = True
        with mock.patch("platform.machine", return_value="aarch64"):
            module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        stock = module('stock_bfb')
        spec = self.runtime/'native-doca-spec.json'
        original = spec.read_bytes()
        vm = Path(self.config['working_directory'])/'bin/vm'
        vm.parent.mkdir(parents=True, exist_ok=True)
        vm.write_text('#!/bin/sh\necho "stack commands: build up"\n')
        vm.chmod(0o755)
        with self.assertRaisesRegex(ValueError, 'managed image'):
            stock.authorize(self.runtime)
        self.assertEqual(spec.read_bytes(), original)
        public_key = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA fixture\n'
        key = Path(self.config['working_directory'])/'state/ssh/identity.pub'
        key.parent.mkdir(parents=True)
        key.write_text(public_key)
        stock.authorize(self.runtime)
        flavor = json.loads(spec.read_text())
        hook = '\n'.join(flavor['bfcfgParameters'])
        self.assertIn('vm-vsock-ssh.service', hook)
        self.assertNotIn('PRIVATE KEY', hook)
        self.assertIn('rd.debug', flavor['grub']['kernelParameters'])
        self.assertIn('rd.systemd.debug_shell=ttyAMA0',
                      flavor['grub']['kernelParameters'])
        self.assertIn('rd.systemd.mask=dracut-cmdline-ask.service',
                      flavor['grub']['kernelParameters'])
        self.assertIn('rd.udev.log_level=debug', flavor['grub']['kernelParameters'])
        installed = [gzip.decompress(base64.b64decode(payload)).decode() for payload in
                     re.findall(r"printf '%s' ([A-Za-z0-9+/=]+) \| base64 -d \| chroot /mnt /bin/bash", hook)]
        self.assertEqual(installed[0], (SNAPSHOT/'dante/install-sysroot-requeue.sh').read_text())
        capture = [script for script in installed if 'dante-udev-capture' in script]
        self.assertEqual(len(capture), 1)
        script = capture[0]
        self.assertEqual(script, (SNAPSHOT/'dante/install-udev-capture.sh').read_text())
        self.assertIn('Before=systemd-udev-trigger.service', script)
        self.assertIn('/modules.d/99dante-udev-capture', script)
        self.assertIn('depends() { echo systemd-initrd; }', script)
        self.assertIn('^KERNEL - the kernel uevent', script)
        self.assertIn('Environment=LIBBLKID_DEBUG=all', script)
        self.assertIn('Requires=dante-udev-debug-directory.service', script)
        self.assertIn('After=dante-udev-debug-directory.service', script)
        self.assertIn('ExecStart=/usr/bin/install -d -m 0700 /run/dante-udev-debug', script)
        self.assertNotIn('RuntimeDirectory=', script)
        self.assertIn('/etc/default/grub.d/99-dante-udev-debug.cfg', script)
        fragment = re.search(r"<<'GRUB'\n(.*?)\nGRUB", script, re.S).group(1)
        command = fragment + '\n' + fragment + '\nprintf "%s" "$GRUB_CMDLINE_LINUX"'
        result = subprocess.run(['sh', '-c', command], text=True, capture_output=True,
                                check=True, env={**os.environ, 'GRUB_CMDLINE_LINUX': 'console=ttyAMA0 rd.debug'})
        self.assertEqual(result.stdout.split().count('rd.debug'), 1)
        self.assertIn('rd.systemd.debug_shell=ttyAMA0', result.stdout.split())
        self.assertIn('After=systemd-udevd.service', script)
        self.assertIn('exec strace -f -ttt -T -yy', script)
        self.assertIn('DANTE_UDEV_SYSCALL_TRACE_ATTACHED', script)
        self.assertIn('/proc/$1/status', script)
        self.assertIn('/proc/$pid/task/$pid/children', script)
        self.assertIn('worker-$worker.log', script)
        self.assertIn('initrd.target.wants/dante-udev-trace.service', script)
        self.assertNotIn('SystemCallFilter=', script)
        self.assertIn('dracut --force --add dante-udev-capture', script)
        self.assertNotIn('uname -r', script)
        subprocess.run(['bash', '-n'], input=script, text=True, check=True)
        subprocess.run(['bash', '-n'], input=hook, text=True, check=True)

    def test_stock_bfb_installs_the_sysroot_requeue_unit_in_every_boot(self):
        # A hard reset can leave the initramfs waiting forever after udev
        # re-probes the root partition during the journal replay. The bf.cfg
        # install hook must add the recovery unit without boot diagnostics.
        self.config['dpu_boot_diagnostics'] = False
        with mock.patch("platform.machine", return_value="aarch64"):
            module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        flavor = module('stock_bfb').prepare_flavor(self.runtime/'source'/'stock')
        hook = '\n'.join(flavor['bfcfgParameters'])
        payloads = re.findall(r"printf '%s' ([A-Za-z0-9+/=]+) \| base64 -d \| chroot /mnt /bin/bash", hook)
        self.assertEqual(len(payloads), 1)
        script = gzip.decompress(base64.b64decode(payloads[0])).decode()
        self.assertEqual(script, (SNAPSHOT/'dante/install-sysroot-requeue.sh').read_text())
        self.assertLess(hook.index(payloads[0]), hook.index('chroot /mnt update-grub'))
        self.assertNotIn('rd.debug', flavor['grub']['kernelParameters'])
        for contract in ('ConditionPathExists=/etc/initrd-release', 'After=initrd-fs.target',
                         'Before=initrd.target dracut-mount.service dracut-pre-pivot.service',
                         'grep -q " /sysroot " /proc/mounts && exit 0', 'udevadm settle -t 60',
                         'systemctl start initrd-root-fs.target && exec systemctl start initrd-parse-etc.service',
                         'initrd.target.wants/dante-sysroot-requeue.service',
                         '/etc/dracut.conf.d/90-dante-sysroot-requeue.conf', 'dracut --force "$image" "$version"'):
            self.assertIn(contract, script)
        self.assertNotIn('uname -r', script)
        subprocess.run(['bash', '-n'], input=script, text=True, check=True)
        subprocess.run(['bash', '-n'], input=hook, text=True, check=True)
        # The unit rides in the installer payload; keep bf.cfg under the vendor's 128 KiB limit.
        self.assertLess(len('\n'.join(flavor['bfcfgParameters']).encode()), 128 * 1024)

    def run_sysroot_requeue_hook(self, dracut_status=0):
        """Run the generated bf.cfg command that installs the requeue unit.

        The installed OS is a temporary root and chroot is left out. The
        dracut and lsinitrd stubs fail if stdin still carries the script."""
        self.config['dpu_boot_diagnostics'] = False
        with mock.patch("platform.machine", return_value="aarch64"):
            module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        flavor = module('stock_bfb').prepare_flavor(self.runtime/'source'/'stock')
        pattern = r"printf '%s' ([A-Za-z0-9+/=]+) \| base64 -d \| chroot /mnt /bin/bash"
        lines = [line for hook in flavor['bfcfgParameters'] for line in hook.splitlines()
                 if re.search(pattern, line)]
        self.assertEqual(len(lines), 1)
        payload = re.search(pattern, lines[0]).group(1)
        root = Path(tempfile.mkdtemp(dir=self.temporary.name))
        script = gzip.decompress(base64.b64decode(payload)).decode()
        for path in ('/etc/', '/lib/modules/', '/boot/'):
            script = script.replace(path, str(root) + path)
        rooted = base64.b64encode(gzip.compress(script.encode(), mtime=0)).decode()
        command = lines[0].replace(payload, rooted).replace('chroot /mnt ', '')
        version = '6.8.0-test'
        (root/'lib/modules'/version).mkdir(parents=True)
        (root/'etc/systemd/system').mkdir(parents=True)
        (root/'boot').mkdir()
        (root/'boot'/('vmlinuz-' + version)).write_text('kernel')
        (root/'boot'/('initrd.img-' + version)).write_text('original initramfs')
        stubs = root/'stubs'
        stubs.mkdir()
        # Any line on stdin is the rest of the streamed script.
        reader = 'if IFS= read -r line; then echo "$0 read the streamed script: $line" >&2; exit 97; fi\n'
        (stubs/'dracut').write_text('#!/bin/bash\n' + reader +
                                    f'[ {dracut_status} -eq 0 ] || exit {dracut_status}\n'
                                    'printf "rebuilt initramfs" >"$2"\n')
        (stubs/'lsinitrd').write_text('#!/bin/bash\n' + reader + 'printf "%s\\n" '
                                      'etc/systemd/system/dante-sysroot-requeue.service '
                                      'etc/systemd/system/initrd.target.wants/dante-sysroot-requeue.service '
                                      'usr/bin/grep\n')
        for stub in stubs.iterdir():
            stub.chmod(0o755)
        hook = 'install_hook() {\n' + command + '\n  echo DANTE_TEST_HOOK_CONTINUED\n}\ninstall_hook\n'
        result = subprocess.run(['bash', '-c', hook], text=True, capture_output=True,
                                env={**os.environ, 'PATH': f"{stubs}:{os.environ['PATH']}"})
        return result, root, version

    def test_sysroot_requeue_install_keeps_its_script_from_nested_stdin_readers(self):
        # bf.cfg pipes the script into bash, which reads it as it runs. No
        # child may see the rest of the script on stdin: a reader would consume
        # it, and bash would then exit 0 without running the remaining steps.
        result, root, version = self.run_sysroot_requeue_hook()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f'DANTE_SYSROOT_REQUEUE_INITRAMFS_READY kernel={version}\n', result.stdout)
        self.assertIn('DANTE_TEST_HOOK_CONTINUED', result.stdout)
        self.assertTrue((root/'etc/systemd/system/initrd.target.wants/dante-sysroot-requeue.service').is_symlink())
        self.assertEqual((root/'boot'/('initrd.img-' + version)).read_text(), 'rebuilt initramfs')

    def test_sysroot_requeue_install_failure_is_logged_and_the_bfb_install_continues(self):
        # The unit only recovers a rare initramfs hang. A failure to install
        # it must not fail the BFB install, and must leave a bootable initramfs.
        result, root, version = self.run_sysroot_requeue_hook(dracut_status=3)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn('DANTE_SYSROOT_REQUEUE_INITRAMFS_READY', result.stdout)
        self.assertIn(f'DANTE_SYSROOT_REQUEUE_INITRAMFS_FAILED kernel={version}', result.stderr)
        self.assertIn('DANTE_SYSROOT_REQUEUE_INSTALL_FAILED: continuing the BFB install', result.stderr)
        self.assertIn('DANTE_TEST_HOOK_CONTINUED', result.stdout)
        self.assertEqual((root/'boot'/('initrd.img-' + version)).read_text(), 'original initramfs')
        self.assertFalse(list((root/'boot').glob('*.orig')))

    def test_native_identity_and_stock_cni_replace_simulated_helpers(self):
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        example = self.runtime/"source/examples/nico-local-dpf"
        stack = yaml.safe_load((example/"vm.yaml").read_text())
        for number in range(1, 4):
            self.assertEqual(stack["devices"][f"mlx5nic-{number}"]["parameters"]["mac"],
                             f"02:00:00:{number:02x}:00:02")
            for name, suffix in [("nic-client", ""), ("nic-fabric-b", "b")]:
                self.assertEqual(stack["vms"][f"nico-local-dpf-dpu-{number}"]["devices"][name]["network"],
                                 f"nico-local-dpf-uplink-{number}{suffix}")
        for retired in ("src/flint", "src/host-link", "src/vf-link", "src/ovsdb-proxy", "src/hbn-chart", "src/ovs-cni", "cni-image/build-linked.sh"):
            self.assertFalse((example/retired).exists(), retired)
        self.assertTrue((example/"cni-image/export-stock.sh").is_file())
        native = json.loads((self.runtime/"native-doca-spec.json").read_text())
        self.assertEqual(native["dpuMode"], "zero-trust")
        self.assertIn("rshim_install_platform", "\n".join(native["bfcfgParameters"]))
        vf_counts = {parameter.split("=", 1)[1]
                     for entry in native["nvconfig"] for parameter in entry["parameters"]
                     if parameter.startswith("NUM_OF_VFS=")}
        self.assertEqual(len(vf_counts), 1)
        for number in range(1, 4):
            self.assertEqual({stack["devices"][f"mlx5nic-{number}"]["parameters"]["num_vfs"]},
                             vf_counts)

    @unittest.skipUnless(sys.platform == "linux", "embedded native device SDK requires Linux headers and ABI")
    def test_devices_compile_against_dante_embedded_sdk(self):
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        sdk = os.environ["DANTE_TEST_DEVICE_SDK"]
        for device, package, ports in [("mlx5", "./cmd/mlx5-direct", {"host", "dpu", "dpu-b"}),
                                       ("power_reset_controller", ".", {"host", "chip"})]:
            with self.subTest(device=device):
                root = self.runtime/"source/devices"/device
                if device == "mlx5":
                    # This checks SDK declarations and compilation. Live image
                    # builds compile the pinned iPXE source for boot acceptance.
                    rom = bytearray(512)
                    rom[:2] = b'\x55\xaa'
                    (root/"internal/optionrom/rom/15b3a2dc.efirom").write_bytes(rom)
                result = subprocess.run(["go", "mod", "edit",
                    "-replace=github.com/nvidia/dante/src/vm="+sdk], cwd=root,
                    capture_output=True, text=True, timeout=30)
                self.assertEqual(result.returncode, 0, result.stderr)
                result = subprocess.run(["go", "run", "-mod=mod", "-buildvcs=false", package], cwd=root,
                    capture_output=True, text=True, timeout=180)
                self.assertEqual(result.returncode, 0, result.stderr)
                descriptor = json.loads(result.stdout)
                self.assertEqual(set(descriptor["ports"]), ports)
                result = subprocess.run(["go", "build", "-mod=mod", "-buildvcs=false", "-buildmode=c-shared",
                    "-o", str(self.runtime/(device+".so")), package], cwd=root,
                    capture_output=True, text=True, timeout=180)
                self.assertEqual(result.returncode, 0, result.stderr)


    def setUp(self):
        machine_patch = mock.patch("platform.machine", return_value="aarch64")
        machine_patch.start()
        self.addCleanup(machine_patch.stop)
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.runtime = Path(self.temporary.name).resolve() / "runtime"
        self.runtime.mkdir()
        self.config = dict(working_directory=str(Path(self.temporary.name).resolve()/"vm"), source_path=str(Path(self.temporary.name).resolve()/"nico"),
            kubeconfig_path="/home/test/.kube/config", kubectl_path="/snap/microk8s/current/kubectl",
            registry="192.0.2.1:5000/team/nico", image_tag="example-v1", chart_version="0.2.1-build.3",
            scout_binary_path="/home/test/source with spaces/forge-scout", cni_artifacts_directory="",
            host_pxe_artifact_image="192.0.2.1:5000/team/nico/boot-artifacts-x86_64:example-v1",
            pxe_artifact_base_image="192.0.2.1:5000/team/nico/nico:example-v1", pod_cidr="10.42.0.0/16")

    def test_pxe_chart_and_vm_artifacts_share_the_served_volume(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            pxe = module("pxe_artifacts")
        local = {"name": "nico-local-boot-artifacts", "mountPath": "/forge-boot-artifacts"}
        chart = {"name": "boot-artifacts", "mountPath": pxe.ROOT}
        deployment = {"metadata": {"annotations": {"meta.helm.sh/release-name": "nico"}},
            "spec": {"template": {"spec": {
                "volumes": [{"name": "boot-artifacts", "emptyDir": {}},
                            {"name": "nico-local-boot-artifacts", "emptyDir": {}}],
                "initContainers": [
                    {"name": "machine-validation-config", "volumeMounts": [copy.deepcopy(chart)]},
                    {"name": "nico-local-pxe-artifacts", "volumeMounts": [copy.deepcopy(local)]}],
                "containers": [
                    {"name": "nico-pxe", "volumeMounts": [copy.deepcopy(local), copy.deepcopy(chart)]},
                    {"name": "nico-local-pxe-http-80", "volumeMounts": [copy.deepcopy(local)]}]}}}}
        spec = deployment['spec']['template']['spec']
        patches = []
        def kube(*args):
            if args[0] == 'get':
                return json.dumps(deployment)
            if args[0] == 'patch':
                patch = json.loads(args[-1])['spec']['template']['spec']
                patches.append(patch)
                for group, containers in patch.items():
                    for container in containers:
                        current = next(c for c in spec[group] if c['name'] == container['name'])
                        current['volumeMounts'].extend(container['volumeMounts'])
            return ''
        with mock.patch.object(pxe, 'kube', side_effect=kube), \
             mock.patch.dict(os.environ, {'DANTE_DPF_RUNTIME': str(self.runtime)}):
            pxe.reconcile()
            pxe.reconcile()
            self.assertEqual(len(patches), 1)
            for container in spec['initContainers'] + spec['containers']:
                mounted = [m for m in container['volumeMounts'] if m['mountPath'] == pxe.ROOT]
                self.assertEqual(mounted, [chart], container['name'])
            self.assertIn(local, spec['initContainers'][1]['volumeMounts'])
            spec['containers'][0]['volumeMounts'][-1]['name'] = 'foreign'
            with self.assertRaisesRegex(ValueError, 'unrelated volume'):
                pxe.reconcile()
            self.assertEqual(len(patches), 1)

    def test_pxe_source_only_artifacts_share_the_parent_volume(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            pxe = module("pxe_artifacts")
        local = {"name": "nico-local-boot-artifacts", "mountPath": "/forge-boot-artifacts"}
        deployment = {"metadata": {"annotations": {"meta.helm.sh/release-name": "nico"}},
            "spec": {"template": {"spec": {
                "volumes": [{"name": "nico-local-boot-artifacts", "emptyDir": {}}],
                "initContainers": [{"name": "nico-local-pxe-artifacts", "volumeMounts": [copy.deepcopy(local)]}],
                "containers": [{"name": name, "volumeMounts": [copy.deepcopy(local)]}
                               for name in ['nico-pxe', 'nico-local-pxe-http-80']]}}}}
        calls = []
        def kube(*args):
            calls.append(args)
            return json.dumps(deployment) if args[0] == 'get' else ''
        with mock.patch.object(pxe, 'kube', side_effect=kube), \
             mock.patch.dict(os.environ, {'DANTE_DPF_RUNTIME': str(self.runtime)}):
            pxe.reconcile()
            pxe.reconcile()
            self.assertFalse(any(args[0] == 'patch' for args in calls))
            self.assertEqual(sum(args[:2] == ('rollout', 'status') for args in calls), 2)
            for mounts in [[], [dict(local, name='foreign')], [dict(local, subPath='other')],
                           [dict(local, subPathExpr='other')],
                           [local, {'name': 'foreign', 'mountPath': pxe.ROOT}],
                           [local, {'name': 'foreign', 'mountPath': pxe.ROOT + '/aarch64'}]]:
                with self.subTest(mounts=mounts):
                    deployment['spec']['template']['spec']['containers'][0]['volumeMounts'] = mounts
                    with self.assertRaisesRegex(ValueError, 'unrelated volume'):
                        pxe.reconcile()
            self.assertFalse(any(args[0] == 'patch' for args in calls))

    def test_pxe_dns_uses_routed_service_and_oob(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            dns = module("dns")
        result = dns.resources("coredns:test", "10.0.0.10", "192.168.51.201", "192.168.51.221")
        corefile = result["items"][0]["data"]["Corefile"]
        self.assertEqual(corefile.count("192.168.51.201 carbide-pxe.forge"), 2)
        self.assertNotIn("192.168.50.201", corefile)
        attachments = json.loads(result["items"][1]["spec"]["template"]["metadata"]["annotations"]["k8s.v1.cni.cncf.io/networks"])
        self.assertEqual([attachment["name"] for attachment in attachments], ["vm-oob"])
        self.assertEqual(result["items"][2]["spec"]["ports"], [
            {"name": "dns-udp", "port": 53, "targetPort": 1053, "protocol": "UDP"},
            {"name": "dns-tcp", "port": 53, "targetPort": 1053, "protocol": "TCP"}])
        self.assertEqual(corefile.count("192.168.51.221 nico-api.nico-system"), 2)
        self.assertEqual(corefile.count("192.168.51.221 carbide-api.forge"), 2)
        self.assertNotIn("192.168.50.176", corefile)
        changed = dns.resources("coredns:test", "10.0.0.10", "192.168.51.202", "192.168.51.221")
        annotations = lambda r: r["items"][1]["spec"]["template"]["metadata"]["annotations"]
        self.assertNotEqual(annotations(result), annotations(changed))
        with self.assertRaises(ValueError):
            dns.resources("coredns:test", "10.0.0.10", "not-an-address", "192.168.51.221")

    def test_dns_service_follows_owned_deployment_cleanup(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            dns = module("dns")
        with mock.patch.object(dns, 'kube', side_effect=[
                json.dumps({'metadata': {'uid': 'owned'}}), json.dumps({'metadata': {}}), '']) as client:
            dns.own_resolver_service()
        patch = json.loads(client.call_args.args[-1])
        self.assertEqual(patch['metadata']['ownerReferences'][0]['uid'], 'owned')
        with mock.patch.object(dns, 'kube', side_effect=[
                json.dumps({'metadata': {'uid': 'owned'}}),
                json.dumps({'metadata': {'ownerReferences': [{'uid': 'other', 'kind': 'Deployment'}]}})]):
            with self.assertRaises(ValueError):
                dns.own_resolver_service()

    def test_dhcp_advertises_routed_resolver_without_changing_pxe(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            dns = module("dns")
        parameters = {"nico-nameservers": "192.168.50.206", "carbide-nameservers": "192.168.50.206",
                      "nico-provisioning-server-ipv4": "192.168.51.201"}
        config = {"Dhcp4": {"hooks-libraries": [{"parameters": parameters}]}}
        resource = {"data": {"kea_config.json": json.dumps(config)}}
        patches = []
        def kube(*args):
            if args[0] == "get":
                return json.dumps(resource)
            if args[:2] == ("patch", "configmap"):
                patches.append(json.loads(args[-1]))
            return ""
        with mock.patch.object(dns, "kube", side_effect=kube), \
             mock.patch.dict(os.environ, {"DANTE_DPF_RUNTIME": str(self.runtime)}):
            dns.configure_dhcp_resolver("192.168.51.207")
        updated = json.loads(patches[0]["data"]["kea_config.json"])["Dhcp4"]["hooks-libraries"][0]["parameters"]
        self.assertEqual(updated, {**parameters, "nico-nameservers": "192.168.51.207", "carbide-nameservers": "192.168.51.207"})

    def test_dhcp_reload_tracks_config_revision_across_helm_reapply(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            dns = module("dns")
        original = json.dumps({"Dhcp4": {"hooks-libraries": [{"parameters": {
            "carbide-nameservers": "192.168.50.206"}}]}})
        resource = {"metadata": {"resourceVersion": "1"}, "data": {"kea_config.json": original}}
        revisions = []
        def kube(*args):
            if args[0] == "get":
                return json.dumps(resource)
            if args[:2] == ("patch", "configmap"):
                resource["data"].update(json.loads(args[-1])["data"])
                resource["metadata"]["resourceVersion"] = str(int(resource["metadata"]["resourceVersion"]) + 1)
            if args[:2] == ("patch", "deployment"):
                revisions.append(json.loads(args[-1])["spec"]["template"]["metadata"]["annotations"])
            return ""
        with mock.patch.object(dns, "kube", side_effect=kube), \
             mock.patch.dict(os.environ, {"DANTE_DPF_RUNTIME": str(self.runtime)}):
            dns.configure_dhcp_resolver("192.168.51.224")
            dns.configure_dhcp_resolver("192.168.51.224")
            self.assertEqual(revisions[0], revisions[1])
            resource["data"]["kea_config.json"] = original
            resource["metadata"]["resourceVersion"] = "3"
            dns.configure_dhcp_resolver("192.168.51.224")
            self.assertNotEqual(revisions[1], revisions[2])

    def test_discovery_retry_preserves_other_controller_settings(self):
        state, values = module("k8s_state"), module("core_values")
        with mock.patch.dict(sys.modules, {"k8s_state": state, "core_values": values}):
            retry = module("discovery_retry")
        original = {"metadata": {"resourceVersion": "1"}, "data": {
            "nico-api-site-config.toml": '[machine_state_controller]\nfailure_retry_time = "90m"\npower_down_wait = "2m"\n',
            "casbin-policy.csv": "unchanged"}}
        current = copy.deepcopy(original)
        backups = self.runtime/"backups"
        backups.mkdir()
        api = {"spec": {"template": {"metadata": {}}}}
        for name in ['before', 'after']:
            (backups/f'kubernetes-{name}.json').write_text(json.dumps({
                'nico-system/deployment/nico-api': api}))
        patches = []
        drained = []
        def kube(*args):
            if args[:2] == ('get', 'deployment'):
                return json.dumps({'spec': {'selector': {'matchLabels': {'app': 'nico-api'}}}})
            if args[:2] == ('get', 'pods'):
                return json.dumps({'items': [{'metadata': {'name': 'old-api', 'deletionTimestamp': 'pending'}, 'spec': {'terminationGracePeriodSeconds': 240}}]})
            if args[:2] == ('wait', '--for=delete'):
                drained.append(args)
                return ''
            if args[0] == 'get':
                return json.dumps(current)
            if args[:2] == ('patch', 'configmap'):
                patch = json.loads(args[-1])
                current['data'].update(patch['data'])
                patches.append(patch)
            return ''
        with mock.patch.object(retry, 'kube', side_effect=kube):
            retry.configure(self.runtime, 900)
            retry.configure(self.runtime, 900)
        self.assertEqual(len(patches), 1)
        self.assertEqual(len(drained), 2)
        self.assertEqual(drained[0][-1], '--timeout=300s')
        parsed = tomllib.loads(current['data']['nico-api-site-config.toml'])
        self.assertEqual(parsed['machine_state_controller'], {
            'failure_retry_time': '900s', 'power_down_wait': '2m'})
        self.assertEqual(current['data']['casbin-policy.csv'], 'unchanged')
        saved = json.loads((backups/'kubernetes-before.json').read_text())
        self.assertEqual(saved['nico-system/configmap/nico-api-site-config-files'], original)
        with self.assertRaises(ValueError):
            retry.configure(self.runtime, 60)

    def test_guest_dns_refresh_retries_and_preserves_final_failure(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            dns = module("dns")
        command = ["/vm", "--state-dir", "/state", "shell", "nico-local-dpf-dpu-1", "--", "refresh"]
        timeout = subprocess.TimeoutExpired(command, 90)
        failed = subprocess.CalledProcessError(255, command)
        cases = [("immediate", [mock.Mock()], 1, 0, None),
                 ("recovers", [timeout, failed, mock.Mock()], 3, 2, None),
                 ("late-recovery", [failed] * 8 + [mock.Mock()], 9, 8, None),
                 ("exhausted", [timeout] * 9, 9, 8, timeout)]
        for name, effects, calls, delays, expected in cases:
            with self.subTest(name=name), \
                 mock.patch.object(dns.subprocess, "run", side_effect=effects) as run, \
                 mock.patch.object(dns.time, "sleep") as sleep:
                if expected is None:
                    dns.refresh_guest_dns(command)
                else:
                    with self.assertRaises(subprocess.TimeoutExpired) as raised:
                        dns.refresh_guest_dns(command)
                    self.assertIs(raised.exception, expected)
                self.assertEqual(run.call_count, calls)
                self.assertEqual(sleep.call_count, delays)
                for call in run.call_args_list:
                    self.assertEqual(call.args[0], command)
                    self.assertEqual(call.kwargs["timeout"], 90)
                    self.assertEqual(call.kwargs["stdin"], subprocess.DEVNULL)
                for call in sleep.call_args_list:
                    self.assertEqual(call.args, (10,))

    def test_agent_dns_refresh_is_idempotent_and_scoped(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            dns = module("dns")
        daemonset = {"metadata": {"name": "agent", "namespace": "dpf"},
                     "spec": {"template": {"spec": {"containers": [{"name": "nico-dpu-agent"}]}}}}
        patches = []
        boot = ["first-boot"]
        def run(command, **kwargs):
            if command[0] == "/vm":
                self.assertIn("nameserver 192.168.51.224", command[-1])
                return mock.Mock(stdout="")
            self.assertEqual(command[0], "/source/examples/nico-local-dpf/guest-dpu-kubectl.sh")
            if command[1:3] == ["get", "nodes"]:
                return mock.Mock(stdout=json.dumps({"items": [{"metadata": {"name": "dpu-1"},
                    "status": {"nodeInfo": {"bootID": boot[0]}, "conditions": [{"type": "Ready", "status": "True"}]}}]}))
            if command[1] == "get":
                return mock.Mock(stdout=json.dumps({"items": [daemonset]}))
            patch = json.loads(command[-1])
            patches.append(patch)
            daemonset["spec"]["template"]["metadata"] = patch["spec"]["template"]["metadata"]
            return mock.Mock(stdout="")
        with mock.patch.dict(os.environ, {"DANTE_DPF_SOURCE": "/source"}), \
             mock.patch.object(dns, "kube", return_value=json.dumps({"items": [
                 {"metadata": {"name": "dpu-1"}, "spec": {"dpuDeviceName": "device-02-00-00-01-00-01"}, "status": {"phase": "Ready"}}]})), \
             mock.patch.object(dns.subprocess, "run", side_effect=run):
            dns.reconcile_agent_dns("configuration-one")
            dns.reconcile_agent_dns("configuration-one")
            self.assertEqual(len(patches), 1)
            dns.reconcile_agent_dns("configuration-two")
            self.assertEqual(len(patches), 2)
            with mock.patch.dict(os.environ, {"VM_BIN": "/vm", "VM_STATE_DIR": "/state"}):
                dns.reconcile_agent_dns("configuration-two", "192.168.51.224")
            self.assertEqual(len(patches), 3)
            boot[0] = "second-boot"
            with mock.patch.dict(os.environ, {"VM_BIN": "/vm", "VM_STATE_DIR": "/state"}):
                dns.reconcile_agent_dns("configuration-two", "192.168.51.224")
                dns.reconcile_agent_dns("configuration-two", "192.168.51.224")
            self.assertEqual(len(patches), 4)
        with mock.patch.object(dns, "kube", return_value=json.dumps({"items": [
                {"spec": {"dpuDeviceName": "device-02-00-00-01-00-01"}, "status": {"phase": "OS Installing"}}]})), \
             mock.patch.object(dns.subprocess, "run") as guest:
            dns.reconcile_agent_dns("configuration-one", "192.168.51.224")
            guest.assert_not_called()
        with mock.patch.dict(os.environ, {"DANTE_DPF_SOURCE": "/source"}), \
             mock.patch.object(dns, "kube", return_value=json.dumps({"items": [
                {"metadata": {"name": "dpu-1"}, "spec": {"dpuDeviceName": "device-02-00-00-01-00-01"}, "status": {"phase": "Ready"}}]})), \
             mock.patch.object(dns.subprocess, "run", return_value=mock.Mock(stdout='{"items": []}')) as guest:
            dns.reconcile_agent_dns("configuration-one", "192.168.51.224")
            self.assertEqual(guest.call_count, 1)
            self.assertEqual(guest.call_args.args[0][1:3], ["get", "nodes"])
        with mock.patch.object(dns, "kube", return_value=json.dumps({"items": [
                {"spec": {"dpuDeviceName": "unrelated"}}]})):
            with self.assertRaises(ValueError):
                dns.reconcile_agent_dns("configuration-one")

    def test_scout_uses_routed_api_port_and_restores_previous_url(self):
        state = module("k8s_state")
        with mock.patch.dict(sys.modules, {"k8s_state": state}):
            dns = module("dns")
        for previous in [None, "https://previous.example:443"]:
            before = {"metadata": {"uid": "pxe-config"}, "data": {
                "CARBIDE_API_INTERNAL_URL": "https://nico-api:1079",
                "CARBIDE_STATIC_PXE_URL": "http://192.168.49.201:8080"}}
            if previous is not None:
                before["data"]["CARBIDE_API_URL"] = previous
            current = copy.deepcopy(before)
            def kube(*args):
                self.assertEqual(args[:7], ('patch', 'configmap', 'nico-pxe-env-config',
                                           '-n', 'nico-system', '--type=merge', '-p'))
                current["data"].update(json.loads(args[7])["data"])
            with mock.patch.object(dns, "kube", side_effect=kube) as client:
                dns.configure_scout_api()
                dns.configure_scout_api()
            self.assertEqual(client.call_count, 2)
            self.assertEqual(current["data"], {**before["data"],
                             "CARBIDE_API_URL": "https://nico-api.nico-system:443"})
            current["metadata"]["resourceVersion"] = "2"
            restore = state.restore(before, current, current)
            self.assertEqual(restore[1]["path"], "/data/CARBIDE_API_URL")
            self.assertEqual(restore[1]["op"], "remove" if previous is None else "replace")
            if previous is not None:
                self.assertEqual(restore[1]["value"], previous)

    def test_agent_networking_waits_for_its_native_hbn_service(self):
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        example=self.runtime/"source/examples/nico-local-dpf"
        script=(self.runtime/"source/dante/wait-functions.sh").read_text()
        functions="\n".join(re.search(r"^"+name+r"\(\) \{.*?^\}",script,re.M|re.S).group(0)
            for name in ["wait_for_dpu_daemonset","verify_dpu_agent_networking"])
        self.assertEqual((example/"dpu/native-hbn-service.jq").read_bytes(),
            (SNAPSHOT/"examples/nico-local-dpf/dpu/native-hbn-service.jq").read_bytes())
        for scenario in ["ready","delayed","absent","forbidden","bad-policy","bad-selector","bad-port","malformed","bad-env"]:
            with self.subTest(scenario=scenario):
                work=self.runtime/scenario
                work.mkdir()
                native_env=[
                    {"name":"NVUE_HTTPS_ADDRESS","value":"native-hbn.dpf-operator-system.svc.cluster.local:8765"},
                    {"name":"NVUE_USERNAME","value":"fixture-user"},
                    {"name":"NVUE_PASSWORD","valueFrom":{"secretKeyRef":{"name":"hbn-user-password","key":"password"}}}]
                spec={"template":{"spec":{"containers":[{"name":"nico-dpu-agent",
                    "args":["--config-path","/etc/forge/forge-agent.toml"],"env":native_env,"volumeMounts":[]}]}}}
                daemonset={"metadata":{"name":"agent","annotations":{
                    "kubectl.kubernetes.io/last-applied-configuration":json.dumps({"spec":spec})}},
                    "spec":spec,"status":{"desiredNumberScheduled":3}}
                if scenario=="bad-env":daemonset["spec"]["template"]["spec"]["containers"][0]["env"][0]["value"]="127.0.0.1:8765"
                service={"spec":{"internalTrafficPolicy":"Local","selector":{"app.kubernetes.io/name":"hbn"},
                    "ports":[{"port":8765,"targetPort":8765,"protocol":"TCP"}]}}
                if scenario=="bad-policy":service["spec"]["internalTrafficPolicy"]="Cluster"
                if scenario=="bad-selector":service["spec"]["selector"]["app.kubernetes.io/name"]="other"
                if scenario=="bad-port":service["spec"]["ports"][0]["targetPort"]=443
                (work/"fixtures.json").write_text(json.dumps({"daemonset":daemonset,"service":service}))
                fake=work/"kubectl"
                fake.write_text('''#!/usr/bin/env python3
import json,os,sys
from pathlib import Path
work=Path(os.environ["CHECK_WORK"])
args=sys.argv[1:]
with (work/"calls").open("a") as out:out.write(json.dumps(args)+"\\n")
data=json.loads((work/"fixtures.json").read_text())
if args[:2]==["get","daemonsets"]:print(json.dumps({"items":[data["daemonset"]]}))
elif args[:2]==["get","daemonset/agent"]:print(json.dumps(data["daemonset"]))
elif args[:2]==["get","service/native-hbn"]:
    assert args[2:]==["-n","dpf-operator-system","--ignore-not-found","-o","json"],args
    counter=work/"service-reads"
    count=int(counter.read_text())+1 if counter.exists() else 1
    counter.write_text(str(count))
    if work.name=="forbidden":sys.exit(17)
    if work.name=="absent" or (work.name=="delayed" and count<3):sys.exit(0)
    print("{malformed" if work.name=="malformed" else json.dumps(data["service"]))
else:sys.exit(99)
''')
                fake.chmod(0o755)
                runner=work/"check.sh"
                runner.write_text('set -euo pipefail\nnamespace=dpf-operator-system\n'
                    'example_dir=$CHECK_EXAMPLE\nsleep() { :; }\n'
                    'dpu_kube() { "$CHECK_WORK/kubectl" "$@"; }\n'+functions+'\nverify_dpu_agent_networking\n')
                result=subprocess.run(["bash",str(runner)],env={**os.environ,"CHECK_WORK":str(work),
                    "CHECK_EXAMPLE":str(example)},capture_output=True,text=True,timeout=60 if scenario=="absent" else 20)
                self.assertEqual(result.returncode==0,scenario in ["ready","delayed"],result.stderr)
                calls=[json.loads(line) for line in (work/"calls").read_text().splitlines()]
                expected_reads=300 if scenario=="absent" else 3 if scenario=="delayed" else 1
                self.assertEqual(int((work/"service-reads").read_text()),expected_reads)
                self.assertTrue(all(call[0]=="get" for call in calls),calls)
                if scenario=="absent":self.assertIn("timed out waiting for native HBN Service",result.stderr)
                if scenario=="forbidden":self.assertEqual(result.returncode,17)
                if scenario in ["bad-policy","bad-selector","bad-port"]:self.assertIn("Native NVUE Service must route",result.stderr)
                if scenario=="bad-env":self.assertIn("must retain its chart-owned native NVUE environment",result.stderr)

    def test_bfb_readiness_wait_validates_selected_built_image(self):
        for scenario in ["ready", "timeout", "wrong-image", "ambiguous", "missing", "changed"]:
            with self.subTest(scenario=scenario):
                work = self.runtime/scenario
                work.mkdir()
                (work/"top-hash").write_text("sha256:"+"a"*64+"\n")
                fake = work/"kubectl"
                fake.write_text('''#!/usr/bin/env python3
import json,os,sys
from pathlib import Path
work=Path(os.environ["NICO_LOCAL_DPU_IMAGE_METADATA_DIR"])
scenario=work.name
args=sys.argv[1:]
assert args[:2]==["--kubeconfig",str(work/"config")]
args=args[2:]
with (work/"calls").open("a") as out: out.write(json.dumps(args)+"\\n")
if args[:2]==["get","dpudeployments"]:
    names=["built-image"]
    if scenario=="ambiguous": names.append("another-image")
    if scenario=="missing": names=[]
    if scenario=="changed" and (work/"waited").exists(): names=["changed-image"]
    print(json.dumps({"items":[{"spec":{"dpus":{"bfb":name}}} for name in names]}))
elif args[:2]==["get","bfb/built-image"]:
    digest="b"*64 if scenario=="wrong-image" else "a"*64
    print(json.dumps({"spec":{"url":"http://nico-pxe-external.nico-system.svc.cluster.local:8080/public/blobs/internal/dpu-image/layers/"+digest+"/disk.bfb"},"status":{"phase":"Ready" if (work/"waited").exists() else "Error"}}))
elif args[0]=="wait":
    assert "--for=jsonpath={.status.phase}=Ready" in args
    assert "--timeout=20m" in args
    assert "bfb/built-image" in args
    if scenario=="timeout": sys.exit(17)
    (work/"waited").touch()
else: sys.exit(99)
''')
                fake.chmod(0o755)
                result = subprocess.run(["bash",str(SNAPSHOT/"dante/wait-bfb.sh")],
                    env={**os.environ,"KUBECTL_BIN":str(fake),"KUBECONFIG":str(work/"config"),
                         "NICO_LOCAL_DPU_IMAGE_METADATA_DIR":str(work)},capture_output=True,text=True,timeout=10)
                self.assertEqual(result.returncode==0,scenario=="ready",result.stderr)
                calls=[json.loads(line) for line in (work/"calls").read_text().splitlines()]
                waits=[call for call in calls if call[0]=="wait"]
                self.assertEqual(len(waits),int(scenario in ["ready","timeout","changed"]))
                if scenario=="ready":
                    self.assertEqual([call[0] for call in calls],["get","get","wait","get","get"])
                if scenario=="timeout": self.assertEqual(result.returncode,17)

    def test_bfb_registry_service_and_address_match_its_clients(self):
        for proxy, scheme, patches in [(None, "http", []), ("true", "http", []), ("false", "https", [
                ["patch", "service/nico-local-dpf-bfb-registry", "-n", "dpf-operator-system", "--type=json",
                 "-p", '[{"op":"replace","path":"/spec/ports/0/targetPort","value":8443}]']])]:
            with self.subTest(proxy=proxy):
                work = self.runtime / f"bfb-registry-{proxy}"
                work.mkdir()
                fake = work / "kubectl"
                fake.write_text(f'''#!/usr/bin/env python3
import json, sys
assert sys.argv[1:3] == ["--kubeconfig", "{work}/config"], sys.argv
print("applied")
with open("{work}/calls", "a") as out: out.write(json.dumps(sys.argv[3:]) + "\\n")
''')
                fake.chmod(0o755)
                environment = {**os.environ, "KUBECTL_BIN": str(fake), "KUBECONFIG": str(work / "config"),
                               "DANTE_DPF_SOURCE": str(SNAPSHOT), "DANTE_DPF_BFB_NODE_PORT": "30085"}
                environment.pop("DANTE_DPF_ENABLE_PROXY", None)
                if proxy is not None:
                    environment["DANTE_DPF_ENABLE_PROXY"] = proxy
                result = subprocess.run(["bash", str(SNAPSHOT / "dante/bfb-registry.sh")], env=environment,
                                        capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, scheme + "://192.168.50.250:30085\n")
                calls = [json.loads(line) for line in (work / "calls").read_text().splitlines()]
                service = str(SNAPSHOT / "library/nico/lab/k8s/dpf-bfb-registry-service.yaml")
                self.assertEqual(calls, [["apply", "-f", service], *patches])
        activation = (SNAPSHOT / "dante/activate.sh").read_text()
        self.assertIn('bfb_registry=$("$adapter/bfb-registry.sh")', activation)
        self.assertIn('--arg bfb "$bfb_registry"', activation)
        self.assertNotIn("dpf-bfb-registry-service.yaml", activation)

    def test_deploy_requires_setup_before_reporting_vms_ready(self):
        for outcome,enrolled,prepared,prepare_outcome in [
                (0,False,False,0), (17,False,False,0), (17,True,False,0),
                (0,False,True,0), (0,False,False,23), (0,True,True,0)]:
            with self.subTest(outcome=outcome,enrolled=enrolled,prepared=prepared,prepare_outcome=prepare_outcome):
                working=self.runtime/f"{outcome}-{enrolled}-{prepared}-{prepare_outcome}"
                runtime=working/"dpf/runtime"
                source=runtime/"source"
                adapter=source/"dante"
                lab=source/"library/nico/lab"
                example=source/"examples/nico-local-dpf"
                for directory in [adapter,lab,example]:directory.mkdir(parents=True,exist_ok=True)
                (runtime/".dante-owned").write_text(str(runtime)+"\n")
                for marker in ["prepared","activated","stack-owned"]:(runtime/marker).touch()
                preparation_marker=runtime/"stock-targets-prepared"
                if prepared: preparation_marker.touch()
                prepare_targets=source/"stock/examples/nico-local/rshim/prepare-targets.sh"
                prepare_targets.parent.mkdir(parents=True)
                prepare_calls=runtime/"prepare-targets.called"
                prepare_targets.write_text(f'printf "%s\\n" "$*" > "{prepare_calls}"\nexit {prepare_outcome}\n')
                vm=runtime/"vm"
                vm_calls=runtime/"vm.called"
                machines = [{'name': 'nico-local-dpf-tor', 'nics': [
                    {'network_name': network} for network in
                    [f'nico-local-dpf-uplink-{n}{suffix}' for n in range(1,16) for suffix in ('','b')]
                    + ['nico-local-dpf-fabric','nico-local-dpf-admin']]}]
                for n in range(1,4):
                    machines.append({'name': f'nico-local-dpf-dpu-{n}',
                        'nics': [{'network_name': f'nico-local-dpf-uplink-{n}{suffix}', 'native_device': port}
                                 for suffix,port in [('', 'dpu'),('b','dpu-b')]],
                        'devices': [{'name': port, 'port': port, 'descriptor': {'ports': {port: {'network': True}}}}
                                    for port in ('dpu','dpu-b')]})
                vm.write_text(f'#!/bin/sh\nprintf "%s\\n" "$*" >> "{vm_calls}"\n'+"cat >/dev/null\ncat <<'JSON'\n"+json.dumps({'machines':machines})+"\nJSON\n");vm.chmod(0o755)
                (example/'dpu').mkdir()
                shutil.copyfile(SNAPSHOT/'examples/nico-local-dpf/dpu/native-stack.jq', example/'dpu/native-stack.jq')
                (runtime/"environment").write_text(f'export DANTE_DPF_SOURCE="{source}"\nexport DANTE_DPF_RUNTIME="{runtime}"\nexport VM_BIN="{vm}"\nexport VM_STATE_DIR="{runtime}/state"\nexport KUBECTL_BIN=kubectl\nexport KUBECONFIG=config\nexport NICO_LOCAL_HOST_COUNT=3\nexport DANTE_DPF_UNIT_PREFIX=dante-test\nsudo() {{ return 0; }}\n')
                with (runtime/"environment").open("a") as stream:
                    items = [{'spec': {'dpuDeviceName': 'device-02-00-00-01-00-01'}}] if enrolled else []
                    stream.write("kubectl() { echo '"+json.dumps({'items':items})+"'; }\n")
                (adapter/"networks.sh").write_text("exit 0\n")
                for name in ("routed-services.py", "k8s_state.py"):
                    (adapter/name).write_text("pass\n")
                shutil.copyfile(SNAPSHOT/"dante/setup.sh",adapter/"setup.sh")
                (adapter/"setup-functions.sh").write_text(f'example_dir="{example}"\ncluster=cluster\nnamespace=dpf\n'+
                    ''.join(name+'() { :; }\n' for name in ["host_kube","verify_runtime_cluster_artifacts","ensure_multus_crd","configure_flannel_interface"]))
                for path in [example/"check-native-stack.sh",example/"configure-dpf-topology.sh",example/"start-power-controller.sh",lab/"publish-site-root.sh"]:
                    path.write_text("#!/bin/sh\nexit 0\n");path.chmod(0o755)
                (adapter/"wait-bfb.sh").write_text(f'exit {outcome}\n')
                (example/"verify.sh").write_text('#!/bin/sh\nfor artifact in ipxe.efi qcow-imager.efi dpu-qcow-imager.efi scout.efi; do :; done\n'+f'touch "{runtime}/verified"\n');(example/"verify.sh").chmod(0o755)
                validation=working/"validation/dante"
                validation.mkdir(parents=True)
                validator=validation.parent/'examples/nico-local-dpf/dpu/native-stack.jq'
                validator.parent.mkdir(parents=True)
                shutil.copyfile(SNAPSHOT/'examples/nico-local-dpf/dpu/native-stack.jq', validator)
                stack = 'version: "0.6"\nname: test\nvms: {}\n'
                (example/"vm.yaml").write_text(stack)
                (example/"deploy-vm.yaml").write_text(stack)
                (example/"deploy-vm.source.sha256").write_text(hashlib.sha256(stack.encode()).hexdigest())
                shutil.copyfile(SNAPSHOT/"dante/deployment_stack.py", validation/"deployment_stack.py")
                shutil.copyfile(SNAPSHOT/"dante/runtime_artifacts.py", validation/"runtime_artifacts.py")
                artifacts = module("runtime_artifacts")
                for name in artifacts.REQUIRED:
                    artifact = runtime/name
                    if not artifact.exists():
                        artifact.parent.mkdir(parents=True, exist_ok=True)
                        artifact.write_text("prepared\n")
                artifacts.main("record", runtime)
                shutil.copyfile(adapter/"setup.sh",validation/"setup.sh")
                shutil.copyfile(adapter/"networks.sh",validation/"networks.sh")
                shutil.copyfile(adapter/"wait-bfb.sh",validation/"wait-bfb.sh")
                (validation/"dns.py").write_text("pass\n")
                (validation/"pxe_artifacts.py").write_text("pass\n")
                shutil.copyfile(SNAPSHOT/"dante/pxe-ready.sh",validation/"pxe-ready.sh")
                shutil.copyfile(SNAPSHOT/"dante/verify-vms.py",validation/"verify-vms.py")
                (adapter/"pxe-ready.sh").write_text("stale readiness adapter\n")
                (adapter/"wait-bfb.sh").write_text('exit 99\n')
                environment={key:value for key,value in os.environ.items() if key!="DANTE_DPF_BFB_MODE"}
                result=subprocess.run(["bash","-s"],input=(TASKS/"vms/deploy_nico_vms/scripts/dpf.sh").read_text(),env={**environment,"DANTE_DPF_WORKING_DIRECTORY":str(working),"DANTE_DPF_ASSET_DIRECTORY":str(validation.parent)},capture_output=True,text=True,timeout=10)
                should_prepare=not enrolled and not prepared
                expected=0 if enrolled else (prepare_outcome if should_prepare and prepare_outcome else outcome)
                self.assertEqual(result.returncode,expected,result.stderr)
                self.assertEqual(prepare_calls.exists(),should_prepare)
                if should_prepare: self.assertEqual(prepare_calls.read_text(),"1 2 3\n")
                self.assertEqual(preparation_marker.exists(),prepared or (should_prepare and prepare_outcome==0))
                self.assertEqual(vm_calls.exists(),not enrolled)
                stack_up_calls = [line for line in vm_calls.read_text().splitlines() if 'stack up ' in line] if vm_calls.exists() else []
                self.assertEqual(len(stack_up_calls),int(should_prepare))
                self.assertEqual((adapter/"pxe-ready.sh").read_bytes(),(validation/"pxe-ready.sh").read_bytes())
                self.assertEqual((runtime/"deployed").exists(),expected==0)
                self.assertEqual((runtime/"verified").exists(),not enrolled and expected==0)

    def test_wait_does_not_repeat_setup_or_verify_after_failure(self):
        for scenario in ['ready', 'wait-failure', 'scrape-retry', 'scrape-stuck', 'permanent']:
            outcome = 0 if scenario in ['ready', 'scrape-retry'] else 17
            wait_outcome = 17 if scenario == 'wait-failure' else 0
            with self.subTest(scenario=scenario):
                working=self.runtime/scenario
                runtime=working/"dpf/runtime"
                adapter=runtime/"source/dante"
                example=runtime/"source/examples/nico-local-dpf"
                for directory in [adapter,example,runtime/"cni"]:directory.mkdir(parents=True,exist_ok=True)
                (runtime/".dante-owned").write_text(str(runtime)+"\n")
                (runtime/"environment").write_text("")
                (runtime/"deployment-config.json").write_text(json.dumps({'image_tag':'source-sha','service_image_tag':'v1'}))
                (runtime/"deployed").touch()
                (runtime/"cni/cni-cluster.ref").write_text("registry/cni:immutable\n")
                (adapter/"setup.sh").write_text("exit 99\n")
                (adapter/"wait.sh").write_text(f'exit {wait_outcome}\n')
                (adapter/"pxe_artifacts.py").write_text("pass\n")
                (adapter/"dns.py").write_text(f'from pathlib import Path\nPath("{runtime}/dns.called").touch()\n')
                (adapter/"routed-services.py").write_text(
                    f'from pathlib import Path\nassert not Path("{runtime}/verify-dpf.sh.called").exists()\n'
                    f'Path("{runtime}/admin-routes.called").touch()\n')
                for name in ["verify-dpf.sh","verify.sh"]:
                    path=example/name
                    checks = 'test "$DANTE_DPF_IMAGE_TAG" = v1 && test "$NICO_LOCAL_DPU_AGENT_TAG" = v1 || exit 98\n' if name == 'verify-dpf.sh' else ''
                    if name == 'verify.sh':
                        checks = 'for artifact in ipxe.efi qcow-imager.efi dpu-qcow-imager.efi scout.efi; do :; done\n'
                    if name == 'verify-dpf.sh' and scenario in ['scrape-retry', 'scrape-stuck', 'permanent']:
                        checks += f'echo attempt >> "{runtime}/attempts"\n'
                        error = 'External FMDS verification failed: could not scrape the DPU agent metrics endpoint' if scenario.startswith('scrape') else 'invalid topology'
                        condition = f'[ ! -f "{runtime}/attempted" ]' if scenario == 'scrape-retry' else 'true'
                        checks += f'if {condition}; then touch "{runtime}/attempted"; echo "{error}" >&2; exit 17; fi\n'
                    path.write_text(f'#!/bin/sh\n{checks}touch "{runtime}/{name}.called"\n');path.chmod(0o755)
                result=subprocess.run(["bash",str(SNAPSHOT/"dante/observe-dpf.sh")],env={**os.environ,"DANTE_DPF_WORKING_DIRECTORY":str(working),"DANTE_DPF_ASSET_DIRECTORY":str(adapter.parent),"DANTE_DPF_SOURCE":str(adapter.parent)},capture_output=True,text=True,timeout=10)
                self.assertEqual(result.returncode,outcome,result.stderr)
                self.assertEqual((runtime/"provisioned").exists(),outcome==0)
                self.assertEqual((runtime/"admin-routes.called").exists(),wait_outcome==0)
                self.assertEqual((runtime/"dns.called").exists(),wait_outcome==0)
                if scenario in ["scrape-retry", "scrape-stuck", "permanent"]:
                    self.assertEqual(len((runtime/"attempts").read_text().splitlines()), 1 if scenario == "permanent" else 2)
                self.assertEqual((runtime/"verify-dpf.sh.called").exists(),outcome==0)
                self.assertFalse((runtime/"verify.sh.called").exists())
                if outcome == 0:
                    final = subprocess.run(["bash", str(SNAPSHOT/"dante/verify-dpf-stack.sh")],
                        env={**os.environ, "DANTE_DPF_WORKING_DIRECTORY": str(working), "DANTE_DPF_SOURCE": str(adapter.parent), "DANTE_DPF_ASSET_DIRECTORY":str(SNAPSHOT)},
                        capture_output=True, text=True, timeout=10)
                    self.assertEqual(final.returncode, 0, final.stderr)
                    self.assertTrue((runtime/"verify.sh.called").exists())


    def test_api_endpoint_preserves_sans_and_rejects_guest_local_addresses(self):
        endpoint = module("api_endpoint")
        for address in ["10.0.2.15", "10.0.2.2", "127.0.0.1", "0.0.0.0"]:
            with self.assertRaisesRegex(ValueError, "guest-local"):
                endpoint.validate_address(address)
        endpoint.validate_address("192.168.50.250")
        original = "[ alt_names ]\nIP.1 = 127.0.0.1\nDNS.1 = kubernetes\n#MOREIPS\n[ v3_ext ]\n"
        names = "DNS:kubernetes, DNS:admin.example, IP Address:10.0.2.15, IP Address:127.0.0.1"
        updated = endpoint.extend_template(original, names, endpoint.ENDPOINT)
        self.assertIn("IP.2 = 192.168.50.250", updated)
        self.assertIn("IP.3 = 10.0.2.15", updated)
        self.assertIn("DNS.2 = admin.example", updated)
        self.assertIn("#MOREIPS", updated)
        self.assertEqual(updated, endpoint.extend_template(updated, names, endpoint.ENDPOINT))

    def test_api_certificate_refresh_keeps_ca_and_is_idempotent(self):
        endpoint = module("api_endpoint")
        snap = self.runtime/"snap"
        (snap/"certs").mkdir(parents=True)
        (snap/"var/lock").mkdir(parents=True)
        (self.runtime/"backups").mkdir()
        (snap/"var/lock/no-cert-reissue").write_text(f"dante-nico-dpf:{self.runtime}\n")
        (snap/"certs/ca.crt").write_bytes(b"existing CA")
        (snap/"certs/csr.conf.template").write_text("[ alt_names ]\nIP.1 = 127.0.0.1\n#MOREIPS\n")
        refreshed = False
        calls = []
        def run(*args):
            nonlocal refreshed
            calls.append(args)
            if "refresh-certs" in args:
                self.assertEqual(args, ("/snap/bin/microk8s","refresh-certs","-e","server.crt"))
                refreshed = True
                return ""
            if "-checkip" in args:
                return f"IP {endpoint.ENDPOINT} does {'match' if refreshed else 'NOT match'} certificate"
            return "DNS:kubernetes, IP Address:10.0.2.15"
        with mock.patch.object(endpoint,"run",side_effect=run):
            endpoint.ensure_certificate(self.runtime,endpoint.ENDPOINT,snap)
            endpoint.ensure_certificate(self.runtime,endpoint.ENDPOINT,snap)
        self.assertEqual(len([c for c in calls if "refresh-certs" in c]),1)
        self.assertEqual((snap/"certs/ca.crt").read_bytes(),b"existing CA")
        (snap/"var/lock/no-cert-reissue").write_text("administrator")
        with self.assertRaisesRegex(ValueError,"must own"):
            endpoint.ensure_certificate(self.runtime,endpoint.ENDPOINT,snap)

    def test_api_endpoint_changes_only_advertised_fields_and_is_idempotent(self):
        endpoint = module("api_endpoint")
        (self.runtime/".dante-owned").write_text(str(self.runtime))
        (self.runtime/"backups").mkdir()
        path = self.runtime/"backups/kubernetes-after.json"
        resource = {"metadata":{"uid":"owned","resourceVersion":"7"},
                    "spec":{"overrides":{"kubernetesAPIServerVIP":"10.0.2.15","kubernetesAPIServerPort":16443,"argoCDNamespace":"existing"}}}
        path.write_text(json.dumps({endpoint.RESOURCE:resource,"unrelated":{"keep":True}}))
        (self.runtime/"backups/kubernetes-before.json").write_text(json.dumps({endpoint.RESOURCE:resource}))
        calls = []
        def run(*args):
            calls.append(args)
            if args[0] == "ip": return json.dumps([{"addr_info":[{"local":endpoint.ENDPOINT}]}])
            if "get" in args: return json.dumps(resource)
            if "patch" in args:
                patch = json.loads(args[-1])
                self.assertEqual(patch[0], {"op":"test","path":"/metadata/resourceVersion","value":"7"})
                self.assertEqual(patch[1:], [{"op":"add","path":"/spec/overrides/kubernetesAPIServerVIP","value":endpoint.ENDPOINT}])
                resource["spec"]["overrides"]["kubernetesAPIServerVIP"] = endpoint.ENDPOINT
            return "ok"
        with mock.patch.object(endpoint,"run",side_effect=run), mock.patch.object(endpoint,"ensure_certificate") as cert:
            endpoint.configure(self.runtime,"kubectl","config")
            endpoint.configure(self.runtime,"kubectl","config")
            self.assertEqual(cert.call_count,2)
            self.assertEqual(len([c for c in calls if "patch" in c]),1)
            self.assertTrue(any("--certificate-authority" in c and "--insecure-skip-tls-verify=false" in c and "--raw=/livez" in c for c in calls))
            self.assertEqual(json.loads(path.read_text())["unrelated"],{"keep":True})
            resource["spec"]["overrides"]["kubernetesAPIServerVIP"] = "10.0.2.15"
            endpoint.configure(self.runtime,"kubectl","config")
            self.assertEqual(len([c for c in calls if "patch" in c]),2)
            resource["spec"]["overrides"]["kubernetesAPIServerVIP"] = "192.0.2.10"
            with self.assertRaisesRegex(ValueError,"outside DANTE"):
                endpoint.configure(self.runtime,"kubectl","config")

    def test_control_plane_only_does_not_start_or_reprovision_vms(self):
        runtime = self.runtime/"dpf/runtime"
        runtime.mkdir(parents=True)
        (runtime/".dante-owned").write_text(str(runtime))
        for marker in ["prepared","activated","stack-owned"]: (runtime/marker).touch()
        (runtime/"environment").write_text('export KUBECTL_BIN=kubectl\nexport KUBECONFIG=config\nsudo() { printf "%s\\n" "$*"; }\n')
        result = subprocess.run(["bash",str(TASKS/"vms/deploy_nico_vms/scripts/dpf.sh")],
            env={**os.environ,"DANTE_DPF_WORKING_DIRECTORY":str(self.runtime),
                 "DANTE_DPF_ASSET_DIRECTORY":"/staged", "DANTE_DPF_CONTROL_PLANE_ONLY":"true"},capture_output=True,text=True)
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertEqual(result.stdout.strip(),f"-n python3 /staged/dante/api_endpoint.py {runtime} kubectl config")
        self.assertFalse((runtime/"deployed").exists())

    def test_certificate_lock_preserves_existing_and_rejects_changed_ownership(self):
        certs = module("certificate_lock")
        snap = self.runtime / "snap"
        lock = snap / "var/lock/no-cert-reissue"
        lock.parent.mkdir(parents=True)
        record = self.runtime / "certificate-lock-owned"
        with mock.patch.object(certs.subprocess, "run") as check:
            success = lambda args, **kwargs: subprocess.CompletedProcess(args, 0, f"IP {args[-1]} does match certificate\n")
            check.side_effect = success
            lock.write_text("administrator\n")
            certs.configure(self.runtime, "prepare", "192.0.2.1", snap)
            certs.configure(self.runtime, "destroy", snap_data=snap)
            self.assertEqual(lock.read_text(), "administrator\n")
            self.assertFalse(record.exists())
            lock.unlink()
            check.side_effect = subprocess.CalledProcessError(1, "openssl")
            with self.assertRaises(subprocess.CalledProcessError):
                certs.configure(self.runtime, "prepare", "192.0.2.1", snap)
            self.assertFalse(lock.exists())
            check.side_effect = lambda args, **kwargs: subprocess.CompletedProcess(args, 0, f"IP {args[-1]} does NOT match certificate\n")
            with self.assertRaisesRegex(SystemExit, "does not cover"):
                certs.configure(self.runtime, "prepare", "192.0.2.1", snap)
            self.assertFalse(lock.exists())
            check.side_effect = success
            certs.configure(self.runtime, "prepare", "192.0.2.1", snap)
            certs.configure(self.runtime, "prepare", "192.0.2.1", snap)
            owner = lock.read_text()
            lock.write_text("changed\n")
            for phase in ["prepare", "destroy"]:
                with self.assertRaisesRegex(SystemExit, "ownership changed"):
                    certs.configure(self.runtime, phase, "192.0.2.1", snap)
            self.assertEqual(lock.read_text(), "changed\n")
            lock.write_text(owner)
            certs.configure(self.runtime, "destroy", snap_data=snap)
            self.assertFalse(lock.exists())
            self.assertFalse(record.exists())

    def test_bootstrap_auth_preserves_admin_settings_and_restores_owned_flag(self):
        auth = module("bootstrap_auth")
        snap = self.runtime/"snap"
        args = snap/"args/kube-apiserver"
        args.parent.mkdir(parents=True)
        record = self.runtime/"bootstrap-auth-owned.json"
        with mock.patch.object(auth, "restart") as restart:
            args.write_text(auth.FLAG + "\n")
            auth.configure(self.runtime, "prepare", snap)
            auth.configure(self.runtime, "destroy", snap)
            self.assertEqual(args.read_text(), auth.FLAG + "\n")
            self.assertFalse(record.exists())
            restart.assert_not_called()
            for conflict in ["--enable-bootstrap-token-auth=false\n", auth.FLAG + "\n" + auth.FLAG + "\n"]:
                args.write_text(conflict)
                with self.assertRaisesRegex(ValueError, "conflicting"):
                    auth.configure(self.runtime, "prepare", snap)
                self.assertEqual(args.read_text(), conflict)
                self.assertFalse(record.exists())
            args.write_text("--authorization-mode=RBAC\n")
            auth.configure(self.runtime, "prepare", snap)
            auth.configure(self.runtime, "prepare", snap)
            self.assertEqual(restart.call_count, 1)
            args.write_text(args.read_text() + "--anonymous-auth=false\n")
            auth.configure(self.runtime, "destroy", snap)
            self.assertEqual(args.read_text(), "--authorization-mode=RBAC\n--anonymous-auth=false\n")
            self.assertFalse(record.exists())
            self.assertEqual(restart.call_count, 2)

    def test_bootstrap_auth_retries_failed_restart_and_rejects_external_changes(self):
        auth = module("bootstrap_auth")
        snap = self.runtime/"snap"
        args = snap/"args/kube-apiserver"
        args.parent.mkdir(parents=True)
        args.write_text("--authorization-mode=RBAC\n")
        record = self.runtime/"bootstrap-auth-owned.json"
        with mock.patch.object(auth, "restart") as restart:
            restart.side_effect = RuntimeError("restart failed")
            with self.assertRaisesRegex(RuntimeError, "restart failed"):
                auth.configure(self.runtime, "prepare", snap)
            self.assertEqual(json.loads(record.read_text())["state"], "enabling")
            restart.side_effect = None
            auth.configure(self.runtime, "prepare", snap)
            self.assertEqual(args.read_text().count(auth.FLAG), 1)
            saved = args.read_text()
            args.write_text(saved.replace(auth.FLAG, "--enable-bootstrap-token-auth=false"))
            for phase in ["prepare", "destroy"]:
                with self.assertRaises(ValueError):
                    auth.configure(self.runtime, phase, snap)
            self.assertTrue(record.exists())
            args.write_text(saved)
            restart.side_effect = RuntimeError("restart failed")
            with self.assertRaisesRegex(RuntimeError, "restart failed"):
                auth.configure(self.runtime, "destroy", snap)
            self.assertNotIn(auth.FLAG, args.read_text())
            restart.side_effect = None
            auth.configure(self.runtime, "destroy", snap)
            self.assertFalse(record.exists())

    def test_bridge_adoption_requires_explicit_empty_unowned_bridge(self):
        prefix = (SNAPSHOT/"dante/networks.sh").read_text().split("allow_bridge_forwarding()")[0]
        fake = self.runtime/"bridge-tools"
        fake.mkdir()
        ip = fake/"ip"
        ip.write_text('''#!/usr/bin/env python3
import json,os,sys
case=os.environ['BRIDGE_CASE']
if 'master' in sys.argv:
    print(json.dumps([{'ifname':'active-port'}] if case=='ports' else []))
elif 'address' in sys.argv:
    print(json.dumps([{'addr_info':[{'family':'inet','scope':'global'}] if case=='address' else [{'family':'inet6','scope':'link'}]}]))
else:
    print(json.dumps([{'linkinfo':{'info_kind':'dummy' if case=='kind' else 'bridge'},'mtu':9000 if case=='mtu' else 1500,'ifalias':'foreign' if case=='owner' else ''}]))
''')
        ip.chmod(0o755)
        for policy in ['reject', 'adopt-empty']:
            for case in ['empty', 'ports', 'address', 'owner', 'kind', 'mtu']:
                with self.subTest(policy=policy, case=case):
                    result = subprocess.run(['bash', '-c', prefix+'\nbridge=nico-vm-admin\nadopt_empty_bridge\n', 'test', 'prepare'],
                        env={**os.environ, 'PATH':str(fake)+':'+os.environ['PATH'], 'DANTE_DPF_RUNTIME':str(self.runtime),
                             'DANTE_DPF_BRIDGE_POLICY':policy, 'BRIDGE_CASE':case}, capture_output=True, text=True)
                    self.assertEqual(result.returncode == 0, policy == 'adopt-empty' and case == 'empty', result.stderr)

    def test_network_identity_survives_export_and_rejects_replacement(self):
        if not shutil.which("jq"):
            self.skipTest("jq is required for network identity tests")
        fake = self.runtime/"fake"
        fake.mkdir()
        records = self.runtime/"networks"
        records.mkdir()
        for name in ["admin", "oob-underlay", "fabric"]:
            (records/f"nico-local-dpf-{name}.json").write_text(json.dumps({"network":{"id":name}}))
        log = self.runtime/"commands"
        script = '''#!/usr/bin/env python3
import json,os,sys
from pathlib import Path
tool=Path(sys.argv[0]).name
args=sys.argv[1:]
with open(os.environ['TEST_COMMANDS'],'a') as log: log.write(tool+' '+' '.join(args)+'\\n')
if tool=='sudo': os.execvp(args[1],args[1:])
if tool=='iptables' and '-C' in args and os.environ.get('TEST_PHASE')!='destroy': sys.exit(1)
if tool=='vm':
    if 'inspect' in args:
        name=args[-1].removeprefix('nico-local-dpf-')
        identity=name if os.environ['TEST_IDENTITY']=='valid' else os.environ['TEST_IDENTITY']
        if identity=='unexported': print(json.dumps({'network':{'id':name}}))
        else: print(json.dumps({'network':args[-1], 'network_id':None if identity=='missing' else identity}))
    elif 'export' in args: print(json.dumps({'host_interface':'vm-export'}))
elif tool=='ip' and '-j' in args:
    print(json.dumps([{'ifalias':'dante-nico-dpf:'+os.environ['DANTE_DPF_RUNTIME']}]))
'''
        for tool in ["vm", "sudo", "ip", "iptables"]:
            (fake/tool).write_text(script)
            (fake/tool).chmod(0o755)
        for phase in ["prepare", "verify", "destroy"]:
            for identity in ["replacement", "missing", "valid", "unexported"]:
                with self.subTest(phase=phase, identity=identity):
                    log.unlink(missing_ok=True)
                    for marker in records.glob("*.detached"):
                        marker.unlink()
                    env={**os.environ, "PATH":str(fake)+":"+os.environ["PATH"], "DANTE_DPF_RUNTIME":str(self.runtime),
                         "VM_BIN":str(fake/"vm"), "VM_STATE_DIR":str(self.runtime/"state"), "TEST_COMMANDS":str(log), "TEST_IDENTITY":identity, "TEST_PHASE":phase}
                    result=subprocess.run(["bash",str(SNAPSHOT/"dante/networks.sh"),phase],env=env,capture_output=True,text=True)
                    if identity in ["valid", "unexported"]:
                        self.assertEqual(result.returncode,0,result.stderr)
                        for bridge in ["nico-vm-admin", "nico-vm-oob", "nico-vm-fabric"]:
                            operation = "-D FORWARD" if phase == "destroy" else "-I FORWARD 1"
                            self.assertIn(f"iptables -w {operation} -i {bridge} -o {bridge} -m comment --comment dante-nico-dpf:{self.runtime} -j ACCEPT", log.read_text())
                        if phase == "destroy":
                            if identity == "unexported":
                                self.assertNotIn("unexport", log.read_text())
                            for name in ["admin", "oob-underlay", "fabric"]:
                                self.assertIn("network destroy " + name + "\n", log.read_text())
                    else:
                        self.assertNotEqual(result.returncode,0)
                        self.assertNotIn("ip ",log.read_text())
                        self.assertNotIn("unexport",log.read_text())
                        self.assertNotIn("network destroy",log.read_text())
                        self.assertNotIn("iptables",log.read_text())

    def test_network_verification_requires_live_network_or_ready_export(self):
        if not shutil.which("jq"):
            self.skipTest("jq is required for network verification tests")
        predicate = module("configure").NETWORK_READY_JQ
        exported = {"network":"test-net", "network_id":"owned", "desired_state":"visible", "operation_state":"ready", "runtime":"present"}
        for value, ready in [
            ({"network":{"name":"test-net", "namespace_pid":123}}, True),
            ({"network":{"name":"test-net", "namespace_pid":0}}, False),
            (exported, True),
            ({**exported, "network":"other-net"}, False),
            ({**exported, "network_id":None}, False),
            ({**exported, "runtime":"absent"}, False),
            ({**exported, "operation_state":"failed"}, False),
        ]:
            with self.subTest(value=value):
                result = subprocess.run(["jq", "-e", "--arg", "network", "test-net", predicate],input=json.dumps(value),text=True,capture_output=True)
                self.assertEqual(result.returncode == 0, ready, result.stderr)

    def test_destroy_uses_stack_ownership_before_removing_exports(self):
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        source = self.runtime/"source"
        fake = self.runtime/"fake"
        fake.mkdir()
        command = '''#!/usr/bin/env python3
import os,sys
from pathlib import Path
tool=Path(sys.argv[0]).name
args=sys.argv[1:]
root=Path(os.environ['DANTE_DPF_RUNTIME'])
if tool=='sudo': os.execvp(args[1],args[1:])
elif tool=='kubectl':
    if args[:1]==['--kubeconfig']: args=args[2:]
    if args[:2]==['get','pods']: print('{"items":[]}')
elif tool=='iptables': sys.exit(1)
elif tool=='vm':
    assert args==['--state-dir',str(root/'state'),'stack','down','--force','-f',str(root/'source/examples/nico-local-dpf/vm.yaml')], args
    if os.environ['TEST_STACK_FAIL']=='true': sys.exit(2)
    (root/'stack-removed').touch()
'''
        for name in ["sudo", "kubectl", "iptables", "vm"]:
            (fake/name).write_text(command)
            (fake/name).chmod(0o755)
        for name in ["k8s_state.py", "bootstrap_auth.py", "certificate_lock.py"]:
            (source/"dante"/name).write_text("")
        (source/"dante/networks.sh").write_text('test -f "$DANTE_DPF_RUNTIME/stack-removed"\ntouch "$DANTE_DPF_RUNTIME/networks-removed"\n')
        (self.runtime/"stack-owned").touch()
        for fails in [True, False]:
            with self.subTest(stack_fails=fails):
                env = {**os.environ, "PATH":str(fake)+":"+os.environ["PATH"], "DANTE_DPF_RUNTIME":str(self.runtime),
                    "DANTE_DPF_SOURCE":str(source), "KUBECTL_BIN":str(fake/"kubectl"), "KUBECONFIG":"fixture",
                    "VM_BIN":str(fake/"vm"), "VM_STATE_DIR":str(self.runtime/"state"),
                    "DANTE_DPF_REDFISH_CHAIN":"OWNED", "TEST_STACK_FAIL":str(fails).lower()}
                result = subprocess.run(["bash",str(source/"dante/destroy.sh")],env=env,capture_output=True,text=True)
                self.assertEqual(result.returncode == 0, not fails, result.stderr)
                self.assertEqual((self.runtime/"networks-removed").exists(), not fails)
                self.assertEqual((self.runtime/"destroyed").exists(), not fails)

    def test_destroy_task_uses_current_code_with_legacy_ownership(self):
        working = self.runtime/"vm"
        runtime = working/"dpf/runtime"
        legacy = runtime/"source/dante"
        legacy.mkdir(parents=True)
        (runtime/".dante-owned").write_text(str(runtime) + "\n")
        (runtime/"environment").write_text("export DANTE_DPF_SOURCE=" + str(runtime/"source") + "\n")
        (legacy/"destroy.sh").write_text("exit 99\n")
        current = self.runtime/"current/dante"
        current.mkdir(parents=True)
        (current/"destroy.sh").write_text('test -f "$DANTE_DPF_RUNTIME/.dante-owned"\ntest "$DANTE_DPF_SOURCE" = "$DANTE_DPF_RUNTIME/source"\nprintf "current cleanup, retained ownership\\n"\n')
        result = subprocess.run(["bash",str(DESTROY_TASKS/"vms/destroy_nico_vms/scripts/dpf.sh")],env={**os.environ,"DANTE_DPF_WORKING_DIRECTORY":str(working),"DANTE_DPF_ASSET_DIRECTORY":str(current.parent)},capture_output=True,text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "current cleanup, retained ownership\n")
        self.assertEqual((legacy/"destroy.sh").read_text(), "exit 99\n")

    def test_destroy_task_handles_absent_runtime_without_accepting_unowned_paths(self):
        for state in ["absent", "unowned", "wrong-owner", "symlink", "dangling-symlink"]:
            with self.subTest(state=state):
                working = self.runtime/state
                runtime = working/"dpf/runtime"
                runtime.parent.mkdir(parents=True)
                if state in ["unowned", "wrong-owner"]:
                    runtime.mkdir()
                    if state == "wrong-owner":
                        (runtime/".dante-owned").write_text("/another/deployment\n")
                elif state in ["symlink", "dangling-symlink"]:
                    target = working/"outside"
                    if state == "symlink":
                        target.mkdir()
                    runtime.symlink_to(target)
                result = subprocess.run(
                    ["bash", str(DESTROY_TASKS/"vms/destroy_nico_vms/scripts/dpf.sh")],
                    env={**os.environ, "DANTE_DPF_WORKING_DIRECTORY": str(working)},
                    capture_output=True, text=True, timeout=10,
                )
                self.assertEqual(result.returncode == 0, state == "absent", result.stderr)
                if state == "absent":
                    self.assertIn("No DPF runtime exists", result.stdout)
                    self.assertFalse(runtime.exists())
                elif state in ["unowned", "wrong-owner"]:
                    self.assertIn("ownership mismatch", result.stderr)
                    self.assertTrue(runtime.is_dir())
                else:
                    self.assertIn("must not be symlinks", result.stderr)
                    self.assertTrue(runtime.is_symlink())

    def test_initial_flavor_configuration_preserves_reference_ownership_guards(self):
        if not shutil.which("jq"):
            self.skipTest("jq is required for flavor ownership tests")
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        suite = self.runtime / "source/examples/nico-local-dpf/tests/static-dpf-flavor/test.sh"
        result = subprocess.run(["bash", str(suite)], capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_shared_bmc_source_overrides_reach_builder(self):
        self.config["bmc"] = {"source_path":"/home/test/bmc sources", "revision":"018bb3322d3c9cb58622e1cf01f0515e149f506e"}
        module("configure").prepare(self.runtime, SNAPSHOT, self.config)
        values = subprocess.check_output(["bash","-c",'. "$1"; printf "%s\\n" "$NICO_BMC_SOURCE_PATH" "$NICO_BMC_SOURCE_REVISION" "$NICO_BMC_SOURCE_REPOSITORY"',"bash",str(self.runtime/"environment")],text=True).splitlines()
        self.assertEqual(values,[self.config["bmc"]["source_path"], self.config["bmc"]["revision"], ""])
        with self.assertRaises(ValueError):
            module("configure").prepare(self.runtime,SNAPSHOT,{**self.config,"bmc":{"revision":"0"*40}})

    def test_all_bmc_build_arguments_match_host_and_dpu_disks_remain_arm(self):
        for machine, architecture in (("x86_64", "x86_64"), ("aarch64", "aarch64"), ("arm64", "aarch64")):
            with self.subTest(machine=machine), mock.patch("platform.machine", return_value=machine):
                runtime = self.runtime / machine
                runtime.mkdir()
                module("configure").prepare(runtime, SNAPSHOT, self.config)
                stack = yaml.safe_load((runtime / "source/examples/nico-local-dpf/vm.yaml").read_text())
                for number in range(1, 4):
                    for role in ("host", "dpu"):
                        image = stack["vms"][f"nico-local-dpf-{role}-bmc-{number}"]["image"]
                        self.assertEqual(image["tag"], "nico-local/bmc-" + architecture)
                        # vmctl gives these explicit args precedence over PKR_VAR_*
                        # environment defaults, including during stack rebuilds.
                        self.assertEqual(image["build"]["args"]["nico_bmc_arch"], architecture)
                    dpu = stack["vms"][f"nico-local-dpf-dpu-{number}"]
                    self.assertEqual(dpu["arch"], "aarch64")

    def test_snapshot_adaptation_is_repeatable(self):
        configure = module("configure")
        configure.prepare(self.runtime, SNAPSHOT, self.config)
        source = self.runtime/"source"
        manifest = source/"examples/nico-local-dpf/vm.yaml"
        original = manifest.read_bytes()
        stack = yaml.safe_load(original)
        self.assertEqual(len(stack["vms"]),13)
        self.assertNotIn("nico-local-dpf-nico",stack["vms"])
        external = {name for name, network in stack["networks"].items() if network.get("external")}
        self.assertEqual(external, {"nico-local-dpf-" + suffix for suffix in ["admin", "oob-underlay", "fabric"]})
        for name in external:
            self.assertEqual(stack["networks"][name], {"name": name, "external": True})
        for vm in stack["vms"].values():
            self.assertNotIn("nico-local-dpf-nico",vm.get("depends_on",[]))
        for number in range(1,4):
            self.assertEqual(stack["vms"][f"nico-local-dpf-dpu-{number}"]["env"]["NICO_CORE_API"]["value"],"https://carbide-api.forge.")
            for role in ["host", "dpu"]:
                image = stack["vms"][f"nico-local-dpf-{role}-bmc-{number}"]["env"]["NICO_BMC_IMAGE"]["value"]
                self.assertEqual(image, "192.168.50.250:32000/team/nico/bmc-mock:nico-local")
        self.assertEqual(sorted(path.name for path in (source/"library/bmc/bmc-mock").iterdir()),
                         ["persistent-accounts.patch"])
        self.assertFalse((source/"library/bmc/build").exists())
        for role in ["host", "dpu"]:
            bmc = stack["vms"][f"nico-local-dpf-{role}-bmc-1"]
            self.assertEqual(bmc["image"]["build"]["path"], str(source/"examples/nico-local/bmc"))
            self.assertEqual(bmc["env"]["BMC_PORT"], {"value":"8443"} if role == "dpu" else {"value":"443"})
            self.assertEqual(bmc["env"]["BMC_HARDWARE_PROFILE"], {"value":"dell_poweredge_r750"})
        self.assertEqual((source/"examples/nico-local/build-bmc-mock.sh").read_bytes(),
                         (SNAPSHOT/"examples/nico-local/build-bmc-mock.sh").read_bytes())
        pxe = (source/"library/nico/lab/build-pxe-artifacts.sh").read_text()
        self.assertNotIn("docker system prune",pxe)
        self.assertNotIn("fstrim --all",pxe)
        self.assertNotIn("/usr/share/nico/forge-scout",pxe)
        compatibility = (source/"library/nico/lab/enable-dpf-compatibility.sh").read_text()
        self.assertIn("10.42.0.0/16",compatibility)
        self.assertNotIn("10.1.0.0/16",compatibility)
        environment = subprocess.check_output(["bash","-c",'. "$1"; printf "%s" "$DANTE_DPF_BFB_NODE_PORT"',"bash",str(self.runtime/"environment")],text=True)
        service = yaml.safe_load((source/"library/nico/lab/k8s/dpf-bfb-registry-service.yaml").read_text())
        self.assertEqual(environment,str(service["spec"]["ports"][0]["nodePort"]))
        pxe_image = subprocess.check_output(["bash", "-c", '. "$1"; printf "%s" "$NICO_LOCAL_PXE_ARTIFACT_IMAGE"', "bash", str(self.runtime/"environment")], text=True)
        self.assertEqual(pxe_image, "192.0.2.1:5000/team/nico/nico:example-v1-dpf-pxe")
        for script in [*source.glob("dante/*.sh"), *source.glob("library/nico/lab/*.sh"), *source.glob("examples/nico-local-dpf/*.sh")]:
            subprocess.run(["bash","-n",str(script)],check=True,capture_output=True)
        configure.prepare(self.runtime,SNAPSHOT,self.config)
        self.assertEqual(original,manifest.read_bytes())
        with self.assertRaisesRegex(ValueError,"inputs changed"):
            configure.prepare(self.runtime,SNAPSHOT,{**self.config,"image_tag":"changed"})


    def cache_workspace(self):
        self.runtime = Path(self.temporary.name).resolve()/"vm/dpf/runtime"
        self.runtime.mkdir(parents=True)
        self.config["working_directory"] = str(self.runtime.parent.parent)

    def reset_cache_runtime(self):
        # Exercise the real lifecycle reset, stopping before any host work.
        snapshot = Path(self.temporary.name).resolve()/"reset-snapshot"
        shutil.copytree(SNAPSHOT, snapshot, dirs_exist_ok=True)
        (snapshot/"dante/preflight.sh").write_text("#!/bin/sh\nexit 73\n")
        script = '''sudo() {
  [[ $# == 5 && $1 == -n && $2 == rm && $3 == -rf && $4 == -- && $5 == "$DPF_TEST_RUNTIME" ]] || return 99
  command "$2" "$3" "$4" "$5"
}
export -f sudo
bash "$DANTE_DPF_ASSET_DIRECTORY/dante/reset-runtime.sh" "$DPF_TEST_RUNTIME" "$DANTE_DPF_ASSET_DIRECTORY"
mkdir -p "$DPF_TEST_RUNTIME"
python3 -c 'import platform,runpy,sys; platform.machine=lambda: "aarch64"; runpy.run_path(sys.argv.pop(1),run_name="__main__")' "$DANTE_DPF_ASSET_DIRECTORY/dante/configure.py" "$DPF_TEST_RUNTIME" "$DANTE_DPF_ASSET_DIRECTORY"
exit 73
'''
        (self.runtime/".dante-owned").write_text(str(self.runtime)+"\n")
        (self.runtime/"destroyed").touch()
        reset = subprocess.run(["bash", "-c", script, "bash", str(TASKS/"dpf/prepare_nico_dpf/scripts/dpf.sh")], text=True, capture_output=True,
            env={**os.environ, "DPF_TEST_RUNTIME":str(self.runtime),
                 "DANTE_DPF_CONFIG":json.dumps(self.config),
                 "DANTE_DPF_WORKING_DIRECTORY":self.config["working_directory"],"DANTE_DPF_ASSET_DIRECTORY":str(snapshot)})
        self.assertEqual(reset.returncode, 73, reset.stdout + reset.stderr)

    def test_cache_survives_task_reset_without_retaining_deployment_state(self):
        self.cache_workspace()
        configure = module("configure")
        configure.prepare(self.runtime, SNAPSHOT, self.config)
        cache = self.runtime.parent/"cache"
        artifacts = (self.runtime/"inputs").resolve().parent
        self.assertEqual(artifacts.parent, cache/"artifacts")
        for name in configure.CACHED_DIRECTORIES:
            link = self.runtime/name
            if name == "cni":
                link.resolve().mkdir()
                (link/".complete").touch()
            (link/"cached-fixture").write_text(name)
        (cache/"mkosi/download.deb").write_text("package cache")
        for name in ["backups/private-fixture", "dpu-kubeconfig/private-fixture",
                     "networks/owned-fixture", "vm-disk-fixture", "provisioned"]:
            (self.runtime/name).write_text("deployment state")
        self.reset_cache_runtime()
        for name in configure.CACHED_DIRECTORIES:
            self.assertTrue((self.runtime/name).is_symlink())
            self.assertEqual((self.runtime/name/"cached-fixture").read_text(), name)
        self.assertEqual((self.runtime/"inputs").resolve().parent, artifacts)
        self.assertTrue((self.runtime/"cni/.complete").is_file())
        self.assertEqual((self.runtime/"mkosi-cache/download.deb").read_text(), "package cache")
        self.assertEqual(list(self.runtime.rglob("*-fixture")), [])
        self.assertFalse((self.runtime/"provisioned").exists())
        self.assertFalse((self.runtime/"destroyed").exists())
        pxe = (self.runtime/"source/library/nico/lab/build-pxe-artifacts.sh").read_text()
        self.assertIn("mkosi_cache="+str(cache/"mkosi"), pxe)
        # Configuration changes select new artifacts but retain package downloads.
        self.config["image_tag"] = "example-v2"
        self.reset_cache_runtime()
        self.assertNotEqual((self.runtime/"inputs").resolve().parent, artifacts)
        self.assertFalse((self.runtime/"inputs/cached-fixture").exists())
        self.assertEqual((artifacts/"inputs/cached-fixture").read_text(), "inputs")
        self.assertEqual((self.runtime/"mkosi-cache/download.deb").read_text(), "package cache")

    def test_driver_preserves_legacy_cache_before_removing_runtime(self):
        self.cache_workspace()
        for name in ["mkosi-cache", "boot-artifacts", "cni", "backups"]:
            (self.runtime/name).mkdir()
            (self.runtime/name/"legacy-fixture").write_text(name)
        (self.runtime/"cni/.complete").touch()
        self.reset_cache_runtime()
        cache = self.runtime.parent/"cache"
        self.assertEqual((cache/"mkosi/legacy-fixture").read_text(), "mkosi-cache")
        legacy = list((cache/"legacy").iterdir())
        self.assertEqual(len(legacy), 1)
        for name in ["boot-artifacts", "cni"]:
            self.assertEqual((legacy[0]/name/"legacy-fixture").read_text(), name)
            self.assertFalse((self.runtime/name/"legacy-fixture").exists())
        self.assertFalse((self.runtime/"cni/.complete").exists())
        self.assertFalse(list(cache.rglob("backups")))
        self.assertFalse((self.runtime/"backups/legacy-fixture").exists())

    def test_artifact_cache_separates_snapshot_and_supplied_cni_inputs(self):
        configure = module("configure")
        self.config["cni_artifacts_directory"] = str(Path(self.temporary.name).resolve()/"cni-input")
        cni = Path(self.config["cni_artifacts_directory"])
        cni.mkdir()
        for name in ["cni-image.id", "cni-image.ref", "cni-image.tar.gz"]:
            (cni/name).write_text(name)
        cache, first = configure.bind_artifact_cache(self.runtime, SNAPSHOT, self.config)
        (cache/"mkosi/download.deb").write_text("package cache")
        second_runtime = self.runtime.parent/"second-runtime"
        second_runtime.mkdir()
        (cni/"cni-image.tar.gz").write_text("changed CNI archive")
        _, second = configure.bind_artifact_cache(second_runtime, SNAPSHOT, self.config)
        self.assertNotEqual(first, second)
        third_runtime = self.runtime.parent/"third-runtime"
        third_runtime.mkdir()
        snapshot = self.runtime.parent/"changed-snapshot"
        shutil.copytree(SNAPSHOT, snapshot)
        manifest = snapshot/"dante-source-manifest.json"
        manifest.write_text(manifest.read_text()+"\n")
        _, third = configure.bind_artifact_cache(third_runtime, snapshot, self.config)
        self.assertNotEqual(second, third)
        self.assertEqual((third_runtime/"mkosi-cache/download.deb").read_text(), "package cache")

    def test_artifact_cache_follows_every_installed_os_script(self):
        # stock_bfb.py embeds these scripts in the generated flavor, so an
        # edit to only one of them must select new generated artifacts.
        configure = module("configure")
        _, first = configure.bind_artifact_cache(self.runtime, SNAPSHOT, self.config)
        for number, name in enumerate(["install-sysroot-requeue.sh", "install-udev-capture.sh"]):
            with self.subTest(script=name):
                snapshot = self.runtime.parent/f"changed-{number}"
                shutil.copytree(SNAPSHOT, snapshot)
                script = snapshot/"dante"/name
                script.write_text(script.read_text() + "# changed\n")
                runtime = self.runtime.parent/f"runtime-{number}"
                runtime.mkdir()
                _, changed = configure.bind_artifact_cache(runtime, snapshot, self.config)
                self.assertNotEqual(first, changed)

    def test_completed_cni_package_cannot_hide_changed_registry_inputs(self):
        configure = module("configure")
        with mock.patch.dict(os.environ, {"DANTE_DPF_CNI_CACHE_IMAGE": "nvcr.io/org/team/cni:inputs-old"}):
            _, first = configure.bind_artifact_cache(self.runtime, SNAPSHOT, self.config)
        (first / "cni").mkdir()
        (first / "cni/.complete").touch()
        second_runtime = self.runtime.parent / "second-runtime"
        second_runtime.mkdir()
        with mock.patch.dict(os.environ, {"DANTE_DPF_CNI_CACHE_IMAGE": "nvcr.io/org/team/cni:inputs-current"}):
            _, second = configure.bind_artifact_cache(second_runtime, SNAPSHOT, self.config)
        self.assertNotEqual(first, second)
        self.assertTrue((first / "cni/.complete").exists())
        self.assertFalse((second_runtime / "cni/.complete").exists())

    def test_cache_rejects_unowned_directories_and_redirected_links(self):
        configure = module("configure")
        cache = self.runtime.parent/"cache"
        cache.mkdir()
        with self.assertRaisesRegex(ValueError, "unowned"):
            configure.bind_artifact_cache(self.runtime, SNAPSHOT, self.config)
        cache.rmdir()
        cache.symlink_to(self.runtime, target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "symlinks"):
            configure.bind_artifact_cache(self.runtime, SNAPSHOT, self.config)
        cache.unlink()
        configure.bind_artifact_cache(self.runtime, SNAPSHOT, self.config)
        (self.runtime/"inputs").unlink()
        (self.runtime/"inputs").symlink_to(self.runtime/"bin", target_is_directory=True)
        with self.assertRaisesRegex(ValueError, "cache link changed"):
            configure.bind_artifact_cache(self.runtime, SNAPSHOT, self.config)
        (self.runtime/".dante-owned").write_text(str(self.runtime)+"\n")
        with self.assertRaisesRegex(ValueError, "owned and destroyed"):
            configure.preserve_legacy_cache(self.runtime)

    def site(self):
        return '''allow_insecure_discovery = false
tpm_required = true
site_fabric_prefixes = ["10.0.0.0/24"]
[networks.admin]
prefix = "192.168.49.0/24"
[networks.oob]
prefix = "192.168.50.0/24"
[pools.lo-ip]
ranges = [{ start = "10.255.248.1", end = "10.255.248.254" }]
[dpf]
enabled = true
docker_image_pull_secret = "old"
[unrelated]
preserved = "yes"
'''

    def test_core_configuration_and_early_validation(self):
        core = module("core_values")
        rendered = core.modeled_site(self.site(), self.config, "a"*64)
        result = tomllib.loads(rendered)
        self.assertEqual(result["dpf"]["services"]["doca_hbn"]["helm_chart"],"doca-hbn")
        self.assertEqual(result["dpf"]["services"]["doca_hbn"]["helm_version"],"3.4.0")
        self.assertEqual(result["dpf"]["services"]["fmds"]["extra_helm_values"]["podSecurityContext"],{"runAsUser":0,"runAsGroup":0})
        self.assertEqual(result["unrelated"]["preserved"],"yes")
        self.assertEqual(result["pools"]["lo-ip"]["ranges"][0]["start"],"10.120.0.240")
        self.assertEqual(result["dpf"]["services"]["dpu_agent"]["helm_repo_url"],"oci://192.168.49.250:32443/team/nico")
        self.assertEqual(result["dpf"]["services"]["dpu_agent"]["helm_version"],"0.2.1-build.3")
        self.assertNotIn("forgeSystem", result["dpf"]["services"]["dpu_agent"]["extra_helm_values"])
        self.assertNotIn("docker_image_pull_secret",result["dpf"])
        self.assertFalse(result["allow_insecure_discovery"])
        self.assertEqual(rendered,core.modeled_site(rendered,self.config,"a"*64))
        self.assertNotIn("ntp_servers", result)
        timed = core.modeled_site(self.site(), self.config, "a"*64, ["192.0.2.123", "192.0.2.124"])
        self.assertEqual(tomllib.loads(timed)["ntp_servers"], ["192.0.2.123", "192.0.2.124"])
        self.assertEqual(timed, core.modeled_site(timed, self.config, "a"*64, ["192.0.2.123", "192.0.2.124"]))
        self.assertEqual(core.site_ntp_servers({"nico-dhcp":{"config":{"kea":{"hookParameters":{"ntpServer":"192.0.2.123, 192.0.2.124"}}}}}), ["192.0.2.123", "192.0.2.124"])
        for value in [{}, {"ntpServer": ""}]:
            with self.assertRaisesRegex(ValueError, "ntpServer"):
                core.site_ntp_servers({"nico-dhcp":{"config":{"kea":{"hookParameters":value}}}})
        with self.assertRaises(ValueError):
            core.site_ntp_servers({"nico-dhcp":{"config":{"kea":{"hookParameters":{"ntpServer":"nico-ntp.forge"}}}}})
        selected = dict(self.config, service_chart_versions={"nico-fmds": "0.1.0-bundle-2.0.0-source.1234"})
        selected_site = tomllib.loads(core.modeled_site(self.site(), selected, "a"*64))
        self.assertEqual(selected_site["dpf"]["services"]["fmds"]["helm_version"], "0.1.0-bundle-2.0.0-source.1234")
        for version in ["0.1.0+source.1234", "0.1.0_source.1234"]:
            with self.assertRaisesRegex(ValueError, "metadata-free SemVer OCI tag"):
                core.modeled_site(self.site(), dict(self.config, service_chart_versions={"nico-fmds": version}), "a"*64)
        with self.assertRaisesRegex(ValueError,"secure discovery"):
            core.modeled_site(self.site().replace("enabled = true","enabled = false"),self.config,"a"*64)
        with self.assertRaisesRegex(ValueError,"before Core initializes"):
            core.modeled_site(self.site().replace("192.168.49.0/24","192.168.99.0/24"),self.config,"a"*64)
        path=Path(self.config["source_path"])/"helm-prereqs/values/nico-core.yaml"
        path.parent.mkdir(parents=True)
        original='nico-api:\n  nicoApiSiteConfig: |\n'+''.join('    '+line+'\n' for line in self.site().splitlines())+'nico-dhcp:\n  config:\n    kea:\n      hookParameters:\n        nameservers: "192.0.2.53"\n        ntpServer: "192.0.2.123"\nunrelated: keep\n'
        path.write_text(original)
        (self.runtime/"config.json").write_text(json.dumps(self.config))
        core.update(self.runtime,"check")
        self.assertEqual(path.read_text(),original)
        (self.runtime/"backups").mkdir()
        (self.runtime/"install-images/dpu").mkdir(parents=True)
        (self.runtime/"install-images/dpu/top-hash").write_text("sha256:"+"a"*64)
        core.update(self.runtime)
        actual=yaml.safe_load(path.read_text())
        self.assertEqual(actual["unrelated"],"keep")
        self.assertEqual(actual["nico-dhcp"]["config"]["kea"]["hookParameters"]["nameservers"],"192.168.50.206")
        self.assertEqual(actual["nico-dhcp"]["config"]["kea"]["hookParameters"]["ntpServer"],"192.0.2.123")
        self.assertEqual(tomllib.loads(actual["nico-api"]["nicoApiSiteConfig"])["ntp_servers"],["192.0.2.123"])
        self.assertEqual((self.runtime/"backups/nico-core-values.yaml").read_text(),original)

    def test_kubernetes_restoration_preserves_other_edits(self):
        state=module("k8s_state")
        before={"metadata":{"uid":"owned","resourceVersion":"1"},"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"api","image":"original"}]}}}}
        after=copy.deepcopy(before)
        after["spec"]["template"]["spec"]["containers"][0]["image"]="attached"
        current=copy.deepcopy(after)
        current["metadata"]["resourceVersion"]="3"
        current["spec"]["replicas"]=2
        patch=state.restore(before,after,current)
        self.assertEqual(patch[0],{"op":"test","path":"/metadata/resourceVersion","value":"3"})
        self.assertEqual(len(patch),2)
        self.assertEqual(patch[1]["path"],"/spec/template/spec/containers")
        self.assertEqual(state.restore(before,after,before),[])
        current["spec"]["template"]["spec"]["containers"][0]["image"]="someone-else"
        with self.assertRaisesRegex(ValueError,"changed after DPF"):
            state.restore(before,after,current)
        current["metadata"]["uid"]="replacement"
        with self.assertRaisesRegex(ValueError,"recreated"):
            state.restore(before,after,current)


if __name__ == "__main__":
    unittest.main()
