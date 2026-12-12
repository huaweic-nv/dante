// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//! The VM BMC: a generated bmc-mock BMC backed by the vm-bmc-virsh shim.
//!
//! bmc-mock's libvirt backend runs unchanged. This binary describes the shim's
//! restart semantics to it and adds the VM's Redfish OEM extensions; see
//! `redfish.rs`. It accepts the libvirt-mode options of upstream `bmc-mock`
//! that the VM launchers pass, and also accepts the NVSwitch tray profiles as
//! host-role BMCs.

mod media;
mod redfish;
mod tray;

use std::borrow::Cow;
use std::collections::BTreeMap;
use std::net::{Ipv4Addr, Ipv6Addr, SocketAddr};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, OnceLock, Weak};
use std::time::Duration;

use bmc_mock::libvirt::{Config, LibvirtActor, LibvirtCallbacks};
use bmc_mock::mac_address_pool::{
    Config as MacAddressConfig, MacAddressPool, PoolConfig as MacAddressPoolConfig,
    RangesConfig as MacAddressRangesConfig,
};
use bmc_mock::{
    ActionError, BmcState, Callbacks, DpuFirmwareVersions, DpuMachineInfo, DpuSettings,
    HardwareType, HostMachineInfo, ListenerOrAddress, MachineInfo, MachineRouterOptions,
    ResourceResetType, VirtualMediaDeviceConfig,
};
use clap::{Parser, ValueEnum};
use mac_address::MacAddress;
use tokio::task::JoinSet;
use tokio_util::sync::CancellationToken;

#[derive(Clone, Copy, Debug, Eq, PartialEq, ValueEnum)]
enum MachineRole {
    Host,
    Dpu,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, ValueEnum)]
enum StateBackend {
    Libvirt,
}

/// Parses a bmc-mock hardware profile that a VM BMC can serve: a host, a DPU,
/// or an NVSwitch tray. A tray runs as a host-role BMC: its machine model
/// already gives it the switch chassis, NVOS MAC and serial, and no DPUs.
fn parse_hardware_profile(value: &str) -> Result<HardwareType, String> {
    let hardware_type = serde_json::from_value(serde_json::Value::String(value.to_owned()))
        .map_err(|_| format!("unknown hardware profile: {value}"))?;
    match hardware_type {
        HardwareType::LiteOnPowerShelf | HardwareType::DeltaPowerShelf => Err(format!(
            "hardware profile is not a host, DPU or NVSwitch tray: {value}"
        )),
        hardware_type => Ok(hardware_type),
    }
}

/// Parses a serial number for `--chassis-serial`: a nonempty word of letters,
/// digits, `.`, `_` and `-`, as hardware serials are.
fn parse_chassis_serial(value: &str) -> Result<String, String> {
    if value.is_empty()
        || !value
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-'))
    {
        return Err(format!("invalid chassis serial: {value:?}"));
    }
    Ok(value.to_owned())
}

/// Generated VM BMC backed by the vm-bmc-virsh shim.
#[derive(Debug, Parser)]
struct Args {
    #[clap(short, long)]
    cert_path: Option<String>,
    #[clap(short, long, default_value_t = 1266)]
    port: u16,
    #[clap(long, value_parser = parse_hardware_profile, default_value = "generic_ami")]
    hardware_profile: HardwareType,
    #[clap(long, value_enum, default_value_t = MachineRole::Host)]
    machine_role: MachineRole,
    #[clap(long)]
    dpu_count: Option<u8>,
    #[clap(long)]
    dpu_index: Option<u8>,
    #[clap(long, default_value_t = 0)]
    instance_index: u8,
    #[clap(long)]
    dpu_bmc_firmware: Option<String>,
    #[clap(long)]
    dpu_uefi_firmware: Option<String>,
    #[clap(long)]
    dpu_bsp_firmware: Option<String>,
    #[clap(long)]
    dpu_cec_firmware: Option<String>,
    #[clap(long)]
    dpu_nic_firmware: Option<String>,
    /// The serial number of the host this BMC manages, which Redfish reports as
    /// its system and chassis `SerialNumber`; for example the serial in the
    /// VM's SMBIOS. Without it, bmc-mock derives the serial from the BMC's MAC
    /// address. Only a host-role BMC with the `hpe_proliant_dl380a_gen11` or
    /// `supermicro_server` profile accepts it: other profiles report other
    /// serials, and a DPU's
    /// serial must match the one its host's inventory reports. The host's DPUs
    /// keep their own serials.
    #[clap(long, value_parser = parse_chassis_serial)]
    chassis_serial: Option<String>,
    /// How long one virtual media insert may take: the vm daemon's virtual media import budget
    /// (.vm.cfg timeouts.virtual-media-import) and some margin. Unset keeps bmc-mock's 30 seconds.
    #[clap(long)]
    virtual_media_timeout_seconds: Option<u64>,
    /// Answer InsertMedia and EjectMedia once the change is queued, as a BMC that attaches a
    /// remote image at once; the drive reports the image at once and is cleared if the import
    /// fails. For an installer image whose import takes longer than a Redfish client waits.
    #[clap(long)]
    virtual_media_returns_when_queued: bool,
    /// Fetch inserted HTTP(S) media from their URLs again whenever a power command starts the
    /// host, as a BMC that streams remote media while its host boots; a medium that cannot be
    /// fetched again is ejected. For an installer that checks its host read the image again.
    #[clap(long)]
    reinsert_virtual_media_on_start: bool,
    #[clap(long)]
    redfish_auth: bool,
    /// Accepted for compatibility with upstream launch options; only libvirt is supported.
    #[clap(long, value_enum, default_value_t = StateBackend::Libvirt)]
    state_backend: StateBackend,
    /// Durable BMC state, as upstream bmc-mock's `--state-file`.
    #[clap(long)]
    state_file: Option<PathBuf>,
    #[clap(long)]
    libvirt_domain: String,
    #[clap(long, default_value = "vm:///system")]
    libvirt_uri: String,
    #[clap(long, default_value = "/usr/local/libexec/vm-bmc-virsh")]
    virsh_path: PathBuf,
    /// Run a Redfish `GracefulRestart` as `ForceRestart` on a BMC that reports
    /// vendor HPE, as HPE iLO 5 firmware before 2.90 did (HPE advisory
    /// a00133982en_us). Current iLO firmware restarts gracefully, so this is off
    /// by default; enable it only for a controller that relies on the old
    /// behavior. BMCs of other vendors are unaffected.
    #[clap(long)]
    hpe_ilo5_legacy_graceful_restart: bool,
    /// Serve a host BMC's AC power cycle (HPE `AuxCycle`) by keeping the host
    /// off for this many seconds, then powering it on again and answering;
    /// see `tray.rs`. Without it the BMC rejects an AC power cycle, because
    /// the shim reaches only the host itself. Set it only where something
    /// else powers the tray's DPUs off while their host is off: the BMC
    /// cannot check that it did. A Redfish client gives up on the request
    /// after its own timeout (libredfish: 60 seconds), and the backend gives
    /// the settle time and the power-on after it 45 seconds together, so the
    /// value is 1 to 40.
    #[clap(long)]
    tray_power_settle_seconds: Option<u64>,
}

/// The longest settle time. The pinned bmc-mock libvirt backend gives the
/// tray's cycle 45 seconds in all (its `TRAY_POWER_CYCLE_TIMEOUT`, which is
/// not public), and the cycle is the settle time and then the request for the
/// host's power-on: a settle time of 45 seconds would run into that limit
/// before the power-on is requested. Forty leaves five seconds for it, and
/// still answers before a Redfish client with a 60-second request timeout
/// gives up.
const MAX_TRAY_POWER_SETTLE_SECONDS: u64 = 40;

impl Args {
    fn dpu_count(&self) -> u8 {
        self.hardware_profile
            .fixed_number_of_dpu()
            .or(self.dpu_count)
            .unwrap_or(match self.machine_role {
                MachineRole::Host => 0,
                MachineRole::Dpu => self.dpu_index.map_or(1, |index| index.saturating_add(1)),
            })
    }

    fn has_dpu_firmware(&self) -> bool {
        [
            &self.dpu_bmc_firmware,
            &self.dpu_uefi_firmware,
            &self.dpu_bsp_firmware,
            &self.dpu_cec_firmware,
            &self.dpu_nic_firmware,
        ]
        .iter()
        .any(|version| version.is_some())
    }

    /// Rejects the option combinations upstream bmc-mock rejects, and a
    /// `--chassis-serial` the BMC would not report.
    fn validate(&self) -> eyre::Result<()> {
        if let Some(fixed) = self.hardware_profile.fixed_number_of_dpu()
            && let Some(dpu_count) = self.dpu_count
            && dpu_count != fixed
        {
            eyre::bail!(
                "invalid DPU count for profile {:?}. specified: {dpu_count}. expect: {fixed}",
                self.hardware_profile,
            );
        }
        if self.dpu_index.is_some() && self.machine_role != MachineRole::Dpu {
            eyre::bail!("DPU index must be specified only for DPU machine role");
        }
        let dpu_count = self.dpu_count();
        if self.machine_role == MachineRole::Dpu && self.dpu_index.unwrap_or(0) >= dpu_count {
            eyre::bail!("DPU index must be less than the configured DPU count");
        }
        if self.has_dpu_firmware() && dpu_count == 0 {
            eyre::bail!("DPU firmware options require at least one DPU");
        }
        if let Some(seconds) = self.tray_power_settle_seconds {
            if self.machine_role != MachineRole::Host {
                eyre::bail!("a tray power settle time must be specified only for host machine role");
            }
            if !(1..=MAX_TRAY_POWER_SETTLE_SECONDS).contains(&seconds) {
                eyre::bail!(
                    "the tray power settle time must be 1 to {MAX_TRAY_POWER_SETTLE_SECONDS} seconds"
                );
            }
        }
        // The HPE and Supermicro server profiles' Redfish system and chassis both
        // report the host's serial; other profiles report other serials for one
        // or the other.
        if self.chassis_serial.is_some()
            && (self.machine_role != MachineRole::Host
                || !matches!(
                    self.hardware_profile,
                    HardwareType::HpeProliantDl380aGen11 | HardwareType::SupermicroServer
                ))
        {
            eyre::bail!(
                "--chassis-serial requires the host machine role and the hpe_proliant_dl380a_gen11 or supermicro_server profile"
            );
        }
        Ok(())
    }

    fn machine_info(&self) -> eyre::Result<MachineInfo> {
        self.validate()?;
        let instance = self.instance_index;
        let mut pool = MacAddressPool::new(MacAddressConfig {
            pool: Some(MacAddressPoolConfig::new(
                MacAddress::new([2, 0, 0, instance, 0, 0]),
                16,
            )?),
            ranges: Some(MacAddressRangesConfig::new(
                MacAddress::new([6, 0, 0, instance, 0, 0]),
                16,
                8,
            )?),
        });
        let dpu_settings = || DpuSettings {
            firmware_versions: DpuFirmwareVersions {
                bmc: self.dpu_bmc_firmware.clone(),
                uefi: self.dpu_uefi_firmware.clone(),
                bsp: self.dpu_bsp_firmware.clone(),
                cec: self.dpu_cec_firmware.clone(),
                nic: self.dpu_nic_firmware.clone(),
            },
            ..DpuSettings::default()
        };
        let dpu_count = self.dpu_count();
        Ok(match self.machine_role {
            MachineRole::Host => {
                let dpus = (0..dpu_count)
                    .map(|_| DpuMachineInfo::new(self.hardware_profile, &mut pool, dpu_settings()))
                    .collect();
                let mac_range = pool
                    .allocate_range_config()
                    .map_err(|error| eyre::eyre!("MAC address pool: {error:?}"))?;
                let mut host =
                    HostMachineInfo::new(self.hardware_profile, dpus, &mut pool, mac_range);
                if let Some(serial) = &self.chassis_serial {
                    host.serial.clone_from(serial);
                }
                MachineInfo::Host(host)
            }
            MachineRole::Dpu => {
                let index = self.dpu_index.unwrap_or(0);
                let dpu = (0..=index)
                    .map(|_| DpuMachineInfo::new(self.hardware_profile, &mut pool, dpu_settings()))
                    .last()
                    .expect("at least one DPU");
                MachineInfo::Dpu(dpu)
            }
        })
    }

    /// The drives upstream's libvirt launcher configures, at the shim's targets.
    /// A host has the OS CD and the configuration drive; a DPU has only the latter.
    /// A host's configuration drive is a USB stick, as on hosts whose BMC mounts
    /// an installer's seed image over USB beside the OS CD; a DPU's is a CD.
    /// The guest sees a disk either way: the shim presents every medium as one.
    fn virtual_media(&self) -> (Vec<VirtualMediaDeviceConfig>, BTreeMap<String, String>) {
        let drive = |id: &'static str, name: &'static str, media_types: &[&'static str]| {
            VirtualMediaDeviceConfig {
                id: Cow::Borrowed(id),
                name: Cow::Borrowed(name),
                media_types: media_types.iter().copied().map(Cow::Borrowed).collect(),
            }
        };
        let mut devices = vec![];
        let mut targets = BTreeMap::new();
        if self.machine_role == MachineRole::Host {
            devices.push(drive("Cd", "Operating System Virtual CD", &["CD", "DVD"]));
            targets.insert("Cd".to_owned(), "sdb".to_owned());
            devices.push(drive("ConfigCd", "Configuration Virtual USB", &["USBStick"]));
        } else {
            devices.push(drive("ConfigCd", "Configuration Virtual CD", &["CD", "DVD"]));
        }
        targets.insert("ConfigCd".to_owned(), "sdc".to_owned());
        (devices, targets)
    }
}

/// A started VM BMC: its router, state and backend.
struct VmBmc {
    router: axum::Router,
    state: Arc<BmcState<LibvirtCallbacks>>,
    callbacks: Arc<LibvirtCallbacks>,
}

async fn start(
    args: &Args,
    tasks: &mut JoinSet<()>,
    stop: CancellationToken,
) -> eyre::Result<VmBmc> {
    let machine_info = args.machine_info()?;
    let (devices, targets) = args.virtual_media();
    let (actor, callbacks) = LibvirtActor::new(
        Config {
            state_file: args.state_file.clone(),
            virsh_path: args.virsh_path.clone(),
            uri: args.libvirt_uri.clone(),
            domain: args.libvirt_domain.clone(),
            virtual_media_targets: targets.clone(),
            // The vm daemon relaunches the target from its saved definition on
            // reboot and reset, and consumes its boot selection there.
            restart_loads_persistent_definition: true,
            virtual_media_timeout: args.virtual_media_timeout_seconds.map(Duration::from_secs),
            virtual_media_returns_when_queued: args.virtual_media_returns_when_queued,
            reinsert_virtual_media_on_start: args.reinsert_virtual_media_on_start,
        },
        stop.clone().drop_guard(),
    );
    // The tray's power-on goes through the backend, which exists only once the
    // tray's cycle is part of it: set below.
    let backend = Arc::new(OnceLock::<Weak<LibvirtCallbacks>>::new());
    let callbacks = match args.tray_power_settle_seconds {
        Some(seconds) => {
            let backend = backend.clone();
            // A Redfish `On`: the backend refuses it if the host is not off,
            // queues it behind the cycle it is serving, and records it in the
            // BMC's event log when it has run.
            let power_on: tray::PowerOn = Arc::new(move || {
                let backend = backend.clone();
                Box::pin(async move {
                    let Some(callbacks) = backend.get().and_then(Weak::upgrade) else {
                        return Err(ActionError::Internal(eyre::eyre!(
                            "the BMC's backend is not running"
                        )));
                    };
                    callbacks.computer_system_reset(ResourceResetType::On).await
                })
            });
            let tray = Arc::new(tray::TraySettle::new(Duration::from_secs(seconds), power_on));
            callbacks.with_tray_power_cycle(move || {
                let tray = tray.clone();
                async move { tray.cycle().await }
            })
        }
        None => callbacks,
    };
    let callbacks = Arc::new(callbacks);
    // Cannot be set already: this is the only place that sets it.
    let _ = backend.set(Arc::downgrade(&callbacks));
    let vm = Arc::new(redfish::VmMedia {
        callbacks: callbacks.clone(),
        domain: args.libvirt_domain.clone(),
        targets,
    });
    // Set below, once the router reports the BMC's vendor.
    let legacy_graceful_restart = Arc::new(AtomicBool::new(false));
    let restart = legacy_graceful_restart.clone();
    let (router, state) = bmc_mock::machine_router_with_extension(
        &machine_info,
        callbacks.clone(),
        String::default(),
        args.redfish_auth,
        MachineRouterOptions {
            virtual_media_devices: Some(devices),
            ..MachineRouterOptions::default()
        },
        |router, state| {
            redfish::extend(router, state, vm, restart)
                .layer(axum::middleware::from_fn(tray::note_arrival))
        },
    );
    if args.hpe_ilo5_legacy_graceful_restart {
        let vendor = redfish::service_root_vendor(&router).await;
        let enabled = vendor.as_deref() == Some("HPE");
        legacy_graceful_restart.store(enabled, Ordering::Relaxed);
        tracing::info!(
            ?vendor,
            enabled,
            "HPE iLO 5 legacy GracefulRestart emulation requested"
        );
    }
    let state = Arc::new(state);
    actor.run(&state, tasks, stop).await?;
    Ok(VmBmc {
        router,
        state,
        callbacks,
    })
}

/// Binds the Redfish port on every address: dual-stack where IPv6 is available,
/// IPv4 otherwise.
fn bind(port: u16) -> std::io::Result<std::net::TcpListener> {
    let listener = std::net::TcpListener::bind(SocketAddr::from((Ipv6Addr::UNSPECIFIED, port)))
        .or_else(|_| {
            std::net::TcpListener::bind(SocketAddr::from((Ipv4Addr::UNSPECIFIED, port)))
        })?;
    listener.set_nonblocking(true)?;
    Ok(listener)
}

async fn shutdown_signal() -> std::io::Result<()> {
    let mut terminate = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())?;
    tokio::select! {
        result = tokio::signal::ctrl_c() => result,
        _ = terminate.recv() => Ok(()),
    }
}

#[tokio::main]
async fn main() -> eyre::Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()),
        )
        .init();
    let args = Args::parse();
    tracing::info!(
        hardware_type = ?args.hardware_profile,
        role = ?args.machine_role,
        "Using generated VM BMC"
    );
    let stop = CancellationToken::new();
    let mut tasks = JoinSet::new();
    let bmc = start(&args, &mut tasks, stop.clone()).await?;
    let mut server = bmc_mock::CombinedServer::run_router(
        "vm-bmc-mock",
        bmc.router,
        Some(ListenerOrAddress::Listener(bind(args.port)?)),
        bmc_mock::tls::server_config(args.cert_path.as_deref())?,
    );
    let result = tokio::select! {
        result = server.wait() => result.map_err(eyre::Report::from),
        result = shutdown_signal() => result.map_err(eyre::Report::from),
        result = tasks.join_next(), if !tasks.is_empty() => match result {
            Some(Ok(())) | None => Err(eyre::eyre!("BMC backend stopped unexpectedly")),
            Some(Err(error)) => Err(error.into()),
        },
    };
    // Stop accepting mutations before taking the final snapshot.
    let server_result = server.stop().await;
    let persistence_result = bmc.callbacks.finish().await;
    drop(bmc.state);
    tasks.shutdown().await;
    result?;
    server_result?;
    persistence_result
}

#[cfg(test)]
mod tests;
