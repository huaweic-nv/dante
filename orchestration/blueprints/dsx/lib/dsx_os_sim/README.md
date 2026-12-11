<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# DSX OS simulator: dsx-site assets and client

This package stages the DSX OS simulator's site (dsx-site) on one arm64 host
over SSH and runs its stages as root. The site has these parts:

- Common Services and Data Hall Services.
- Two data hall units with DPF-managed BlueField-3 DPUs.
- The VMaaS worker.
- One InfraSim rack and the DS9 racks.

The tasks `deploy-dsx-site`, `validate-dsx-site`, `validate-dsx-site-host` and
`destroy-dsx-site` use the `Client` in `client.go`. The shared host settings
are `types.Site` in `types/config.go`.

## Asset layout

`Archive()` makes one deterministic `tar.gz` and its SHA-256. The archive has
these trees:

| Archive path | Source | Contents |
| --- | --- | --- |
| `dsx-site.sh`, `catalog.sh`, `validate-host.sh` | `assets/` | Stage runner, artifact catalog, host check |
| `host-container/` | `assets/host-container/` | `Containerfile` and `host-container.sh` for host container mode |
| `site/` | `assets/site/` | Simulator scripts, patches, package locks, image locks, stack YAML, `rack-sim/`, `ds9/`, `nvke/` (csc-host on the NVKE node OS) |
| `dante/nico-local/` | `pkg/dsx/nico_vm` (`NICoLocalAssets()`) | DANTE's in-tree nico-local tree: the BMC runtime and the `vm-bmc-mock` adapter |

The archive gives mode `0755` to `*.sh`, `*.py` and extension-less files that
start with `#!` or are ELF files. All other files get mode `0644`. Go sources
in `assets/site` are stored as `*.go.txt` and `go.mod.txt`, so the DANTE
module does not build them. The archive restores their names.

`Stage()` extracts the archive to `<work_dir>/assets/<sha256>` and writes the
inputs to `<work_dir>/inputs` with mode `0400`. An asset directory with a
`.complete` marker is not extracted again. The inputs directory is made again
on each run, so a removed input does not stay on the host. Each `dsx-site.sh`
run points `<work_dir>/dsx-site/assets` at the `site` directory of its staged
archive. Tools that run site scripts after the bring-up use this stable path.

| Input file | Written when |
| --- | --- |
| `redfish-password` | `redfish_password` is set |
| `tpm-ca-key`, `tpm-ca-cert` | `tpm_ca_key_file` or `tpm_ca_cert_file` is set; DANTE reads the local file |
| `git-token` | `git_token` is set |
| `stratum-git-token` | `stratum_git_token` is set |
| `registry-auth.json` | `registry`, `registry_user` and `registry_token` are all set |

## Stock firmware on DPU BMCs

`stock_dpu_bmc.units` names the DPF units (`dhs`, `dh`, `dh2`, `dh3`) whose DPU
BMC runs the vendor BF-26.04-8 firmware on vmctl's BlueField-3 BMC board
instead of the simulated BMC. The task documentation of `deploy-dsx-site`
describes the setting and what the site does for such a unit.

The stock units report UEFI `4.15.0-19-g37c6f5adb2` and BSP `4.15.0.13977` for
their DPU by default, the versions of the BFB the site installs. Set
`stock_dpu_bmc.uefi_version` and `stock_dpu_bmc.bsp_version` for a BFB that
expects other values. The settings are for one deploy: a deploy with other
`stock_dpu_bmc` settings than the site was built with stops and asks for
`destroy-dsx-site` first, as a deploy with another VM source does.

The stock units' entries in the role manifests are written by the same
`attach_unit` as the `nico-local-dpf` stack's (`stock_dpu_bmc.py`), through
`stock-dpu-bmc-roles.py`. The FRU device that answers the firmware's inventory
is vmctl-library's `bluefield-fru`, built from the site's VM source, so
`vmctl_library_revision` must name a commit that has it. The device reports
the DPU's two uplink MACs and the MAC of its own OOB interface, which NICo
requires before it lets the DPU's agent register.

## Stages

`dsx-site.sh STAGE [STAGE...]` runs each stage in order. `all`, or no
argument, runs these stages:

1. `baremetal_host`
2. `host_prerequisites`
3. `credentials`
4. `source`
5. `tools_and_runtime`
6. `baremetal_el2`
7. `native_el2`
8. `images`
9. `dante_topology_images`
10. `tpm_ca`
11. `topology`
12. `rack`
13. `ds9`
14. `acceptance`

Some stages write a marker keyed by the asset digest. These stages skip their
work on a later run with the same digest. `markers/vm-source` records the vmctl
and vmctl-library commits (no record means the pins). Before a stage other than
`health` and `destroy`, a run with other commits removes these markers, of
every digest, and `bringup-complete`. It stops instead while guests of the simulator
run. This includes a DANTE update that changes a pin after a run recorded the
previous pins. `acceptance` writes the `bringup-complete`
marker.

Two stages are not part of `all`:

- `health` runs the site health checks. It fails when `bringup-complete` is
  missing. It repeats the rack and DS9 checks for each of those stages that ran
  on the host, and reports a stage that did not run.
- `destroy` stops what this simulator owns: the rack and DS9 services, its
  stacks, and QEMU processes that run from its state directory. Other guests of
  the operator are left alone. When everything has stopped, it removes the
  topology, rack, DS9 and `bringup-complete` markers. With
  `DSX_SITE_PURGE=true`, it then stops the operator's VM daemon and deletes
  `<work_dir>/dsx-site`. It fails, and keeps the markers and the state, when
  something is still running or when the VM daemon serves other guests.

## Environment contract

`Client.Run` and `Client.RunOnHost` start each script with `sudo -n env` and
these variables. Secrets are never in the environment; the variables give
paths to the input files.

| Variable | Value |
| --- | --- |
| `DSX_SITE_ASSETS_DIR` | `<work_dir>/assets/<sha256>` |
| `DSX_SITE_ASSETS_SHA256` | Archive SHA-256; stage markers use it |
| `DSX_SITE_INPUTS_DIR` | `<work_dir>/inputs` |
| `DSX_SITE_WORK_DIR` | `work_dir` |
| `DSX_SITE_OPERATOR` | `operator` |
| `DSX_SITE_HOST_KIND` | `host_kind`, or `container` when the host container is enabled |
| `DSX_SITE_REGISTRY` | `registry` without a trailing `/` |
| `DSX_SITE_REGISTRY_AUTH` | `<inputs>/registry-auth.json` |
| `DSX_SITE_REGISTRY_TLS_VERIFY` | `registry_tls_verify` (`true` or `false`) |
| `DSX_SITE_ARTIFACT_PUBLISH` | `artifact_publish` (`true` or `false`) |
| `DSX_SITE_GIT_TOKEN_FILE` | `<inputs>/git-token` |
| `DSX_SITE_STRATUM_REPOSITORY` | `stratum_repository` |
| `DSX_SITE_STRATUM_GIT_TOKEN_FILE` | `<inputs>/stratum-git-token` |
| `DSX_SITE_UBUNTU_SNAPSHOT_URL`, `DSX_SITE_UBUNTU_ARCHIVE_URL`, `DSX_SITE_UBUNTU_PORTS_URL`, `DSX_SITE_DEBIAN_URL`, `DSX_SITE_DEBIAN_SNAPSHOT_URL` | Package mirrors |
| `DSX_SITE_INFRA_CONTROLLER_ARCHIVE_URL`, `DSX_SITE_GOPROXY` | Source mirrors |
| `DSX_SITE_CLOUD_IMAGE_URL`, `DSX_SITE_CLOUD_IMAGE_SHA256` | Ubuntu 22.04 arm64 cloud image for the guest images |
| `DSX_SITE_VMCTL_REPOSITORY`, `DSX_SITE_VMCTL_LIBRARY_REPOSITORY` | vmctl source repositories |
| `DSX_SITE_VMCTL_REVISION`, `DSX_SITE_VMCTL_LIBRARY_REVISION`, `DSX_SITE_INFRASIM_COMMIT` | `vmctl_revision`, `vmctl_library_revision` and `infrasim_commit`; set only when the setting is not empty |
| `DSX_SITE_HOST_KSM` | `true` when `host_ksm` is on; not set otherwise |
| `DSX_SITE_NTP_SERVER` | `true` when `site_ntp_server` is on or `stock_dpu_bmc.units` names a unit; not set otherwise |
| `DSX_SITE_TELEPORT` | `true` when `site_teleport` is on; not set otherwise |
| `DSX_SITE_CSC_HOST_OS`, `DSX_SITE_NVKE_REPOSITORY` | `csc_host_os` and `nvke_repository`; set only when `csc_host_os` is `nvke` (and, for the repository, when it is set). Without `DSX_SITE_CSC_HOST_OS`, the scripts use `ubuntu`, the default |

The tasks add these variables for single scripts:

- `destroy-dsx-site`: `DSX_SITE_PURGE`.
- `validate-dsx-site-host`: `DSX_SITE_CONTAINER`, `DSX_SITE_FIX`,
  `DSX_SITE_MIN_CPUS`, `DSX_SITE_MIN_MEMORY_GIB` and `DSX_SITE_MIN_DISK_GIB`.
- `host-container.sh`: `DSX_SITE_HOST_CONTAINER_NAME`,
  `DSX_SITE_HOST_CONTAINER_IMAGE` and `DSX_SITE_HOST_CONTAINER_BASE_IMAGE`.

## Host container mode

`dsx-site.sh` runs on Ubuntu 24.04 (noble) only. It checks the host's `ID`
and `VERSION_CODENAME`, then installs the noble package locks in `site/` from
the dated Ubuntu snapshot. Set `host_container.enabled: true` when the host
runs a later Ubuntu release, for example 25.10: dsx-site then runs in an
Ubuntu 24.04 container.

`EnsureHostContainer` runs `host-container.sh start` on the host. The script
loads the kernel modules, builds `host_container.image` from the embedded
`Containerfile` when the image is missing, and starts a privileged systemd
container. `work_dir` is bind-mounted at the same path. `Run` then uses
`sudo -n docker exec <name> env`. `RunOnHost` always runs on the host itself.

`host_container.base_image` defaults to `docker.io/library/ubuntu:24.04`
pinned by the digest of its multi-architecture index.
`RemoveHostContainer` runs `host-container.sh remove`. The data in `work_dir`
stays on the host.

## Artifact catalog rule

`catalog.sh` gets each large artifact from the OCI repository in `registry`.
An artifact is one file at `/artifact` in a one-layer image. The image tag is
made from the build inputs, for example source pins and the patch set.

1. If the output file exists, the catalog uses it.
2. If `registry` is set, the catalog pulls `<registry>/<name>:<tag>`.
3. If the registry reports that the artifact does not exist, the catalog
   builds it on the host. Any other pull failure stops the run.
4. If `registry` is empty, the catalog builds the artifact.
5. If `artifact_publish` is `true`, the catalog pushes the artifact that it
   built.

Every artifact has a build recipe. The InfraSim (formerly
StratumSim) recipe reads a source that is not public yet and has no default
(`stratum_repository`). `site/UPSTREAM.md` lists the credentials that it
needs.

## Dry-run

`NewClient` sets `DryRun` when the global exec mode is `dry-run`. In dry-run,
`Stage`, `Run`, `RunOnHost`, `EnsureHostContainer` and `RemoveHostContainer`
record a named action event and do not connect over SSH. The events give the
asset digest, the script, its arguments, flags and input names. They do not
give secrets. `Stage` does not read the TPM CA files in dry-run.

## Provenance

`assets/site/UPSTREAM.md` gives the origin of the simulator files, the pinned
sources, the carried patches and the prebuilt artifacts without a recipe.
The `DSX OS simulator assets` section of `THIRD_PARTY_NOTICE` at the
repository root has the license notice.
