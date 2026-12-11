<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# Embedded NICo VM source inputs

These source-only assets were derived from the `examples/nico-local` and
`examples/nico-e2e/images/{dpu-agent,dhcp-server}` trees in the sibling `vm`
development repository on 2026-08-21. Generated qcow images, Packer manifests,
caches, runtime state, and example prose are intentionally excluded.

The SHA-256 of the sorted `sha256sum` manifest for the included upstream files
was `a888a9fbac21ed18547f89213c71e2889fd2c360e2adec14f0017bc980a70ca7`.
DANTE then adapted the orchestration scripts for streamed sudo credentials,
mandatory forced reconciliation, MicroK8s-owned Multus readiness, exact NICo
state snapshot and restoration, best-effort partial-state cleanup, and building the
embedded TFTP helper without depending on the sibling `vm` Go module. Default
source-derived binaries and registry images are rebuilt instead of trusting
fixed-name outputs left by an earlier deploy.

The manifest digest above identifies the exact imported source snapshot before
the DANTE adaptations. The adapted copies in this directory are DANTE source
files licensed under Apache-2.0, as declared by their SPDX headers and the
repository's root `LICENSE` file.

On 2026-10-01 the DPF and non-DPF BMC paths were unified here. Both use
`nico-local/bmc`, `nico-local/build-bmc-mock.sh`, and one simulator patch,
`nico-local/bmc-mock/vmctl-bmc-runtime.patch`. The default source is
infra-controller commit `921fe91f7826bb0947e47c9fda74578c26639e32`, recorded
in `nico-local/bmc-mock/source.env`. Config may override the source directory,
repository, or full commit. Builds use isolated copies and exact patch
applicability; the original checkout is never patched.

On 2026-10-08 the shared patch also adopted vmctl PR #244's persistent
AccountService implementation, ported to this newer simulator's grouped CLI
and generic callback APIs. Both generated BMC backends load the guest-owned
account file before serving requests. The raw upstream patch remains in the
reference manifest; the combined runtime patch is the build/cache identity.
The launcher mounts `/var/lib/vm-bmc-mock` read-write and selects `accounts.json`.

The unified patch combines successful-reset event logs and one-shot boot
handling with DPF's media identity and explicit media boot actions. Periodic
power observation, unknown-state handling, configurable firmware inventory,
and persistent Redfish boot selection are already in the pinned upstream.
The former separate firmware/boot-order/event-log patches and DPF simulator
copy have been removed. Both x86_64 and aarch64 guest images use the native
`vm-bmc-virsh` adapter and daemon power protocol.

On 2026-11-06 the BMC moved from a patched bmc-mock to the `vm-bmc-mock`
adapter. Upstream infra-controller now carries the event-log, durable-account,
standalone `ResetToDefaults` and HPE factory-password behavior that
`vmctl-bmc-runtime.patch` added, plus four library seams (router extension,
virtual-media drive lock, exclusive libvirt session and the
`restart_loads_persistent_definition` flag). `nico-local/bmc-mock/adapter`
serves the VM's media identity and `VM.BootOnce` on those seams and is built as
`crates/vm-bmc-mock` of the pinned source with `nico-local/bmc-mock/Containerfile`.
The adapter, its lock update and the Containerfile were
imported from NVIDIA's vmctl-library `584fbdde7454a907425876c4ab349c5c4fddff4d`
(`library/bmc/adapter` and `library/bmc/bmc-mock/Containerfile`). They match
that revision except for one Containerfile comment, which names
`build-bmc-mock.sh` instead of `assemble.sh`, and `adapter/testdata/vm-bmc-virsh`,
which accepts only the argument forms that DANTE's `vm-bmc-virsh` shim accepts
and renders the bmc-mock drives (see the shim note in `src/vm/UPSTREAM.md`).
Compare the copies with that revision when the adapter is refreshed. The copies keep their upstream copyright and MIT
license notices, and `THIRD_PARTY_NOTICE` lists them; the image license label
is `MIT AND Apache-2.0`, as upstream. `vmctl-bmc-runtime.patch` was removed, and the default
source moved to commit `25655bd505236315190b5019dae3f826048e2042`. `hpe-warm-reset.patch`
was replaced by the adapter's opt-in `--hpe-ilo5-legacy-graceful-restart`,
which `nico-local/bmc/run-bmc.sh` enables only when
`BMC_HPE_ILO5_LEGACY_GRACEFUL_RESTART=true`.

On 2026-11-17 `nico-local/bmc/run-bmc.sh` started running every BMC as a
standalone BMC: the adapter's `--redfish-auth` with the durable factory
accounts, and a persistent per-BMC self-signed certificate (`--cert-path`)
named by `BMC_TLS_SERVER_NAME`. The `BMC_REDFISH_AUTH` and
`BMC_TLS_CERTIFICATE` settings were removed, so no BMC serves unauthenticated
Redfish or the certificate built into the image. NICo already authenticates
with the factory credentials it is given and accepts self-signed BMC
certificates.

The adapter can serve a host BMC's AC power cycle (HPE iLO `AuxCycle`) with
`--tray-power-settle-seconds`, which `nico-local/bmc/run-bmc.sh` passes only
when `BMC_TRAY_POWER_SETTLE_SECONDS` is set. The BMC then keeps the host off
for that time, powers it on again the way a Redfish `On` does, and answers
the cycle; its event log records the power-on. If the host does not start,
the cycle is still answered and the host stays off. Its shim reaches only the
host, so it relies on something else to power the tray's DPUs off meanwhile
and cannot check that. Without the setting the BMC rejects the cycle. For this the default source moved on 2026-12-05 to commit
`018bb3322d3c9cb58622e1cf01f0515e149f506e`, the first that serves the HPE
actions and has `LibvirtCallbacks::with_tray_power_cycle`. That source builds
with Rust 1.100.0, so the Containerfile's toolchain image moved to the digest
its bmc-mock Dockerfile uses, and `Cargo.lock.patch` was regenerated for its
`Cargo.lock`.

On 2026-12-08 the adapter gained `--chassis-serial`, which vmctl-library's
copy does not have. It replaces the serial bmc-mock derives from the BMC's MAC
address with the configured one, which Redfish reports as the host's system and
chassis `SerialNumber`; the host's DPUs keep their serials. Only a host-role BMC
with the `hpe_proliant_dl380a_gen11` or `supermicro_server` profile accepts
it, the profiles whose system and chassis both report that serial; other
profiles and DPU BMCs, whose
serial must match their host's inventory, refuse it at startup.
`nico-local/bmc/run-bmc.sh` passes it only when `BMC_CHASSIS_SERIAL` is set,
so a BMC without the setting reports the serial it did before.

DPF source inputs from vmctl `c2fc9c4b8f82b8eba4d5d2fc2d042a2c92e82a8c`
live in `reference`, with host adaptation scripts in `adapter` and only DPU
image inputs and the stack in `../../nico_dpf/assets`. The importer manifest
records each raw input and its storage path. DANTE's existing BMC recipe
replaces the upstream BMC recipes; service images remain owned by
`build-nico-images`. See `src/vm/UPSTREAM.md` for runtime provenance.

On 2026-10-13 the embedded native devices and their runtime dependencies were
refreshed to `942b5e663d9559ff15d722cce1fbdae8a7a054c5`, matching `src/vm`.
The profile and image recipes retain their existing inputs. The manifest's
`runtime_source_revision` identifies the new runtime inputs separately from
the profile's `source_revision`. Use the importer's `--runtime-only` mode to
repeat this scoped refresh without replacing the profile.

On 2026-09-08 the embedded Packer recipes were aligned with vmctl's current
recipe metadata contract. Runtime image metadata now uses reserved top-level
`local.vm_*` values, and the retired manifest post-processor and
`packer-manifest.json` cache dependency are intentionally absent.

The production source for `vm` and `vm-bmc-virsh` now lives under DANTE's
top-level `src/` tree. `Dockerfile.dante` cross-compiles those tools into
`/dante/src/nico-vm-tools`; the lifecycle client streams the `vm` executable
matching the controller/managed-host architecture and the amd64 BMC adapter to
the managed host and records their content digests. No vm source checkout is
required on the target host. The NVUE DPU shim (`nico-hardware-shim`,
`nico-flint`) that the non-DPF DPUs ran has been removed.
