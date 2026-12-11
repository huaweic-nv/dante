<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Deploy dsx-site Task

## Overview

`deploy-dsx-site` brings up a dsx-site simulator on the SSH target host. The
simulator has a VM topology, BMCs, DPF DPUs and InfraSim racks. The host
must be arm64. Run `validate-dsx-site-host` first.

dsx-site runs on Ubuntu 24.04 (noble) only. Without the host container, the
host must run Ubuntu 24.04. With `host_container.enabled: true`, dsx-site runs
in an Ubuntu 24.04 container on an Ubuntu 24.04 or later host, and the deploy
refuses an older host before it starts the container. The
`host_prerequisites` stage reads `ID` and `VERSION_CODENAME` from
`/etc/os-release` and installs the package locks `ubuntu-outer-noble.packages`
and `ubuntu-outer-baremetal-noble.packages` from the dated
`ubuntu_snapshot_url` snapshot `20261201T000000Z`. The `apparmor` package in
the lock provides the AppArmor 4.0 policy ABI. The stage fails on other
releases, Ubuntu 22.04 included, and on other distributions with an Ubuntu
codename, before it changes the apt sources.

The task does these steps:

1. Stage the embedded dsx-site assets and the inputs under `work_dir`.
2. If `host_container.enabled` is `true`, build the host container image when
   it is missing and start the container.
3. Run `dsx-site.sh` as root with the selected `stages`.

The host BMCs force a Redfish `GracefulRestart` that their host does not
complete in 4 minutes, for example when the host waits at its UEFI shell
after a failed network boot. The DPU BMCs do not.

Some stages write a marker keyed by the asset SHA-256. A later run with the
same assets skips the work of these stages. The `acceptance` stage marks the
bring-up as complete.

The default stage list `all` runs these stages in order:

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

Large artifacts come from the OCI repository in `registry`. If the registry
reports that an artifact does not exist, the host builds it. Any other
registry failure stops the run. With `artifact_publish: true`, the host pushes
the artifacts that it builds. The InfraSim (formerly StratumSim) source is
not public yet. If the registry does not have its image, set
`stratum_repository`, and `stratum_git_token` when the repository needs
credentials.

The InfraSim switches (NVOS) start with an expired factory `admin` password,
as switches do from the factory. An SSH login as `admin` with the factory
password gets the password-change dialogue, and the shell opens only after a
new password is set. The new password stays until the InfraSim container
restarts. A deploy on a host where the rack or DS9 InfraSim container already
exists keeps that container and its settings.

To build from other source commits, set `vmctl_revision`,
`vmctl_library_revision` or `infrasim_commit`. Each value is empty or a full
40-character lowercase commit SHA. The task rejects other values before any
task of the workflow runs. When the clone of vmctl or vmctl-library does not
have the commit, for example a pull request head, the task fetches the commit
by its SHA. The repository must allow this, as GitHub does.

A vmctl commit with request-scoped recovery can leave a power-on that a BMC
requested accepted but not carried out: the BMCs' own power-state reads keep
cancelling the VM daemon's background launch. For such a commit the site
installs a workaround, the `dsx-site-pending-boot-replay` timer. Every 20
seconds it reads the site's hosts and DPUs with one `vm inspect`. A machine
that is stopped with the same accepted boot on two passes gets one
`vm start`, which replays that boot; each boot gets at most three. A machine
that was powered off without a pending boot is never started. The dsx-site
pin does not need the timer and does not get it.

A pin keeps its catalog tag. A set commit that differs from the pin appears
in full in the catalog tags of these artifacts:

- The VM source. Its tag names the vmctl and the vmctl-library commit.
- The mlx5 option ROM and the RShim loader.
- The InfraSim image. The image name also contains the full commit. The load
  does not compare this image with the archive digest and image ID of the lock.

The native QEMU tag is the build ID that the selected vmctl reports. The
reference digests in the dsx-site locks apply to the builds of the pins. The
deploy does not compare a build from another commit with them.

When the vmctl or vmctl-library commit differs from the previous run on the
host, the stages that build from the VM source run again. If guests of the
simulator run on the host, the deploy stops before its first stage. Run
`destroy-dsx-site` first. This also applies without the settings: the first
run records the commits in `markers/vm-source`. After a DANTE update that
changes a vmctl or vmctl-library pin, a deploy on a host with running guests
stops and asks for `destroy-dsx-site`. Earlier DANTE versions continued in
this case. The `source` stage does not patch the VM source. It stops when
the source lacks a vmctl feature that the site uses, for example the BMC shim
forms of vmctl #330.

## Host KSM

`host_ksm: true` turns Linux KSM (kernel same-page merging) on for the host.
The guests of the site hold many identical memory pages. QEMU marks guest
memory as mergeable, and KSM keeps one copy of each identical page. The host
gets memory back and spends CPU time on the KSM scanner. The default is
`false`: the deploy then changes neither the KSM settings of the host nor the
stack of the site.

With `host_ksm: true`, the deploy does these steps:

1. The `topology` stage adds `mem-merge=off` to the machine type of each
   guest that asks for `virtualization=on`. In the site this is `dh-host`,
   the VMaaS worker. The stack is otherwise the same.
2. After its checks pass, the `acceptance` stage sets `pages_to_scan` to
   5000 and `sleep_millisecs` to 20 in `/sys/kernel/mm/ksm`, and then sets
   `run` to 1.

A guest with nested virtualization must stay out of KSM. Each page that KSM
merges in such a guest makes KVM unmap the nested stage-2 tables of the
guest. The scanner then stalls while it holds the KSM lock, and a later
write to `run` blocks behind it. The memory of an excluded guest is not
merged.

The KSM step does not fail the deploy. It leaves KSM as it was, and logs the
reason, in these cases:

- The kernel of the host has no KSM (`/sys/kernel/mm/ksm` is missing).
- A running QEMU asks for `virtualization=on` without `mem-merge=off`. The
  check covers every QEMU process that the step can see, also guests that
  do not belong to the site.
- The step finds no running QEMU to check.
- KSM is already on. The step then does not change its settings.
- A write to `/sys/kernel/mm/ksm` fails.

A guest takes `mem-merge=off` when its stack starts. On a host where the
site already runs, a deploy with a changed `host_ksm` does not restart the
guests: run `destroy-dsx-site`, then deploy again. KSM is a setting of the
whole host. `destroy-dsx-site` sets `run` to 0 when this simulator turned
KSM on.

These results come from an earlier build of this site on one arm64 host with
a Linux 7.0 kernel, with the site software deployed and its test suites run:

- KSM merged about 74 GiB to 81 GiB of guest memory into about 11 GiB.
  Without KSM, the guests held about 193 GiB.
- Two full runs with KSM on passed with the same test results as runs
  without KSM.
- With `dh-host` mergeable, the scanner stalled, and a write to `run` blocked
  for more than 20 minutes.

These points are not measured:

- A site that this DANTE version deploys with `host_ksm: true`.
- The CPU time of the scanner during a full run.
- A run with KSM and a run without KSM on the same host at the same time.
- A host that is short of memory.
- `host_ksm` together with `host_container.enabled`.

## Site Teleport

`site_teleport: true` gives the site the path that operators use to reach a
production site's CSC hosts: a Teleport proxy and an agent on each host. Tools
that check the operator's `tsh` session against the site's proxy and reach the
host with `tsh proxy ssh`, such as the CSC host reimage, then run against the
simulator unchanged.

At the end of the topology stage, the task does these steps:

1. Download Teleport 18.7.4 for the host's architecture from
   `cdn.teleport.dev` and check it against its pinned digest.
2. Make a CA for the site, a certificate for `10.44.0.1` signed by it, and a
   join token, once, in `/etc/dsx-site-teleport`.
3. Start the Teleport auth and proxy service on `10.44.0.1:443` as
   `dsx-site-teleport.service`, and wait until it answers. The same service
   makes the simulator host a node, `dsx-site-host` on `10.44.0.1:3022`, for
   tools that stage installer media on a site host they reach through
   Teleport.
4. Create the role and user `dsx-site-ci`, which may log in as `vm` or
   `ubuntu` on any node.
5. Install the Teleport SSH agent in csc-host. It joins with the token and
   keeps the guest's host name as its node name.
6. Issue the operator's credentials for `dsx-site-ci` into
   `dsx-site-teleport` in the operator's home: `identity` (for `tsh -i` or
   `TELEPORT_IDENTITY_FILE`), the same identity as an OpenSSH key and
   certificate (`id_ecdsa`, `id_ecdsa-cert.pub`), `ca.pem`, `known_hosts`
   (the nodes' host CA, for any host name) and `tsh`. They
   expire after 24 hours; `configure-dsx-site-teleport.sh credentials` issues
   new ones.

The acceptance stage adds `TELEPORT_PROXY`, `TELEPORT_CA_CERT`,
`TELEPORT_IDENTITY_FILE`, `TELEPORT_SSH_KEY` and `TELEPORT_TSH` to
`dsx-site-endpoints`. Clients must trust the site CA, for example with
`SSL_CERT_FILE`. This is Teleport Community Edition, so a host can join only
with the token: a host that a reimage installs again joins only when its
image joins the same way.

## Site NTP server

`site_ntp_server: true` serves the simulator host's clock to the site over NTP.
It is for machines of the site that have no clock of their own at boot, such
as a BMC that runs vendor firmware and comes up at its firmware's build date.
The site's simulated BMCs take their time from the host and do not need it.

A site with stock DPU BMC firmware (`stock_dpu_bmc.units`) needs it: that
firmware has no clock of its own at boot and comes up at its build date. Such
a deploy turns the server on by itself. NICo's `ntp_servers` in the site
configuration must then name the admin gateways so that NICo sets them on
each BMC.

With `site_ntp_server: true`, the topology stage does these steps after the
host has its gateway addresses and before the BMC services start:

1. Stop and disable the distribution's `chrony.service`, which would take the
   NTP port on every address.
2. Start one `chronyd` for each gateway address the host owns on the site's
   admin and OOB networks (`10.44.0.1`, `10.44.1.1`, `10.45.0.1`,
   `10.45.1.1`), as `dsx-site-ntp@<address>.service`.
3. Wait until each address answers on UDP port 123, and fail the stage
   otherwise.

Each server runs with `chronyd -x`, so it answers requests and never adjusts
the host's clock. It answers the site's own networks only (`10.44.0.0/15` and
`10.46.0.0/16`) and has no control socket. Its configuration is under
`/etc/chrony/dsx-site` and its PID files are under `/run/chrony`, the paths
that Ubuntu's AppArmor profile for `chronyd` allows.

The setting needs `chronyd` on the host. The host's package lock
(`ubuntu-outer-noble.packages`) installs `chrony` on every host, with or
without the setting.

The server does not configure its clients. A machine uses it only when
something names the gateways as its NTP servers. For BMCs that NICo manages,
set NICo's `ntp_servers` in the site configuration to the admin gateways.

`destroy-dsx-site` stops and removes the server.

## csc-host on the NVKE node OS

With `csc_host_os: nvke`, csc-host boots the NVKE node OS image, for a CSC spec
that bootstraps Kubernetes with nkectl. Every other VM boots the site's node
image. The default, `csc_host_os: ubuntu`, boots csc-host on the site's node
image too.

The `dante_topology_images` stage gets two more catalog artifacts. Each is
pulled from `registry` when it is there, and built on the host when it is not:

| Artifact | Build |
| --- | --- |
| `nvke-os-image` | The NVKE repository's own Packer recipe (`make -C os-image/packer os-image-non-fde`) at the commit, Ubuntu release, Kubernetes version and Packer release that `site/nvke/nvke-node-arm64.lock.json` pins. Packer runs the Ubuntu Server installer under KVM, and the node packages are built on the host first |
| `vmctl-image-nvke` | The `nvke-os-image` qcow2, booted once to add the vmctl guest contract (the first-boot hook, vsock SSH, the `vm` user and a baked SSH host key) and the CSC bootstrap tools that the lock pins by SHA-256: nerdctl (full archive, under `/opt/nkectl/nerdctl`), kind, kubectl, helm, clusterctl and oras (in `/usr/local/bin`) |

The NVKE image build needs Podman 4 or later. The host package lock installs
Podman 4.9 on Ubuntu 24.04, on the host and in the host container.

With the image, csc-host gets:

- The static management address `10.44.0.13/24` with the default route
  through `10.44.0.1`, instead of DHCP, and one netplan stanza for `admin0`.
- The node name `dsx-sim-csc`.
- Its LVM root grown to 256 GiB. csc-host's disks are NVMe, like a production
  CSC's; QEMU's NVMe disk shows its new size only after a restart, so the
  deploy restarts csc-host once.
- Its data volume (`csc-host-data`), formatted once and mounted for
  `/var/lib/containerd`, `/var/lib/kubelet` and `/var/lib/etcd`.
- A kubelet drop-in that sets `--max-pods=220`.

Every step fails the deploy when it fails. The `acceptance` stage, and the
`health` stage of `validate-dsx-site`, check csc-host's image, node name,
management address and default route, netplan, data volume, pod limit, TPM
and the NVKE agent package. `health` checks the OS that the site was deployed
with: the deploy records `csc_host_os: nvke` in `markers/csc-host-os`.

A deploy with another `csc_host_os` than the previous deploy on the host runs
the `dante_topology_images` and `topology` stages again. If guests of the
simulator run, the deploy stops before its first stage. Run
`destroy-dsx-site` first.

### Reimaging csc-host through its BMC

A bring-up can reinstall csc-host through its BMC with the CSC OS installer
and Config ISO (dsx-cluster-bootstrap's `cscHostAutoImage`). The operator runs
`site/reimage-dsx-csc-host.sh` around it, from the staged assets:

- `prepare`, before the reset: detaches vmctl's config drive from csc-host,
  which restarts once on its OS. The drive is a second file system labelled
  `CIDATA`, and the installed OS could take it for the Config ISO.
- `adopt KEY`, after the reimage: with the private key of the `vm` account
  that the Config ISO creates, authorizes vmctl's guest key for `vm`, serves
  SSH on the vsock for `vm shell`, and trusts the new host key in vm's
  managed known_hosts. Then it grows the LVM root, mounts the data volume and
  sets the pod limit, as the deploy does for the NVKE node image.

The NVKE image checks then skip csc-host, and the DHCP hand-off leaves it
alone: it keeps the Config ISO's static addresses.

## Parameters

| Parameter | Type | Default | Required | Description |
|---|---|---|---|---|
| `skip` | boolean | `false` | No | Skip the dsx-site bring-up |
| `stages` | list of strings | `[]` (`all`) | No | Stages to run, in order. Empty runs every stage of `all` |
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

### Stock DPU BMC firmware

`stock_dpu_bmc.units` names the DPF units whose DPU BMC is vmctl's
`bluefield3-bmc` board booting the vendor BlueField-3 BMC firmware instead of
the simulated BMC. The unit's RShim becomes that BMC's USB RShim, a BlueField
FRU device answers the firmware's inventory requests, and the BMC keeps its
OOB NIC and MAC. The CSC's own DPU is not DPF-provisioned and always keeps the
simulated BMC. With no unit, the site is built exactly as without the setting.

The `stock_dpu_bmc` settings are for one deploy. The site records the units,
`large_writes`, the firmware SHA-256 and the reported versions. A later deploy
with the same settings resumes. A deploy with other settings runs the
`topology` stage again. If guests of the simulator run, the deploy stops
before its first stage. Run `destroy-dsx-site` first.

The setting needs the following:

- A VM source with the `bluefield3-bmc` board and the USB RShim. The dsx-site
  pins predate them, so with a unit named and neither `vmctl_revision` nor
  `vmctl_library_revision` set, the site builds from a second pinned pair of
  commits that has them. A site with no unit named builds from the same pins
  as before. The second pair is temporary: it goes when the dsx-site pins
  move. Setting one of the two revisions keeps the dsx-site pin for the other;
  set both to build from other commits. The FRU device is vmctl-library's `bluefield-fru`:
  the vmctl-library commit must have it, in the form that serves its network
  inventory in areas sized to their text. The stage fails before it builds
  anything when the device is missing or still serves fixed 3200-byte areas,
  which the firmware does not read reliably.
- The firmware package `bf3-bmc-fw.fwpkg` of BF-26.04-8, from
  `stock_dpu_bmc.firmware_file`, `stock_dpu_bmc.firmware_host_file` or
  `stock_dpu_bmc.firmware_url`. The host
  verifies `stock_dpu_bmc.firmware_sha256` before it builds anything.
- `mkfs.jffs2`, `unsquashfs`, `qemu-img` and PyYAML on the simulator host
  (`mtd-utils`, `squashfs-tools`, `qemu-utils`, `python3-yaml`).
- The site NTP server. A deploy with a stock unit turns `site_ntp_server` on
  by itself, whatever the setting says. See [Site NTP server](#site-ntp-server).

No `vm shell` reaches stock firmware, so the host treats a stock unit's DPU BMC
differently from a simulated one:

| Step | Simulated DPU BMC | Stock DPU BMC |
| --- | --- | --- |
| Bootstrap address | Written into the guest over `vm shell` | Leased from the site's bootstrap DHCP by the BMC's MAC, on a 5 minute lease |
| Redfish service | Started over `vm shell` | Started by the firmware. The host waits for its TLS endpoint, up to `DSX_SITE_STOCK_DPU_BMC_BOOT_SECONDS` (default 1200) |
| TLS identity | Certificate read from the guest and compared with the endpoint | Certificate and key made by the host and put into the BMC's writable flash before its first boot; the endpoint must present that certificate |
| DHCP hand-off to NICo | Guest switched to DHCP over `vm shell` | Nothing. The short bootstrap lease makes the firmware ask NICo's DHCP within minutes |
| Current address | The bootstrap address | Found by the BMC's MAC on its OOB network (`dsx-stock-dpu-bmc-address.sh`) |
| SSH host key rotation | Rotated over `vm shell` | Not touched |
| DPU's installed host key | Trusted by the DPU BMC proxy after its install | Read from the DPU's console by a timer (`dsx-site-dpu-host-key.timer`) |

The certificate the host makes is a stock BMC's identity only until DPF
provisions the unit's DPU. DPF then replaces the BMC's certificate with one
from its own certificate authority, named after the BMC's address. The host
cannot tell that certificate from another party's, so from then on
`dsx-redfish-curl.sh`, `capture-dsx-bmc-certificates.sh` and
`configure-dsx-bmc-auth.sh` refuse the BMC and say so. They never fall back to
an unverified connection. After provisioning, the BMC's state is NICo's and
DPF's to read. The health checks still pass: for a stock unit they only ask
for the Redfish service root, without a credential, and check that the
address is at the BMC's MAC.

A stock BMC answers for itself. The site's DPU BMC proxy gives such a unit no
listener, address translation, address follower or power follower, so DPF and
NICo reach the BMC at its own address and nothing on the simulator host is in
its TLS path. The proxy keeps serving the pinned BFB to DPF.

The host BMC of a stock unit rejects the AC power cycle of the tray (HPE
iLO's `AuxCycle`), which the host BMCs of the other units serve. A host BMC
answers that cycle on the assumption that something else cuts the DPU's power
while the host is off. The proxy's power follower does that for the units
behind the proxy. A stock unit is outside it, and its own follower is installed
in observe mode and changes nothing, so answering would report an AC power
cycle that never reached the DPU. A NICo decommission of a stock unit's host
therefore stops at the host power cycle. Serving the cycle there needs a real
power cut for the unit's DPU.

The BMC installs the BFB that DPF's registry serves with DPF's `bf.cfg`
unchanged. The settings the virtual DPU board needs, which the proxy appends for
a simulated BMC, must therefore be in that `bf.cfg` already. Deploy writes them
as NICo's `[dpf]` `extra_bfcfg_parameters` to
`state/dpf-bfcfg-extra-parameters.toml` under the site root. Put that line into
the `[dpf]` table of the site config of each NICo before NICo starts:

```bash
python3 dpf-bfcfg/site-config-bfcfg.py apply carbide-api-site-config.toml \
  state/dpu-bmc-proxy-bfcfg-suffix.sh
```

The value holds the public SSH keys of this deployment's vmctl stacks, so it
exists only after the hardware stacks are up. One value serves every DPF unit
of both NICos, and a simulated unit installs correctly with it.

The site holds no credential for a stock BMC, because its factory account must
stay untouched for NICo's ingest. For such a unit the health and hardware
contract checks confirm that a Redfish service answers at the BMC's address and
MAC, and skip the checks that log in or reset the BMC.

The stock BMC has no power link to its DPU. For the stock units the site
installs `dsx-dpu-power-follow.service` on the simulator host, which watches
each unit's host. In the mode the site installs it in, it logs when a unit's
host is powered off and changes nothing.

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
  deploy-dsx-site:
    work_dir: /var/lib/dsx-site
    operator: ubuntu
    registry: registry.example.com/team/dsx-site
    host_container:
      enabled: true

workflows:
  deploy-dsx-site:
    - deploy-dsx-site
```

To turn KSM on for the host, add `host_ksm: true` to the task settings.

To serve the host's clock to the site over NTP, add `site_ntp_server: true`
to the task settings.

To reach csc-host through Teleport, add `site_teleport: true` to the task
settings.

To run only some stages, set `stages`, for example `stages: [topology,
acceptance]`.

When you run DANTE in Docker, publish the Visualizer port, for example
`-p 127.0.0.1:8888:8888`. The complete example workspace is
`docs/examples/dsx/dsx-os-sim/dante.yaml` at the repository root.

## Results

| Field | Description |
|---|---|
| `assets_sha256` | SHA-256 of the staged asset archive |
| `stages` | Stages that the task ran; `[all]` when `stages` is empty |

In dry-run, the task records the staging, host container and script actions.
It does not connect to the host. `assets_sha256` is the real archive digest.
