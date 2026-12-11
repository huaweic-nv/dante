<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Destroy dsx-site Task

## Overview

`destroy-dsx-site` stops the dsx-site simulator on the SSH target host. The
task stages the assets and runs `dsx-site.sh destroy`. The `destroy` stage does
these steps:

1. Stop and disable the `dsx-site-ds9` and `dsx-site-rack` services.
2. Stop each VM stack of the simulator.
3. Stop QEMU processes of `operator` that still run from the simulator's state
   directory. Other guests of `operator` are not touched.
4. Check that the services and the guests have stopped.
5. Remove the topology, rack and DS9 markers and the bring-up completion
   marker.
6. With `purge: true`, stop the VM daemon of `operator` and delete
   `<work_dir>/dsx-site`.

When a deploy with `host_ksm: true` turned KSM on for the host, the task sets
`run` to 0 in `/sys/kernel/mm/ksm` after step 4. It leaves KSM on when a QEMU
that asks for `virtualization=on` without `mem-merge=off` still runs on the
host, because the write would block.

When a deploy with `site_teleport: true` started the site Teleport, the task
stops its service and removes the service, its state and the operator's
credentials. The agent in csc-host goes with the guest.

When a deploy with `site_ntp_server: true` started the site NTP server, the
task stops its services with the other services. It removes their unit and
configuration only after it has confirmed that every service is stopped and
nothing answers NTP on the site's gateway addresses. When a stop fails or
cannot be confirmed, the task reports the error, keeps the unit and the
configuration, and fails, so that it can run again. A host that never had the
server is not touched.

When a deploy installed the power follower or the host key timer of a site
with stock DPU BMC firmware (`dsx-dpu-power-follow.service`,
`dsx-site-dpu-host-key.timer`), or the pending boot replay
(`dsx-site-pending-boot-replay.timer`), the task stops, disables and removes
those units before step 2. When one of them cannot be stopped, the task
reports the error, keeps that unit and the markers, and fails, so that it can
run again. A host that has none of them is not touched.

The task fails when a service or a guest is still running after steps 1 to 3.
The markers and the state then stay on the host, and the task can run again.

The VM daemon of `operator` is shared with every other VM workload of that
user. The task stops it only for a purge. A purge fails, and keeps the state,
while the daemon runs guests that do not belong to the simulator.

Without `purge`, the state and the artifact cache stay under `work_dir`. A
later `deploy-dsx-site` uses them again.

With `remove_container: true` and `host_container.enabled: true`, the task then
stops and removes the host container. `work_dir` stays on the host.

## Parameters

| Parameter | Type | Default | Required | Description |
|---|---|---|---|---|
| `skip` | boolean | `false` | No | Skip the dsx-site teardown |
| `purge` | boolean | `false` | No | Also delete the simulator state under `work_dir`, including the artifact cache |
| `remove_container` | boolean | `false` | No | Also remove the host container when `host_container` is enabled |
| `work_dir` | string | `/var/lib/dsx-site` | No | Host directory for the simulator state, the catalog cache, the outputs, the staged assets and the inputs |
| `operator` | string | `ubuntu` | No | Existing non-root host user that owns the VM daemon and the guests. Must be ubuntu when host_container.enabled is true |
| `host_kind` | string | `host` | No | `host` for an ordinary machine. `container` for a privileged systemd container whose large data must be under `work_dir`. An enabled host container sets `container` |
| `registry` | string | `""` | No | OCI repository prefix for dsx-site artifacts, for example `registry.example.com/team/dsx-site`. Empty builds every artifact on the host |
| `registry_user` | string | `""` | No | Registry user name. Environment alias `DSX_SITE_REGISTRY_USER` |
| `registry_token` | string (secret) | `""` | No | Registry token or password. Environment alias `DSX_SITE_REGISTRY_TOKEN` |
| `registry_tls_verify` | boolean | `true` | No | Verify the TLS certificate of the registry. Set `false` for a local plain-HTTP registry |
| `artifact_publish` | boolean | `false` | No | Push the artifacts that this run builds to `registry` |
| `git_token` | string (secret) | `""` | No | HTTPS token for private source repositories that a build needs. Environment alias `DSX_SITE_GIT_TOKEN` |
| `stratum_repository` | string | `""` | Only to build the InfraSim image | InfraSim (formerly StratumSim) source repository (HTTPS). Required when the registry does not have the InfraSim image; the build uses `infrasim_commit`, or the commit in the dsx-site InfraSim lock |
| `stratum_git_token` | string (secret) | `""` | No | HTTPS token that can read the InfraSim repository and its private Cargo dependencies. Necessary only if the registry does not have the InfraSim image. Environment alias `DSX_SITE_STRATUM_GIT_TOKEN` |
| `ubuntu_snapshot_url` | string | `https://snapshot.ubuntu.com/ubuntu` | No | Ubuntu snapshot service base URL (apt mirror for the host) |
| `ubuntu_archive_url` | string | `http://archive.ubuntu.com/ubuntu` | No | Ubuntu archive base URL (apt mirror for amd64 guest images) |
| `ubuntu_ports_url` | string | `http://ports.ubuntu.com/ubuntu-ports` | No | Ubuntu ports archive base URL (apt mirror for arm64 guest images and single packages) |
| `debian_url` | string | `http://deb.debian.org/debian` | No | Debian archive base URL (BMC container build, arm64 iPXE package) |
| `debian_snapshot_url` | string | `https://snapshot.debian.org/archive/debian` | No | Debian snapshot service base URL (apt mirror for the DPU router image) |
| `infra_controller_archive_url` | string | `https://github.com/dsx-ai-factory/infra-controller/archive` | No | Base URL of infra-controller source archives (`<url>/<commit>.tar.gz`) for the BMC container build |
| `goproxy` | string | `https://proxy.golang.org` | No | Go module proxy for the Go toolchain and the Go builds |
| `cloud_image_url` | string | `https://cloud-images.ubuntu.com/releases/jammy/release-20261020/ubuntu-22.04-server-cloudimg-arm64.img` | No | Ubuntu 22.04 arm64 cloud image (qcow2) for the guest images |
| `cloud_image_sha256` | string | `e720ae083f93baae47ac9b76a096243fe1027f60998cf1127a47a74c880f64ed` | No | SHA-256 of `cloud_image_url` |
| `vmctl_repository` | string | `https://github.com/NVIDIA/vmctl.git` | No | vmctl source repository |
| `vmctl_library_repository` | string | `https://github.com/NVIDIA/vmctl-library.git` | No | vmctl-library source repository |
| `vmctl_revision` | string | `""` | No | Full 40-character lowercase commit SHA of `vmctl_repository` for the VM source. Empty uses the dsx-site pin |
| `vmctl_library_revision` | string | `""` | No | Full 40-character lowercase commit SHA of `vmctl_library_repository` for the device models. Empty uses the dsx-site pin |
| `infrasim_commit` | string | `""` | No | Full 40-character lowercase commit SHA of `stratum_repository` for the InfraSim image. Empty uses the commit in the dsx-site InfraSim lock |
| `redfish_password` | string (secret) | `""` | No | 64 hexadecimal characters for the site BMCs. Empty generates one password for each simulator. Environment alias `DSX_SITE_REDFISH_PASSWORD` |
| `tpm_ca_key_file` | path | `""` | No | TPM manufacturer CA signing key (PEM). Used only with `tpm_ca_cert_file`; otherwise the simulator makes its own CA |
| `tpm_ca_cert_file` | path | `""` | No | TPM manufacturer CA certificate (PEM) that matches `tpm_ca_key_file`. The CA signs the EK and platform certificates of the hosts |
| `host_ksm` | boolean | `false` | No | Turn Linux KSM (kernel same-page merging) on for the host after the site is accepted, and start the guests that use nested virtualization with `mem-merge=off`. Takes effect on a fresh deploy |
| `site_ntp_server` | boolean | `false` | No | Serve the simulator host's clock over NTP on the site's admin and OOB gateways, for site machines without a clock of their own. Does not adjust the host's clock |
| `site_teleport` | boolean | `false` | No | Run Teleport Community Edition on the site-admin gateway (`10.44.0.1:443`) with an SSH agent in csc-host, and give the operator a short-lived CI identity for it. Downloads Teleport from `cdn.teleport.dev` |
| `csc_host_os` | string | `ubuntu` | No | OS image of csc-host. `ubuntu`, the default, boots csc-host on the site's node image. `nvke` builds the NVKE node OS image from source and boots csc-host on it, for the nkectl CSC bootstrap. See [csc-host on the NVKE node OS](deploy-dsx-site.md#csc-host-on-the-nvke-node-os) |
| `nvke_repository` | string | `""` | No | NVKE source repository (HTTPS) for the `csc_host_os: nvke` image build. Empty uses the repository in the dsx-site NVKE lock. The URL must not contain a user name or token; set `git_token` instead. Not valid with `csc_host_os: ubuntu` |
| `host_container.enabled` | boolean | `false` | No | Run every dsx-site stage in a privileged Ubuntu 24.04 systemd container on the host |
| `host_container.name` | string | `dsx-site-host` | No | Container name on the host |
| `host_container.image` | string | `localhost/dsx-site-host:24.04` | No | Image tag that the host builds from the embedded `Containerfile` |
| `host_container.base_image` | string | `docker.io/library/ubuntu:24.04@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391` | No | Ubuntu 24.04 base image for the container build, pinned by digest |
| `stock_dpu_bmc.units` | list of strings | `[]` | No | DPF units (`dhs`, `dh`, `dh2`, `dh3`) whose DPU BMC runs stock BlueField-3 BMC firmware. Empty keeps every DPU BMC simulated |
| `stock_dpu_bmc.large_writes` | boolean | `true` | No | Use the 128 KiB USB RShim boot FIFO, the patched vendor RShim daemon and 128 KiB batched BFB downloads for faster BFB installs. `false` keeps the vendor daemon unchanged |
| `stock_dpu_bmc.firmware_url` | string | `""` | With `units`, unless `firmware_file` or `firmware_host_file` is set | HTTPS URL of the BlueField-3 BMC firmware package (`bf3-bmc-fw.fwpkg`) that the simulator host downloads |
| `stock_dpu_bmc.firmware_sha256` | string | `b6f4c7009afd049614ab8ac041ea9bdc8fa046117b2ab507b77b655dd6149bee` | No | SHA-256 of the firmware package |
| `stock_dpu_bmc.firmware_file` | path | `""` | With `units`, unless `firmware_host_file` or `firmware_url` is set | Firmware package on the DANTE host, staged to the simulator host. Takes precedence over `firmware_url` |
| `stock_dpu_bmc.firmware_host_file` | string | `""` | With `units`, unless `firmware_file` or `firmware_url` is set | Firmware package that is already on the simulator host, as an absolute path there. Used when `firmware_file` is empty, before `firmware_url` |
| `stock_dpu_bmc.rshim_image` | string | `""` | No | Digest-pinned USB-capable RShim device package (`name@sha256:...`) for the stock units. Empty builds the RShim device from vmctl-library |
| `stock_dpu_bmc.uefi_version` | string | `""` | No | UEFI version the stock units report for their DPU. Empty uses the version of the stock BFB the site installs |
| `stock_dpu_bmc.bsp_version` | string | `""` | No | BSP version the stock units report for their DPU. Empty uses the version of the stock BFB the site installs |

The target host comes from the workflow's `ssh` settings. Relative
`tpm_ca_key_file` and `tpm_ca_cert_file` paths resolve from the directory of
the workspace YAML. The four dsx-site tasks share the site parameters. Give
each task the same values. The example workspace uses a YAML anchor for them.

## Example

```yaml
global:
  environment: noop
  block_on_exit: always
  visualizer:
    enabled: true
    host: 0.0.0.0
    port: 8888

ssh:
  ip_address: YOUR_DSX_SITE_HOST
  user: YOUR_REMOTE_USER
  ssh_key_path: /absolute/local/path/to/ssh-key

tasks:
  destroy-dsx-site:
    work_dir: /var/lib/dsx-site
    host_container:
      enabled: true
    purge: false
    remove_container: false

workflows:
  destroy-dsx-site:
    - destroy-dsx-site
```

When you run DANTE in Docker, publish the Visualizer port, for example
`-p 127.0.0.1:8888:8888`. The complete example workspace is
`docs/examples/dsx/dsx-os-sim/dante.yaml` at the repository root.

## Results

The task has no result fields. In dry-run, the task records the actions and
does not connect to the host.
