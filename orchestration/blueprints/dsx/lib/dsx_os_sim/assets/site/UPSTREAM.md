<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# dsx-site simulator sources

This directory holds the dsx-site simulator files that `dsx-site.sh` runs on
the target host. DANTE stages them as `site/` next to DANTE's own in-tree
`dante/nico-local` tree.

## Notes

- The simulator uses DANTE's in-tree `nico_vm/assets/nico-local` unpatched:
  `bmc/run-bmc.sh`, its first boot and unit, and the `vm-bmc-mock` adapter
  (`bmc-mock/`). The BMCs run in `run-bmc.sh`'s standalone mode, which
  `stack-arm64.yaml` selects with `BMC_REDFISH_AUTH` and
  `BMC_TLS_CERTIFICATE=self-signed`. Every BMC starts on its factory
  credentials; `configure-dsx-bmc-auth.sh` gives the CSC BMCs the site
  credential and NICo's ingest rotates the others.
- The host BMCs set `VM_BMC_GRACEFUL_RESTART_FORCE_AFTER: 4m` (vmctl #336),
  which `run-bmc.sh` passes to the BMC container. A host at its UEFI shell
  ignores the ACPI shutdown of a Redfish `GracefulRestart`, for example
  after its DPU came back too late for its network boot. The BMC's vmctl shim
  then forces the restart after 4 minutes. The value stays below the vm
  daemon's 5-minute graceful shutdown timeout, so the shim forces the restart
  while the graceful one still runs. The DPU BMCs do not set it.
- The host BMCs of the four units the DPU BMC proxy follows (`dhs`, `dh`,
  `dh2`, `dh3`) set `BMC_TRAY_POWER_SETTLE_SECONDS: 30`, which `run-bmc.sh`
  passes to the `vm-bmc-mock` adapter. A unit on stock DPU BMC firmware
  (`stock_dpu_bmc.units`) is not behind the proxy, so nothing cuts its DPU
  while its host is off: `stock-dpu-bmc-roles.py` removes the setting from
  that unit's host BMC, which then rejects the cycle. NICo's full power cycle of an HPE host
  forces the host off and then sends iLO's `AuxCycle`. A host BMC reaches only
  its host, so it can neither stop the DPU nor see its power state. The
  proxy's power follower stops the DPU when it sees the host stopped. The BMC
  therefore keeps the host off for 30 seconds, then powers it on again, as a
  server set to power on when AC power returns does, and answers the cycle.
  The power-on is the BMC's ordinary one: the unit's board power device
  starts the DPU with its host, and the BMC's event log records "Server
  power restored.", which is what NICo looks for before it goes on; left
  off, the host would get NICo's forced restart, which a powered-off host
  refuses. The 30 seconds are an assumption about the follower, not a
  check: it needs the follower to have seen the host running before, and to
  list the machines within that time. The pinned bmc-mock source below has
  the HPE actions and the tray power cycle hook.
- A BMC factory reset also restarts the BMC's network, as a real BMC's restart
  does. bmc-mock's VM backend restores only the BMC's own state, so the BMC
  guest image carries vmctl-library's factory reset network service
  (DANTE's `nico-local/bmc/reset-network.sh` and
  `vm-bmc-reset-network.service`, copied unchanged; the table below pins their
  commit and digests) and a drop-in (`vm-nico-bmc-reset-network.conf`) that
  makes `vm-nico-bmc.service` bring it up and record the reset count before
  the simulator starts. The service does nothing unless a BMC's
  environment sets `BMC_FACTORY_RESET_NETWORK=true`, which the host BMCs of
  `dhs`, `dh`, `dh2` and `dh3` do: their addresses are leased from NICo, and
  NICo's decommission factory resets a host BMC, withholds DHCP from it and
  waits for it to ask again. After a factory reset the service takes each
  interface that holds a DHCP lease down, drops the leased address, brings it
  up and starts a new DHCP client, and records the reset in
  `/var/lib/vm-bmc-reset-network/events.log` in the guest. On the bootstrap
  static addresses it changes nothing. The DPU BMCs and the CSC's BMCs do not
  set it. vmctl-library's `library/bmc/README.md` describes the service.
- Only `csc-host-bmc` sets `BMC_CHASSIS_SERIAL` (`DSX-CSC-0001`, csc-host's
  SMBIOS serial), which `run-bmc.sh` passes to the adapter as
  `--chassis-serial`; the adapter accepts it only for a host BMC with the
  `hpe_proliant_dl380a_gen11` or `supermicro_server` profile. csc-host-bmc
  uses `supermicro_server`, the vendor of the CSC hosts the
  `cscHostAutoImage` component reimages; the data hall host BMCs stay HPE. The other
  BMCs keep bmc-mock's MAC-derived serials
  (`0200000N0004` for a host, `MT0200000N0003` for a DPU), which the data hall
  site configurations' expected machines name.
- The site starts its own role stacks (`start-dsx-site-stacks.sh`); DANTE no
  longer has a hardware-only mode. `node-first-boot.sh` is the node image's
  first-boot hook, from DANTE's last nico-local node image.
- The DPF DPUs start on blank targets (`nico-local/blank-dpu`). Each DPU BMC
  has vmctl-library's BlueField-3 RShim device, and `dpu-bmc-proxy` installs
  the stock BFB through it when DPF asks for one, with DPF's `bf.cfg` and the
  virtual-board suffix `dpf-bfcfg/make-bfcfg-suffix.py` writes. It serves the
  BFB at `/bfb/SHA256/NAME` on both OOB gateways' media port; a site config's
  NICo `[dpf.deployments.bf3] bfb_url` names that URL.
- `dpu-bmc-proxy` accepts a `DPU_OS` `SimpleUpdate` in two shapes and refuses
  anything else, naming both:

  | Shape | `TransferProtocol` | `ImageURI` | BFB check | `bf.cfg` |
  | --- | --- | --- | --- | --- |
  | DPF | `HTTPS` | `<private IPv4>[:port]/bfb/??<bfb>,bfcfg/<name>?/bfb-to-install` | Fetched from DPF's registry, verified with DPF's CA in the BMC truststore; SHA-256 is the pinned stock BFB's | DPF's, then the virtual-board suffix |
  | NICo native | `HTTP` | `<DNS name or IPv4>[:port]//public/blobs/internal/aarch64/preingestion.bfb` | Fetched over plain HTTP; a well-formed BlueField-3 BFB of any build, its SHA-256 recorded | The virtual-board suffix alone |

  The native shape is the request NICo sends to return a DPU to its vanilla
  OS when it decommissions a managed host. The proxy resolves the server's
  name with the DNS of the BMC's own OOB gateway (the area's relay DNS,
  `handoff-dsx-dhcp.sh`), fetches only that path, from an address in the
  site's networks, without following redirects and up to 4 GiB
  (`nativeInstall.maxBytes`).

  Which vanilla BFB a NICo release publishes as `preingestion.bfb` is NICo's
  choice and changes between releases, so the proxy does not require the
  pinned stock BFB's digest. It requires a well-formed BlueField-3 BFB:

  | Check | Refused when |
  | --- | --- |
  | Framing | The stream is empty or is not a sequence of BFB image records: 24-byte header with magic `0x13026642`, format 1.0 to 1.2, three header words |
  | Completeness | A header or payload is cut short, bytes follow the last record, or a record's bitmap names a following image that is missing |
  | Integrity | A payload's CRC-32 differs from its header's |
  | Bounds | More than 1024 image records, or more bytes than the limit |
  | Platform | The BFB carries no software inventory with `BF3_UEFI` and `BF3_BSP` |

  These checks catch a truncated or corrupted download and a file that is
  not a BFB. They are not a signature check and do not show the image boots.
  A refused BFB fails the task with the reason and installs nothing.

  The DPU's BMC always installs the site's pinned stock BFB, never the
  downloaded bytes: the virtual board and its suffix are qualified with that
  BFB only. The proxy records the BFB NICo named in the BMC's `state.json`
  (`nativeBfb`: URL, SHA-256, size, image count, its software inventory and
  whether it is the pinned BFB), logs it and names it in the task's message.
  When NICo publishes another build, the log carries a notice, the task's
  message names both builds, and the firmware inventory reports the pinned
  BFB's versions, which are the installed ones. NICo's
  managed image (`forge.bfb`) is refused. The native task's messages carry
  the `MessageId` NICo's Redfish client requires, and after a native install
  the BlueField system reports `BootProgress.LastState` `OSRunning`, which
  NICo waits for; DPF's replies are unchanged. The suffix skips its one
  DPF-only install step for a native install, the normalization of DPF's
  cloud-init seed; the DPF pieces it writes (kubelet node IP, HBN AppArmor,
  the nl2doca heal timer) stay inert until DPF provisions the DPU again.
- The lock files have no URLs or registry names. Catalog tags come from build
  inputs. `import-vmctl-images.sh` imports from the artifact catalog.
- Package and source mirrors are `DSX_SITE_*` settings with public defaults.
- The `dpu-bmc-proxy` Go sources are stored as `*.go.txt` and `go.mod.txt`.
  `Archive()` restores their names.
- Every file has an SPDX header or a `.license` sidecar.

The `DSX OS simulator assets` section of `THIRD_PARTY_NOTICE` at the
repository root gives the license notice for these files.

## Pinned sources

| Input | Repository | Revision | Use |
| --- | --- | --- | --- |
| VM layer | `vmctl` | `875e656b22c99690d3af74df815bdec0f24e05fd` (main, #350) | `dsx-site.sh`; reference archive SHA-256 `bf5f7a9924900ae8a217d71349c1f2276777bb03a660e6020310a2ce9a61c3a0` |
| Device models (`mlx5`, `power_reset_controller`, `rshim`) | `vmctl-library` | `37c96f48f6b4e17ce84c27d1e6f798f3f77f9533` | `dsx-site.sh`; built against the vmctl pin above |
| Native QEMU | `vmctl`'s own recipe | QEMU 11.1.0, build ID `c076efd3c4e9d068778638c8e51966411ce8c24b9084f341c23e15f23891f390` (arm64) | `native-devices-arm64.lock.json`; `dsx-site.sh` `build_native_qemu` |
| VM layer, with a stock DPU BMC unit only (temporary) | `vmctl` | `a11c65ef77ebe772c8d44b0099852aa7f6eec8da` (main, #372) | `dsx-site.sh` `STOCK_DPU_BMC_VMCTL_PIN`, used when `stock_dpu_bmc.units` names a unit and no revision is set; reference archive SHA-256 `0f71352f8be9830540fe347e4378247a19754b754fd24325f320b7cbe591837b`. Retire with the next pin move |
| Device models, with a stock DPU BMC unit only (temporary) | `vmctl-library` | `26b623dda122ff8298502df5f36c9d456ddc2333` (main, #81) | `dsx-site.sh` `STOCK_DPU_BMC_VMCTL_LIBRARY_PIN`; adds `bluefield-fru` |
| Native QEMU, with a stock DPU BMC unit only (temporary) | `vmctl`'s own recipe | QEMU 11.1.0, build ID `3eb61aad572e87c91000273c8ea6b2b248ae7a765233a8d1becc96af99932598` (arm64) | `native-devices-arm64-stock-dpu-bmc.lock.json` |
| bmc-mock | `huaweic-nv/infra-controller` (the Supermicro server profile, on top of `dsx-ai-factory/infra-controller` `018bb3322d3c9cb58622e1cf01f0515e149f506e`) | `f7a6a3a2abba28eea601ac4adc6f8dfd72d03fa9` (DANTE's `nico-local/bmc-mock/source.env`) | `build-dante-bmc-image.sh`; archive SHA-256 `4df6fccc9de55d3504d0e2d7fa23dd6d5b2034e5cf402718dd72c4eeb364aac4` |
| BMC factory reset network service | `vmctl-library` | `ba47d51f7aeb25954fa5f1e8059082e8d937b511` (main, #85), `library/bmc/reset-network.sh` and `library/bmc/vm-bmc-reset-network.service` | DANTE's `nico-local/bmc/`, installed by `build-bmc-image-guest.sh`; SHA-256 `22e088255ea25d3ee8961257fb1d11445ff3a0b78898f5943da515192a8f7295` and `95902ca87fc59338b0dfb4e9f3194a03a5946544203c2801b17e0db69848cf33`. Independent of the two device pins above |
| Stock BFB | NVIDIA BlueField BFBs | `bf-bundle-3.4.0-92_26.04_ubuntu-24.04_64k_prod.bfb`, SHA-256 `691173d8fa6926f79549683ce885347fdf0eee686b3eb54bd176af7b078bf8d1` (DANTE's stock-bfb.json) | `configure-dsx-dpu-bmc-proxy.sh` (`DSX_SITE_STOCK_BFB_URL`) |
| RShim tools | NVIDIA DOCA 3.4.0, Ubuntu 24.04 arm64 | `rshim_2.7.3-0.g17aaf11.2604086_arm64.deb`, SHA-256 `b796cf5ec6b665acfb957f83df5a6a6be5b505bf5c3e67aaa10fa913e8f31cbb` | `build-vmctl-images.sh` BMC image (`DSX_SITE_RSHIM_DEB_URL`) |
| InfraSim | InfraSim (`stratum_repository`) | `9b3e6d37c06410d3756544c3df2a18e88bc13695` | `rack-sim/` and `ds9/` image, built by `dsx-site.sh` `build_stratumsim` |
| Base cloud image | Ubuntu 22.04 | `release-20261020` | `build-vmctl-images.sh` (`cloud_image_url`, `cloud_image_sha256`); the BMC and DPU images upgrade to Ubuntu 24.04 from snapshot `20261022T000000Z` |
| Router image packages | Debian trixie | snapshot `20261120T000000Z` (Debian 13.7) | `build-vmctl-images.sh` (`debian_trixie_snapshot`, `debian_snapshot_url`); `debian-router.packages` pins that snapshot's versions |
| Host container base image | `docker.io/library/ubuntu:24.04` | `sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391` (multi-architecture index, 2026-12-04) | `host-container/Containerfile` (`host_container.base_image`) |
| NVKE node OS image (`csc_host_os: nvke`) | [dsx-ai-factory/nvke](https://github.com/dsx-ai-factory/nvke) `os-image/v0.2.0` (v0.22.0), non-FDE, Ubuntu 24.04.5, Kubernetes v1.36.3, Packer 1.15.4 | `400c24fb6465b042be883d6b62472528520d6291` | `nvke/nvke-node-arm64.lock.json`; built by `dsx-site.sh` `build_nvke_os_image` with the repository's Packer recipe, then `nvke/build-nvke-vmctl-image.sh` adds the vmctl guest contract and the CSC bootstrap tools (nerdctl 2.3.5, kind v0.32.0, kubectl v1.36.0, helm v4.2.4, clusterctl v1.12.3, oras 1.3.0), pinned by SHA-256 in the same lock |

The `vmctl_revision`, `vmctl_library_revision` and `infrasim_commit` settings
replace the vmctl, vmctl-library and InfraSim revisions for a run.

## Carried patches

None. `build-vm-source.sh` combines vmctl and vmctl-library at the selected
commits and changes only the devices' `go.mod` `replace` directives to point
at the combined tree. `stage_source` checks the staged source for a marker of each
vmctl feature that the site uses: `update-device` in the BMC shim (#330),
`vm stack identity` (#334), the BMC GracefulRestart escalation (#336), the
one-shot network boot (#308), UEFI HTTP boot (#309) and the persistent TPM
(#310).

The DPUs set `netboot: {protocols: [http]}` in `stack-arm64.yaml` (vmctl #309), so
the DPU firmware network-boots over UEFI HTTP only. The hosts set `tpm: {}` (vmctl #310): each
host has a persistent swtpm TPM 2.0, signed by the CA in `<state>/tpm-ca`.

## Sources that need credentials

Every artifact has a build recipe. The InfraSim (formerly StratumSim) recipe
reads sources that are not public yet: `stratum_repository`, which has no
default, and the private Cargo Git dependencies of InfraSim. Set
`stratum_repository`, and `stratum_git_token` if the repositories need
credentials.

If the configured registry has the InfraSim image, a run does not need the
credentials.
