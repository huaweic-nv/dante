#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""Bind prepared simulation artifacts to the selected Kubernetes control plane."""
import json
import os
from pathlib import Path
import shlex
import sys


def dpu_bmc_settings(config):
    bmc = config.get("dpu_bmc")
    if bmc is None:
        return None
    return {"large_writes": False, "enable_proxy": False, **bmc}


def bind(runtime, requested):
    recorded = json.loads((runtime / 'config.json').read_text())
    for key in ('working_directory', 'registry', 'image_tag', 'chart_version',
                'scout_binary_path', 'pxe_artifact_base_image', 'pod_cidr'):
        if recorded[key] != requested[key]:
            raise ValueError(f'{key} differs from the VM artifact build; prepare matching artifacts first')
    if dpu_bmc_settings(requested) != dpu_bmc_settings(recorded):
        raise ValueError("dpu_bmc differs from the VM artifact build")
    diagnostics = requested.get('dpu_boot_diagnostics', False)
    recorded_diagnostics = recorded.get('dpu_boot_diagnostics', False)
    if type(diagnostics) is not bool or type(recorded_diagnostics) is not bool:
        raise ValueError('dpu_boot_diagnostics must be a boolean')
    if diagnostics != recorded_diagnostics:
        raise ValueError('dpu_boot_diagnostics differs from the VM artifact build; prepare matching artifacts first')
    # The original build can have no cluster at all. These values configure
    # deployment only and do not alter the artifact identity or source snapshot.
    settings = {
        'KUBECONFIG': requested['kubeconfig_path'],
        'NICO_LOCAL_KUBECONFIG': requested['kubeconfig_path'],
        'KUBECTL_BIN': requested['kubectl_path'],
        'NICO_LOCAL_KUBECTL_BIN': requested['kubectl_path'],
    }
    environment = runtime / 'environment'
    marker = '\n# DANTE deployment binding\n'
    original = environment.read_text().split(marker)[0]
    environment.write_text(original + marker + ''.join(f'export {key}={shlex.quote(value)}\n' for key, value in settings.items()))
    (runtime / 'deployment-config.json').write_text(json.dumps(requested, sort_keys=True))


if __name__ == '__main__':
    bind(Path(sys.argv[1]), json.loads(os.environ['DANTE_DPF_CONFIG']))
