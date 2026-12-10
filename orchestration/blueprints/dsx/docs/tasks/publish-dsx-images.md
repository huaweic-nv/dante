<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# publish-dsx-images

## Synopsis

Resolve the DSX/NICo source-image catalog, build missing images and publish them
to a shared registry for later Dante test runs. This workflow runs directly on
a Linux builder. It does not deploy a NICo cluster or run the test lifecycles.

The default destination is `nvcr.io/0494871591892252/devtech-core`. NVCR rejects
another directory level below its team namespace, so images use flat names such
as `nico`, `mono-settings`, `rms-api` and `dante-local-run`. Image names come
from their original build recipes; catalog keys remain stable for configuration.

Run `images-publish-all` to publish every concrete source version selected by
the checked-in DSX/NICo workflows. It runs the base catalog, the real NICo CI
source profile, and the additional RMS release profile in separate build
directories. `images-inventory-all` resolves their combined references without
accessing a registry. Generated disk-dependent artifacts still need the explicit
inputs described below.

The consolidated bundle workflow imports private Launch Layer and Stratum
images from NGC and builds missing public-source images. Its native workers
check the selected private seeds for both AMD64 and ARM64 before publishing
image groups. Missing or invalid seeds fail the bundle; private GitLab source
builds are performed separately with the procedure below.

## Parameters

| Parameter | Default | Description |
| --- | --- | --- |
| `ngc.api_key` | unset | NGC API key used for automatic NVCR authentication on the local or remote image builder. Empty uses the existing NGC environment aliases or Docker authentication. |
| `global.image_registry.repository` | unset | Base repository inherited by DSX/NICo tasks. |
| `global.image_registry.tag` | unset | Optional common tag; omit to retain each image's known version. |
| `global.image_registry.images` | empty | Per-image defaults keyed by catalog name. |
| `image_registry.repository` | inherit global | Publication task base repository override. |
| `image_registry.tag` | inherit global | Common publication tag override. |
| `image_registry.images.<key>.repository` | inherit task/global | Optional base repository override for one image. |
| `image_registry.images.<key>.path` | Original image name | Image repository name relative to the base repository; see the key-to-name mapping below. |
| `image_registry.images.<key>.tag` | known version, then `0.0.1` | Explicit version for one image. |
| `inventory_only` | `false` | Resolve and report the catalog without publishing images. |
| `fail_fast` | `false` | Stop after the first failed image group. The batch command also stops later profiles when the failing profile enables this option. Completed publications and failure reports are retained. |
| `platform` | `linux/arm64` | Native builder platform. Individual image targets are reported separately in the inventory. |
| `single_platform` | `false` | Build runnable catalog containers only for the selected native platform. Used by each consolidated bundle worker before their outputs are joined into verified AMD64/ARM64 indexes; ARM DPU data payloads retain their target architecture. |
| `work_dir` | `/var/tmp/dante-dsx-images` | Builder checkout and working directory. |
| `dante_source_path` | workspace selection | Dante repository root for embedded test builds. The example resolves `../../../..` relative to its workspace. |
| `chart_registry` | Global setting | Optional pristine chart cache used by the NICo DPF build; see [publish-dsx-charts](publish-dsx-charts.md). |
| `groups` | all groups | Select `launch-layer`, `exchange`, `nico`, `simulators`, `rms-tests`, or `vm-support`. |
| `sources.<name>.repository` | task source defaults | Git URL override for a source checkout. |
| `sources.<name>.revision` | task source defaults | Source revision override. Source names: `launch-layer`, `exchange`, `nico`, `nico-vm-bmc`, `stratum`, `rms`, `rms-tests`, `stratum-tests`. |
| `staging_registry` | `127.0.0.1:5000/dsx-build` | Builder-local registry used by upstream image builds. |
| `nico_target` | `images-all` | NICo upstream build scope. |
| `nico_tag` | NICo source revision | Tag for NICo service and boot images. |
| `builder_name` | `dante-dsx-images` | Dedicated NICo Buildx builder. |
| `reuse_builder` | `false` | Reuse an existing Buildx builder without recreating it. Configure its native nodes, registry access and DNS before publication. Useful when building both architectures on native ARM64/amd64 workers. |
| `packaging_builder_name` | unset | Optional existing Buildx builder used only for machine-validation runner/config and boot-artifact packaging. The example selects `default` to keep large artifacts on the local Docker daemon. Empty uses `builder_name` for all builds. |
| `bfb_kernel_version` | unset | Explicit NVIDIA 64K kernel ABI for the physical BFB ARM Scout and loader profiles; requires `nico_target: images-all` and `include_dpf: false`. Empty preserves upstream kernel selection. |
| `include_dpf` | `true` | Include NICo DPF images. |
| `include_pxe` | `false` | Include generated PXE containers when the required artifact inputs are provided. |
| `include_dpf_pxe` | `false` | Include generated modeled-DPF static and firmware images. The DPF PXE builder itself is included with DPF support. |
| `dpu_image_path` | unset | Existing DPU qcow2 used to build PXE artifacts. |
| `pxe_artifact_base_image` | unset | Pinned base image used for generated PXE artifacts. |
| `dpf_pxe_base_image` | unset | Pinned base image for generated modeled-DPF static PXE contents. |
| `dpf_host_pxe_image` | unset | Pinned x86 boot-artifact image required by modeled-DPF static PXE builds on amd64. |
| `dpf_scout_binary_path` | NICo build output | Prebuilt ARM64 Scout binary; defaults to the pinned NICo checkout's `target-arm64-local/aarch64-unknown-linux-gnu/release/forge-scout`. |
| `dpf_dpu_vmi_path` | unset | Existing flattened DPU `.vmi` export, including its manifest and `disk.qcow2` layer. |
| `dpf_host_vmi_path` | unset | Optional flattened host `.vmi` export included in the modeled-DPF firmware image. |
| `bazel_path` | `bazel` | Bazel executable compatible with the pinned simulator sources. |
| `jobs` | `16` | Parallel jobs for native simulator builds. |
| `timeout_seconds` | `28800` | Client build budget per image group. Supported clients limit commands; others check the deadline after operations. Use the Actions job timeout to bound the complete run. |

## Image selection

The inventory workflow is the authoritative list for the selected sources and
options. The source-built application families include:

| Family | Image keys |
| --- | --- |
| Launch Layer CSC | `mono-settings`, `mono-tenant-mgmt`, `mono-vpc`, `mono-sg`, `mono-compute-api`, `mono-events`, `mono-events-monitor` |
| Launch Layer DH/VMaaS | `mono-inventory`, `mono-baremetal-instance-controller`, `mono-shard-allocation`, `mono-compute-provisioning`, `mono-vpc-shard`, `mono-virtual-instance-controller`, `mono-vm-image-controller`, `mono-vm-images`, `mono-sg-shard` |
| Exchange | `auth-callout` |
| NICo services | `nico`, `nico-rest-api`, `nico-rest-workflow`, `nico-rest-site-manager`, `nico-rest-site-agent`, `nico-rest-db`, `nico-rest-cert-manager`, `nico-flow`, `nico-psm`, `nico-nsm`, `nico-mcp` |
| NICo base images | `nico-buildcontainer-arm64`, `nico-buildcontainer-amd64`, `nico-runtime-container-arm64`, `nico-runtime-container-amd64` (both architectures with `images-all`; native architecture with `images`) |
| NICo boot/simulation | `machine-validation`, `machine-validation-runner`, `boot-artifacts-x86_64`, `nico-pxe-builder`, `nico-fleet-network`; the physical BFB profile (`include_dpf: false`) also selects `boot-artifacts-aarch64`, `nico-bfb-builder`, and `nico-bfb-arm64-builder` |
| NICo DPF | `nico-dpf-forge-dpu-agent`, `nico-dpf-forge-dhcp-server`, `nico-dpf-carbide-fmds`, `nico-dpf-otelcol-contrib`, `nico-dpf-transceiver-exporter`, `nico-dpf-build-artifacts`, `nico-dpf-arm64-builder` |
| Simulators/RMS | `stratumsim`, `stratumsim-rust-builder`, `rms` |
| RMS tests | `rms-test-service`, `rms-test-device-environment`, `rms-test-runner` |
| VM support | `nico-vm-arm64-builder`, `nico-vm-arm64-binaries`, `nico-vm-bmc-mock`, `nico-vm-forge-dpu-agent`, `nico-vm-forge-dhcp-server`, `nico-vm-otelcol-contrib`, `nico-vm-router`, `nico-vm-socks`, `nico-vm-pxe-builder` |
| DPF runtime support | `nico-dpf-bmc-mock`, `nico-dpf-ovs-cni`, `nico-dpf-pxe-builder` |
| Generated VM/DPF artifacts | `nico-vm-pxe-artifacts` with `include_pxe`; `nico-dpf-pxe-static` and `nico-dpf-pxe-artifacts` with `include_dpf_pxe` |

Catalog keys identify task roles and do not always equal image repository names.
Most service keys retain their names, including the genuine upstream `mono-`
and `nico-` prefixes. The following mappings preserve the original image names:

| Catalog key | Default image name |
| --- | --- |
| `stratumsim` | `stratumsim-<architecture>` |
| `rms` | `rms-api` |
| `rms-test-runner` | `dante-local-run` |
| `nico-buildcontainer-<architecture>` | `nico-buildcontainer` (architecture stays in the tag) |
| `nico-runtime-container-<architecture>` | `nico-runtime-container` (architecture stays in the tag) |
| `nico-dpf-forge-dpu-agent`, `nico-vm-forge-dpu-agent` | `forge-dpu-agent` |
| `nico-dpf-forge-dhcp-server`, `nico-vm-forge-dhcp-server` | `forge-dhcp-server` |
| `nico-dpf-otelcol-contrib`, `nico-vm-otelcol-contrib` | `otelcol-contrib` |
| `nico-dpf-carbide-fmds`, `nico-dpf-transceiver-exporter` | `carbide-fmds`, `transceiver-exporter` |
| `nico-pxe-builder` | `carbide-pxe-builder` |
| `nico-dpf-arm64-builder`, `nico-bfb-arm64-builder`, `nico-vm-arm64-builder` | `build-artifacts-container-cross-aarch64` |
| `nico-bfb-builder`, `nico-dpf-build-artifacts` | `bfb-builder`, `build-artifacts` |
| `nico-vm-arm64-binaries` | `arm64-binaries` |
| `nico-vm-bmc-mock`, `nico-dpf-bmc-mock` | `bmc-mock` |
| `nico-vm-router`, `nico-vm-socks` | `nico-local-router`, `nico-local-socks` |
| `nico-vm-pxe-builder`, `nico-dpf-pxe-builder` | `nico-local-pxe-builder` |
| `nico-vm-pxe-artifacts` | `nico-local-pxe-artifacts` |
| `nico-dpf-ovs-cni` | `nico-local-ovs-cni` |
| `nico-dpf-pxe-static`, `nico-dpf-pxe-artifacts` | `nvmetal-carbide` |

Variants sharing one image name retain distinct tags. In particular, the VM PXE
builder uses `nico-local-<architecture>-trixie-v1` and the DPF PXE builder uses
`nico-local`. Generated DPF static and final images use the respective
`nico-local-pxe-static-inputs<digest>` and
`nico-local-pxe-artifacts-inputs<digest>` tags. Keep any common or per-image tag
overrides distinct across different recipes sharing a repository name.

Optional PXE support adds `nico-vm-pxe-artifacts`;
generated artifact tags include a digest of their inputs. Inspect
`images-inventory` for the selected references. Third-party
dependencies, such as PostgreSQL, NATS, KubeVirt and vendor firmware, retain
their existing upstream image settings.

The generated artifact types are available to the catalog but excluded from
the default publication until their inputs are selected. VM PXE artifacts need
an existing DPU qcow2 and a pinned base containing the ARM64 boot artifacts.
DPF static artifacts need a pinned NICo source checkout, its ARM64 Scout binary,
and an explicit base image; amd64 builds also need an x86 host-PXE image. DPF
firmware artifacts additionally need a flattened DPU `.vmi` export and may
include a flattened host `.vmi`. A `.vmi` is a tar archive with `manifest.json`
and its referenced `layers/<digest>/disk.qcow2`, not a raw qcow2 file.

Selecting a generated profile without its required inputs is an incomplete
publication. Generated static/firmware tags include an input digest; the
publisher does not assign different disk contents to a generic `0.0.1` tag.

The optional physical BFB profile uses `include_dpf: false` together with
`nico_target: images-all`. It adds `boot-artifacts-aarch64` and omits the modeled
DPF support images. Its vendor BFB downloads are separate from the modeled-DPF
publication. The all-source workflow includes this profile for the real CI source.

The CI source profile pins `bfb_kernel_version: 6.8.0-1064-nvidia-64k`, which
is compatible with its NVIDIA driver `580.126.16`. The moving upstream HWE
kernel otherwise selects a newer kernel with an incompatible driver API. This
setting overrides only the two ARM Scout and loader mkosi configurations through
generated build inputs; the pinned source checkout remains unchanged. The
`boot-artifacts-aarch64` cache tag gains `-kernel-6.8.0-1064-nvidia-64k`.
Changing this version changes that one cache reference; compiler, service, x86
boot and upstream staging tags remain unchanged. Explicit common or per-image
tag overrides still take precedence, so keep those aligned with the kernel input.

Known tags are retained. Launch Layer and Exchange use their configured source
release; NICo uses its existing build tag; RMS, StratumSIM and the RMS test source
images retain their revision-derived tags. The VM BMC image also uses its own
source revision's first 12 characters. Images without a known version use
`0.0.1`. Per-image overrides take precedence over task settings and global
defaults. Keep the publication and test workspace selections aligned.
The Stratum Rust builder uses `<source-sha12>-<architecture>` because the
compiler container itself is native to its build host.

The all-source workflows cover these concrete consumer selections:

| Publication profile | Consumer and versions |
| --- | --- |
| Base catalog | Full-stack example: NICo `b2a72e643609a8c188d06fb31ee2781c638d6bf8`, RMS `5db9c6b3c3805a8549920111c097358d67b4c2c4`, plus the other pinned sources below. |
| CI NICo | Real NICo Actions: `https://github.com/dsx-ai-factory/infra-controller.git` at `956544eb66ab86b60df9452d9ec649a711f82304`, with `images-all`, DPF disabled. Its source-specific VM compiler/binary/runtime images use `956544eb66ab`. This covers the canonical VM profile and native service-only CI. |
| RMS release | Standalone MicroK8s RMS example: `dsx-ai-factory/nv-rms` at `9a8549cfb32297bbcfe2ade7a5bed5d9396acbdb`. Other simulator references are reused. |

The CI NICo pin predates the ARM-only Make targets. Its generated canonical
workspace therefore selects the supported `images-all` target while preserving
the source revision and image tags. Self-target CI keeps `images` because it
does not deploy VM boot or machine-validation artifacts.
The generator also selects the same reviewed kernel for the canonical CI pin.
Other revisions and the native service-only profile keep the upstream kernel
default. For a physical `images-all` workspace, `--bfb-kernel-version VERSION`
selects another explicit NVIDIA 64K kernel ABI; passing an empty value restores
upstream selection. Keep this field identical in publication and consumer YAML.

Operator placeholders and the fake revisions in dry-run fixtures are not build
inputs. A customized workspace with another source pin retains its own cache tag
and builds that version on a miss. Add the same source selection to a publication
profile to prepopulate it.

Changing the NICo source also requires matching per-image tag overrides for
`nico-vm-arm64-builder`, `nico-vm-arm64-binaries`, `nico-vm-forge-dpu-agent`,
`nico-vm-forge-dhcp-server`, and `nico-vm-otelcol-contrib` in both publication and
consuming test YAML. These containers include source-specific inputs or binaries.
The base `b2a72e` profile retains its first-publication `0.0.1` tags; the generator
and CI source profile explicitly isolate the `956544` variants. Source-independent
VM support images and the separately pinned BMC image are shared.

The example pins every source used by the catalog:

| Source key | Repository | Revision |
| --- | --- | --- |
| `launch-layer` | `https://github.com/dsx-ai-factory/nvicp.git` | `v1.1.0-rc.11` |
| `exchange` | `https://github.com/NVIDIA/dsx-exchange.git` | `v2.9.0` |
| `nico` | `https://github.com/NVIDIA/infra-controller.git` | `b2a72e643609a8c188d06fb31ee2781c638d6bf8` |
| `nico-vm-bmc` | `https://github.com/dsx-ai-factory/infra-controller.git` | `018bb3322d3c9cb58622e1cf01f0515e149f506e` |
| `stratum` | `https://github.com/NVIDIA/infrasim.git` | `7e3296a19ec584055b52c52e4f5ea60454ee4361` |
| `rms` | `https://github.com/dsx-ai-factory/nv-rms.git` | `5db9c6b3c3805a8549920111c097358d67b4c2c4` |
| `rms-tests` | `https://github.com/dsx-ai-factory/nv-rms.git` | `9a8549cfb32297bbcfe2ade7a5bed5d9396acbdb` |
| `stratum-tests` | `https://github.com/NVIDIA/infrasim.git` | `e3828b16616eb15270125352fe16756a0d1f0ee9` |

The VM BMC source is separate because the public NICo revision does not contain
the BMC image recipe consumed by the VM lifecycle. Test workspaces select the
same source and cache tag:

```yaml
global:
  image_registry:
    repository: nvcr.io/0494871591892252/devtech-core
    images:
      nico-vm-bmc-mock:
        tag: 018bb3322d3c
tasks:
  deploy-nico:
    deploy-nico-vms:
      bmc_source_repository: https://github.com/dsx-ai-factory/infra-controller.git
      bmc_source_revision: 018bb3322d3c9cb58622e1cf01f0515e149f506e
```

When changing that source revision, update the matching per-image tag in the
test workspace as well. The publisher derives its default BMC tag from
`sources.nico-vm-bmc.revision`.

## Builder prerequisites

Inventory requires only the Go-built batch command and the YAML workspace. For
publication, prepare the self-hosted runner before starting the workflow:

| Requirement | Preparation and checks |
| --- | --- |
| Linux and disk | Use an Ubuntu/Debian builder with enough space for Rust targets, Bazel caches, checkouts and Docker layers. `platform` must match its native architecture. Check both the `work_dir` filesystem and Docker's data filesystem. |
| Docker, Buildx and Skopeo | The runner account must pass `docker info` and `docker buildx version` without an interactive sudo prompt. Install Skopeo to validate and copy multi-platform manifests. Permit privileged build containers for mkosi. Register cross-architecture binfmt support before building the full catalog; VM BMC and x86 boot-artifact userspace are amd64 while DPF and VM service images are arm64. |
| Source access | Configure Git authentication and SSH host trust for every source above. Private GitLab uses SSH port **12051**. The publisher recursively initializes NICo's pinned mkosi and iPXE submodules. |
| Registry access | Authenticate the same account running the builder to the destination and any private base-image registries. Provide outbound access to Docker Hub, package mirrors and Rust/Go/Bazel dependency registries. |
| Common tools | Install Git, GNU Make, Bash, GNU coreutils (`timeout`), Python 3, and Go matching `src/dante/go.mod`. |
| Launch Layer | Install Buck2 at the version pinned by the selected source's `scripts/buck2/install-buck2.sh`. The pinned `v1.1.0-rc.11` source uses Buck2 image targets; permit its toolchain and base-image downloads. |
| NICo DPF | Install Helm 3 with OCI support and binutils (`strings`). DPF builds Rust binaries in the source-defined Docker compiler image. |
| DPF OVS CNI | Install `jq`, ripgrep (`rg`), GNU `sha256sum` and a native C compiler for Go race tests. The source-linked CNI requires Go 1.26.7, selected by the embedded source's toolchain directive; permit Go's automatic toolchain download or preinstall that version. |
| NICo boot artifacts | The cached native PXE/BFB compilers supply Rust, cargo-make, mkosi dependencies and cross-compilers; host Rust is unnecessary. Physical BFB builds selected with `include_dpf: false` require privileged native compiler containers, the local Docker socket, and outbound access to the pinned BFB, HBN and Ubuntu package downloads. |
| StratumSIM | Install `mold` and a `bazel` command that selects the pinned checkout's `.bazelversion` (Bazelisk is suitable). The simulator client verifies the Bazel version before building. Private dependencies in containerized source fallback additionally require the caller's authorized SSH agent and existing `known_hosts`; only that agent socket and host trust are forwarded. |
| Optional generated PXE images | Supply an existing `dpu_image_path` qcow2 and a pinned `pxe_artifact_base_image`, then set `include_pxe: true`. These artifacts are not created by the default image publication workflow. |

The Actions job installs Go and Python, checks the common builder prerequisites,
and preserves source-specific build errors in its reports. It does not install
system packages, configure Docker privileges, register binfmt handlers, or
provision Git credentials. The source-specific checks also run when a cache
miss requires compilation.

The pinned public NVIDIA OVS CNI base is pulled with an isolated anonymous Docker
configuration. Some organization-scoped NVCR keys deny access to this public
repository. Publishing the derived `nico-dpf-ovs-cni` image continues to use the
builder's authenticated Docker configuration; its base digest and source-archive
checksum remain pinned.

Stratum's Bazel subprocess likewise uses an isolated anonymous Docker
configuration for its pinned public NVCR base images. Its source checkout and
image publication keep the normal Git and Docker credentials. An additional
Bazel wrapper for this credential separation is unnecessary.

NICo source builds use Python 3 to create a temporary Docker configuration that
reads public NVIDIA bases anonymously while retaining credentials for other
registries. Cache pulls and publication retain the normal NVCR credentials.
This isolation applies when the staging registry is on a different hostname,
as in the default local staging registry. If `staging_registry` itself uses
`nvcr.io`, its credentials must also be able to read NVIDIA's public bases.

## Architecture selection

`platform` selects the native builder; individual inventory entries retain their
actual target architecture. The DPF and VM DPU services and binary artifacts are
ARM64, while VM BMC and `machine-validation-runner` are amd64. Compiler images
(`nico-pxe-builder`, `nico-bfb-builder`, `nico-bfb-arm64-builder`, `nico-dpf-arm64-builder`, `nico-dpf-pxe-builder`, `nico-vm-arm64-builder`, and
`nico-vm-pxe-builder`) run on the native builder even when they produce ARM64
binaries. `images-all` also publishes both architecture-specific NICo base images.

The example publication uses an ARM64 builder. Native compiler tags cannot be
reused on an amd64 builder unless the original tag already separates native
architectures, as the VM PXE builder does. Select a separate base repository for
an amd64 publication, or give native compiler variants distinct tags in both
publication and consuming test YAML. For the base NICo source profile:

```yaml
global:
  image_registry:
    repository: nvcr.io/0494871591892252/devtech-core
    images:
      nico-pxe-builder: {tag: b2a72e643609a8c188d06fb31ee2781c638d6bf8-amd64}
      nico-dpf-arm64-builder: {tag: b2a72e643609a8c188d06fb31ee2781c638d6bf8-amd64}
      nico-dpf-pxe-builder: {tag: nico-local-amd64}
      nico-vm-arm64-builder: {tag: 0.0.1-amd64}
```

For the physical CI profile, apply equivalent native architecture suffixes to
`nico-bfb-builder` and `nico-bfb-arm64-builder`, retaining that profile's source
revision in their tags.
Apply the same separation to any single-platform application images published
for both architectures. A cached image with the wrong platform is an error;
changing `platform` does not overwrite its existing tag. This also applies to
the Actions workflow: select a base repository prepared for the chosen platform,
or configure the per-image overrides in its publication template.

For multi-platform NICo builds, prepare a Buildx builder with native ARM64 and
amd64 nodes. The tested Rust builds crashed under QEMU amd64 emulation on ARM,
so the complete publication should use native workers for both architectures.
Configure node connectivity, staging-registry access and DNS before starting.
Other native build steps still run on the host selected by `platform`.

Machine-validation and boot-artifact packaging can use a separate existing
builder through `packaging_builder_name`. The five upstream packaging recipes
copy existing payloads; the machine-validation config recipes also run `tar`
and `cp`. Selecting the local `default` builder avoids sending large archives
to a remote compiler worker and then pushing them back to the local staging
registry. The requested image platforms and source inputs remain unchanged.
The packaging builder must already support those platforms and reach the
staging registry; on an ARM host, AMD64 config packaging needs registered x86
binfmt support. Dante does not create or reconfigure this builder. Rust, Go,
PXE compiler and mkosi builds keep their existing builder selection.

To use that builder with the CLI, set these values in its workspace YAML before
running the batch command:

```yaml
tasks:
  publish-dsx-images:
    builder_name: dante-dsx-images
    reuse_builder: true
    packaging_builder_name: default
```

The task and standalone example default `reuse_builder` to `false` for creating
a dedicated builder. The Actions dispatch defaults it to `true` and exposes
`builder_name`, checks that the selected builder bootstraps before publication,
and preserves its prepared nodes. Set the dispatch input to `false` only when
the workflow should create its dedicated builder.
The example and Actions dispatch select `packaging_builder_name: default` for
local artifact packaging. The API default is empty; an empty Actions input
also keeps packaging on the main builder. Actions validates a nonempty packaging
builder with `docker buildx inspect --bootstrap` before publication.

## Run

### Seed private images for bundles

Use `ci/dsx-publication/publish-private-images.sh` on one native Linux AMD64
host and one native Linux ARM64 host, with the same selected publisher checkout.
Both hosts need authorized private GitLab access on SSH port 12051, Docker,
NGC read/write access, and at least 150 GiB free on the workspace and Docker
filesystems. The wrapper accepts these arguments:

| Argument | Meaning |
| --- | --- |
| `SOURCE_DIRECTORY` | Publisher checkout with the source pins to seed; select the same commit on both hosts and for the bundle. |
| `NGC_REPOSITORY` | Bundle destination in `nvcr.io/organization/team` form. |

Install Go matching `src/dante/go.mod` and Python 3.12, then prepare the
remaining dependencies from the tooling checkout. The installer supports
Ubuntu 24.04:

```bash
bash ci/dsx-publication/install-prerequisites.sh images
python3.12 -m venv /tmp/dante-private-images-venv
source /tmp/dante-private-images-venv/bin/activate
python3 -m pip install PyYAML==6.0.3
```

Provide `DSX_NVCR_KEY` through your normal secret mechanism. Use an existing
authorized SSH identity/agent and trusted host keys, or set `DSX_BUILD_SSH_KEY`
and `DSX_BUILD_KNOWN_HOSTS`. Run this on each host, replacing `"$PWD"` with the
absolute publisher source path when it differs from the tooling checkout:

```bash
bash ci/dsx-publication/publish-private-images.sh "$PWD" \
  nvcr.io/0494871591892252/devtech-core
```

The wrapper selects the host's native architecture and publishes the
`launch-layer`, `simulators` and `rms-tests` groups. The current source catalog
requires 19 private images per architecture: 16 Launch Layer services, the
Stratum runtime and Rust builder, and the RMS test device environment. Public
companion images in those groups may also build. No charts, VM artifacts, or
complete bundle are published by this command.

Private seed tags use the `prebuilt-v1` source/recipe contract. They encode the
source identity and architecture independently of the bundling Dante commit,
and must retain their original digest. A recipe change with unchanged source
selection requires a reviewed bump to `CONTRACT_VERSION` in
`ci/dsx-publication/private-images.py` and new seeds on both architectures;
do not overwrite the existing tags.

The printed reports directory is retained on success and failure.
`image-publication.json` describes the current host's result, and
`private-image-requirements.json` lists seed references for both architectures.
Scoped credentials and disposable build directories are removed on exit.
The internal inventory tag `private-images` does not publish or reserve a
complete bundle tag. After both seed publications succeed, the normal bundle
workflow imports and verifies their immutable digests without private source
access or a source-build fallback.

### Publish the standalone catalog

Start from `docs/examples/dsx/images/dante.yaml`, review the source revisions and
run on the Linux Docker builder with private Git access. Source builds also
need upstream toolchains, base-image credentials and sufficient free disk.
Build the batch command from the repository root; it needs no frontend assets:

```bash
(cd src/dante && go build -o /tmp/dante-dsx-images ./scripts/publish_dsx_images)
/tmp/dante-dsx-images --workspace docs/examples/dsx/images --workflow images-inventory-all
```

Set your key in the selected workspace's `dante.yaml`, then publish. The same
field authenticates DSX/NICo test builders when they pull or build cached images:

```yaml
ngc:
  api_key: "YOUR_NGC_API_KEY"
```

```bash
/tmp/dante-dsx-images --workspace docs/examples/dsx/images --workflow images-publish-all
```

The builder receives the key through Docker's standard input. Inventory and
dry-run do not log in. Leave `ngc.api_key` empty to use `DANTE_NGC_API_KEY`,
`NGC_CLI_API_KEY`, or `NGC_PERSONAL_API_KEY` (in that order), or existing Docker
authentication. A nonempty YAML value takes precedence over these environment
variables. Custom registry hosts use their own Docker credentials; the NGC key
is sent only to `nvcr.io`. Keep credential-bearing workspace files private;
`dante render` reproduces supplied configuration values. Runtime credentials are
excluded from publication reports.

The separate `login_dsx_registry` helper still accepts `DSX_NVCR_KEY` for CI
login with `--password-stdin`. It supports preparing Docker authentication
before starting the batch command.

The batch entrypoint loads the same YAML and calls the same publication package
as the Dante task. It exits when the result is recorded without starting a
Visualizer, so `global.block_on_exit: always` remains available for interactive
Dante runs. With Dante and its frontend assets already built,
`just dante-dsx-images-inventory` and `just dante-dsx-images-publish` run those
workflows interactively and leave the Visualizer available afterward.

The manually dispatched **Dante DSX image publication** GitHub workflow uses
this batch entrypoint with the same configuration. Select a self-hosted Linux
runner with source access, choose `images-inventory-all` or `images-publish-all`, and
configure the optional `DSX_NVCR_KEY` repository secret unless the runner is
already authenticated. The secret is available only to the login step; builds
use Docker's stored credentials.

For a single profile, choose `images-publish`, `images-publish-ci-nico`, or
`images-publish-rms-release`; matching inventory workflows are also available.

The batch command writes its combined result to
`<workspace>/reports/image-publication.json`, including failed or incomplete
publication results, and returns a failing exit status if any profile fails.
Before any profile runs, it replaces an earlier aggregate report with an
incomplete result containing the selected workflow and ordered profile IDs,
work directories, groups and configured source revisions. An interruption
during publication cannot leave a previous successful result looking current.
By default, multi-profile runs continue independent profiles after a build failure, write
individual reports as `image-publication-01.json`, `-02.json`, and `-03.json`, and
deduplicate exact image references in the combined report. Verified images remain
available even if another profile fails.
Set `fail_fast: true` on the publication task to stop after a failed group, or
pass `--fail-fast` to the batch command to enable this behavior for every profile.
Later groups are reported as `skipped`; the failing profile and combined report
remain incomplete, and later profiles are not started. Inventory and dry-run
still report the full selected catalog.
During a real build, the catalog also atomically updates
`<work_dir>/publication.json` before work starts, while groups are publishing,
after each group, and at completion. The all-source workflow uses `base`,
`ci-nico`, and `rms-release` build subdirectories. GitHub Actions uploads the
per-profile and combined JSON reports as artifacts; build output remains in
the Actions job logs. Inventory and dry-run modes do not create the build workspace.

Generated PXE inventory entries have `input_derived: true`, an empty reference
and status `awaiting-build-inputs` until their input artifacts are available.
The builder replaces those entries with the actual image references whose tags
include the input digest.

## Test workflows and failure behavior

The DSX/NICo workflow YAML files expose `global.image_registry`. Their image
preparation steps check the shared registry before building missing images.
NICo still publishes/imports the selected images into its deployment-local
registry, preserving its Helm and VM image references.

A definite missing manifest permits a source build. Authentication and network
failures remain errors. Registry hits must match the requested platform.
Source fallback still requires the source checkout/revision and build tools.
Successful publications remain available if another image later fails; rerun
the workflow to continue using those images. Launch Layer, Exchange and VMaaS
DH image preparation also reconciles the owned `dante-dsx-registry` Kubernetes
pull secret from `ngc.api_key` before Helm when using NVCR cache images.
An explicit `image_build.pull_secret` remains caller-managed. Existing upstream
Launch Layer secrets retain their separate credentials; other workloads that
pull directly from NVCR still need Kubernetes image-pull credentials configured.

The full-stack examples seed the existing Exchange Vault credentials and private
chart repository after Vault bootstrap and before `deploy-event-bus` waits for
its pods. That upstream access remains a separate prerequisite from access to
the shared image repository. Before `deploy-event-bus`, run
`bootstrap-event-bus-vault` to configure Vault PKI and Kubernetes authentication,
then seed the Exchange credentials, generate NKeys, and run
`apply-event-bus-jetstream-crds`. During deployment, Dante installs Vault Secrets
Operator, waits for its VaultAuth and VaultStaticSecret CRDs, and reconciles the
VaultAuth and TLS certificates before the dependent resource and NATS releases.
The later `apply-event-bus-cert-resources` task is safe to repeat. Cert-manager
and the initialized NICo Vault must already be available. The Launch Layer CSC
sequence seeds its database passwords with `seed-csc-db-credentials` before
`apply-csc-resources` waits for their VaultStaticSecret mirrors.

For a local dry run, use a validation copy with `global.exec_mode: dry-run`,
`global.block_on_exit: always`, Visualizer enabled and `tofu.iac_directory` set
to the absolute repository `iac` directory.
