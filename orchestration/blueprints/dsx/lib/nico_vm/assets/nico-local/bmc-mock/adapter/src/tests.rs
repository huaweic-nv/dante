// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//! End-to-end tests: the adapter's CLI, upstream's libvirt actor and Redfish
//! router, and `testdata/vm-bmc-virsh` standing in for the shim.

use std::time::Duration;

use axum::body::Body;
use axum::http::{Request, StatusCode};
use serde_json::{Value, json};
use tower::ServiceExt;

use super::*;

const IMAGE: &str = "http://example.com/config.img";
const SHIM: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/testdata/vm-bmc-virsh");

async fn request(
    router: &axum::Router,
    method: &str,
    path: &str,
    body: Value,
) -> (StatusCode, Value) {
    let response = router
        .clone()
        .oneshot(
            Request::builder()
                .method(method)
                .uri(path)
                .header("content-type", "application/json")
                .body(Body::from(body.to_string()))
                .unwrap(),
        )
        .await
        .unwrap();
    let status = response.status();
    let bytes = axum::body::to_bytes(response.into_body(), usize::MAX)
        .await
        .unwrap();
    (
        status,
        serde_json::from_slice(&bytes).unwrap_or(Value::Null),
    )
}

fn args(options: &[&str], directory: &std::path::Path) -> Args {
    let uri = format!("test://{}", directory.display());
    let mut command_line = vec!["vm-bmc-mock"];
    command_line.extend_from_slice(options);
    command_line.extend_from_slice(&[
        "--libvirt-domain",
        "power-target",
        "--libvirt-uri",
        &uri,
        "--virsh-path",
        SHIM,
    ]);
    Args::try_parse_from(command_line).unwrap()
}

/// A VM BMC running against the shim stand-in in a temporary control directory.
struct Fixture {
    directory: tempfile::TempDir,
    bmc: VmBmc,
    stop: CancellationToken,
    tasks: JoinSet<()>,
}

impl Fixture {
    async fn start(options: &[&str]) -> Self {
        let directory = tempfile::tempdir().unwrap();
        Self::start_in(directory, options).await
    }

    async fn start_in(directory: tempfile::TempDir, options: &[&str]) -> Self {
        let control = directory.path();
        std::fs::write(control.join("power"), "running\n").unwrap();
        if !control.join("selection").exists() {
            std::fs::write(
                control.join("selection"),
                r#"{"pending":{"boot_device":"disk"}}"#,
            )
            .unwrap();
        }
        let args = args(options, control);
        let stop = CancellationToken::new();
        let mut tasks = JoinSet::new();
        let bmc = start(&args, &mut tasks, stop.clone()).await.unwrap();
        Self {
            directory,
            bmc,
            stop,
            tasks,
        }
    }

    async fn request(&self, method: &str, path: &str, body: Value) -> (StatusCode, Value) {
        request(&self.bmc.router, method, path, body).await
    }

    async fn system(&self) -> String {
        let (_, systems) = self.request("GET", "/redfish/v1/Systems", json!({})).await;
        systems["Members"][0]["@odata.id"]
            .as_str()
            .unwrap()
            .to_owned()
    }

    /// The shim commands run so far.
    fn log(&self) -> Vec<String> {
        std::fs::read_to_string(self.directory.path().join("log"))
            .unwrap_or_default()
            .lines()
            .map(str::to_owned)
            .collect()
    }

    /// Waits for the backend to run one of `commands` after the first `skip`
    /// shim commands, and returns the one it ran.
    async fn wait_for_command(&self, skip: usize, commands: &[&str]) -> String {
        for _ in 0..500 {
            if let Some(command) = self.log()[skip.min(self.log().len())..]
                .iter()
                .find(|command| commands.contains(&command.as_str()))
            {
                return command.clone();
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        panic!("none of {commands:?} ran: {:?}", self.log());
    }

    /// Stops the BMC after its final save, and returns its control directory.
    async fn stop(mut self) -> tempfile::TempDir {
        self.bmc.callbacks.finish().await.unwrap();
        drop(self.bmc);
        self.stop.cancel();
        self.tasks.shutdown().await;
        self.directory
    }
}

#[tokio::test]
async fn serves_media_identity_and_boots_the_exact_medium_once() {
    let directory = tempfile::tempdir().unwrap();
    std::fs::write(
        directory.path().join("selection"),
        r#"{"pending":{"boot_device":"network"}}"#,
    )
    .unwrap();
    let bmc = Fixture::start_in(
        directory,
        &[
            "--machine-role",
            "dpu",
            "--hardware-profile",
            "dell_poweredge_r750",
        ],
    )
    .await;
    let drive = format!("{}/VirtualMedia/ConfigCd", bmc.system().await);
    let drive = drive.as_str();
    let boot = format!("{drive}/Actions/Oem/VM.BootOnce");
    let intent = json!({"Image": IMAGE, "MediaId": "media-1"});

    let (status, body) = bmc.request("GET", drive, json!({})).await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.get("Oem").is_none(), "an empty drive has no identity");
    let (status, _) = bmc.request("POST", &boot, intent.clone()).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "nothing is inserted");

    for write_protected in [false, true] {
        let (status, _) = bmc
            .request(
                "POST",
                &format!("{drive}/Actions/VirtualMedia.InsertMedia"),
                json!({"Image": IMAGE, "WriteProtected": write_protected}),
            )
            .await;
        assert_eq!(status, StatusCode::NO_CONTENT);
        let (_, body) = bmc.request("GET", drive, json!({})).await;
        if write_protected {
            assert_eq!(body["Oem"]["VM"]["MediaId"], "media-1");
            assert_eq!(body["Actions"]["Oem"]["#VM.BootOnce"]["target"], boot);
            assert_eq!(body["Image"], IMAGE, "bmc-mock's resource is kept");
        } else {
            assert!(body.get("Oem").is_none(), "writable media has no identity");
            let (status, _) = bmc.request("POST", &boot, intent.clone()).await;
            assert_eq!(status, StatusCode::BAD_REQUEST);
        }
    }

    for invalid in [
        json!({"Image": IMAGE, "MediaId": "stale"}),
        json!({"Image": "http://example.com/other.img", "MediaId": "media-1"}),
        json!({"Image": IMAGE, "MediaId": ""}),
        json!({"Image": IMAGE}),
    ] {
        let (status, _) = bmc.request("POST", &boot, invalid.clone()).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{invalid}");
    }

    let before = bmc.log().len();
    let (status, body) = bmc.request("POST", &boot, intent.clone()).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(body, intent);
    let commands: Vec<_> = bmc.log()[before..]
        .iter()
        .filter(|command| *command != "domstate")
        .cloned()
        .collect();
    assert_eq!(
        commands,
        [
            "domblklist",
            "boot-selection",
            "boot-default",
            "boot-once-media",
            "reset"
        ],
        "the boot keeps the shim's selection: no boot order is defined before the reset"
    );
    assert_eq!(
        std::fs::read_to_string(bmc.directory.path().join("selection")).unwrap(),
        r#"{"pending":{"boot_device":"media","media_id":"media-1"}}"#
    );
    bmc.stop().await;
}

#[tokio::test]
async fn media_boot_leaves_a_pending_redfish_one_time_override_for_the_next_reset() {
    let bmc = Fixture::start(&["--hardware-profile", "dell_poweredge_r750"]).await;
    let system = bmc.system().await;
    let (status, body) = bmc
        .request(
            "PATCH",
            &system,
            json!({"Boot": {"BootSourceOverrideEnabled": "Once", "BootSourceOverrideTarget": "Pxe"}}),
        )
        .await;
    assert!(status.is_success(), "{status} {body}");
    let drive = format!("{system}/VirtualMedia/ConfigCd");
    let (status, _) = bmc
        .request(
            "POST",
            &format!("{drive}/Actions/VirtualMedia.InsertMedia"),
            json!({"Image": IMAGE, "WriteProtected": true}),
        )
        .await;
    assert_eq!(status, StatusCode::NO_CONTENT);

    let before = bmc.log().len();
    let (status, body) = bmc
        .request(
            "POST",
            &format!("{drive}/Actions/Oem/VM.BootOnce"),
            json!({"Image": IMAGE, "MediaId": "media-1"}),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let media_boot = bmc.log()[before..].to_vec();
    assert!(
        media_boot.iter().any(|command| command == "reset"),
        "{media_boot:?}"
    );
    assert!(
        !media_boot.iter().any(|command| command == "define"),
        "the media boot does not apply the Redfish override: {media_boot:?}"
    );
    let (_, body) = bmc.request("GET", &system, json!({})).await;
    assert_eq!(
        body["Boot"]["BootSourceOverrideEnabled"], "Once",
        "a media boot leaves the Redfish one-time override pending"
    );

    // The next Redfish reset applies the override and consumes it.
    let before = bmc.log().len();
    let (status, _) = bmc
        .request(
            "POST",
            &format!("{system}/Actions/ComputerSystem.Reset"),
            json!({"ResetType": "ForceRestart"}),
        )
        .await;
    assert!(status.is_success(), "{status}");
    bmc.wait_for_command(before, &["reset"]).await;
    let reset = bmc.log()[before..].to_vec();
    let position = reset.iter().position(|command| command == "reset").unwrap();
    assert!(
        reset[..position].iter().any(|command| command == "define"),
        "a Redfish reset applies the boot order first: {reset:?}"
    );
    let mut enabled = Value::Null;
    for _ in 0..500 {
        let (_, body) = bmc.request("GET", &system, json!({})).await;
        enabled = body["Boot"]["BootSourceOverrideEnabled"].clone();
        if enabled == "Disabled" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert_eq!(
        enabled, "Disabled",
        "the Redfish reset consumes the override"
    );
    bmc.stop().await;
}

/// `--hpe-ilo5-legacy-graceful-restart` runs an HPE BMC's `GracefulRestart` as a
/// forced restart, as iLO 5 firmware before 2.90 did. Without it, and for BMCs of
/// other vendors (a Dell host, or a BlueField DPU in an HPE host), a
/// `GracefulRestart` stays a graceful reboot.
#[tokio::test]
async fn hpe_ilo5_legacy_graceful_restart_is_opt_in() {
    const LEGACY: &str = "--hpe-ilo5-legacy-graceful-restart";
    for (options, expected) in [
        (
            &["--hardware-profile", "hpe_proliant_dl380a_gen11", LEGACY][..],
            "reset",
        ),
        (
            &["--hardware-profile", "hpe_proliant_dl380a_gen11"][..],
            "reboot",
        ),
        (
            &["--hardware-profile", "dell_poweredge_r750", LEGACY][..],
            "reboot",
        ),
        (
            &[
                "--hardware-profile",
                "hpe_proliant_dl380a_gen11",
                "--machine-role",
                "dpu",
                LEGACY,
            ][..],
            "reboot",
        ),
    ] {
        let bmc = Fixture::start(options).await;
        let reset = format!("{}/Actions/ComputerSystem.Reset", bmc.system().await);
        let before = bmc.log().len();
        let (status, _) = bmc
            .request("POST", &reset, json!({"ResetType": "GracefulRestart"}))
            .await;
        assert!(status.is_success(), "{options:?}: {status}");
        assert_eq!(
            bmc.wait_for_command(before, &["reset", "reboot"]).await,
            expected,
            "{options:?}"
        );
        if options.contains(&LEGACY) {
            // Other reset types pass through unchanged.
            let before = bmc.log().len();
            let (status, _) = bmc
                .request("POST", &reset, json!({"ResetType": "ForceRestart"}))
                .await;
            assert!(status.is_success(), "{options:?}: {status}");
            assert_eq!(
                bmc.wait_for_command(before, &["reset", "reboot"]).await,
                "reset",
                "{options:?}"
            );
        }
        bmc.stop().await;
    }
}

#[tokio::test]
async fn nvswitch_tray_profiles_run_as_switch_bmcs() {
    let directory = tempfile::tempdir().unwrap();
    for profile in ["nvidia_switch_nd5200_ld", "nvidia_switch_n5700_ld"] {
        let MachineInfo::Host(tray) = args(&["--hardware-profile", profile], directory.path())
            .machine_info()
            .unwrap()
        else {
            panic!("{profile}: an NVSwitch tray runs as a host-role BMC");
        };
        assert_eq!(tray.nvos_mac_addresses.len(), 1, "{profile}");
        assert!(
            tray.switch_serial_number
                .as_deref()
                .is_some_and(|serial| serial.starts_with("MT")),
            "{profile}: {:?}",
            tray.switch_serial_number
        );
        assert!(tray.dpus.is_empty(), "{profile}");
        assert!(
            args(
                &["--hardware-profile", profile, "--dpu-count", "1"],
                directory.path()
            )
            .validate()
            .is_err(),
            "{profile}: a switch tray has no DPUs"
        );

        let bmc = Fixture::start(&["--hardware-profile", profile]).await;
        let (status, system) = bmc
            .request("GET", "/redfish/v1/Systems/System_0", json!({}))
            .await;
        assert_eq!(status, StatusCode::OK, "{profile}");
        assert_eq!(system["PowerState"], "On", "{profile}");
        let before = bmc.log().len();
        let (status, _) = bmc
            .request(
                "POST",
                "/redfish/v1/Systems/System_0/Actions/ComputerSystem.Reset",
                json!({"ResetType": "ForceRestart"}),
            )
            .await;
        assert!(status.is_success(), "{profile}: {status}");
        bmc.wait_for_command(before, &["reset"]).await;
        bmc.stop().await;
    }
    let shelf = Args::try_parse_from([
        "vm-bmc-mock",
        "--hardware-profile",
        "liteon_power_shelf",
        "--libvirt-domain",
        "power-target",
    ])
    .unwrap_err()
    .to_string();
    assert!(
        shelf.contains("hardware profile is not a host, DPU or NVSwitch tray"),
        "{shelf}"
    );
}

#[tokio::test]
async fn dpu_firmware_and_media_follow_the_machine_role() {
    let firmware = [
        "--hardware-profile",
        "hpe_proliant_dl380a_gen11",
        "--dpu-count",
        "1",
        "--dpu-bmc-firmware",
        "test-bmc",
        "--dpu-uefi-firmware",
        "test-uefi",
        "--dpu-bsp-firmware",
        "test-bsp",
        "--dpu-cec-firmware",
        "test-cec",
        "--dpu-nic-firmware",
        "test-nic",
    ];
    // A host's configuration drive is a USB stick beside the OS CD; a DPU's is a CD.
    let cd = &["CD", "DVD"][..];
    for (role, drives) in [
        ("host", &[("Cd", cd), ("ConfigCd", &["USBStick"][..])][..]),
        ("dpu", &[("ConfigCd", cd)][..]),
    ] {
        let mut options = firmware.to_vec();
        options.extend_from_slice(&["--machine-role", role]);
        let bmc = Fixture::start(&options).await;
        for (id, expected) in [
            ("BMC_Firmware", "test-bmc"),
            ("DPU_UEFI", "test-uefi"),
            ("DPU_BSP", "test-bsp"),
            ("Bluefield_FW_ERoT", "test-cec"),
            ("DPU_NIC", "test-nic"),
        ] {
            let version = bmc
                .bmc
                .state
                .update_service_state
                .firmware_version(id)
                .unwrap();
            assert_eq!(version, expected, "{role} {id}");
        }
        let (status, media) = bmc
            .request(
                "GET",
                &format!("{}/VirtualMedia", bmc.system().await),
                json!({}),
            )
            .await;
        assert_eq!(status, StatusCode::OK, "{role}");
        let members: Vec<_> = media["Members"]
            .as_array()
            .unwrap()
            .iter()
            .map(|member| {
                member["@odata.id"]
                    .as_str()
                    .unwrap()
                    .rsplit('/')
                    .next()
                    .unwrap()
                    .to_owned()
            })
            .collect();
        let ids: Vec<_> = drives.iter().map(|(id, _)| *id).collect();
        assert_eq!(members, ids, "{role}");
        for (id, media_types) in drives {
            let (status, drive) = bmc
                .request(
                    "GET",
                    &format!("{}/VirtualMedia/{id}", bmc.system().await),
                    json!({}),
                )
                .await;
            assert_eq!(status, StatusCode::OK, "{role} {id}");
            assert_eq!(drive["MediaTypes"], json!(media_types), "{role} {id}");
        }
        bmc.stop().await;
    }

    let directory = tempfile::tempdir().unwrap();
    assert!(
        args(&["--dpu-bmc-firmware", "test-bmc"], directory.path())
            .validate()
            .is_err(),
        "DPU firmware requires a DPU"
    );
    assert!(
        args(&["--dpu-index", "0"], directory.path())
            .validate()
            .is_err(),
        "a DPU index requires the DPU role"
    );
}

#[tokio::test]
async fn state_file_loads_a_legacy_account_snapshot() {
    let directory = tempfile::tempdir().unwrap();
    let path = directory.path().join("accounts.json");
    // Literal version-1 document written by the retired persistent-accounts patch.
    let legacy = json!({"version":1,"accounts":[{"id":"2","username":"previously-renamed","password":"test-only-rotated","factory_default_password":"factory_password","role_id":"Administrator"}]});
    std::fs::write(&path, legacy.to_string()).unwrap();
    let bmc = Fixture::start_in(directory, &["--state-file", path.to_str().unwrap()]).await;
    // Upstream also persists system and manager state; the legacy accounts must
    // load unchanged and survive its save.
    let loaded = serde_json::to_value(bmc.bmc.state.persisted()).unwrap();
    assert_eq!(loaded["version"], legacy["version"], "{loaded}");
    assert_eq!(loaded["accounts"], legacy["accounts"], "{loaded}");
    let _directory = bmc.stop().await;
    let saved = serde_json::from_slice::<Value>(&std::fs::read(&path).unwrap()).unwrap();
    assert_eq!(saved["accounts"], legacy["accounts"], "{saved}");
}

const HPE_PROFILE: [&str; 2] = ["--hardware-profile", "hpe_proliant_dl380a_gen11"];
const HPE_AUX_CYCLE: &str = "Actions/Oem/Hpe/HpeComputerSystemExt.SystemReset";

/// Forces the host off, as iLO's clients do before an `AuxCycle`, and returns
/// the system's path.
async fn force_off(bmc: &Fixture) -> String {
    let system = bmc.system().await;
    std::fs::write(bmc.directory.path().join("power"), "shut off\n").unwrap();
    let (status, _) = bmc
        .request(
            "POST",
            &format!("{system}/Actions/ComputerSystem.Reset"),
            json!({"ResetType": "ForceOff"}),
        )
        .await;
    assert!(status.is_success(), "{status}");
    for _ in 0..500 {
        let (_, body) = bmc.request("GET", &system, json!({})).await;
        if body["PowerState"] == "Off" {
            return system;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    panic!("the host did not power off");
}

async fn aux_cycle(bmc: &Fixture, system: &str) -> StatusCode {
    bmc.request(
        "POST",
        &format!("{system}/{HPE_AUX_CYCLE}"),
        json!({"ResetType": "AuxCycle"}),
    )
    .await
    .0
}

/// Without a settle time an HPE host BMC rejects iLO's AC power cycle: the
/// shim reaches only the host, and powering it off alone is not that cycle.
#[tokio::test]
async fn hpe_aux_cycle_is_rejected_without_a_settle_time() {
    let bmc = Fixture::start(&HPE_PROFILE).await;
    let system = force_off(&bmc).await;
    assert_eq!(aux_cycle(&bmc, &system).await, StatusCode::BAD_REQUEST);
    bmc.stop().await;
}

/// iLO refuses an AC power cycle while the system is on. The BMC then sends
/// the host no power command and answers at once, not after the settle time.
#[tokio::test]
async fn hpe_aux_cycle_is_refused_while_the_host_is_on() {
    let options = [HPE_PROFILE[0], HPE_PROFILE[1], "--tray-power-settle-seconds", "5"];
    let bmc = Fixture::start(&options).await;
    let system = bmc.system().await;
    let (_, body) = bmc.request("GET", &system, json!({})).await;
    assert_eq!(body["PowerState"], "On");
    let before = bmc.log().len();
    let started = std::time::Instant::now();
    assert_eq!(aux_cycle(&bmc, &system).await, StatusCode::BAD_REQUEST);
    assert!(started.elapsed() < Duration::from_secs(4), "{:?}", started.elapsed());
    let commands = bmc.log()[before..].to_vec();
    assert!(
        !commands
            .iter()
            .any(|command| ["destroy", "shutdown", "reset", "reboot", "start"]
                .contains(&command.as_str())),
        "a refused cycle must not change the host's power: {commands:?}"
    );
    let (_, body) = bmc.request("GET", &system, json!({})).await;
    assert_eq!(body["PowerState"], "On");
    bmc.stop().await;
}

/// Sets the stand-in host's power state, as the shim's target would report it
/// after a power command, and waits for the BMC to serve it.
async fn host_power_becomes(bmc: &Fixture, system: &str, domain_state: &str, power_state: &str) {
    std::fs::write(
        bmc.directory.path().join("power"),
        format!("{domain_state}\n"),
    )
    .unwrap();
    for _ in 0..1000 {
        let (_, body) = bmc.request("GET", system, json!({})).await;
        if body["PowerState"] == power_state {
            return;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    panic!("the host's power state did not become {power_state}");
}

/// The messages in the HPE BMC's integrated event log.
async fn event_log_messages(bmc: &Fixture) -> Vec<String> {
    let (_, managers) = bmc.request("GET", "/redfish/v1/Managers", json!({})).await;
    let manager = managers["Members"][0]["@odata.id"].as_str().unwrap();
    let (status, entries) = bmc
        .request(
            "GET",
            &format!("{manager}/LogServices/IEL/Entries"),
            json!({}),
        )
        .await;
    assert!(status.is_success(), "{status}");
    entries["Members"]
        .as_array()
        .expect("the event log lists its entries")
        .iter()
        .map(|entry| entry["Message"].as_str().unwrap_or_default().to_owned())
        .collect()
}

fn count(commands: &[String], command: &str) -> usize {
    commands.iter().filter(|ran| *ran == command).count()
}

/// With a settle time, an accepted AC power cycle keeps the host off that
/// long, then powers it on the way a Redfish `On` does, and answers: one start,
/// recorded in the event log as a server whose power came back. A forced
/// restart after it is an ordinary restart of a running host. Forced off and
/// cycled again, the host gets the same.
#[tokio::test]
async fn hpe_aux_cycle_keeps_the_host_off_for_the_settle_time_then_powers_it_on() {
    let options = [HPE_PROFILE[0], HPE_PROFILE[1], "--tray-power-settle-seconds", "1"];
    let bmc = Fixture::start(&options).await;
    for attempt in 1..=2 {
        let system = force_off(&bmc).await;
        let before = bmc.log().len();
        let restored = count(&event_log_messages(&bmc).await, "Server power restored.");
        let started = std::time::Instant::now();
        assert_eq!(aux_cycle(&bmc, &system).await, StatusCode::OK, "attempt {attempt}");
        assert!(
            started.elapsed() >= Duration::from_secs(1),
            "attempt {attempt} answered after {:?}",
            started.elapsed()
        );
        assert_eq!(
            bmc.wait_for_command(before, &["start", "reset", "reboot"]).await,
            "start",
            "attempt {attempt}"
        );
        host_power_becomes(&bmc, &system, "running", "On").await;
        for _ in 0..500 {
            if count(&event_log_messages(&bmc).await, "Server power restored.") > restored {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        assert_eq!(
            count(&event_log_messages(&bmc).await, "Server power restored."),
            restored + 1,
            "attempt {attempt}: the event log records the power-on"
        );
        let (status, _) = bmc
            .request(
                "POST",
                &format!("{system}/Actions/ComputerSystem.Reset"),
                json!({"ResetType": "ForceRestart"}),
            )
            .await;
        assert!(status.is_success(), "attempt {attempt}: {status}");
        bmc.wait_for_command(before, &["reset"]).await;
        let commands = bmc.log()[before..].to_vec();
        assert_eq!(count(&commands, "start"), 1, "attempt {attempt}: {commands:?}");
    }
    bmc.stop().await;
}

/// A client that gave up on its request and sent it again, through Redfish and
/// the backend as it does on a site. The backend serves one cycle at a time,
/// so the repeated request reaches the tray only when the first cycle is over.
/// It must not start a second settle time: both requests succeed, the second
/// right after the first, and the host is started once, when the first settle
/// time ends, not a settle time later.
#[tokio::test]
async fn hpe_aux_cycle_repeated_while_it_runs_is_one_cycle_and_one_start() {
    const SETTLE: Duration = Duration::from_secs(2);
    let options = [HPE_PROFILE[0], HPE_PROFILE[1], "--tray-power-settle-seconds", "2"];
    let bmc = Fixture::start(&options).await;
    let system = force_off(&bmc).await;
    let before = bmc.log().len();
    let started = std::time::Instant::now();
    let first = async {
        let status = aux_cycle(&bmc, &system).await;
        (status, started.elapsed())
    };
    let repeated = async {
        tokio::time::sleep(Duration::from_millis(500)).await;
        let status = aux_cycle(&bmc, &system).await;
        (status, started.elapsed())
    };
    // When the shim is first told to start the host.
    let start = async {
        loop {
            if count(&bmc.log()[before.min(bmc.log().len())..], "start") > 0 {
                return started.elapsed();
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
    };
    let ((first, first_at), (repeated, repeated_at), start_at) =
        tokio::join!(first, repeated, start);
    assert_eq!(first, StatusCode::OK);
    assert_eq!(repeated, StatusCode::OK);
    assert!(first_at >= SETTLE, "the first request was answered after {first_at:?}");
    assert!(
        repeated_at >= first_at && repeated_at < SETTLE + Duration::from_millis(1500),
        "the repeated request was answered after {repeated_at:?}, the first after {first_at:?}: \
         it must not wait a second settle time"
    );
    assert!(
        start_at >= SETTLE && start_at < SETTLE + Duration::from_millis(1500),
        "the host was started after {start_at:?}: once the first settle time is over, \
         not behind a second one"
    );
    // Nothing more is started afterwards.
    tokio::time::sleep(SETTLE + Duration::from_millis(500)).await;
    let commands = bmc.log()[before..].to_vec();
    assert_eq!(count(&commands, "start"), 1, "{commands:?}");
    assert_eq!(count(&commands, "destroy"), 0, "{commands:?}");
    bmc.stop().await;
}

/// A request that reaches the BMC after a cycle's power-on was sent is a new
/// cycle, even right after it and with the host still reported off: it keeps
/// the host off for a settle time of its own and powers it on again.
#[tokio::test]
async fn hpe_aux_cycle_sent_after_a_cycle_ended_is_a_new_cycle() {
    let options = [HPE_PROFILE[0], HPE_PROFILE[1], "--tray-power-settle-seconds", "1"];
    let bmc = Fixture::start(&options).await;
    let system = force_off(&bmc).await;
    let before = bmc.log().len();
    assert_eq!(aux_cycle(&bmc, &system).await, StatusCode::OK);
    assert_eq!(bmc.wait_for_command(before, &["start"]).await, "start");
    // The stand-in host still reports off, so the next cycle is accepted.
    let again = std::time::Instant::now();
    assert_eq!(aux_cycle(&bmc, &system).await, StatusCode::OK);
    assert!(again.elapsed() >= Duration::from_secs(1), "{:?}", again.elapsed());
    for _ in 0..500 {
        if count(&bmc.log()[before..], "start") == 2 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    let commands = bmc.log()[before..].to_vec();
    assert_eq!(count(&commands, "start"), 2, "{commands:?}");
    bmc.stop().await;
}

/// A client's own power-on that arrives during the settle time is accepted
/// and waits for the cycle: the host is not started before the settle time
/// ends, and both requests succeed.
#[tokio::test]
async fn hpe_aux_cycle_holds_a_client_power_on_until_the_settle_time_ends() {
    let options = [HPE_PROFILE[0], HPE_PROFILE[1], "--tray-power-settle-seconds", "2"];
    let bmc = Fixture::start(&options).await;
    let system = force_off(&bmc).await;
    let before = bmc.log().len();
    let reset = format!("{system}/Actions/ComputerSystem.Reset");
    let client_power_on = async {
        tokio::time::sleep(Duration::from_millis(500)).await;
        let (status, _) = bmc.request("POST", &reset, json!({"ResetType": "On"})).await;
        tokio::time::sleep(Duration::from_millis(500)).await;
        let early = bmc.log()[before..].to_vec();
        (status, early)
    };
    let (cycle, (power_on, early)) = tokio::join!(aux_cycle(&bmc, &system), client_power_on);
    assert_eq!(cycle, StatusCode::OK);
    assert!(power_on.is_success(), "{power_on}");
    assert_eq!(
        count(&early, "start"),
        0,
        "the host must stay off for the settle time: {early:?}"
    );
    assert_eq!(bmc.wait_for_command(before, &["start"]).await, "start");
    host_power_becomes(&bmc, &system, "running", "On").await;
    bmc.stop().await;
}

/// If the host does not start after the settle time, the cycle is still
/// answered, the host stays off, and the BMC goes on serving: the client's
/// own power-on works once the host can start.
#[tokio::test]
async fn hpe_aux_cycle_survives_a_host_that_does_not_start() {
    let options = [HPE_PROFILE[0], HPE_PROFILE[1], "--tray-power-settle-seconds", "1"];
    let bmc = Fixture::start(&options).await;
    let system = force_off(&bmc).await;
    let failing = bmc.directory.path().join("start-fails");
    std::fs::write(&failing, "").unwrap();
    let before = bmc.log().len();
    assert_eq!(aux_cycle(&bmc, &system).await, StatusCode::OK);
    assert_eq!(bmc.wait_for_command(before, &["start"]).await, "start");
    tokio::time::sleep(Duration::from_millis(200)).await;
    let (_, body) = bmc.request("GET", &system, json!({})).await;
    assert_eq!(body["PowerState"], "Off");
    std::fs::remove_file(&failing).unwrap();
    let after_failure = bmc.log().len();
    let (status, _) = bmc
        .request(
            "POST",
            &format!("{system}/Actions/ComputerSystem.Reset"),
            json!({"ResetType": "On"}),
        )
        .await;
    assert!(status.is_success(), "{status}");
    assert_eq!(bmc.wait_for_command(after_failure, &["start"]).await, "start");
    bmc.stop().await;
}

#[test]
fn a_tray_power_settle_time_is_for_host_bmcs_and_stays_below_a_client_timeout() {
    let directory = tempfile::tempdir().unwrap();
    let parse = |options: &[&str]| args(options, directory.path()).validate();
    assert!(parse(&["--tray-power-settle-seconds", "30"]).is_ok());
    assert!(parse(&["--tray-power-settle-seconds", "40"]).is_ok());
    assert!(parse(&["--tray-power-settle-seconds", "0"]).is_err());
    // The backend gives the settle time and the power-on after it 45 seconds
    // together: a longer settle time would leave no time to request it.
    assert!(parse(&["--tray-power-settle-seconds", "41"]).is_err());
    assert!(parse(&["--tray-power-settle-seconds", "45"]).is_err());
    assert!(
        parse(&["--machine-role", "dpu", "--tray-power-settle-seconds", "30"]).is_err(),
        "a DPU BMC has no tray to cycle"
    );
}

/// iLO's factory reset action has the effect of the standard one on a VM BMC:
/// the rotated account is back at its factory password, and the saved state's
/// factory reset count rises by one. A BMC guest can read that count from the
/// state file to tell a factory reset from an ordinary restart.
#[tokio::test]
async fn hpe_factory_reset_restores_the_account_and_raises_the_saved_reset_count() {
    let directory = tempfile::tempdir().unwrap();
    let path = directory.path().join("state.json");
    let rotated = json!({"version":1,"accounts":[{"id":"2","username":"previously-renamed","password":"test-only-rotated","factory_default_password":"factory_password","role_id":"Administrator"}]});
    std::fs::write(&path, rotated.to_string()).unwrap();
    let options = [
        HPE_PROFILE[0],
        HPE_PROFILE[1],
        "--state-file",
        path.to_str().unwrap(),
    ];
    let bmc = Fixture::start_in(directory, &options).await;
    let before = serde_json::to_value(bmc.bmc.state.persisted()).unwrap();
    assert_eq!(before["accounts"][0]["password"], "test-only-rotated");
    let count = before["factory_reset_generation"].as_u64().unwrap();
    let (_, managers) = bmc.request("GET", "/redfish/v1/Managers", json!({})).await;
    let manager = managers["Members"][0]["@odata.id"].as_str().unwrap();
    let (_, advertised) = bmc.request("GET", manager, json!({})).await;
    let target = advertised["Oem"]["Hpe"]["Actions"]["#HpeiLO.ResetToFactoryDefaults"]["target"]
        .as_str()
        .expect("the HPE manager advertises its factory reset action")
        .to_owned();
    assert_eq!(
        target,
        format!("{manager}/Actions/Oem/Hpe/HpeiLO.ResetToFactoryDefaults")
    );
    // The body libredfish sends.
    let (status, _) = bmc
        .request(
            "POST",
            &target,
            json!({"Action": "HpeiLO.ResetToFactoryDefaults", "ResetType": "Default"}),
        )
        .await;
    assert!(status.is_success(), "{status}");
    let after = serde_json::to_value(bmc.bmc.state.persisted()).unwrap();
    assert_eq!(after["factory_reset_generation"], count + 1, "{after}");
    let account = &after["accounts"][0];
    assert_eq!(
        account["password"], account["factory_default_password"],
        "the account is back at its factory password: {after}"
    );
    assert_ne!(account["password"], "test-only-rotated");
    let _directory = bmc.stop().await;
    let saved = serde_json::from_slice::<Value>(&std::fs::read(&path).unwrap()).unwrap();
    assert_eq!(
        saved["factory_reset_generation"],
        count + 1,
        "the reset count must reach the state file: {saved}"
    );
}

/// `--chassis-serial` is the serial an HPE or Supermicro host BMC's Redfish system
/// and chassis report, such as its VM's SMBIOS serial. Without it the serial stays
/// derived from the BMC's MAC address, and the host's DPUs keep theirs either way.
#[tokio::test]
async fn chassis_serial_replaces_the_mac_derived_serial() {
    const SERIAL: &str = "DSX-CSC-0001";
    let directory = tempfile::tempdir().unwrap();
    let host_info = |options: &[&str]| match args(options, directory.path()).machine_info().unwrap()
    {
        MachineInfo::Host(host) => host,
        MachineInfo::Dpu(_) => panic!("{options:?}: not a host"),
    };
    for profile in ["hpe_proliant_dl380a_gen11", "supermicro_server"] {
        let host = ["--hardware-profile", profile, "--dpu-count", "1"];
        let configured = [&host[..], &["--chassis-serial", SERIAL]].concat();
        let default = host_info(&host);
        assert_eq!(
            default.serial,
            default.bmc_mac_address.to_string().replace(':', "")
        );
        let overridden = host_info(&configured);
        assert_eq!(overridden.serial, SERIAL);
        assert_eq!(overridden.bmc_mac_address, default.bmc_mac_address);
        assert_eq!(overridden.dpus.len(), 1);
        assert_eq!(overridden.dpus[0].serial, default.dpus[0].serial);

        let bmc = Fixture::start(&configured).await;
        for path in ["/redfish/v1/Systems/1", "/redfish/v1/Chassis/1"] {
            let (status, body) = bmc.request("GET", path, json!({})).await;
            assert_eq!(status, StatusCode::OK, "{profile} {path}");
            assert_eq!(body["SerialNumber"], SERIAL, "{profile} {path}");
        }
        bmc.stop().await;
    }

    // A DPU BMC, and host profiles whose system or chassis reports another
    // serial, refuse it before the BMC starts.
    for options in [
        &[
            "--machine-role",
            "dpu",
            "--hardware-profile",
            "hpe_proliant_dl380a_gen11",
        ][..],
        &["--hardware-profile", "generic_ami"][..],
        &["--hardware-profile", "nvidia_switch_n5700_ld"][..],
    ] {
        assert!(
            args(options, directory.path()).machine_info().is_ok(),
            "{options:?}"
        );
        let options = [options, &["--chassis-serial", SERIAL]].concat();
        assert!(
            args(&options, directory.path()).machine_info().is_err(),
            "{options:?}"
        );
    }

    for invalid in ["", "DSX CSC", "DSX;CSC", "DSX/CSC"] {
        assert!(
            Args::try_parse_from([
                "vm-bmc-mock",
                "--chassis-serial",
                invalid,
                "--libvirt-domain",
                "power-target",
            ])
            .is_err(),
            "{invalid:?}"
        );
    }
}

/// `--reinsert-virtual-media-on-start` fetches an inserted medium from its URL again before a
/// Redfish reset starts the host, as a BMC that streams remote media while its host boots.
#[tokio::test]
async fn reinsert_virtual_media_on_start_fetches_the_media_again_before_a_reset() {
    for (options, fetches) in [
        (&["--hardware-profile", "dell_poweredge_r750"][..], 0),
        (
            &[
                "--hardware-profile",
                "dell_poweredge_r750",
                "--reinsert-virtual-media-on-start",
            ][..],
            1,
        ),
    ] {
        let bmc = Fixture::start(options).await;
        let system = bmc.system().await;
        let (status, _) = bmc
            .request(
                "POST",
                &format!("{system}/VirtualMedia/ConfigCd/Actions/VirtualMedia.InsertMedia"),
                json!({"Image": IMAGE}),
            )
            .await;
        assert_eq!(status, StatusCode::NO_CONTENT);
        let before = bmc.log().len();
        let (status, _) = bmc
            .request(
                "POST",
                &format!("{system}/Actions/ComputerSystem.Reset"),
                json!({"ResetType": "ForceRestart"}),
            )
            .await;
        assert!(status.is_success(), "{options:?}: {status}");
        bmc.wait_for_command(before, &["reset"]).await;
        let commands = bmc.log()[before..].to_vec();
        let reset = commands.iter().position(|command| command == "reset").unwrap();
        assert_eq!(
            commands[..reset]
                .iter()
                .filter(|command| *command == "update-device")
                .count(),
            fetches,
            "{options:?}: {commands:?}"
        );
        bmc.stop().await;
    }
}
