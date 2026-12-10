<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Deploy NICo Task

## Overview

`deploy-nico` deploys a complete NVIDIA Infrastructure Controller (NICo) lab
on the configured SSH host with a single task. It checks out and builds the
unified `infra-controller` source, starts a registry and a Kubernetes cluster,
generates lab configuration, installs the NICo prerequisites and Helm
releases, and optionally runs the DPF, simulator-site,
managed-host VM, and hardware-validation stages. Diagnostics, validation, and
run analysis always run at the end, even when an earlier stage fails.
A DANTE-owned RMS release is not a stage: install it with the standalone
[deploy-rms](deploy-rms.md) task in a later workflow step.

The task runs a fixed, internal sequence of **stages**. Each stage corresponds
to a task that was previously registered separately (for example
`build-nico-images` or `deploy-nico-vms`). A stage is configured through a
nested block under `deploy-nico` that uses the former task name as its key, so
an existing per-task block moves under `deploy-nico:` unchanged. Stages pass
their results directly to later stages; for example, `deploy-nico-core` reads
the registry and tag from the `build-nico-images` result.

Stage selection is config-driven:

- The selection flags in the next section choose which optional stage groups
  run and which Kubernetes backend is used.
- Every stage block also accepts `skip: true`, which skips that one stage while
  the rest of the sequence still runs. When the workflow invokes `deploy-nico`
  more than once, skipped stages retain their earlier outputs for later stages
  and standalone workflow tasks.

The stage order is fixed. Individual stages cannot be run standalone or
targeted with `--resume-from`; to repeat part of a deployment, run
`deploy-nico` again with the already-completed stages skipped (most stages are
idempotent and reuse existing state). [destroy-nico](destroy-nico.md) is the
matching teardown task.

### Helm chart selection

`chart_registry` inherits [the shared chart registry configuration](publish-dsx-charts.md#shared-chart-selection).
Primary release charts are selected while `prepare-nico-lab-config` still has a
pristine worktree; generated values and local patches are applied afterwards.

| Scope | Preparation behavior |
| --- | --- |
| `prepare-nico-lab-config.chart_registry` | Base policy for pristine source charts. Unset release settings preserve its overrides. |
| `deploy-nico-core.chart_registry` | Explicit common settings select `nico`; explicit `charts` entries select their original chart names. |
| `deploy-nico-rest.chart_registry` | Explicit common settings select `nico-rest`. |
| `deploy-nico-flow.chart_registry` | Explicit common settings select `nico-flow`, independently of parent `nico`. |
| `deploy-nico-site-agent.chart_registry` | Explicit common settings select `nico-rest-site-agent`. |
| Release `chart_path` | An explicit external path uses that source chart. Known leaf roots inside the prepared tree are protected from parent hydration; custom parent or unknown internal paths require moving the chart outside the tree or disabling preparation caching. |

For example, retain Core's published chart while keeping Flow's pristine source:

```yaml
tasks:
  deploy-nico:
    prepare-nico-lab-config:
      skip: false
    deploy-nico-core:
      chart_registry:
        repository: oci://nvcr.io/0494871591892252/devtech-core
    deploy-nico-flow:
      chart_registry:
        enabled: false
```

A release selection must use `prepare-nico-lab-config.output_path` as its source.
When changing that selection, run preparation again; skipping it requires a
retained preparation result with the same chart-selection fingerprint. Existing
workflows that reuse a prepared source without explicit release overrides, and
invocations that skip or do not manage the affected releases, retain their prior
behavior. Enabling a release's cache while preparation caching is disabled is
an error; enable preparation caching and opt out unwanted charts individually.
Disabling a parent chart does not disable an independently selected nested chart.
Conflicting release selections for one chart must be consolidated under
`prepare-nico-lab-config.chart_registry`.

## Selection Flags

These top-level keys are what most operators change. All are optional.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `cluster_backend` | string | `microk8s` | Kubernetes backend for the NICo control plane. `microk8s` runs `deploy-nico-microk8s`, then `export-nico-kubeconfig`. `k3s` runs `deploy-nico-k3s`, then `configure-nico-registry-trust`. Any other value fails task initialization. |
| `dpf_lifecycle.enabled` | boolean | `false` | Run `prepare-nico-dpf` before `deploy-nico-prerequisites`. When `vm_lifecycle` is also enabled, `install-nico-vm-prereqs` is moved ahead of `prepare-nico-dpf`, because DPF preparation consumes its result. |
| `simulator_site_lifecycle.enabled` | boolean | `false` | Run `build-nico-simulator-images` after `build-nico-images`, and `register-nico-simulator-site` plus `import-nico-expected-inventory` after the NICo releases. |
| `vm_lifecycle` | boolean | `true` | Run `install-nico-vm-prereqs`, `deploy-nico-vms`, and `exercise-nico-machine-flow`. Set `false` when the host cannot provide `/dev/kvm` and `/dev/vhost-vsock`; the managed-host VM fleet is then not validated. |
| `hardware_validation` | boolean | `false` | Run `validate-nico-hardware` after the VM lifecycle stages. |
| `build-nico-vm-images.enabled` | boolean | `false` | Build native VM disks after VM prerequisites; requires DPF and VM lifecycles. |
| `build-nico-vm-runtime.enabled` | boolean | `false` | Build VM runtime artifacts after VM disks and before DPF preparation. |
| `deploy-rms.enabled` | boolean | `false` | Deploy RMS after cluster prerequisites and before NICo releases. |
| `deploy-stratum-sim.enabled` | boolean | `false` | Deploy StratumSIM after RMS and before NICo releases. |

The top-level `dpf_lifecycle.enabled` flag decides whether the DPF preparation
stage runs at all. It is independent of the `dpf` blocks nested inside
individual stages (`build-nico-images.dpf`, `prepare-nico-lab-config.dpf`,
`deploy-nico-prerequisites.dpf`, `deploy-nico-vms.dpf`,
`exercise-nico-machine-flow.dpf`), which control each stage's own DPF behavior
once it runs. A DPF deployment sets both; see
[`dante-nico-dpf.yaml`](https://github.com/NVIDIA/dante/blob/main/orchestration/docs/examples/dsx/dante-nico-dpf.yaml).

### Task control settings

`deploy-nico` accepts the standard task control keys (`run_when`,
`max_retries`, `min_successes`, `num_executions`, and so on) described in the
[Workflow Reference](../guides/workflow-reference.md). They apply to the
task as a whole, not to individual stages.

`exercise-nico-machine-flow` submits non-idempotent NICo mutations. When
`vm_lifecycle` is enabled and `exercise-nico-machine-flow.skip` is not `true`,
task initialization requires `max_retries: 1`, `min_successes: 1`, and
`num_executions` no greater than `1`, so the engine cannot repeat an accepted
mutation.

## Stage Execution Order

Stages run in the order below. A stage failure stops the sequence; the
always-run stages then execute and the task returns every error.

1. `checkout-nico-source`
2. `validate-nico-build-host`
3. `deploy-nico-registry`
4. `build-nico-images`
5. `build-nico-simulator-images` — only with `simulator_site_lifecycle.enabled`
6. `validate-nico-registry`
7. Cluster, selected by `cluster_backend`: `deploy-nico-microk8s` then
   `export-nico-kubeconfig` for `microk8s`, or `deploy-nico-k3s` then
   `configure-nico-registry-trust` for `k3s`
8. `prepare-nico-lab-config`
9. `configure-nico`
10. DPF preparation — only with `dpf_lifecycle.enabled`:
    `install-nico-vm-prereqs` (only when `vm_lifecycle` is also enabled),
    optionally `build-nico-vm-images` then `build-nico-vm-runtime`, and finally
    `prepare-nico-dpf`
11. `deploy-nico-prerequisites`
12. Optional services: `deploy-rms`, then `deploy-stratum-sim`, each selected
    with its own `enabled: true`
13. NICo releases: `deploy-nico-core`, `deploy-nico-rest`,
    `deploy-nico-openapi`, `deploy-nico-flow`, `deploy-nico-site-agent`
14. Simulator site — only with `simulator_site_lifecycle.enabled`:
    `register-nico-simulator-site`, then `import-nico-expected-inventory`
15. VM lifecycle — only with `vm_lifecycle`: `install-nico-vm-prereqs`
    (unless it already ran in step 10), `deploy-nico-vms`,
    `exercise-nico-machine-flow`
16. `validate-nico-hardware` — only with `hardware_validation`

Always run, in this order, after the sequence completes or fails. Each runs
regardless of the others' outcome:

1. `diagnose-nico`
2. `validate-nico`
3. `analyze-nico-run`

## Parameters

In addition to the [selection flags](#selection-flags), `deploy-nico` accepts
one nested block per stage. Every block is optional; a stage without a block
runs with the defaults below, and many empty fields are filled from earlier
stage results. Parameter names in the tables are relative to the stage block;
for example, `dpf.enabled` in the `build-nico-images` table is written as:

```yaml
tasks:
  deploy-nico:
    build-nico-images:
      dpf:
        enabled: true
```

Values marked (secret) are redacted from reports. Where an environment alias
is listed, the value can be supplied through that process environment variable
instead of the workspace file.

### Source and Build Stages

#### `checkout-nico-source`

Clones or updates the unified `infra-controller` checkout and checks out a
detached revision. Existing checkouts must be clean and have the configured
repository as `origin`. The untracked `target-arm64-local/` DPF build output is
retained so a full deployment can run again after building ARM64 services.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip the NICo source checkout |
| `repository` | string | — | Git repository containing the unified NICo source |
| `revision` | string | — | Required branch, tag, or commit to fetch and check out |
| `source_path` | string | — | Destination path for the unified NICo checkout |
| `update` | boolean | `true` | Fetch the configured revision from origin before checkout |
| `include_submodules` | boolean | `true` | Initialize and update repository submodules recursively |

#### `validate-nico-build-host`

Checks the checkout, operating system, architecture, required commands, and
free disk space before building. DANTE does not install host-owned tools. The
default command list is Git, Make, Docker, and Helmfile; the later VM stages
additionally require `docker info` and `docker buildx version` to succeed for
the SSH user. On a new Ubuntu 22.04 or 24.04 host, install Git, Make, Snap, SSH,
Docker Engine with the Buildx plugin (from Docker's official apt repository),
and Helmfile, add the SSH user to the `docker` group, and reconnect before
running the task. The filesystem containing `source_path` must meet
`minimum_disk_gb` (150 GB in the canonical workspace).

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo build-host validation |
| `source_path` | string | — | Path to the unified NVIDIA infra-controller checkout |
| `source_revision` | string | unset | Full lowercase 40-character NICo source commit for DPF service caching. Defaults to the checkout stage result, then a full commit in `tag`. |
| `minimum_disk_gb` | integer | `150` | Minimum free disk space required on the build filesystem |
| `require_linux` | boolean | `true` | Require a Linux build host |
| `commands` | list of string | — | Commands that must be available; defaults to git, make, docker, helm, helmfile, and python3. Image caching additionally requires skopeo. |

#### `deploy-nico-registry`

Creates or starts a persistent Docker Distribution registry on the current
host. The data volume is retained during normal cleanup.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip local NICo registry deployment |
| `name` | string | `nico-registry` | Docker container name for the registry |
| `image` | string | `registry:2` | Public OCI registry image |
| `address` | string | — | Address advertised to all Kubernetes nodes |
| `port` | integer | `5000` | Host port exposed for the registry |
| `data_volume` | string | `nico-registry-data` | Persistent Docker volume used for registry data |

#### `build-nico-images`

When shared image caching is configured, the workflow's top-level
`ngc.api_key` authenticates the image builder to NVCR automatically. Leave it
empty to use the existing NGC environment aliases or Docker authentication.
The key travels through Docker's standard input and is not part of image
references or publication reports. This also applies to the simulator, VM and
DPF image stages; custom registry hosts use their own Docker credentials.

Runs the upstream NICo image targets. Command output streams into the report
and the Visualizer. Before the build, DANTE configures the dedicated BuildKit builder
with the host's non-loopback DNS resolvers and runs a DNS preflight; a failing
preflight stops the stage before the long build.

Machine-a-Tron support has been removed from DANTE. Its image-build, installation,
cleanup, and lab-compatibility options are no longer available.

- `target: images` builds native service images for the detected host
  architecture (`uname -m`, normalized to `amd64` or `arm64`).
- `target: images-arm64` builds ARM64 services and ARM machine validation on an
  ARM64 host. With DPF disabled it also builds `images-bfb-arm` and
  `boot-artifacts-aarch64`.
- `target: images-all` retains the upstream multi-architecture service,
  machine-validation, and x86 host PXE artifacts.

With `dpf.enabled`, the stage also cross-compiles and publishes the five ARM64
DPF service images (`forge-dpu-agent`, `forge-dhcp-server`, `carbide-fmds`,
`otelcol-contrib`, `transceiver-exporter`) and four OCI charts (`nico-dpu-agent`,
`nico-dhcp-server`, `nico-fmds`, `nico-otelcol`). It omits the physical
BlueField BFB artifacts; the explicit VM build tasks produce the modeled DPU firmware
instead. The builder must support ARM64 container execution, and Helm with OCI
support and binutils `strings` must be installed. Transient registry failures
during DPF builds are retried three times within `timeout_seconds`.

The shared `forge-dpu-agent` and `forge-dhcp-server` cache tags include a digest
of the full NICo source commit, ARM64 target, embedded build version, and Dante
service Dockerfile. The agent also includes the modeled firmware-query helper.
Changes to those inputs select new cache tags while the local runtime tag stays
unchanged. The build requires a matching source checkout with no tracked changes.
`source_revision` supplies the full commit explicitly; when unset, the stage uses
the preceding checkout result, or a full commit already supplied as `tag`.

The result records the source path, registry, tag, target, detected
architecture, published service and validation images,
and, with DPF, `dpf_enabled` and the `dpf_charts` references. The NICo release
stages use its registry and tag as the lowest-precedence default for
`global.image.repository` and `global.image.tag`; an explicit `values_path`
overrides them, and inline `values` override both. `prepare-nico-lab-config`
and `prepare-nico-dpf` use the DPF artifacts by default.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo image builds |
| `source_path` | string | — | Path to the unified NVIDIA infra-controller checkout |
| `registry` | string | — | Destination registry namespace reachable by every cluster node |
| `tag` | string | — | Immutable image tag |
| `target` | string | `images` | Build scope: images (native services), images-all (upstream multi-architecture), or images-arm64 (ARM-only services and ARM boot artifacts; requires an ARM host) |
| `builder_name` | string | `dante-nico` | Dedicated Docker Buildx builder whose cache is owned by this NICo deployment |
| `packaging_builder_name` | string | unset | Optional existing Buildx builder for machine-validation runner/config and boot-artifact packaging only. Empty uses `builder_name`; `default` keeps these large payloads on the build host's local Docker daemon. |
| `bfb_kernel_version` | string | unset | Explicit NVIDIA 64K kernel ABI, such as `6.8.0-1064-nvidia-64k`, for the physical BFB ARM Scout and loader profiles. Requires `target: images-all` and `dpf.enabled: false`; empty preserves upstream kernel selection. |
| `registry_insecure` | boolean | `true` | Configure the dedicated builder to push to the registry over insecure HTTP |
| `dpf` | object | — | DPF configuration; enabled by default |
| `dpf.enabled` | boolean | `true` | Build and publish ARM64 DPF lab service images and OCI Helm charts |
| `dpf.chart_version` | string | `0.1.0` | SemVer version assigned to the four published DPF service charts |
| `dpf.build_version` | string | `v0.0.0-dante` | Version embedded in the cross-compiled NICo DPF service binaries |
| `timeout_seconds` | integer | `28800` | Maximum time allowed for the complete image build |

Set `build-nico-images.packaging_builder_name: default` when the native compiler
builder has remote workers but the generated boot artifacts are already on the
build host. Only the five machine-validation and boot-artifact packaging recipes
use this override; compiler and service builds retain their existing builder.
The packaging builder is not created or reconfigured by Dante. It must reach
the staging registry and support the requested image platforms, including
AMD64 shell commands through binfmt when packaging on ARM. Image tags, target
platforms and source revisions are unchanged.

For the physical CI source `956544eb66ab86b60df9452d9ec649a711f82304`, the
workspace generator selects `bfb_kernel_version: 6.8.0-1064-nvidia-64k` to retain
compatibility with NVIDIA driver `580.126.16`. Only the ARM Scout and loader
mkosi inputs are overridden; the source checkout is unchanged. The shared
`boot-artifacts-aarch64` cache tag becomes `<tag>-kernel-<bfb_kernel_version>`
while the upstream deployment tag remains `<tag>`. Publication and consumer
workspaces must select the same kernel. Explicit image-cache tag overrides take
precedence over the generated suffix. Native service-only and DPF profiles leave
this field empty.

#### `build-nico-simulator-images`

Runs only with `simulator_site_lifecycle.enabled`. Clones pinned Stratum and
RMS sources on the build host, builds native images (Stratum with Bazel, RMS
with its upstream Docker release target), and pushes them to `registry`. The
Stratum image is smoke-tested with `/stratumsim --version` before any image is
published. The host must provide Docker, Git, `timeout`, `awk`, `mold`, and the
Bazel version required by Stratum's `.bazelversion`; cross-compilation is not
provided. Image tags derive from the first 12 commit characters. Dry-run records
the plan without cloning, compiling, or pushing.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `build_fleet_network` | boolean | `false` | Also build and publish the Python/iproute2 runtime consumed by `connect-nico-simulator-fleet` |
| `stratum_patch_path` | string | — | Optional build-host patch path applied only during the build |
| `stratum_patch_sha256` | string | — | Required SHA256 for the optional patch; included in the image tag and result |
| `git_config_path` | string | — | Optional build-host Git config for private dependency mirrors. Scoped to the build and passed to Bazel repository rules; does not change host Git defaults. |
| `bazel_cache_path` | string | — | Optional build-host Bazel cache directory |
| `skip` | boolean | `false` | Skip simulator source builds |
| `source_root` | string | — | Remote parent directory for clean stratum and nv-rms checkouts |
| `stratum_repository` | string | — | Authorized Stratum Git repository URL |
| `stratum_revision` | string | — | Full immutable Stratum commit ID |
| `rms_repository` | string | `https://github.com/NVIDIA/nv-rms.git` | RMS Git repository URL |
| `rms_revision` | string | — | Full immutable RMS commit ID |
| `registry` | string | — | Build-host Docker registry repository prefix |
| `bazel_path` | string | `bazel` | Build-host Bazel executable matching Stratum .bazelversion |
| `jobs` | integer | `4` | Concurrent compiler jobs, 1 to 64 |
| `timeout_seconds` | integer | `2700` | Deadline per source build, up to 14400 seconds |

#### `validate-nico-registry`

Probes the OCI Distribution API and optionally requires specific image
manifests. Probes bypass HTTP proxy environment variables. Failures report the
registry URL, HTTP status, and curl exit status.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo registry validation |
| `endpoint` | string | — | Reachable registry host and port without a URL scheme |
| `scheme` | string | `https` | Registry URL scheme: https or http |
| `images` | list of string | — | Image repositories whose manifests must exist; an empty list only probes /v2/ |
| `tag` | string | — | Immutable image tag to verify |

### Cluster Stages

#### `deploy-nico-microk8s`

Runs when `cluster_backend: microk8s`. Installs or reuses a host-level
MicroK8s cluster: snap channel, containerd registry trust, kube-proxy mode,
kernel settings, DNS and hostpath-storage addons, and the generic Multus
secondary-networking prerequisite. It also creates the kubeconfig and the
`kubectl` and `helm` entrypoints used by the upstream NICo installers. The host
must be dedicated to this DANTE-owned cluster, Ubuntu's `snap` command must
exist, and the SSH user needs passwordless sudo or a protected sudo password.
Do not preinstall MicroK8s on a new target. MicroK8s restarts only when
registry trust or kube-proxy arguments change.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip MicroK8s startup |
| `sudo_password` | string | — | Optional sudo password for the MicroK8s host; defaults to ssh.password (secret) Environment alias: `NICO_SUDO_PASSWORD`. |
| `install_if_missing` | boolean | `false` | Install MicroK8s from the configured snap channel when absent |
| `channel` | string | `1.32/stable` | MicroK8s snap channel to install or refresh |
| `restart_existing` | boolean | `false` | Restart an already-running MicroK8s installation before validation |
| `bridge_netfilter` | boolean | `true` | Enable and persist Kubernetes bridge netfilter and IPv4 forwarding on the host |
| `proxy_mode` | string | `iptables` | Kube-proxy mode written to the MicroK8s service arguments |
| `enable_dns` | boolean | `true` | Enable the MicroK8s DNS addon |
| `enable_hostpath_storage` | boolean | `true` | Enable the MicroK8s hostpath storage addon |
| `ensure_schedulable` | boolean | `true` | Remove control-plane NoSchedule taints so a single-node NICo lab can run workloads |
| `insecure_registries` | list of string | — | Explicit HTTP registries trusted by MicroK8s containerd |
| `kubeconfig_path` | string | `~/.kube/config` | Remote kubeconfig path used by NICo kubectl and Helm commands |
| `wait_timeout_seconds` | integer | `600` | Maximum time to wait for MicroK8s and its node |

#### `export-nico-kubeconfig`

Runs when `cluster_backend: microk8s`. Captures the MicroK8s administrator
kubeconfig and writes a Lens-compatible copy with `0600` permissions under
`reports/<run-id>/` on the DANTE operator host. Kubeconfig content is never
streamed into logs. The file contains administrator credentials; do not commit
or share it.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip exporting the NICo MicroK8s kubeconfig |
| `sudo_password` | string | — | Optional sudo password for the MicroK8s host; defaults to ssh.password (secret) Environment alias: `NICO_SUDO_PASSWORD`. |
| `output_path` | string | `kubeconfig/nico-microk8s.yaml` | Lens-compatible kubeconfig path inside the current run report directory |

#### `deploy-nico-k3s`

Runs when `cluster_backend: k3s`. Installs the current host as a K3s server or
agent. An agent accepts a token file, never a raw token in workflow YAML. Use
`disable: [servicelb]` when MetalLB will be deployed.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip K3s installation |
| `role` | string | `server` | Install this host as a K3s server or agent |
| `server_url` | string | — | K3s server URL required for an agent |
| `token_file` | string | — | Local token file required for an agent; raw tokens are intentionally not accepted |
| `node_ip` | string | — | Node address advertised to the multi-host cluster |
| `version` | string | — | Optional pinned K3s version |
| `install_script_url` | string | `https://get.k3s.io` | K3s installer URL used when install_script_path is empty |
| `install_script_path` | string | — | Optional pre-downloaded K3s installer |
| `disable` | list of string | — | K3s packaged components to disable; use servicelb when MetalLB will be deployed |
| `use_sudo` | boolean | `true` | Use sudo for K3s installation |
| `kubeconfig_output` | string | — | Server-only destination for a copied K3s kubeconfig |

#### `configure-nico-registry-trust`

Runs when `cluster_backend: k3s`. Installs a K3s `registries.yaml` on the
current node. HTTP transport must be enabled explicitly and is intended only
for an isolated lab.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip K3s registry configuration |
| `endpoint` | string | — | Registry host and port without a URL scheme |
| `insecure` | boolean | `false` | Use explicit HTTP transport for an isolated lab registry |
| `ca_file` | string | — | Optional certificate-authority file trusted by K3s |
| `target_path` | string | `/etc/rancher/k3s/registries.yaml` | K3s registry configuration path on this node |
| `use_sudo` | boolean | `true` | Use sudo to install the K3s registry configuration |
| `restart_k3s` | boolean | `false` | Restart K3s after changing registry trust |

### Configuration Stages

#### `prepare-nico-lab-config`

Creates a detached Git worktree at `output_path` so the authoritative checkout
stays unchanged, then rewrites it for a non-high-availability lab: one
PostgreSQL and Vault replica (including single-pod Vault unseal and Raft
quorum), the schedulable-node preflight gate, the site identity, explicit L2
MetalLB pools with deterministic service VIPs, absolute `*.svc.cluster.local.`
service names, the architecture-specific Kea DHCP hook, and separate `admin`
and `oob` underlay networks from explicit CIDRs. Each lab network uses its
first host as the gateway and reserves the first five addresses; IPv6,
undersized, and overlapping ranges are rejected. These ranges are for
functional lab validation, not production network planning.

The generated Core site TOML keeps `allow_insecure_discovery = false` so normal
source-IP discovery validation remains enabled. With `dpf.enabled`, the stage
activates Core's DPF configuration and uses the `build-nico-images` DPF artifacts
unless the `dpf.*` overrides are set (supply all four overrides when using
prebuilt artifacts). Set `dpf.bfb_url` to select a published BlueField-3 boot image.

Set `rms.api_url` to connect Core to RMS deployed by the standalone
[`deploy-rms`](deploy-rms.md) task; HTTP
requires the explicit lab opt-in `rms.enforce_tls: false`. Keep
`NICO_SKIP_RMS: "true"` in `deploy-nico-prerequisites.environment` when DANTE
owns the separate RMS release.

NICo creates configuration-defined network segments only when it initializes
the site database, so the lab CIDRs must be correct before Core's first
deployment. The VM-backed workspaces use `lab_admin_cidr: 192.168.49.0/24` and
`lab_oob_cidr: 192.168.50.0/24`, with MetalLB on `192.168.176.0/24`.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo lab worktree generation |
| `source_path` | string | — | Path to the authoritative unified NVIDIA infra-controller checkout |
| `output_path` | string | — | Detached git worktree containing the explicit lab-only configuration |
| `replace_existing` | boolean | `false` | Replace output only when it is a registered worktree of source_path |
| `dpf` | object | — | DPF configuration; disabled by default |
| `dpf.enabled` | boolean | `true` | Enable NICo Core DPF provisioning and secure discovery in generated lab values; requires an installed DPF stack |
| `dpf.service_registry` | string | — | Registry/repository prefix reachable by DPU nodes; defaults to the DPF build result |
| `dpf.helm_repository` | string | — | OCI Helm repository reachable by DPF controllers; defaults to the DPF build result |
| `dpf.image_tag` | string | — | DPF service image tag; defaults to the DPF build result |
| `dpf.chart_version` | string | — | DPF service chart version; defaults to the DPF build result |
| `dpf.bfb_url` | string | — | Published DPU OS/BFB URL selected by NICo for BlueField-3 provisioning |
| `rms` | object | — | Optional separately deployed RMS connection; empty api_url preserves the source values |
| `rms.api_url` | string | — | Explicit HTTP(S) RMS service URL; empty preserves NICo chart defaults |
| `rms.enforce_tls` | boolean | `true` | Require HTTPS for RMS; false is an explicit isolated-lab opt-in |
| `site_name` | string | — | Lowercase site identifier written to NICo prerequisite values |
| `metallb_internal_range` | string | — | IPv4 CIDR or range for internal NICo service VIPs |
| `metallb_external_range` | string | — | IPv4 CIDR or range for external NICo service VIPs |
| `lab_admin_cidr` | string | `192.168.176.0/24` | Isolated IPv4 CIDR for the generated NICo admin network |
| `lab_oob_cidr` | string | `10.96.64.0/24` | Isolated IPv4 CIDR for the generated NICo OOB underlay network |
| `schedulable_nodes` | integer | `2` | Minimum schedulable nodes required by the generated lab preflight |
| `postgres_replicas` | integer | `1` | PostgreSQL replicas in the non-HA lab |
| `vault_replicas` | integer | `1` | Vault replicas in the non-HA lab |

#### `configure-nico`

Validates the (generated) checkout and publishes normalized values-file paths
for the prerequisites, Core, REST, Flow, site-agent, and MetalLB. Later stages
use these paths and the source path when their own fields are empty.

By default, Flow values are discovered at `helm/nico-flow/values.yaml`, with a
fallback to the legacy `helm/charts/nico-flow/values.yaml` layout. With the default
`require_all: true`, an explicit `flow_values_path` must exist and does not use that fallback. The full
DSX profile selects the standalone values and chart paths explicitly and
retains `require_all: true`.

Relative paths supplied in task YAML resolve against the workspace containing
the workflow YAML, before the NICo client receives them. For example, with
`/workspace/deploy-dsx-full.yaml`, `flow_values_path: values/flow.yaml` becomes
`/workspace/values/flow.yaml`. It is not appended to `source_path`. For remote
execution, the resulting path must exist on the SSH target. Use an absolute
target path, as the full DSX generator does, to keep the controller workspace
and remote checkout separate. An empty value still discovers Flow beneath
`source_path`.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo configuration discovery |
| `source_path` | string | — | Unified NICo checkout; relative YAML paths resolve from the workspace. Use an absolute target path for remote workflows. |
| `config_directory` | string | — | Site-specific NICo values directory; relative YAML paths resolve from the workspace. Empty selects `helm-prereqs/values` under `source_path`. |
| `flow_values_path` | string | Auto-discovered | Flow values file; relative YAML paths resolve from the workspace. Use an absolute target path for remote workflows. Empty selects the current layout under `source_path` with legacy fallback. |
| `require_all` | boolean | `true` | Require values files for prerequisites, Core, REST, Flow, site-agent, and MetalLB |

For a remote standalone Flow chart, keep discovery and installation aligned:

```yaml
tasks:
  deploy-nico:
    configure-nico:
      source_path: /home/operator/nico/dsx-lab/infra-controller-dante-lab
      flow_values_path: /home/operator/nico/dsx-lab/infra-controller-dante-lab/helm/nico-flow/values.yaml
      require_all: true
    deploy-nico-flow:
      chart_path: /home/operator/nico/dsx-lab/infra-controller-dante-lab/helm/nico-flow
```

### DPF and Prerequisite Stages

#### `prepare-nico-dpf`

`prepare-nico-dpf` binds the prepared runtime to the deployment configuration,
including per-service chart versions selected through `chart_registry`. Run it
after standalone VM builds and before deploying NICo core.

The DPF topology uses native mlx5 devices with direct ToR uplinks. Preparation
checks the existing VM daemon and `vm doctor`; `install-nico-vm-prereqs` owns
runtime installation and host policy. Preparation does not install native QEMU,
change AppArmor profiles, or restart the VM daemon. When reusing an existing
runtime, its client, daemon, host policy, and KVM access must already be ready.

Runs only with `dpf_lifecycle.enabled`. Consumes artifacts from
`build-nico-vm-images` and `build-nico-vm-runtime` for a ToR plus three host,
DPU, host BMC, and DPU BMC groups (13 VMs). Each pair shares native mlx5 and
board power devices. Preparation validates the artifact checksum receipt,
binds the workspace to the selected MicroK8s kubeconfig, exports the admin,
OOB, and fabric networks, and updates Core values with the modeled BF3 BFB
and service settings. Original values are retained under `dpf/runtime/backups`.
It does not build disks, helpers, containers, or charts. Missing artifacts fail
with an instruction to run the explicit build task.

The modeled resolver publishes API, PXE and NTP service names on the lab
networks. `carbide-ntp.forge` and `nico-ntp.forge` resolve to the published NICo
NTP service VIPs so DPU agents can advertise time servers through DHCP.
Preparation also sets the site's `ntp_servers` in Core values to the NTP
addresses that DHCP advertises. NICo configures those servers on each BMC
before it compares the BMC clock with its own.

The native flavor is `nico-local-doca-on-v1`, with stock HBN 3.4.0 and vendor
CNI. The ToR uses a `10.125.0.0/30` provisioning transit to the MicroK8s host.
Conflicting host routes are rejected. Artifact inputs must match the image
build; Kubernetes paths may be bound separately at deployment time.

The stock-RShim BMC image builds the checksum-pinned userspace RShim daemon
with the vendored DMA transport patch. Its source pin, patch, and C helpers
are staged into the image build context. Only DPU BMCs with a RShim host
attachment enable the guest SMMUv3 IOMMU. The daemon automatically selects DMA
when VFIO can safely own the device, otherwise retaining FIFO before a stream
starts; a failure during an active DMA stream aborts the upload. Console and
network traffic retain the TMFIFO path. Qualification must record the actual
selected transport; importing the patch alone does not establish DMA use or
an upload speed improvement. The genuine vendor BFB is unchanged.

Set `prepare-nico-dpf.dpf.dpu_boot_diagnostics: true` to enable stock-BFB
initramfs debug logging, a serial root debug shell, and early tracing from the
first installed-OS boot. The default is `false`: DANTE adds no diagnostic
kernel arguments, tracing services, or diagnostic initramfs rebuild. The
`deploy-nico` orchestrator passes this selection into its VM image build stage.
When building images separately, set `build-nico-vm-images.dpu_boot_diagnostics`
to the same value; preparation rejects mismatched artifacts. Changing the flag
requires preparing matching artifacts and a fresh DPU provisioning run; it does
not change running guests. This option requires ARM64 `stock-rshim` mode.

Merge this fragment into an existing deployment workspace to enable capture:

```yaml
tasks:
  deploy-nico:
    prepare-nico-dpf:
      dpf:
        dpu_boot_diagnostics: true
```

With diagnostics enabled, the post-install hook rebuilds the installed kernel initramfs with an
early block-event monitor, ordered before udev coldplug. The downloaded BFB
remains unchanged. Capture output is written to `/run/udev-block-events.log`;
retrieve it through the serial debug shell before rebooting if boot stalls.
The diagnostic initramfs also enables libblkid debug logging and attaches
`strace` to udev and its workers before coldplug, preserving udev's original
service security settings. Additional output is stored under the root-only
directory `/run/dante-udev-debug/`: `blkid.log`, `syscalls.log`,
`strace-status.log`, and `metadata.log`. The metadata records the boot's
clock relationship for correlating syscall and event timestamps. Tracing can
change race timing. Both capture services stop at switch-root; their output
is volatile. Initramfs rebuild or inclusion failures fail the install hook.

The stack allocates 32 GiB per worker and 12 GiB per DPU, plus BMC, ToR,
control-plane and build headroom. Workers use ordinary native KVM and the
workflow-installed firmware. This DPF enrollment profile does not enable the
standalone example's nested VMaaS virtualization. Preparation checks required
firmware paths before host configuration.

Use a dedicated lab site with admin `192.168.49.0/24`, OOB `192.168.50.0/24`,
and fabric `10.120.0.0/24`. The runtime user needs KVM access and passwordless sudo. The
stage enables MicroK8s Multus, the control-plane node label, and
bootstrap-token authentication when missing, and locks MicroK8s certificate
reissue; cleanup removes only what this runtime added.

DPF OCI chart sources require metadata-free SemVer tags: DPF fetches the raw
OCI tag, while Argo CD validates it as SemVer. For bundle versions containing
`+source`, use `pull-dsx-artifacts` to copy the published digest to a compatible
local tag such as `0.1.0-bundle-2.0.0-source.abc`, then select that version in
`chart_registry.charts`. This preserves the chart artifact without rebuilding it.
Preparation rejects `+` and `_` versions before deploying broken service sources.

The result records the workspace, asset directory and digest, stack path, PXE
image, `dpu_interface: nico-vm-oob`, and `dpu_cluster_vip: 192.168.50.232`,
which `deploy-nico-prerequisites` inherits. Build artifacts are cached under
`<working_directory>/dpf/cache` and survive DPF cleanup; changed inputs require
an explicit image build after DPF cleanup to replace the runtime. Dry-run records
archive staging and commands without building images, creating VMs, or
contacting Kubernetes.

The shared OVS CNI cache tag appends an input digest after any configured tag.
The digest covers the pinned vendor image, export/publish recipes, cache helper,
and ARM64 platform. Changed inputs select a new immutable reference and a
separate local artifact directory; older patched CNI caches are not reused.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | Skip DPF modeled-hardware preparation |
| `working_directory` | string | — | Remote VM workspace; defaults to install-nico-vm-prereqs results |
| `source_path` | string | — | Prepared NICo lab checkout; defaults to configure-nico or prepare-nico-lab-config results |
| `bmc.source_path` | string | — | Optional absolute remote simulator source directory; isolated copy, or exact local commit when revision is set. Excludes repository. |
| `bmc.repository` | string | Shared infra-controller repository | Optional simulator source repository; requires a full revision. |
| `bmc.revision` | string | `018bb3322d3c9cb58622e1cf01f0515e149f506e` without source_path | Full lowercase 40-character source commit for the shared BMC builder; independent of NICo control-plane source. |
| `kubeconfig_path` | string | — | Existing single-node MicroK8s kubeconfig on the VM host |
| `kubectl_path` | string | `/snap/microk8s/current/kubectl` | Remote kubectl executable |
| `dpf` | object | — | Modeled-DPU configuration; enabled by default |
| `dpf.enabled` | boolean | `true` | Prepare the three-host DPF lab for the MicroK8s control plane |
| `dpf.registry` | string | — | Existing plain-HTTP registry/repository prefix; defaults to the DPF image build result |
| `dpf.image_tag` | string | — | Published NICo and DPF image tag; defaults to the DPF image build result |
| `dpf.bridge_policy` | string | `reject` | Use `adopt-empty` only to claim existing unowned lab bridges with MTU 1500, no ports, and no global addresses; active or owned bridges are rejected. |
| `dpf.dpu_bmc` | mapping | omitted | Selects the [stock BlueField-3 DPU BMC](#stock-bluefield-3-dpu-bmc). `deploy-nico` passes this selection to its `build-nico-vm-images` stage, so set it here, under `prepare-nico-dpf`. It requires `dpf_lifecycle.enabled`. `deploy-nico` rejects a `build-nico-vm-images.dpu_bmc` that differs from it, and a selection made while the DPF stages are off. Supply matching settings for standalone image builds. |
| `dpf.dpu_memory_mib` | integer | `12288` | Memory per stock-BFB DPU in MiB; must be positive and match `build-nico-vm-images.dpu_memory_mib`. |
| `dpf.service_image_tag` | string | `dpf.image_tag` | DPF service container tag, independently of the NICo/PXE base image revision; use `v1` for internal services. |
| `dpf.chart_version` | string | — | Published DPF chart SemVer version; defaults to the DPF image build result. Must equal `build-nico-vm-images.chart_version`, which the VM artifacts record. |
| `dpf.scout_binary_path` | string | — | Remote ARM64 forge-scout binary; defaults to the source build result's target-arm64-local output |
| `dpf.pxe_artifact_base_image` | string | — | Base image for the modeled PXE artifacts; defaults to registry/nico:image_tag |
| `dpf.host_pxe_artifact_image` | string | — | Published x86 boot artifact image for x86 hosts; defaults to registry/boot-artifacts-x86_64:image_tag |
| `dpf.cni_artifacts_directory` | string | — | Optional remote validated OVS CNI package directory; exports the unchanged pinned vendor CNI image when omitted |
| `dpf.pod_cidr` | string | `10.1.0.0/16` | MicroK8s IPv4 pod network used by the scoped modeled-BMC Redfish routing rule |

#### `deploy-nico-prerequisites`

Runs the upstream prerequisites-only installer (`setup.sh --skip-core
--skip-rest`), preserving NICo's ordering for storage, PostgreSQL, MetalLB,
cert-manager, PKI, Vault, External Secrets, and NICo prerequisite resources.
With `dpf.enabled`, the DPF operator prerequisites are installed before
DPF-enabled Core and `NICO_SKIP_DPF` is set consistently. Set `manage: false`
when DSX already owns these services.

Helmfile chart downloads that return HTTP 429, 500, 502, 503, or 504 are retried
through a temporary Helm wrapper (`chart_download_attempts`,
`chart_download_retry_delay`); other errors fail immediately. On ARM64 hosts the
wrapper defaults to the native `ghcr.io/zalando/postgres-operator` image. Explicit
release values files take precedence over that fallback. Supply
secrets through the process environment or pre-created Kubernetes Secrets, not
`environment`.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo prerequisite deployment |
| `manage` | boolean | `true` | If false, treat prerequisites as DSX-managed and record reuse without changing them |
| `dpf` | object | — | DPF configuration; disabled by default |
| `dpf.enabled` | boolean | `true` | Install the DPF operator and prerequisites before deploying DPF-enabled Core |
| `dpf.dpu_interface` | string | — | Control-plane network interface where DPF keepalived configures the DPU cluster VIP |
| `dpf.dpu_cluster_vip` | string | — | Virtual IP used by DPUs to reach the NICo control plane |
| `source_path` | string | — | Path to the unified NVIDIA infra-controller checkout; may come from configure-nico |
| `environment` | map of string to string | — | Non-secret environment overrides passed to the upstream prerequisites installer |
| `extra_args` | list of string | — | Additional supported arguments passed to helm-prereqs/setup.sh |
| `releases` | map of release name to object | `{}` | Explicit operator values overrides; supported names are `metallb`, `postgres-operator`, `cert-manager`, `vault`, `external-secrets`, `argo-cd`, `kamaji`, `maintenance-operator`, `node-feature-discovery`, and `nico-prereqs` |
| `releases.<name>.values_files` | list of string | `[]` | Unique clean absolute paths on the SSH target; checked before installation and appended in order after built-in values for that release's install/upgrade |
| `chart_download_attempts` | integer | `3` | Maximum Helmfile chart download attempts for transient HTTP errors; 1 disables retries |
| `chart_download_retry_delay` | duration | `5s` | Base delay between chart download attempts, multiplied by the failed attempt number |

For example, select a previously published operator image through a values file
on the target host:

```yaml
tasks:
  deploy-nico:
    deploy-nico-prerequisites:
      releases:
        postgres-operator:
          values_files: [/srv/dante/postgres-operator-images.yaml]
```

The referenced file can contain the chart's normal image settings:

```yaml
image:
  registry: nvcr.io
  repository: your-org/your-team/postgres-operator
  tag: v1.15.1
```

Use each selected chart's supported pull-secret settings and provision its
namespace-local credentials before installing a private image. These overrides
preserve the source charts and versions. They do not rewrite raw Kubernetes
manifests, images embedded in generated resources, or the existing MicroK8s
installation. A chart coming from the configured registry does not imply its
runtime images also come from that registry.

### NICo Release Stages

The Core, REST, Flow, and site-agent stages share the Helm release parameters
(`manage` through `timeout_seconds`). `source_path` and `values_path` default to
the `configure-nico` result, and image settings default to the
`build-nico-images` result as described above.

#### `deploy-nico-core`

Creates the legacy `forge-system` compatibility namespace and installs or
upgrades the `nico` release from the checkout's `helm/` chart. Before Helm
starts Core, the stage waits for the Patroni primary to be routed by the
`nico-pg-cluster` Service and for `nico_system_nico` sessions to be writable.
After Helm completes, DANTE records a checksum of each release-owned Deployment's
mounted ConfigMaps on its pod template and waits for rollout readiness. Changed
configuration restarts the affected pods; unchanged checksums preserve them.
For a separate Core namespace, set `postgresql_cluster` and
`postgresql_database` explicitly.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip this NICo component deployment |
| `manage` | boolean | `true` | If false, reuse a DSX-managed release without changing it |
| `source_path` | string | — | Path to the unified NVIDIA infra-controller checkout; may come from configure-nico |
| `chart_path` | string | — | Optional chart path override |
| `values_path` | string | — | Optional site-specific Helm values path; may come from configure-nico |
| `release_name` | string | — | Optional Helm release name override |
| `namespace` | string | — | Optional Kubernetes namespace override |
| `version` | string | — | Optional Helm chart version constraint |
| `values` | map of string to any | — | Additional non-secret Helm values |
| `wait` | boolean | `true` | Wait for Kubernetes resources to become ready |
| `wait_jobs` | boolean | `true` | Wait for Helm hook jobs to complete |
| `timeout_seconds` | integer | `600` | Maximum Helm wait time in seconds |
| `postgresql_namespace` | string | `postgres` | Namespace of the Core PostgreSQL cluster |
| `postgresql_cluster` | string | — | PostgreSQL cluster to check; required for a separate Core namespace |
| `postgresql_database` | string | — | Core database to check; required for a separate Core namespace |

#### `deploy-nico-rest`

Prepares the REST CA and ClusterIssuer, reference PostgreSQL resources,
optional Keycloak, and Temporal TLS resources and namespaces, then installs the
`nico-rest` umbrella chart. PostgreSQL credentials from the prerequisite stack
are passed through a protected temporary values file.

When the matching `global.visualizer` proxies are enabled, the stage starts
supervised, loopback-only Kubernetes service forwards on the NICo host and
carries them over private DANTE SSH listeners, publishing `NICo REST API`,
`NICo Temporal UI`, and `NICo Keycloak` in the Visualizer **Links** section.
With `global.visualizer.nico_ui.development_auth.enabled`, it configures the
development service account's roles in Keycloak; the Visualizer keeps the
client secret and bearer token server-side. With NICo UI Kubernetes status
enabled, it also starts the restricted Kubernetes API proxy.
The authentication configuration reload waits for all REST API replicas using
the stage's `timeout_seconds` deadline, including replacement and shutdown of
the previous replicas.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip this NICo component deployment |
| `manage` | boolean | `true` | If false, reuse a DSX-managed release without changing it |
| `source_path` | string | — | Path to the unified NVIDIA infra-controller checkout; may come from configure-nico |
| `chart_path` | string | — | Optional chart path override |
| `values_path` | string | — | Optional site-specific Helm values path; may come from configure-nico |
| `release_name` | string | — | Optional Helm release name override |
| `namespace` | string | — | Optional Kubernetes namespace override |
| `version` | string | — | Optional Helm chart version constraint |
| `values` | map of string to any | — | Additional non-secret Helm values |
| `wait` | boolean | `true` | Wait for Kubernetes resources to become ready |
| `wait_jobs` | boolean | `true` | Wait for Helm hook jobs to complete |
| `timeout_seconds` | integer | `600` | Maximum wait for Helm readiness and the authentication configuration reload, per operation |
| `bootstrap_dependencies` | boolean | `true` | Install the REST CA, issuer, reference PostgreSQL, optional Keycloak, and Temporal before the REST chart |
| `keycloak_enabled` | boolean | `true` | Deploy the bundled reference Keycloak identity provider during REST bootstrap |
| `rest_service_namespace` | string | `nico-rest` | Kubernetes namespace containing the NICo REST API service exposed through the Visualizer |
| `rest_service_name` | string | `nico-rest-api` | Kubernetes Service name for the NICo REST API Visualizer forward |
| `rest_service_port` | integer | `8388` | Kubernetes Service port for the NICo REST API Visualizer forward |
| `temporal_service_namespace` | string | `temporal` | Kubernetes namespace containing the Temporal UI service |
| `temporal_service_name` | string | `temporal-web` | Kubernetes Service name for the Temporal UI Visualizer forward |
| `temporal_service_port` | integer | `8080` | Kubernetes Service port for the Temporal UI Visualizer forward |
| `keycloak_service_namespace` | string | `nico-rest` | Kubernetes namespace containing the reference Keycloak service |
| `keycloak_service_name` | string | `keycloak` | Kubernetes Service name for the Keycloak Visualizer forward |
| `keycloak_service_port` | integer | `8082` | Kubernetes Service port for the Keycloak Visualizer forward |

#### `deploy-nico-openapi`

Serves the NICo REST OpenAPI specification from a DANTE-owned Swagger UI
container bound to host loopback, and opens a private SSH forward so the UI is
served through the Visualizer at `global.visualizer.openapi_proxy.path`
(published as `NICo OpenAPI` in **Links**). Swagger UI runs in **Mock Mode**:
**Try it out** returns stateless fixtures derived from the specification and
never sends requests to NICo REST.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip serving the NICo OpenAPI specification |
| `source_path` | string | — | Remote unified infra-controller checkout containing the REST OpenAPI specification |
| `spec_path` | string | `rest-api/openapi/spec.yaml` | Absolute specification path or path relative to source_path |
| `container_name` | string | `dante-nico-openapi` | DANTE-owned Swagger UI container name on the remote NICo host |
| `image` | string | — | Version-and-digest-pinned Swagger UI image; defaults to the image pinned by DANTE for browser-mock compatibility |
| `remote_host` | string | `127.0.0.1` | Remote NICo host address where the Swagger container port is published |
| `remote_port` | integer | `8091` | Remote NICo host port published for Swagger UI |

#### `deploy-nico-flow`

Installs or upgrades the Flow release. Before Helm, it pre-applies the Flow and
Temporal client certificates and waits for the Flow PostgreSQL credentials.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip this NICo component deployment |
| `manage` | boolean | `true` | If false, reuse a DSX-managed release without changing it |
| `source_path` | string | — | Path to the unified NVIDIA infra-controller checkout; may come from configure-nico |
| `chart_path` | string | — | Optional chart path override |
| `values_path` | string | — | Optional site-specific Helm values path; may come from configure-nico |
| `release_name` | string | — | Optional Helm release name override |
| `namespace` | string | — | Optional Kubernetes namespace override |
| `version` | string | — | Optional Helm chart version constraint |
| `values` | map of string to any | — | Additional non-secret Helm values |
| `wait` | boolean | `true` | Wait for Kubernetes resources to become ready |
| `wait_jobs` | boolean | `true` | Wait for Helm hook jobs to complete |
| `timeout_seconds` | integer | `600` | Maximum Helm wait time in seconds |
| `prepare_dependencies` | boolean | `true` | Pre-apply Flow certificates and wait for Vault and PostgreSQL credentials |

#### `deploy-nico-site-agent`

Installs or upgrades the site-local agent after Core, REST, and Flow are
reachable. It reuses the prior site UUID or generates one, seeds the REST site
record, pre-applies the client certificate, and creates the per-site Temporal
namespace. For an additional site, set `prepare_dependencies: false`,
`site_uuid`, and `core_address`.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip this NICo component deployment |
| `manage` | boolean | `true` | If false, reuse a DSX-managed release without changing it |
| `source_path` | string | — | Path to the unified NVIDIA infra-controller checkout; may come from configure-nico |
| `chart_path` | string | — | Optional chart path override |
| `values_path` | string | — | Optional site-specific Helm values path; may come from configure-nico |
| `release_name` | string | — | Optional Helm release name override |
| `namespace` | string | — | Optional Kubernetes namespace override |
| `version` | string | — | Optional Helm chart version constraint |
| `values` | map of string to any | — | Additional non-secret Helm values |
| `wait` | boolean | `true` | Wait for Kubernetes resources to become ready |
| `wait_jobs` | boolean | `true` | Wait for Helm hook jobs to complete |
| `timeout_seconds` | integer | `600` | Maximum Helm wait time in seconds |
| `core_address` | string | — | Explicit Core gRPC host:port for a separately registered site; required outside the default nico-rest namespace |
| `prepare_dependencies` | boolean | `true` | Prepare the site record, NICo client certificate, and per-site Temporal namespace |
| `site_uuid` | string | — | Stable UUID for this NICo site; reuses the prior site-agent UUID or generates one when omitted |
| `site_name` | string | — | Site name used to seed the REST site record; defaults to siteName in helm-prereqs/values.yaml |
| `organization` | string | `ncx` | NICo organization used for the REST site record |
| `flow_enabled` | boolean | `true` | Enable the site-agent Flow gRPC integration |

### Simulator Stages

#### `register-nico-simulator-site`

Runs only with `simulator_site_lifecycle.enabled`. Creates a separate simulator
Site through the provider REST API, validated against the deployed OpenAPI
contract. Reruns reuse a site with the exact name and `deployment_id`;
unrelated same-name sites and `protected_site_ids` are rejected. Site creation
normally returns `Pending`; pair a dedicated site agent with its own Core
before enrollment. Supply `api_client_secret` in a private workspace file.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | Skip simulator site registration |
| `source_path` | string | — | Local NICo source checkout containing the deployed REST OpenAPI contract |
| `site_name` | string | — | Exact name of the separate simulator site |
| `deployment_id` | string | — | Stable deployment ownership identifier retained across reruns |
| `protected_site_ids` | list of string | — | Existing site UUIDs that this workflow must never adopt |
| `api_base_url` | string | — | NICo REST origin, without the API route |
| `api_token_url` | string | — | OAuth2 client-credentials token endpoint |
| `api_client_id` | string | — | Provider service-account client ID |
| `api_client_secret` | string | — | Provider service-account client secret (secret) |
| `organization` | string | — | NICo organization |
| `timeout_seconds` | integer | `120` | Overall registration deadline |

#### `import-nico-expected-inventory`

Runs only with `simulator_site_lifecycle.enabled`. Reconciles a JSON manifest
of `expected-machine`, `expected-rack`, `expected-switch`, and
`expected-power-shelf` records through the site-scoped Expected Resource APIs.
All entries and API routes are validated before writing; each write is read
back; reruns resume from current API state. Records are never deleted, and
protected sites never receive inventory. `site_id` defaults to the
`register-nico-simulator-site` result. `inventory_file` defaults to the preceding
`prepare-nico-simulator-inventory` task result. Relative `inventory_file` paths resolve
against the workspace; the manifest is limited to 32 MiB and 20000 entries.
Expected records describe intended equipment only; import does not prove
discovery or readiness.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `machine_batch_size` | integer | `100` | Use the Expected Machine batch API for new machines, 1 to 100; zero uses individual writes |
| `concurrency` | integer | `8` | Concurrent independent REST reconciliations, 1 to 32; racks finish before devices |
| `request_timeout_seconds` | integer | `120` | Per-request deadline for synchronous NICo workflows |
| `skip` | boolean | `false` | Skip expected inventory import |
| `source_path` | string | — | Local NICo checkout containing the deployed REST OpenAPI contract |
| `inventory_file` | string | Prepare-inventory result | JSON inventory manifest containing site-scoped ExpectedResourceSpec records |
| `site_id` | string | — | Target site UUID; defaults to register-nico-simulator-site result |
| `protected_site_ids` | list of string | — | Site UUIDs that must never receive this inventory |
| `api_base_url` | string | — | NICo REST origin, without the API route |
| `api_token_url` | string | — | OAuth2 token endpoint |
| `api_client_id` | string | — | Provider service-account client ID |
| `api_client_secret` | string | — | Provider service-account client secret (secret) |
| `organization` | string | — | NICo organization |
| `timeout_seconds` | integer | `900` | Overall import deadline |

### VM Lifecycle Stages

#### `install-nico-vm-prereqs`

Runs with `vm_lifecycle` (before `prepare-nico-dpf` when DPF is enabled).
Installs the VM runtime and image-build dependencies with apt (x86 and ARM
QEMU, QEMU user emulation, iPXE, OVMF/AAVMF, the AArch64 cross compiler,
Skopeo, and supporting tools), Packer from HashiCorp's apt repository, and the
`vm` executable at `<working_directory>/bin/vm` (never `/usr/local/bin`). By
default the executable is the DANTE-container-bundled artifact for the target
architecture; the `*_vm_binary_*` fields are development overrides (set at
most one).

The host must provide `/dev/kvm` and `/dev/vhost-vsock`; if the target is a
VM, enable nested virtualization first. Otherwise set `vm_lifecycle: false`.
The SSH user needs passwordless sudo or a protected sudo password. The stage
installs DANTE-owned AppArmor and udev rules, grants KVM and vhost-vsock
access, enables user lingering, starts the per-user `vm-daemon.service` (pinned
to one homogeneous CPU class on ARM64), and finishes with `vm doctor`. Package,
`kvm` group, and lingering ownership markers let `uninstall-nico-vm-prereqs`
remove only what DANTE added.

The host scripts that later stages run support Python 3.10.12 or later, so an
Ubuntu 22.04 host needs current `jammy-updates` packages (Ubuntu 22.04.0 ships
3.10.4, which lacks the `tarfile` extraction filters). Python 3.10 has no
`tomllib`, so the stage also installs `python3-tomli`, which the DPF scripts
use in its place.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo VM prerequisite installation |
| `mode` | string | `install` | `existing` applies host policy to the installed `working_directory/bin/vm` and validates its running daemon, without package installation or builds. Requires passwordless sudo and rejects binary/source overrides. |
| `working_directory` | string | — | Absolute remote directory that owns the vm executable, embedded stack assets, build outputs, and runtime state |
| `local_vm_binary_path` | string | — | Optional controller-local vm executable overriding the DANTE-container-bundled binary; configure only one override source |
| `remote_vm_binary_path` | string | — | Optional existing remote vm executable overriding the DANTE-container-bundled binary; configure only one override source |
| `vm_source_revision` | string | — | Full 40-character commit SHA from `https://github.com/dsx-ai-factory/vmctl.git`. In install mode DANTE fetches and verifies this commit, builds `./cmd/vm` on the target, and installs the result at `working_directory/bin/vm` for the client and user daemon. Select only one binary or source override. The host needs Git, Go and access to the public source and Go dependencies. |
| `remote_vm_source_path` | string | — | Optional remote vm source checkout overriding the DANTE-container-bundled binary; configure only one override source |
| `vm_binary_sha256` | string | — | Optional expected SHA-256 digest verified after staging or building the workspace-local vm executable |
| `runtime_user_id` | integer | `0` | Non-root UID granted KVM and vhost-vsock access; zero selects the SSH user UID |
| `sudo_password` | string | — | Optional sudo password for apt and host-policy changes; defaults to ssh.password (secret) Environment alias: `NICO_VM_SUDO_PASSWORD`. |

#### `deploy-nico-vms`

Activate the prepared DPF topology: three managed hosts, three DPU targets,
six BMCs, and one ToR. DPF installs the official BFB through RShim and owns
DPU provisioning and services. Reruns preserve enrolled disks and controller-owned
power state; final verification runs after provisioning.

| Parameter | Default | Description |
| --- | --- | --- |
| `skip` | `false` | Skip DPF VM deployment |
| `working_directory` | `unset` | Prepared DPF VM working directory |
| `dpf` | `unset` | DPF VM deployment settings |

| Parameter | Default | Description |
| --- | --- | --- |
| `dpf.control_plane_only` | `false` | Reconcile the API endpoint and certificate without operating on VMs. |
| `dpf.discovery_retry_seconds` | `0` | Preserve the retry interval, or set at least 300 seconds. |
| `dpf.host_memory_mib` | `0` | Preserve host RAM, or set at least 4096 MiB. |
| `dpf.widen_metallb_asn` | `false` | Declare the installed MetalLB BGPPeer ASN fields as int64 before creating the lab peer. Needed when Kubernetes 1.35 or later rejects the int32 bounds of MetalLB 0.15 and earlier. |

#### `exercise-nico-machine-flow`

Register the DPF Expected Machines, wait for their Core links, and observe
DPF-controlled provisioning followed by host readiness. `register_only` stops
after registration and Core linkage.

The modeled DPF flow installs admin PXE return routes before its longer service
verification. After routing and DPF verification pass, a host still in Core's
`HostInitializing/WaitingForDiscovery` state may receive one NICo-managed retry
if its current firmware log ends in the UEFI shell after an HTTP boot failure.
The retry is fenced durably per VM identity before the power request; a resume
does not replay an uncertain request. Hosts that have booted an OS or progressed
past initial discovery are preserved. FRR lock recovery waits for BGP startup
with bounded retries before continuing gateway configuration.

| Parameter | Default | Description |
| --- | --- | --- |
| `skip` | `false` | If true, skip the live NICo Machine flow |
| `working_directory` | `unset` | Remote NICo VM workspace; may come from deploy-nico-vms |
| `source_path` | `unset` | Unified NICo checkout used to validate the deployed OpenAPI contract |
| `site_name` | `nico-local-dns-lab` | Exact NICo Site name that owns the VM-backed machines |
| `api_base_url` | `unset` | Optional NICo REST base URL; defaults to the private Visualizer REST forward |
| `api_token_url` | `unset` | Optional Keycloak token URL; defaults to the private Visualizer Keycloak forward |
| `api_token_host` | `unset` | HTTP Host for the forwarded Keycloak token request; must match REST externalBaseURL. Defaults to the normalized Visualizer Keycloak tunnel host and port when NICo UI development auth is enabled, otherwise keycloak.nico-rest:8082 |
| `api_client_id` | `unset` | Optional provider-admin service-account client ID; defaults to NICo UI development auth |
| `api_client_secret` | `unset` | Optional provider-admin service-account secret; defaults to NICo UI development auth |
| `api_organization` | `unset` | NICo organization used in REST paths; defaults to the NICo UI organization |
| `api_insecure_skip_verify` | `false` | Allow an explicitly trusted lab endpoint with a self-signed TLS certificate |
| `default_bmc_username` | `root` | Factory BMC username registered on the disposable NICo VM Expected Machines |
| `site_root_password` | `nico-local-rotated` | Site-wide BMC rotation target for the disposable VM lab |
| `uefi_password` | `nico-local-uefi` | Non-empty host and DPU UEFI defaults required by Site Explorer in the disposable VM lab |
| `default_bmc_password` | `factory_password` | Factory BMC password registered on the disposable NICo VM Expected Machines |
| `dpu_factory_bmc_password` | `0penBmc` | DPU factory password supplied to Forge for Core-owned ingestion and password rotation |
| `register_only` | `false` | Stop after Expected Machine creation or reuse and direct Core linkage without DPU rearming, REST association, power, or validation |
| `poll_interval_seconds` | `5` | Seconds between task-owned NICo and VM observations |
| `discovery_timeout_seconds` | `900` | Maximum seconds to wait for BMC DHCP inventory and credential reconciliation, session initialization, Site registration, direct Core linkage, REST Expected Machine association, and host readiness |


#### `validate-nico-hardware`

Runs only with `hardware_validation: true`. Measures TCP reachability for BMC,
Redfish, DHCP, PXE, or DPU-facing endpoints. Reachability is not a claim of
complete machine lifecycle validation.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo hardware-network validation |
| `checks` | list of objects | — | Hardware-facing TCP endpoints that must be reachable from the DANTE host |
| `checks[].name` | string | — | Descriptive name for the BMC, Redfish, DHCP, PXE, or DPU endpoint |
| `checks[].address` | string | — | TCP host and port to probe |
| `checks[].timeout_seconds` | integer | `5` | Connection timeout for this endpoint |

#### `diagnose-nico`

Always runs. Performs read-only inspection over SSH and streams host, Docker,
registry, MicroK8s, Kubernetes, Helm, pod-description, and container-log state
into the report. Its structured inventory records the infra-controller
revision, Kubernetes version, Helm releases, image IDs, and SHA-256 hashes of
selected configuration files. Secret contents, Helm values, and credentials are
never printed.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo Kubernetes diagnostics |
| `source_path` | string | — | Unified infra-controller checkout used to record the deployed source revision; may come from configure-nico |
| `config_paths` | list of string | — | Configuration files hashed into the deployment inventory; defaults to configure-nico values paths |
| `namespaces` | list of string | — | Namespaces whose resources, pod descriptions, and logs are captured |
| `tail_lines` | integer | `-1` | Maximum current and previous log lines captured per container; -1 captures all available lines |
| `follow_seconds` | integer | `15` | Seconds to follow live stdout and stderr from every current Kubernetes pod after the snapshot |
| `registry_name` | string | `nico-registry` | Remote local registry container to inspect |

#### `validate-nico`

Always runs. Runs NICo's `helm-prereqs/health-check.sh` when a checkout is
available and checks namespace stability and exact workload and Service
readiness. When `namespaces` or `resources` are omitted, DANTE applies its
default gates for the Core, REST, Keycloak, Flow, Temporal, PostgreSQL, Vault,
cert-manager, External Secrets, MetalLB, and local-path-storage workloads;
supplying any entry replaces the complete default list. After readiness passes,
`api_validation_mode: probe` requests `api_url`, and `lifecycle` runs the
authenticated read-only NICo API suite, creating temporary REST and Keycloak
forwards when needed. Bearer tokens and client secrets are never recorded.

The read-only suite requires registered sites, Expected Machines, and discovered
machines, including the configured minimum machine count and matching machine
detail. Instance types, allocations, instances, and VPCs may be empty after a
fresh deployment. Their collection endpoints must still return valid successful
responses. Allocation, instance, and VPC detail reads run when resources exist;
otherwise they are explicitly recorded as skipped. Validation creates no tenant
workloads. Empty collection evidence does not certify resource detail coverage.

For DPF labs, preparation expects exactly one hardware-health HTTP probe in the
NICo source's `helm-prereqs/health-check.sh`. A probe of the service root is
changed to `/livez`; a probe of `/livez` or `/metrics` is left as is. When the lab
explicitly uses a plaintext RMS URL, the upstream validator calls the read-only
RMS `GetVersion` RPC from the NICo API pod and requires gRPC status 0. TLS
deployments retain the RMS certificate check. The RMS database credential
check applies to both transports in the RMS namespace.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo validation |
| `fail_on_error` | boolean | `true` | Return a task error when a required NICo health gate fails |
| `source_path` | string | — | Unified NICo checkout; may come from configure-nico |
| `run_upstream_health_check` | boolean | `true` | Run helm-prereqs/health-check.sh when a NICo source path is available |
| `stability_seconds` | integer | `30` | Seconds between readiness samples; pod counts and restart totals must remain unchanged |
| `namespaces` | list of objects | — | Namespace health gates; specifying any entries replaces the complete default namespace list |
| `namespaces[].name` | string | — | Kubernetes namespace to inspect |
| `namespaces[].required` | boolean | `true` | Fail validation when this namespace has no pods or cannot be queried |
| `resources` | list of objects | — | Exact unified-runtime workload and Service readiness gates; specifying any entries replaces the complete default resource list |
| `resources[].component` | string | — | NICo component reported when this resource fails |
| `resources[].kind` | string | — | Kubernetes resource kind: Deployment, StatefulSet, DaemonSet, or Service |
| `resources[].namespace` | string | — | Kubernetes namespace containing the resource |
| `resources[].name` | string | — | Kubernetes resource name |
| `resources[].required` | boolean | `true` | Fail validation when the resource is absent or unready |
| `resources[].require_endpoints` | boolean | `true` | For Services, require at least one ready EndpointSlice or Endpoints address |
| `api_validation_mode` | string | `disabled` | API validation mode: disabled, probe, or lifecycle; lifecycle runs the authenticated read-only NICo API suite after readiness passes |
| `api_url` | string | — | Complete NICo readiness or API URL requested in probe mode |
| `api_expected_status` | integer | `200` | Required HTTP response status in probe mode |
| `api_timeout_seconds` | integer | `15` | HTTP request timeout for API validation |
| `api_insecure_skip_verify` | boolean | `false` | Allow an explicitly trusted lab endpoint with a self-signed TLS certificate |
| `api_base_url` | string | — | Optional NICo REST base URL; lifecycle mode defaults to the configured private Visualizer REST forward |
| `api_token_url` | string | — | Optional Keycloak token URL; lifecycle mode defaults to the configured private Visualizer Keycloak forward |
| `api_client_id` | string | — | Optional read-only validation service-account client ID; defaults to global.visualizer.nico_ui.development_auth.client_id |
| `api_client_secret` | string | — | Optional read-only validation service-account secret; defaults to the server-only NICo UI development secret (secret) Environment alias: `NICO_LIFECYCLE_CLIENT_SECRET`. |
| `api_organization` | string | — | NICo organization used in authenticated read-only API paths; defaults to the embedded NICo UI organization |
| `environment_type` | string | `simulator` | Validation environment classification: simulator, physical, or mock |
| `expected_machine_count` | integer | `1` | Minimum discovered-machine collection size required by the read-only API suite |

#### `analyze-nico-run`

Always runs. Writes a portable `analysis/` bundle for the Visualizer Analysis
tab: `manifest.json`, `bundle-check.json`, `run-summary.json`,
`run-summary.html`, the authoritative `nico-lifecycle-evidence.json`, a
sanitized task-log snapshot, and optionally `telemetry/metrics.json` and
`analysis/system/` host, Docker, GPU, network, and MicroK8s command output.
Lifecycle areas the run could not prove are recorded as `not_exercised` or
`not_evaluated`. Redaction and the final secret scan cannot be disabled.

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `skip` | boolean | `false` | If true, skip NICo lifecycle analysis generation |
| `title` | string | `NICo Full Lifecycle Run Analysis` | Title displayed in the Visualizer Analysis tab |
| `output_dir` | string | — | Analysis output directory; defaults to the analysis directory beside the active engine report |
| `include_system_snapshot` | boolean | `true` | Capture a read-only system snapshot from the remote NICo host |
| `include_system_artifacts` | boolean | `true` | Capture detailed host, Docker, GPU, network, and MicroK8s command output from the remote NICo host |
| `include_metrics` | boolean | `true` | Export the in-process DANTE metrics snapshot into the portable analysis bundle |
| `registry_name` | string | `nico-registry` | Registry container included in the system snapshot |

## Example

Generate a DPF workspace with three managed hosts and the official BFB:

```bash
python3 src/skills/dsx/generate-nico-microk8s-workspace/scripts/generate_workspace.py   --workspace-name nico-workspace-1   --target-host nico-host-1   --ssh-key-path /home/operator/.ssh/id_ed25519   --output /home/operator/nico-workspace-1
```

The generated YAML enables DPF and VM lifecycle stages and configures the
Visualizer and report paths. Prepare the target's existing MicroK8s cluster
and configure source pins as described in the
[workspace guide](https://github.com/NVIDIA/dante/blob/main/orchestration/docs/examples/dsx/NICO_MICROK8S_WORKSPACE.md).

Run the configured deployment:

```bash
dante execute --workspace /home/operator/nico-workspace-1 --config dante-deploy-nico-microk8s.yaml --workflow deploy-nico-microk8s
```

The complete configuration is in
[`dante-nico-dpf.yaml`](https://github.com/NVIDIA/dante/blob/main/orchestration/docs/examples/dsx/dante-nico-dpf.yaml).

## Output

The task records one result, `deploy-nico`, with one field per stage, keyed by
the same names as the stage blocks (for example `build-nico-images` or
`deploy-nico-vms`). Repeated invocations in the same workflow retain earlier
outputs for stages that are skipped, not selected, or not reached; a stage that
produces a new result replaces its previous output. A stage field is empty
until that stage produces a result. Each stage result is the same structure
the former standalone task produced, as summarized in the stage descriptions
above. A separate run needs explicit stage inputs unless it restores the
earlier workflow results from a checkpoint.

`destroy-nico` reads this result when both tasks run in the same DANTE process,
for example to delete only the Expected Machines that
`exercise-nico-machine-flow` created and to include deployment evidence in its
run analysis.

In `dry-run` mode, each stage records its intended commands and a planned
result through the internal clients without changing the host or cluster.

## Optional source-build stages

`deploy-nico` can build VM artifacts and deploy RMS/StratumSIM inside one
invocation. All four stages are disabled by default. Existing standalone
tasks remain available for independent workflows.

| Stage | Position | Additional parameter | Default | Other parameters |
| --- | --- | --- | --- | --- |
| `build-nico-vm-images` | After `install-nico-vm-prereqs`, before DPF preparation | `enabled` (boolean) | `false` | [All VM image-build parameters](build-nico-vm-images.md) |
| `build-nico-vm-runtime` | After VM image builds, before DPF preparation | `enabled` (boolean) | `false` | [All runtime-build parameters](build-nico-vm-runtime.md) |
| `deploy-rms` | After cluster prerequisites, before NICo releases | `enabled` (boolean) | `false` | [All RMS parameters](deploy-rms.md) |
| `deploy-stratum-sim` | After RMS, before NICo releases | `enabled` (boolean) | `false` | [All StratumSIM parameters](deploy-stratum-sim.md) |

VM build stages require `dpf_lifecycle.enabled: true` and `vm_lifecycle: true`.
Each uses its own configuration; `local: false` selects the configured SSH
host and interprets paths there. Both VM stages must use the prepared VM
workspace. The RMS/StratumSIM stages use explicit image settings when supplied,
otherwise they consume `build-nico-simulator-images` results from earlier in
the same invocation. The services retain their existing `skip` settings.

Results are recorded under `deploy-nico` with the corresponding stage names.
A stage failure stops subsequent deployment stages; existing diagnostic and
analysis stages still follow their configured skip settings. Resume restarts
the task from its first enabled stage, without a special partial-success mode.

For example, given a configured DPF deployment and prepared source checkout:

```yaml
tasks:
  deploy-nico:
    dpf_lifecycle: {enabled: true}
    vm_lifecycle: true
    build-nico-vm-images:
      enabled: true
      local: false
      working_directory: /home/lab/nico/vm
      source_path: /home/lab/nico/infra-controller
      vm_binary_path: /home/lab/nico/vm/bin/vm
      scout_binary_path: /home/lab/nico/infra-controller/target-arm64-local/aarch64-unknown-linux-gnu/release/forge-scout
      registry: nvcr.io/0494871591892252/devtech-core
      image_tag: 956544eb66ab86b60df9452d9ec649a711f82304
      image_registry:
        repository: nvcr.io/0494871591892252/devtech-core
    build-nico-vm-runtime:
      enabled: true
      local: false
      working_directory: /home/lab/nico/vm
      image_registry:
        repository: nvcr.io/0494871591892252/devtech-core
workflows:
  deploy:
    - deploy-nico
```


### Factory BMC credentials

For the modeled Dell/BlueField lab, onboarding registers host and DPU factory
defaults using Forge's factory-credential types. NICo Core authenticates with
those defaults, rotates each BMC to the configured site credential, and records
the resulting per-MAC root credential. Onboarding does not pre-populate that
per-MAC store with factory passwords: Core treats a populated entry as an
already-ingested BMC. Authentication and persistent self-signed certificates
remain enabled throughout discovery.

### Stock BlueField-3 DPU BMC

To use the vendor DPU BMC in the DPF VM stack, set the following fields under
`prepare-nico-dpf.dpf`. A standalone `build-nico-vm-images` accepts the same
`dpu_bmc` mapping. Omit the mapping to use the existing BMC simulator.

The selection takes effect only in the DPF lifecycle: `deploy-nico` needs
`dpf_lifecycle.enabled: true`, and `vm_lifecycle: true` to build and start the
VMs. It stops at configuration time when `dpu_bmc` is set while the DPF stages
are off, or when `build-nico-vm-images.dpu_bmc` inside `deploy-nico` differs
from `prepare-nico-dpf.dpf.dpu_bmc`, because either would start the BMC
simulator instead. A mapping with neither `firmware` nor `rshim_image` selects
the simulator. Stock BMC options require both fields.

```yaml
dpu_bmc:
  firmware: /srv/firmware/bf3-bmc-fw.fwpkg
  rshim_image: "<USB-capable RShim device repository>@sha256:<digest>"
  vmctl_library_revision: "26b623dda122ff8298502df5f36c9d456ddc2333"
  large_writes: false
  enable_proxy: false
```

Supply BF-26.04-8 as the vendor firmware package or its 64 MiB boot flash
image on the build host. To extract the package from the NVIDIA Debian archive,
use `dpkg-deb -x bf3-bmc-fw-signed_4.15.0_all.deb firmware` and select
`firmware/lib/firmware/mellanox/bmc/bf3-bmc-fw.fwpkg`.
[NVIDIA DOCA 3.4.0 package](https://linux.mellanox.com/public/repo/doca/3.4.0/ubuntu24.04/dpu-arm64/bf3-bmc-fw-signed_4.15.0_all.deb)

The build checks SHA-256, restores erased flash padding, and uses mkfs.jffs2 (mtd-utils),
qemu-img, and Packer to prepare a separate 128 MiB writable flash disk for
each BMC. The writable flash seeds the U-Boot management MAC and enables the
vendor RShim service on first boot. Install `mtd-utils` on the stock firmware build host.
The bundled vmctl lacks the required board and I²C target support. Select a
`vm_source_revision` or supply a vmctl binary that supports the
`bluefield3-bmc` board, custom I²C targets and USB RShim attachment.
For source builds, install the Go version declared in the selected commit's
`go.mod`, or use Go 1.21+ with automatic toolchain downloads enabled.
The stock firmware VM omits the simulator's `power_target` link, so a BMC
power request has no simulator-backed path to switch the paired DPU VM on or off. Each DPU receives its own BMC,
writable disk and paired USB RShim endpoint on its existing management network.
Omit `dpu_bmc.vmctl_library_revision` to use the SHA-256-verified archive for
the commit shown above. To use another revision, supply its full 40-character
lowercase commit SHA. The build fetches that commit with Git and uses its
`devices/bluefield-fru` directory.
The BMC's `DPU_SYS_IMAGE` firmware inventory entry carries a system image GUID formed from the DPU's PF0 MAC, as on
a BlueField-3 (`0300` after the first six hexadecimal digits). NICo reads the PF0 MAC back from it to pair the DPU with
its host.
Stock firmware starts at its build date and has no clock source of its own in
the lab. It takes its time from the site's `ntp_servers`, which preparation sets
to the NICo NTP service addresses; they must be reachable from the OOB network.

With stock firmware, DPF pods connect directly to the DPU BMC Redfish endpoint by default. Set `dpu_bmc.enable_proxy: true` to route those requests through the host compatibility proxy. Deployments that omit `dpu_bmc` keep the proxy enabled for the simulated BMC. The registry proxies run in both modes. Without the proxy, activation starts no host compatibility service, and `deploy-nico-vms` neither requires nor updates one; it removes the topology setting that an earlier deployment of the same working directory with the proxy left for that service.

The stock daemon uses an 8 KiB boot FIFO. Setting `large_writes: true` also
requires squashfs-tools on the build host and a RShim device package supporting
`usb_boot_fifo_kib`. It installs the patched daemon in the writable overlay and
sets that device parameter to 128 KiB. The overlay also batches Redfish HTTP
and HTTPS BFB downloads into 128 KiB writes to the RShim boot device.
