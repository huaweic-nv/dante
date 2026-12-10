<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Build NICo VM Images

Build the five ARM64 VM disks used by DPF: host target, host OS, DPU target, fabric, and BMC. DPF installs the official NVIDIA BFB onto the DPU target through the guest BMC and RShim. The vendor BFB is checksum verified and published unchanged. Virtual-board configuration is supplied through the DPF flavor.

The runner needs Packer, Go, QEMU, ARM firmware, Docker, Skopeo, Python/PyYAML, and the selected image inputs. `accelerator: auto` probes KVM and can use TCG for disk builds. Live deployment requires ARM64 KVM.

Newly built modeled host OS images install chrony and use the NICo NTP servers
from `nico-dhcp.config.kea.hookParameters.ntpServer` in the prepared
`source_path/helm-prereqs/values/nico-core.yaml`. This lets tenant guests
synchronize time over the lab service network. The value must contain
comma-separated unicast IPv4 addresses. The Ubuntu public NTS pool file is
retained with a `.disabled` suffix so chrony does not wait for unreachable
authenticated Internet sources. Reusing a published VM image retains
the time configuration already baked into that image.

| Parameter | Default | Description |
| --- | --- | --- |
| `dpu_bmc` | omitted | Stock firmware, RShim image and optional Redfish proxy and large writes. See [Stock BlueField-3 DPU BMC](deploy-nico.md#stock-bluefield-3-dpu-bmc). Inside `deploy-nico`, set `prepare-nico-dpf.dpf.dpu_bmc` instead: that selection replaces this one. |
| `dpu_memory_mib` | `12288` | Memory per stock-BFB DPU in MiB; must be positive |
| `architecture` | `unset` | Native host architecture, amd64 or arm64; defaults to the build host |
| `registry_insecure` | `false` | Allow plain HTTP manifest lookup only for the selected image_registry repository host; Docker daemon trust must already be configured |
| `build_support_images` | `false` | Build and publish missing BMC, CNI and PXE builder inputs on the selected build host before building VM disks |
| `local` | `true` | Run on the DANTE runner; false executes on the configured SSH target with target-local paths |
| `working_directory` | `unset` | Dedicated VM image workspace on the selected build host |
| `source_path` | `unset` | Prepared NICo source checkout used by the embedded VM recipes, including configured DHCP/NTP values |
| `vm_binary_path` | `unset` | DANTE vm executable for the native build host |
| `scout_binary_path` | `unset` | ARM64 forge-scout extracted from the published build-artifacts container |
| `registry` | `unset` | Existing local HTTP registry/repository prefix for staging pulled containers |
| `image_tag` | `unset` | Pinned NICo source/image revision |
| `chart_version` | `1.0.0` | DPF service chart version recorded with the VM artifacts; must match `prepare-nico-dpf.dpf.chart_version` |
| `image_registry` | `unset` | Published container source; inherits global image_registry |
| `accelerator` | `auto` | Packer VM accelerator: auto selects usable KVM or software TCG; kvm and tcg require the selected mode |
| `artifact_cache` | `false` | Reuse and optionally publish input-addressed VM artifacts using image_registry settings. Requires a `vm` with the `artifacts` command; a vmctl built from public source has none, so keep this `false` with `vm_source_revision`. |
| `setup_daemon` | `false` | Install and restart the user VM daemon using the selected DANTE binary before building |
| `rebuild` | `true` | Rebuild VM disks even when their recipe inputs match |

```yaml
global:
  block_on_exit: always
  visualizer: {enabled: true, host: 127.0.0.1, port: 8888}
  image_registry:
    repository: nvcr.io/0494871591892252/devtech-core
tasks:
  build-nico-vm-images:
    working_directory: /var/tmp/dante-native-vm-images
    source_path: /home/ubuntu/nico/infra-controller
    vm_binary_path: /home/ubuntu/dante/src/nico-vm-tools/linux-arm64/vm
    scout_binary_path: /var/tmp/dante-image-inputs/scout/forge-scout
    registry: 127.0.0.1:5000/nico
    image_tag: b2a72e643609a8c188d06fb31ee2781c638d6bf8
    rebuild: true
workflows:
  build-vm-images: [build-nico-vm-images]
```

Save this as the workspace `dante.yaml`, then run:

```bash
dante execute --workspace /var/tmp/dante-image-workspace --config dante.yaml --workflow build-vm-images
```

The result reports the workspace, state directory, stack paths, host image archive, and completion status. Dry-run validates configuration and records intended actions without building disks.
