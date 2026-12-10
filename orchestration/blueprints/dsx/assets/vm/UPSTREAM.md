<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Vendored vm source

## DANTE source-archive licensing

The embedded reference archive omits the redundant vmctl root `LICENSE`.
DANTE's root `LICENSE` supplies the Apache-2.0 terms; separately licensed
files retain their upstream notices and are listed in `THIRD_PARTY_NOTICE`.
The reference manifest and snapshot digest below reflect this packaging change.

## Final stock-BFB VM verification (2026-11-20)

DANTE-local change to `examples/nico-local-dpf/verify.sh`: the final boot
artifact check no longer requires the retired `dpu-qcow-imager.efi`. Host
imaging, iPXE, Scout, architecture-specific payloads, and BFB/host image digest
and payload checks remain. The reference manifest includes this local change;
upstream source revisions are unchanged.

The DANTE `verify-vms.py` adapter also handles the exact legacy artifact loop
in a retained prepared verifier, executing the corrected check in memory.
It preserves the original verifier file and its other checks, rejects unknown
loop contracts, and is used for deployment and post-enrollment verification.
Regression fixtures execute the actual final payload checks for both fresh
and retained verifiers and still reject missing required images or metadata.

## DANTE ToR uplink validation (2026-11-20)

DANTE-local change to `examples/nico-local-dpf/dpu/native-stack.jq`, stored
under `src/dante/pkg/dsx/nico_dpf/assets/dpu/`. The verifier accepts an explicit
`tor_uplink_pairs` jq argument and retains the standalone default of 16 pairs.
DANTE supplies 15 pairs to match its management NIC reservation and loads the
current packaged verifier on checkpoint resume. The deployment wrapper retains
the owned prepared VM stack with its cloud-init drives detached, rather than
reapplying the original launch definition. Native DPU device bindings, dual
uplinks, fabric and management attachment checks remain required.

The regression uses the production setup command and prepared topology;
fixtures no longer rewrite the expected uplink count. It rejects missing,
extra or misbound attachments and checks the standalone default separately.
The reference manifest and snapshot below include this local change; upstream
source revisions are unchanged.

## Non-root PXE site-root publication (2026-11-19)

DANTE-local changes to `library/nico/lab/publish-site-root.sh` and both
`library/nico/lab/k8s/pxe*-patch.json` artifact init configurations. Newly
created artifact directories inherit the pod's fsGroup, but do not inherit
group write permission. Initialization now grants group write on only
`blobs/internal`, where the non-root PXE process atomically publishes the
public site CA certificate. The publisher preserves existing directory modes
and fails explicitly if the destination directory is not writable.

PXE remains non-root; no world write permission is added. The regression runs
the actual init and publication commands with separate root and UID/GID 10001
identities, covering publication, rotation, empty input and unwritable output.
The reference manifest and snapshot digest below include these local changes.
Upstream source revisions are unchanged.

## Stock-BFB PXE init artifact contract (2026-11-19)

DANTE-local change to the embedded reference's
`library/nico/lab/k8s/pxe-dpf-patch.json`. The DPF init container makes the published
host disk readable by the PXE server after copying the private VM archive.
The stock-BFB path no longer builds
`dpu-qcow-imager.efi`, so PXE initialization no longer requires that retired
custom DPU installer in its HTTP or TFTP directory. Host imaging, Scout,
x86 boot artifacts, stock BFB payload, and digest-metadata checks remain.

The DPF example's `fabric/evpn-gateway.py` also supports the default external
tenant routing profile on the explicitly provisioned lab subnet. Its return
route uses the tenant-specific route target. The gateway uses the common
router MAC from the stock NICo example for all VNIs on its VTEP.

The regression executes the actual init command against the current producer's
ARM64 output names and checks that missing required payloads or malformed
metadata still fail. The reference manifest records the modified patch and
snapshot SHA-256 `477167011e95e5a1f7600077435787d5ac25c4b7c3732973191a8d421e4dd5a2`.
Upstream source revisions are unchanged; no new vmctl revision is claimed.

## RShim boot input during a pending DPU reset (2026-11-13)

DANTE-local change to `devices/rshim/model/board.go`,
`devices/rshim/model/boot_queue.go` and `devices/rshim/bootstream/index.go`,
with new and updated tests and `DMA.md`/`README.md` notes. It ports the
change in NVIDIA/vmctl-library#55 (based on main `64f56930`), which is not
yet merged; vmctl removed `devices/` after
`d2253fd6`, so a vmctl refresh does not bring it. Import paths are rewritten
to `github.com/nvidia/dante/src/vm`.

A host RShim daemon starts a BFB upload by selecting boot-stream mode, writing
the reset key and immediately pushing data. The reset request advances the DPU
session and clears the boot queues at once, but the lifecycle owner completes
the reset only after powering the DPU off. Boot FIFO writes and boot DMA
submissions in that window were rejected with `ErrResetPending` (DMA status
`6`, which ends the guest stream; a latched fault for the FIFO). The boot
consumer then saw an empty stream after the reset and reported "BFB resource
limit exceeded", so the DPU failed to install.

Boot FIFO and boot DMA input for the new session now queue while the reset is
pending and drain after it completes. Queue capacity still applies (DMA busy,
FIFO full); stale sessions and failed resets are still rejected; TMFIFO input
keeps its reset-pending rejection. An empty boot stream is now an invalid
format ("stream is empty") rather than a resource limit; oversized streams
keep `ErrLimit`.

DPF labs build the RShim device from the embedded DPF reference
(`src/dante/pkg/dsx/nico_vm/assets/reference`). Its copies of the three source
files have the same change, with the reference's `github.com/nvidia-dev/vmctl`
import path; the reference has no RShim tests or docs. The reference manifest
records the new file hashes, and the snapshot SHA-256 is now
`5f8f825b2626176324abc55d17d4d20eb3c55de1bb9df4b185957ac5653b7255`, recomputed
from the manifest entries with the rules in
`src/dante/scripts/import_nico_dpf.py`. `source-manifest.sha256` keeps the raw
upstream hashes. Remove this section when DANTE refreshes RShim from a
vmctl-library revision that contains the change.

## Python 3.10 file hashing and TOML parsing (2026-11-08)

DANTE-local change to `devices/rshim/standalone/boot.py` and
`devices/rshim/standalone/dms-probe.sh`, and to their copies in the embedded
DPF reference (`src/dante/pkg/dsx/nico_vm/assets/reference`), together with
the reference's `stock/examples/nico-local/rshim/publish-stock-bfb.py` and
`stock/examples/nico-local/rshim/verify.sh`. These scripts called
`hashlib.file_digest`, which Python 3.11 added; Ubuntu 22.04 hosts run
Python 3.10. They now hash in 1 MiB blocks with `hashlib.sha256`, which
produces the same SHA-256 values, so behaviour is unchanged.

The reference's `examples/nico-local-dpf/hbn/select-chart.py` also runs on the
VM host and imported `tomllib`, which Python 3.11 added. It now falls back to
`tomli` (Ubuntu 22.04 package `python3-tomli`, installed by
`install-nico-vm-prereqs`) when `tomllib` is missing; the parser is the same.

The reference manifest records the modified reference files; its snapshot
SHA-256 is now `5f8f825b2626176324abc55d17d4d20eb3c55de1bb9df4b185957ac5653b7255`.
`source-manifest.sha256` keeps the raw upstream hashes of the vendored runtime
files. Remove this section when vmctl replaces `hashlib.file_digest` and
`tomllib` in these scripts and DANTE refreshes from that revision.

## Board power device module (2026-11-04)

Add `devices/power_reset_controller/go.mod` from baseline
`159e079dc087ab78541b13618d1a87da34399bcf`, with DANTE's module-path rewrite,
like `devices/mlx5` and `devices/rshim`. The earlier selective imports left it
out, so `vm devices build` refused the directory as a stack's native device
("device must be its own Go module"). The raw source manifest records the
upstream file. No other file changes.

## BMC virsh shim: bmc-mock 25655bd5 command forms (2026-11-10)

DANTE-local change to `library/bmc/shims/virsh/internal/client.go` and
`media.go`, not yet in vmctl-library (main `e603fe9` has the old code). The
bmc-mock pin `25655bd505236315190b5019dae3f826048e2042` creates its CD-ROM
drives at startup and changes media in place
(`crates/bmc-mock/src/libvirt/media_lifecycle.rs` and `commands.rs`). The
shim rejected these command forms, so every VM BMC stopped at startup with
"unsupported command dumpxml". The shim now:

- Accepts `dumpxml <domain>` (the live definition) and renders it the same as
  `dumpxml --inactive <domain>`. The vm daemon keeps one definition.
- Renders the bmc-mock CD-ROM drives as `<disk>` devices in both definitions:
  `ConfigCd` on `sdc` (alias `ua-bmc-mock-vmedia-ConfigCd`) and the host OS
  CD `Cd` on `sdb` (alias `ua-bmc-mock-vmedia-Cd`). bmc-mock finds them and
  does not attach them. A DPU BMC configures only `ConfigCd` and ignores `sdb`.
- Accepts `update-device <domain> /dev/stdin` with `--config`, `--live` or
  `--live --config`. An HTTP or HTTPS source on `sdc` downloads and inserts
  the medium through the daemon; an empty `sdc` ejects and destroys it. The
  daemon keeps one medium, at `sdc`, so `sdb` accepts only an empty drive.
- Accepts `attach-device <domain> /dev/stdin` with the same flags for an empty
  owned drive, as a no-op. The drives are always present.

The earlier forms (`attach-device ... --persistent` and `detach-disk`) are
unchanged. `bmc_mock_forms_test.go` covers the new forms and the rejected
ones. `source-manifest.sha256` still records the upstream files.

DPF labs build `vm-bmc-virsh` from the embedded DPF reference
(`src/dante/pkg/dsx/nico_vm/assets/reference`), not from `src/vm`. The
reference copies of `client.go` and `media.go` have the same change, with
the reference's `github.com/nvidia-dev/vmctl` import path. The reference
manifest records them, and its snapshot digest below includes them. The
adapter's `testdata/vm-bmc-virsh` stand-in now rejects the forms the shim
rejects.

## RShim DMA device and userspace daemon refresh (2026-10-30)

Selectively refresh `devices/rshim/` from vmctl PR 294 revision
`d2253fd61664bbf098d29d615ab8f985ba00bee5`, based on merged core
`47d0263bf2d2b822880b93ccb22437a743e7cfce`. The other runtime inputs retain
baseline `159e079dc087ab78541b13618d1a87da34399bcf` and DANTE adaptations.
The raw source manifest records the refreshed device, daemon patch/build
inputs, and their regression fixtures; retired upstream hostagent fixtures
are removed. This is a selective import, not a complete core re-vendor.

The embedded reference imports runtime dependencies from that core revision,
stock examples from merged `7fb5cb880ecb17b0192922c09b9f6b337a071606`, and
selected native device/platform inputs from library
`a41ab1fb0a509f1c8eebff1e2bbd24349c4a38d6`. The legacy DPF profile remains
pinned to its original baseline. Its manifest records 812 files and snapshot
SHA-256 `5f8f825b2626176324abc55d17d4d20eb3c55de1bb9df4b185957ac5653b7255`.

The device adds optional bulk boot DMA, bounded ordered buffering, session
validation, and duplicate protection. The BMC image builds the pinned
userspace RShim daemon with its VFIO transport patch while retaining the
released BFB installer. DANTE stages these inputs before image cache lookup
and enables SMMUv3 on DPU BMCs. Automatic FIFO fallback is retained when VFIO
cannot safely claim the device before upload; active DMA errors abort the
stream. A clean source-build qualification completed on 2026-10-30 with three
OperationalReady DPUs and three Ready hosts, without resume or manual guest
recovery. All three BFB uploads selected DMA and reported zero transport errors.
Nine installed-OS boots were captured with udev syscall tracing and libblkid
debug logging; none lost the root UUID or reproduced the intermittent boot
stall. Tracing changes boot timing, so this does not establish a stall fix.
General API/workload and full lifecycle certification remain incomplete. The
BFB media remains byte-for-byte unchanged.

## Stock BFB and RShim refresh (2026-10-29)

The runtime is refreshed from vmctl revision
`159e079dc087ab78541b13618d1a87da34399bcf`. Native library inputs use revision
`667a0cc4241b064aeab0cfc1347043fb890e157b`; stock-BFB example inputs use
`e2082505e0b3f7c0fd0ef25b20fe78807ccc4139`. The legacy DPF profile retains
its existing source baseline. The embedded reference manifest distinguishes
these pins and records 841 inputs with snapshot SHA-256
`f2540f8a29a38bcaff18c9155a79f3636b803ab5f688e39639fac4c2b69369f5`.

The refresh adds functional native RShim emulation, shared boot/media ownership
and recovery, mlx5 bridge/checksum and meter synchronization fixes, namespace
startup recovery, parallel image verification, and improved device-build and
timeout diagnostics. DANTE retains its module-path and runtime adaptations.

The runtime source manifest also records the missing upstream test helpers and
text fixtures imported from the same pinned core revision. Imported stack tests
retain DANTE’s existing policy that machine-type changes require recreation,
even when a guest restart is authorized. Before building or
testing the RShim package, generate its EFI loader from source:

```sh
bash src/vm/devices/rshim/bootmedia/loader/build.sh
cd src/vm
go test ./...
```

The loader requires Clang and LLD. Generated loader binaries are build outputs
and are not committed.

The DANTE ARM64 lab uses the unchanged vendor BFB and a blank installation
target. The source-build qualification passed deployment and the DPF machine
flow with three 12 GiB DPUs. It does not certify published stock-BFB bundle
restore, general authenticated API/workload validation, explicit machine power
actions, or separate on-demand machine validation. The legacy v1 VM bundle
format continues to use repository BFB mode.

## ARM64 Ubuntu mirror patch (2026-10-21)

Imported the Ubuntu 24.04 ARM64 base-image mirror fix from the local
`vmctl-ubuntu-apt-fix` library checkout. This is a selective working-tree
import; no new upstream commit revision is claimed. The Packer recipe and
`build/apt-mirrors.cfg` are copied verbatim.

The base image now installs `/etc/cloud/cloud.cfg.d/99-vm-arm64-apt.cfg`,
which directs both primary and security package sources to
`http://ports.ubuntu.com/ubuntu-ports`. Child-image cloud-init runs therefore
retain ARM64-compatible mirrors instead of requesting Noble ARM64 security
packages from `security.ubuntu.com` (which returned HTTP 404 during the Spark3
DPU image build). Rebuild the base image and its children to consume the fix.

The embedded reference's `manifest.json` records the changed recipe and new
configuration file, updating the snapshot identity used by generated assets.
The vendored runtime and its `source-manifest.sha256` are unchanged.

## Runtime refresh (2026-10-13)

Refreshed the runtime and native devices on 2026-10-13 from vmctl's merged
`main` commit `942b5e663d9559ff15d722cce1fbdae8a7a054c5`, using a Git archive
of that commit. The previous import's raw hashes were verified against an
archive of `c2fc9c4b8f82b8eba4d5d2fc2d042a2c92e82a8c` before merging the
upstream changes with DANTE's existing adaptations.

`source-manifest.sha256` records 927 raw runtime inputs before module-path and
DANTE adaptations. Its SHA-256 is
`fdce005feb989a32cde3a757c90e332c871cf3db01e14b06b6f288955f9ea476`.

The refresh includes mlx5 packet-buffer ownership and reuse, targeted peer
wakeups, steering allocation improvements, firmware fanout and UMR queue fixes,
boot configuration, and managed passt networking. Existing DANTE runtime
adaptations and regression tests remain in place. Build the bundled amd64 and
arm64 VM clients and the BMC adapter with `just nico-vm-tools-build`.

The embedded reference's devices and runtime dependencies use the same new
revision. Its profile and image-recipe inputs retain their existing bytes;
`source_revision` identifies the profile baseline and `runtime_source_revision`
identifies the refreshed `devices/`, `pkg/`, `internal/`, `go.mod`, and `go.sum`
inputs. The combined manifest records 517 files with snapshot SHA-256
`fc5f64dec671af203b9ab5e0efc9d6112d042dc01f60b4b87f4480af20c9635f`.
Refresh or verify those runtime inputs without replacing the profile:

```sh
python3 src/dante/scripts/import_nico_dpf.py /path/to/committed-vmctl-archive \
  --runtime-only --revision 942b5e663d9559ff15d722cce1fbdae8a7a054c5
python3 src/dante/scripts/import_nico_dpf.py /path/to/committed-vmctl-archive \
  --runtime-only --revision 942b5e663d9559ff15d722cce1fbdae8a7a054c5 --check
```

The runtime-only import verifies the existing manifest before changing its
device inputs and discovers newly required SDK dependencies. Native device
packages are rebuilt from that embedded source during deployment. Install the
matching VM client, daemon, and devices together; local builds and unit tests
do not establish live DPF deployment acceptance.

## Previous runtime and DPF import (2026-10-08)

The runtime and DPF reference are imported from vmctl's merged `main` commit
`c2fc9c4b8f82b8eba4d5d2fc2d042a2c92e82a8c` (PR #244). The import uses an
archive of the fetched upstream commit, not files from a development working tree.

`source-manifest.sha256` records 881 raw runtime inputs before DANTE adaptations.
Its SHA-256 is
`bb072751fc97580a09b8a9e9e31e5ee2ca1d8ad579e4866481450f90d8b9e6b0`.
The runtime selection includes production Go packages, SQL migrations, native
QEMU build inputs, the complete mlx5 device implementation and its tests,
and the BMC virsh adapter. DANTE regression tests remain alongside that source.

The embedded DPF manifest records 509 unmodified inputs and their storage paths,
with snapshot SHA-256
`9c1cdde660f50940ad5725a6a0094d5c3e7f654bc146504d46e3bb1c49f8f427`.
Reproduce it from an extracted archive of the commit above:

```sh
python3 src/dante/scripts/import_nico_dpf.py /path/to/committed-vmctl-archive \
  --revision c2fc9c4b8f82b8eba4d5d2fc2d042a2c92e82a8c
python3 src/dante/scripts/import_nico_dpf.py /path/to/committed-vmctl-archive \
  --revision c2fc9c4b8f82b8eba4d5d2fc2d042a2c92e82a8c --check
```

The 2026-10-08 refresh adds BMC account persistence, a fixed 32-port ToR,
mlx5 VF queue-capacity recovery, standalone image validation, and bounded
virtual-media reservations and guest BMC connections. The raw upstream BMC
persistence patch is recorded in the DPF manifest. In this refresh DANTE ported
it to its newer pinned infra-controller source in the shared
`vmctl-bmc-runtime.patch`, including both generated-server entry points and the
upstream credential-reload tests. The shared guest launcher bound
`/var/lib/vm-bmc-mock` into the container and passed `--account-state-file`,
and the combined patch digest took part in DPF cache provenance checks.
Since 2026-11-06 upstream bmc-mock persists accounts itself (`--state-file`),
the shared patch is retired, and the adapter input digest replaces the patch
digest in those checks; see `src/dante/pkg/dsx/nico_vm/assets/UPSTREAM.md`.

This refresh includes state schema 50, stack format 0.6, native DPDK/DOCA mlx5
support, updated ToR/EVPN routing, DPU OS recipes, and durable boot-intent
recovery. Upstream recovery observes guest execution and resumes paused boots
through the device gates; it supersedes DANTE's older paused-restart workaround.
Install the matching VM client, daemon, native QEMU, devices and images together.

DANTE adaptations retained:

- Module path `github.com/nvidia/dante/src/vm`, including the embedded SDK.
- Machine-type validation/recreation, explicit QEMU executable selection,
  portable device SDK/TAP validation, and BMC graceful-stop fallback.
- Input-addressed OCI caching, request-scoped registry credentials, portable
  image authorization and helper build inputs.
- The existing MicroK8s control plane and unified BMC image implementation.
- Owned deployment cleanup, firmware-completion acknowledgments, PXE readiness,
  and fresh external FMDS observation.

The DPF adapter selects stock `doca-hbn` chart 3.4.0 and HBN image
`3.4.0-doca3.4.0`, exports the unchanged pinned vendor OVS CNI, and supplies
`flavors/doca-on-v1.yaml` to guarded pre-enrollment flavor initialization.
The internal DPU hardware chart is 1.0.2. Custom HBN/CNI sources, host-link,
VF-link, OVSDB translation, platform-detect and simulated DPF flint are removed.
The DPU-agent image installs checksum-pinned official MFT. The shared base
library and the separate legacy profile retain the helpers they still use.

Native DPU PFs attach directly to each ToR uplink; virtio boot links remain
isolated. DANTE adds the provisioning transit and host return routes on its
owned fabric bridge, and records the MetalLB BGP resources for restoration.
The host lifecycle never requires a standalone NICo control-plane VM.

Local validation establishes source/build readiness, not a live deployment.
Use a fresh dedicated ARM64 host with KVM and sufficient memory for the
13-VM stack. Rebuild images and recreate the owned workspace to adopt this
snapshot; changing source does not migrate running VMs.

## Previous imports (historical)

### Previous unified runtime and DPF import


Refreshed on 2026-10-01 from fetched vmctl `origin/main`, revision
`b62508e73d1c54e98939c0281204104a143f743d`. Both the runtime inputs and
DPF reference were verified against a local Git archive of that exact commit,
independent of the source working tree. All 599 runtime inputs match the
archive before DANTE adaptations. `source-manifest.sha256` records those raw
inputs; its SHA-256 is
`9b26436cc271104abee98b4b1e04d44a51913d95e42458bb738be06946e1500e`.

The active DPF reference contains 445 files with snapshot SHA-256
`1547222c8e11a3782ba09d01f84052770e51fbd971533743cac894c3015e4a07`.
Reproduce the DPF import from that commit. Generated Packer manifests, build
outputs, caches, upstream documentation/tests, superseded BMC recipes and
NICo service-image recipes are excluded. The five CNI unit-test inputs run
by its linked-image builder are retained. Shared inputs and their manifest live
in `nico_vm/assets/reference`; `nico_dpf/assets` holds only the stack and DPU
image inputs. Both stacks use `nico_vm/assets/nico-local/bmc` and its shared
simulator builder.

DANTE retains its existing MicroK8s control plane. The runtime adapter renders
three worker hosts, three native mlx5 DPUs, six BMCs, and one ToR. Each worker
pair shares an mlx5 model and a `power_reset_controller`; the host observes
board power and the DPU chip attachment ensures power is on. Both DPU PFs
share PCI bus 03, at functions 0 and 1. Virtio links carry the host wire and
both external uplinks; native mlx5 owns the guest physical ports.

The runtime refresh includes the corresponding SDK, PCI multifunction/QEMU
frontend, DMA/packet transport, device model, and upstream runtime changes.
The raw reference also includes the board power device and DPU image inputs.
The DPF adapter retains ordinary KVM worker boot settings and workflow-owned
firmware; it does not import the standalone example's nested VMaaS defaults.
Device modules are rehomed only in the staged runtime copy to compile against
DANTE's embedded SDK. Importing a snapshot does not migrate running VMs.

DANTE adaptations retained:

- Module path `github.com/nvidia/dante/src/vm`, including its embedded SDK.
- `machine_type` whitespace validation and recreation policy.
- Explicit QEMU executable overrides, including native device launches.
- BMC graceful-shutdown forced-stop fallback, excluding canceled operations.
- Input-addressed OCI artifact reuse for VM images, native device packages and
  native QEMU, with directory bundles for DANTE guest helpers.
  The project config selects the registry namespace and explicitly enables
  publication; ordinary consumers remain read-only. Keys include source and
  toolchain identities, external recipe inputs, parent images and declared
  checksum-document contents. Copied NICo recipes declare portable SSH identity
  and replace builder authorization with each instance's key at first boot.
  These are DANTE runtime and staging adaptations; the raw upstream manifests
  and imported reference files remain unchanged.
  Existing boot-firmware OCI imports use request-scoped registry credentials;
  firmware files declared by image recipes contribute to those image keys.
  No automatic firmware build/publication cache is added.
- The copied DPF BMC helper durably records an installed-disk boot only after
  independently verifying its current accepted request ID. Task completion and
  boot progress retain that proof across the agent's intentional shutdown and
  proxy restarts; accepting a different request clears it. A copied-image
  systemd dependency requires the installed guest to receive the matching BMC
  acknowledgment before starting `dpu-agent`. The raw reference is unchanged;
  generated helper source and image recipe inputs invalidate affected caches.

The old virtio/software-RDMA HWE adaptation is removed. The native DPU base
uses the captured vendor-driver recipe, DMA kernel helper, guest packet
backend, and separate software OVS instances. The adapter stages the unchanged
provisioner and compiled backend inputs inside the image recipe directory for
cache invalidation. Existing external FMDS verification and control-plane
ownership/cleanup adaptations remain.

See `src/dante/pkg/dsx/nico_dpf/README.md` for test prerequisites and the
fresh-deployment acceptance sequence. Local source and adapter tests do not
establish live DPF or tenant-network acceptance.



Refreshed on 2026-09-30 from published vmctl `main`, revision
`9ebda356ed6c28c3457c164f73e625460ed5715e`, cloned over SSH from
`git@github.com:NVIDIA-dev/vmctl.git`. The runtime and embedded DPF reference
use the same checkout. `source-manifest.sha256` records the unmodified runtime
inputs; its SHA-256 is
`2460bc90c87e1a176af2fb0d58add3e96182c8a4fbbebc057dc6bca591567fff`.

DANTE rehomes `github.com/nvidia-dev/vmctl` to
`github.com/nvidia/dante/src/vm`. The snapshot includes production Go code,
embedded state migrations and native QEMU build inputs, the public device SDK,
the mlx5 model, and the BMC virsh adapter. General upstream test suites,
examples, generated binaries, VM images, caches, runtime state, and Git metadata
are excluded from the runtime. Existing DANTE regression tests are retained.

This refresh includes upstream firmware OCI packages and schema migration 46.
Install the VM client with its matching daemon and native QEMU support.

## DANTE adaptations

- VM `machine_type` remains a stack field that requires recreation. It flows
  through canonical machine resolution and supports `virt,virtualization=on`
  for nested ARM KVM. Values containing whitespace are rejected.
- `VM_QEMU_SYSTEM_AARCH64` and `VM_QEMU_SYSTEM_X86_64` continue to select the
  emulator from the daemon environment. An absolute override also takes precedence
  for native-device launches; that binary must implement the native frontend.
  Bare executable names use the managed native QEMU when installed, otherwise
  the daemon PATH. An invalid absolute override fails instead of silently
  selecting another build.
- BMC graceful shutdown retains DANTE's forced-stop fallback when shutdown
  fails and inspection confirms that the guest is still running. The adapter
  now lives in `internal/app/power.go`; canceled operations do not escalate.

### Artifact directory commands

`vm artifacts key` hashes explicit inputs and build arguments for reusable
helper/runtime directories. `restore` and `push` read `artifact-registry` and
`artifact-publish` from the selected state's `.vm.cfg`. They use the caller's
registry credentials, including Docker configuration and credential helpers.

| Option | Command | Default | Behavior |
| --- | --- | --- | --- |
| `--input PATH` | `key` | Required; repeatable | Hash a source file or directory. Explicit symlinks resolve to their contents; symlinks inside directory trees are rejected. |
| `--arg NAME=VALUE` | `key` | None; repeatable | Include a build setting. Values retain literal commas. Names must be unique and cannot start with `artifact:`. |
| `--kind FAMILY` | `restore`, `push` | `helpers` | Select the artifact family. |
| `--key DIGEST` | `restore`, `push` | Required | SHA-256 input key, with or without the `sha256:` prefix. |
| `--directory PATH` | `restore`, `push` | Required | Restore destination or publication source. Restore requires an absent or empty destination. |
| `--state-dir PATH` | Global option before `artifacts` | Project-selected state | Select the state and its project configuration. |

```sh
artifact_key=$(vm artifacts key --input ./helper-source --arg 'target=linux-arm64')
vm --state-dir ./state artifacts restore --kind helpers \
  --key "$artifact_key" --directory ./restored-helper
vm --state-dir ./state artifacts push --kind helpers \
  --key "$artifact_key" --directory ./built-helper
```

`restore` exits with `0` after verified installation and `3` only when caching
is disabled or the requested manifest is absent. Authentication, transport and
corruption errors are failures, not misses. `push` is a successful no-op unless
publication is enabled; enabled publication refuses different bytes at an
existing input key. VM image builds additionally recheck all declared inputs
after Packer completes and reject publication if they changed during the build.

## Embedded DPF reference

The complete source dependency closure selected by
`src/dante/scripts/import_nico_dpf.py` is imported from the same published
revision without content patches. Its `manifest.json` records every imported
file digest. Reproduce and verify the import using that revision's checkout:

```sh
python3 src/dante/scripts/import_nico_dpf.py /path/to/vmctl
python3 src/dante/scripts/import_nico_dpf.py /path/to/vmctl --check
```

Published main uses stack format 0.1 and four virtio NICs per DPU: OOB, primary
uplink, host link, and secondary uplink. The first-boot template's slot-7 host
lookup now matches the stack. The renderer, image templates, hardware shims,
and verification scripts are imported together; the previous native-device
0.5 DPF topology is replaced. The VM runtime continues to support both stack
formats and native mlx5 devices for other workflows.

The DANTE adapter remains outside the imported snapshot. Its regression test
executes first-boot NIC renames against all three rendered DPUs and requires
serial publication before hardware-init restart.

For this virtio-only DPF topology, the adapter replaces the copied base image's
vendor-driver invocation with Ubuntu Noble's HWE kernel package. It selects
the installed kernel from the HWE package dependency, verifies that `ib_core`,
`ib_uverbs`, `rdma_rxe`, `fwctl`, and `mlx5_fwctl` belong to that kernel's
in-tree modules, and configures GRUB to boot it. This avoids mixing stock RXE
with OFED's incompatible RDMA core. The existing DPU child provisioner still
loads `rdma_rxe` and `fwctl` and requires `/sys/class/fwctl`. The adapter requires
stack format 0.1, virtio NICs, and no native device attachments; the imported
generic vendor-driver profile and reference manifest are unchanged.

The generated provisioner lives inside `library/dpu/build`, and the copied
Packer recipe consumes it there. This includes the adapted package and kernel
logic in VM's build-input hash; a changed base output also invalidates its
dependent image layers. Runtime archive provenance includes the adapter bytes.
Rebuild the DPU/BFB artifacts and recreate the DPF workspace to adopt these
kernel and topology changes; updating sources does not change an already
running attempt or require removing unrelated cached images.

The sections below describe previous imports and their limitations, superseded
by this coherent refresh.

## 2026-09-28 device build and SDK refresh

Pulled upstream commits `09a0f1a4..9a268767` (7 commits) on top of the
2026-09-23 base pin:

- `09a0f1a4` fix: implement mlx5 firmware telemetry counters.
- `391666b8` fix(mlx5): implement Q counters (ALLOC/DEALLOC/QUERY_Q_COUNTER)
  and ACCESS_REG PPCNT/NODE_DESC, needed for a stock (non-blacklisted
  mlx5_ib) Linux 7.0 kernel guest to complete switchdev-mode representor
  probe without the kernel BUG() upstream's HANDOFF.md describes. PPCNT
  returns always-zero counters for the three unconditionally-advertised
  groups; QUERY_VPORT_COUNTER (a separate opcode) is still unimplemented and
  switchdev enablement does not fully succeed on that kernel.
- `b9e9b09e` fix(mlx5): the receive path no longer silently drops frames on
  a full queue; forwardSwitch's external-uplink, host-functions, and
  SF/VF-representor destinations now always report frames consumed and count
  drops (QueueFullDrops/QueueFullRejections) instead of holding them
  indefinitely, which upstream's real-hardware testing found could stall a
  receiver for tens of seconds and collapse TCP's congestion window. Adds
  per-flow switch queues (5-tuple, or Ethernet src/dst/ethertype for non-IP
  traffic) so one stalled flow cannot head-of-line-block unrelated flows.
  Also includes hot-path performance work (precomputed wire-field lookups,
  byte-aligned field access, skipping zero-masked flow-table words, caching
  peer lists) with no behavior change.
- `2f669e08` feat(mlx5): representor miss metering and vendor DPU driver
  (folded into the 2026-09-24 mlx5 device refresh below; re-synced here for
  consistency with the other commits in this range).
- `31c55e4c` feat(devices): `vm devices build` compiles a device's Go main
  package into the local device package cache against a device-only SDK
  embedded in the vm binary (`devicesdk.go`, `pkg/device/descriptor.go`),
  with no vmctl checkout, download, or checked-in `device.json`. Stack
  `build:` declarations use the same builder. `ModulePath` for the embedded
  SDK is rewritten to `github.com/nvidia/dante/src/vm` so device modules
  compile against DANTE's import paths, not upstream's.
- `fc675a88` feat(host): `vm host setup --apply --device-builds` installs a
  checksum-verified, managed Go toolchain (`internal/gotoolchain`, pinned to
  go1.26.7) and a C compiler for native device builds; `vm doctor` reports
  `go`/`cc` availability and the expected managed Go version. Also fixes
  MANAGE_PAGES so drivers that give an empty boot-page set (e.g. the DPU
  image's MLNX_OFED driver) can probe; MANAGE_PAGES's input length check
  changed from fixed 16 bytes to a variable length in units of pages, which
  dante's prior ad-hoc mlx5 refresh had NOT applied (see below).
- `9a268767` Replace DPU OS cli shims with official binaries under a new
  device mock (no vendored-path changes beyond what the commits above cover).

The 2026-09-24 ad-hoc mlx5 device refresh (below) was done from a stale local
vmctl checkout and included one line of drift not present in any upstream
commit: `commands.go`'s short-input gate incorrectly listed `opManagePages`
alongside the fixed-16-byte opcodes, which broke MANAGE_PAGES's new
variable-length page-give path (test failure caught by `go test` and fixed
here by removing it). Several mlx5 `_test.go` files carried over by that same
refresh (`counters_test.go`, `meter_test.go`, `pages_test.go`) were similarly
stale against the new `receive()`/MANAGE_PAGES behavior and have been
re-synced verbatim from upstream.

New vendored packages in this refresh: `internal/devicepackage/build.go`,
`internal/gotoolchain/`, `internal/clients/godownload/`,
`internal/deviceartifact/local.go`, `pkg/device/descriptor.go`, and
`devicesdk.go` (module root). `devices/mlx5/go.mod`/`go.sum` (a standalone
module upstream uses only for its own checkout builds/tests, per its own
comment: "vm builds use its embedded SDK") were deliberately NOT vendored;
`devices/mlx5` stays part of the single `src/vm` module, matching how it was
already integrated. `internal/devicepackage/*_test.go`,
`internal/gotoolchain/toolchain_test.go`,
`internal/clients/godownload/download_test.go`,
`internal/clients/godevice/build_test.go`, `internal/device/build_test.go`,
`internal/host/device_build_setup_test.go`, and their testdata were excluded
as general upstream test suites/tooling, consistent with existing policy.

Caveat: refreshing the embedded DPF reference's `examples/nico-local-dpf`
tree to upstream main (see "Embedded DPF reference" above) broke
`src/dante/pkg/dsx/nico_dpf`'s `TestHostAdapterAgainstSnapshot`
(`adapter_test.py`): device naming (`nic-N` vs `mlx5nic-N`), HBN-owner call
counts, and sysfs-mount error wording all diverge from what that DANTE test
suite expects. This is DANTE product-adapter behavior, not a vendoring
mechanics issue, and was left for a human decision rather than guessed at.

## mlx5 device refresh, 2026-09-24

Refreshed `devices/mlx5` from the local `~/Projects/vm` working tree without
querying Git or claiming a commit revision. The base vmctl runtime and DANTE
adaptations above remain in place. Imported the device's production Go files
and model regression tests, preserving DANTE's module-path rewrite. The embedded
DPF reference contains the same complete device source tree; its existing
example/library topology is preserved.

The update implements representor miss metering through flow-meter ASO,
including meter lifecycle and packet enforcement, and bulk flow counters needed
by the vendor driver's counter-pool cleanup. Upstream isolated ARM vendor-driver
acceptance passed unlimited/limited/restored traffic, counter clearing, refill,
and restart checks. This does not establish VMaaS VPC forwarding. Existing DPUs
need a compatible vendor runtime driver to expose `rep_config/miss_rl_cfg`;
updating the emulated device does not replace their installed drivers.

No vendor kernel driver source is included in this refresh. Per-file upstream
input hashes are recorded in `source-manifest.sha256`; the embedded reference
has its own complete `manifest.json`.
