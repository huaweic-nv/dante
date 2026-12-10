// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"bytes"

	"errors"
	"fmt"

	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	dante_exec "github.com/nvidia/dante/src/dante/pkg/exec"
)

func useDryRun(t *testing.T) {
	t.Helper()
	previousMode := dante_exec.DefaultExecMode
	previousRecordFile := dante_exec.DefaultRecordFile
	dante_exec.DefaultExecMode = "dry-run"
	dante_exec.DefaultRecordFile = ""
	t.Cleanup(func() {
		dante_exec.DefaultExecMode = previousMode
		dante_exec.DefaultRecordFile = previousRecordFile
	})
}

func TestRuntimePackagesIncludeARMBuildSupport(t *testing.T) {
	installed := make(map[string]bool, len(runtimePackages))
	for _, packageName := range runtimePackages {
		installed[packageName] = true
	}
	for _, required := range []string{"qemu-system-arm", "qemu-efi-aarch64", "qemu-user-static", "gcc-aarch64-linux-gnu"} {
		if !installed[required] {
			t.Errorf("runtime package set is missing %s", required)
		}
	}
}

func TestQEMUUserPackageSelection(t *testing.T) {
	for _, tc := range []struct {
		name, available, want, failure string
	}{
		{"older-ubuntu", "qemu-user-static", "qemu-user-static", ""},
		{"ubuntu-26", "qemu-user qemu-user-binfmt", "qemu-user qemu-user-binfmt", ""},
		{"missing-binfmt", "qemu-user", "", "qemu-user-binfmt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Model apt metadata availability, including apt-cache's success with
			// no package stanza for an unavailable package.
			script := `set -euo pipefail
apt-cache() {
  for candidate in ${AVAILABLE_PACKAGES}; do
    if [ "$2" = "$candidate" ]; then
      printf 'Package: %s\n' "$candidate"
    fi
  done
}
` + qemuUserPackagesRemoteScript + `printf '%s\n' "$qemu_user_packages"`
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "AVAILABLE_PACKAGES="+tc.available)
			output, err := cmd.CombinedOutput()
			if tc.failure != "" {
				if err == nil || !strings.Contains(string(output), "unavailable: "+tc.failure) {
					t.Fatalf("expected missing-package failure; got %v: %s", err, output)
				}
				return
			}
			if err != nil || strings.TrimSpace(string(output)) != tc.want {
				t.Fatalf("package selection = %q, %v; want %q", output, err, tc.want)
			}
		})
	}
}

func TestUninstallRetainsSharedHostPackages(t *testing.T) {
	installed := make(map[string]bool, len(runtimePackages))
	for _, packageName := range runtimePackages {
		installed[packageName] = true
	}
	uninstalled := make(map[string]bool)
	for _, packageName := range uninstallPackages() {
		uninstalled[packageName] = true
	}
	for packageName := range retainedRuntimePackages {
		if !installed[packageName] {
			t.Errorf("retained package %s is not installed by the task", packageName)
		}
		if uninstalled[packageName] {
			t.Errorf("shared host package %s would be removed", packageName)
		}
	}
	for _, packageName := range []string{"packer", "qemu-system-x86", "qemu-system-arm", "golang-go"} {
		if !uninstalled[packageName] {
			t.Errorf("task-owned package %s is missing from uninstall", packageName)
		}
	}
}

func TestPackageOwnershipMarkerSurvivesWorkspaceRemoval(t *testing.T) {
	workingDirectory := "/home/devtech1/nico/vm"
	marker := packageOwnershipMarker(workingDirectory)
	if marker != "/home/devtech1/nico/.vm.dante-installed-packages" {
		t.Fatalf("packageOwnershipMarker() = %q", marker)
	}
	if strings.HasPrefix(marker, workingDirectory+"/") {
		t.Fatalf("package ownership marker would be removed with the VM workspace: %s", marker)
	}
	kvmMarker := kvmGroupOwnershipMarker(workingDirectory)
	if kvmMarker != "/home/devtech1/nico/.vm.dante-kvm-group-added" {
		t.Fatalf("kvmGroupOwnershipMarker() = %q", kvmMarker)
	}
	if strings.HasPrefix(kvmMarker, workingDirectory+"/") {
		t.Fatalf("KVM group ownership marker would be removed with the VM workspace: %s", kvmMarker)
	}
}

func TestValidateWorkingDirectory(t *testing.T) {
	for _, valid := range []string{"/home/devtech1/nico-vm", "/opt/dante/nico-vm", "/var/lib/dante-nico-vm"} {
		got, err := validateWorkingDirectory(valid)
		if err != nil || got != valid {
			t.Fatalf("validateWorkingDirectory(%q) = %q, %v", valid, got, err)
		}
	}
	for _, invalid := range []string{
		"", ".", "relative/path", "/", "/home", "/home/devtech1", "/opt/nico\nvm",
		"/etc/dante/nico-vm", "/usr/local/dante-nico-vm", "/run/dante/nico-vm",
	} {
		if _, err := validateWorkingDirectory(invalid); err == nil {
			t.Fatalf("validateWorkingDirectory(%q) unexpectedly succeeded", invalid)
		}
	}
}

func TestValidateRemotePath(t *testing.T) {
	got, err := validateRemotePath("remote_vm_source_path", "/home/ubuntu/src/vm/../vm")
	if err != nil || got != "/home/ubuntu/src/vm" {
		t.Fatalf("validateRemotePath() = %q, %v", got, err)
	}
	for _, invalid := range []string{"relative/vm", "/home/ubuntu/vm\nnext"} {
		if _, err := validateRemotePath("remote_vm_source_path", invalid); err == nil {
			t.Fatalf("validateRemotePath(%q) unexpectedly succeeded", invalid)
		}
	}
}

func TestBundledVMBinaryPathMatchesTargetArchitecture(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("DANTE_NICO_VM_TOOLS_DIR", directory)
	for machine, want := range map[string]string{
		"amd64":   filepath.Join(directory, "linux-amd64", "vm"),
		"x86_64":  filepath.Join(directory, "linux-amd64", "vm"),
		"arm64":   filepath.Join(directory, "linux-arm64", "vm"),
		"aarch64": filepath.Join(directory, "linux-arm64", "vm"),
	} {
		architecture, err := normalizeLinuxArchitecture(machine)
		if err != nil {
			t.Errorf("normalizeLinuxArchitecture(%q): %v", machine, err)
			continue
		}
		if got := bundledVMBinaryPathForArchitecture(architecture); got != want {
			t.Errorf("bundledVMBinaryPathForArchitecture(%q) = %q, want %q", architecture, got, want)
		}
	}
	if _, err := normalizeLinuxArchitecture("riscv64"); err == nil {
		t.Fatal("normalizeLinuxArchitecture(riscv64) unexpectedly succeeded")
	}
}

func TestCrossArchitectureBinfmtRemoteScript(t *testing.T) {
	installScript := crossArchitectureBinfmtRemoteScript(true)
	deployScript := crossArchitectureBinfmtRemoteScript(false)
	for _, required := range []string{
		"x86_64|amd64) required_binfmt=qemu-aarch64",
		"aarch64|arm64) required_binfmt=qemu-x86_64",
		"/proc/sys/fs/binfmt_misc/${required_binfmt}",
		"grep -Fqx enabled",
		"grep -Eq '^flags:.*F'",
		`awk '$1 == "interpreter" { print $2 }'`,
		"rerun install-nico-vm-prereqs",
	} {
		if !strings.Contains(installScript, required) || !strings.Contains(deployScript, required) {
			t.Errorf("cross-architecture binfmt scripts are missing %q", required)
		}
	}
	if !strings.Contains(installScript, "sudo_cmd systemctl restart systemd-binfmt.service") {
		t.Fatal("install must refresh binfmt registrations after installing QEMU")
	}
	if strings.Contains(deployScript, "systemctl restart") {
		t.Fatal("deploy must validate host prerequisites without mutating system services")
	}
}

func TestInstallVMDaemonRemoteScriptUsesUnprivilegedUserUnit(t *testing.T) {
	preflight := validateVMDaemonSetupRemoteScript("/home/devtech1/nico/vm/bin/vm")
	if !strings.Contains(preflight, `"${vm_binary}" setup --help`) {
		t.Fatal("daemon capability preflight does not validate setup support")
	}
	script := installVMDaemonRemoteScript("/home/devtech1/nico/vm/bin/vm")
	for _, required := range []string{`vm_binary='/home/devtech1/nico/vm/bin/vm'`, `"${vm_binary}" setup`, "User lingering: enabled ($(id -un))", "grep -Fqx", "systemctl --user is-active --quiet vm-daemon.service", "50-dante-kvm-affinity.conf", "vm-daemon-kvm-launcher", "ExecStart=", "NotifyAccess=all", "CPUAffinity=", "KillMode=process", `-machine virt,accel=kvm`, `-cpu host`, `run_with_refreshed_kvm_group`, `/usr/bin/sg`, `/usr/bin/setsid`, `candidate_arguments[1]`, `does not have effective kvm group`, `Cpus_allowed_list:`, `for (field_index = 2; field_index <= NF; field_index++)`} {
		if !strings.Contains(script, required) {
			t.Errorf("daemon install script is missing %q", required)
		}
	}
	if strings.Contains(script, "sudo") {
		t.Fatal("user daemon install must not use sudo")
	}
	if strings.Contains(script, "for (index =") {
		t.Fatal("daemon install script must not use awk's built-in index name as a loop variable")
	}
	readinessLoop := strings.Index(script, "for attempt in {1..50}; do")
	activeCheck := strings.Index(script, "if systemctl --user is-active --quiet vm-daemon.service; then")
	mainPIDCheck := strings.Index(script, `main_pid="$(systemctl --user show vm-daemon.service -p MainPID --value)"`)
	if readinessLoop < 0 || activeCheck < readinessLoop || mainPIDCheck < activeCheck {
		t.Fatalf("daemon service and MainPID readiness checks must be polled inside the bounded loop:\n%s", script)
	}
	if strings.Count(script, "systemctl --user is-active --quiet vm-daemon.service") != 1 {
		t.Fatal("daemon service readiness must not be checked outside the bounded loop")
	}
}

func TestConfigureARMVMDaemonKVMAffinitySelectsBestHomogeneousGroup(t *testing.T) {
	cpuRoot := t.TempDir()
	for _, cpu := range []struct {
		index    string
		midr     string
		capacity string
	}{
		{index: "0", midr: "0x00000000410fd871", capacity: "700"},
		{index: "1", midr: "0x00000000410fd871", capacity: "700"},
		{index: "2", midr: "0x00000000410fd851", capacity: "1000"},
		{index: "3", midr: "0x00000000410fd851", capacity: "1000"},
	} {
		directory := filepath.Join(cpuRoot, "cpu"+cpu.index, "regs", "identification")
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "midr_el1"), []byte(cpu.midr+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cpuRoot, "cpu"+cpu.index, "cpu_capacity"), []byte(cpu.capacity+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	commandDirectory := t.TempDir()
	probeLog := filepath.Join(t.TempDir(), "probes")
	commands := map[string]string{
		"setsid": `#!/usr/bin/env bash
exec "$@"
`,
		"uname": `#!/usr/bin/env bash
if [ "${1:-}" = -m ]; then printf 'aarch64\n'; else exec /usr/bin/uname "$@"; fi
`,
		"taskset": `#!/usr/bin/env bash
[ "${1:-}" = -c ] || exit 2
cpu_set="${2:-}"
shift 2
export DANTE_TEST_CPU_SET="${cpu_set}"
exec "$@"
`,
		"id": `#!/usr/bin/env bash
case "${1:-}" in
  -un) printf 'devtech1\n' ;;
  -gn) printf 'devtech1\n' ;;
  -nG) printf 'devtech1 kvm\n' ;;
  *) exec /usr/bin/id "$@" ;;
esac
`,
		"sg": `#!/usr/bin/env bash
[ "${2:-}" = -c ] || exit 2
[ -z "${DANTE_TEST_SG_LOG:-}" ] || printf '%s\n' "${1:-}" >> "${DANTE_TEST_SG_LOG}"
exec bash -c "${3:-}"
`,
		"timeout": `#!/usr/bin/env bash
shift 3
exec "$@"
`,
		"qemu-system-aarch64": `#!/usr/bin/env bash
printf '%s\n' "${DANTE_TEST_CPU_SET}" >> "${DANTE_TEST_PROBE_LOG}"
while IFS= read -r line; do :; done
`,
	}
	for name, content := range commands {
		if err := os.WriteFile(filepath.Join(commandDirectory, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	configHome := filepath.Join(t.TempDir(), "config")
	vmBinary := filepath.Join(t.TempDir(), "bin", "vm")
	if err := os.MkdirAll(filepath.Dir(vmBinary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vmBinary, []byte("#!/usr/bin/env bash\nprintf '%s\\n' \"$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sgLog := filepath.Join(t.TempDir(), "sg-groups")
	testHome := t.TempDir()
	procStatus := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(procStatus, []byte("Cpus_allowed_list:\t2,3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runConfigure := func() []byte {
		t.Helper()
		// The Linux launcher deliberately uses an absolute setsid path. Route
		// that dependency to the existing test double on every test platform.
		script := remoteShellPrefix() + configureARMVMDaemonKVMRemoteScript(vmBinary, cpuRoot, filepath.Join(commandDirectory, "sg"))
		script = strings.ReplaceAll(script, "/usr/bin/setsid", filepath.Join(commandDirectory, "setsid"))
		script = strings.ReplaceAll(script, "/proc/self/status", procStatus)
		command := exec.Command("bash", "-c", script)
		command.Env = append(os.Environ(),
			"PATH="+commandDirectory+":"+os.Getenv("PATH"),
			"HOME="+testHome,
			"XDG_CONFIG_HOME="+configHome,
			"DANTE_TEST_PROBE_LOG="+probeLog,
			"DANTE_TEST_SG_LOG="+sgLog,
		)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("configure ARM KVM affinity: %v\n%s", err, output)
		}
		return output
	}
	output := runConfigure()
	dropinPath := filepath.Join(configHome, "systemd", "user", "vm-daemon.service.d", "50-dante-kvm-affinity.conf")
	dropin, err := os.ReadFile(dropinPath)
	if err != nil {
		t.Fatal(err)
	}
	launcherPath := filepath.Join(filepath.Dir(vmBinary), "vm-daemon-kvm-launcher")
	wantDropin := fmt.Sprintf("# Managed by DANTE install-nico-vm-prereqs.\n[Service]\nExecStart=\nExecStart=%q\nNotifyAccess=all\nCPUAffinity=2 3\nKillMode=process\n", launcherPath)
	if string(dropin) != wantDropin {
		t.Fatalf("affinity drop-in = %q, want %q", dropin, wantDropin)
	}
	launcher, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"Managed by DANTE install-nico-vm-prereqs for refreshed KVM group access", "runtime_primary_group", filepath.Join(commandDirectory, "setsid") + ` "${sg_binary}" kvm`, "forward_termination", vmBinary} {
		if !strings.Contains(string(launcher), required) {
			t.Errorf("KVM daemon launcher is missing %q:\n%s", required, launcher)
		}
	}
	launcherInfo, err := os.Stat(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	if launcherInfo.Mode().Perm() != 0o755 {
		t.Fatalf("KVM daemon launcher mode = %o, want 755", launcherInfo.Mode().Perm())
	}
	if err := os.WriteFile(probeLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runConfigure()
	secondDropin, err := os.ReadFile(dropinPath)
	if err != nil {
		t.Fatal(err)
	}
	secondLauncher, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(secondDropin, dropin) || !bytes.Equal(secondLauncher, launcher) {
		t.Fatal("repeated ARM KVM configuration changed the managed runtime files")
	}
	if err := os.WriteFile(sgLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	launcherCommand := exec.Command(launcherPath)
	launcherCommand.Env = append(os.Environ(),
		"PATH="+commandDirectory+":"+os.Getenv("PATH"),
		"DANTE_TEST_SG_LOG="+sgLog,
	)
	launcherOutput, err := launcherCommand.CombinedOutput()
	if err != nil {
		t.Fatalf("run KVM daemon launcher: %v\n%s", err, launcherOutput)
	}
	if string(launcherOutput) != "daemon\n" {
		t.Fatalf("KVM daemon launcher arguments = %q, want daemon", launcherOutput)
	}
	launcherGroups, err := os.ReadFile(sgLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(launcherGroups) != "kvm\ndevtech1\n" {
		t.Fatalf("KVM daemon launcher group transitions = %q, want kvm then primary group", launcherGroups)
	}
	probes, err := os.ReadFile(probeLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(probes) != "0\n1\n2\n3\n2,3\n" {
		t.Fatalf("KVM probe CPU sets = %q, want every core followed by the selected group", probes)
	}
	for _, expected := range []string{
		"ARM KVM core probe: CPU 0 ok", "ARM KVM core probe: CPU 3 ok",
		"VM daemon ARM KVM affinity:", "MIDR 0x00000000410fd851", "2 of 4 allowed cores",
	} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("affinity output is missing %q:\n%s", expected, output)
		}
	}
}

func TestConfigureHostPolicyAppliesACLAfterUdevSettles(t *testing.T) {
	script := configureHostPolicyRemoteScript("/home/devtech1/nico/vm/bin/vm", 1000)
	if !strings.Contains(script, `/etc/udev/rules.d/99-dante-nico-vm-uaccess-${runtime_uid}.rules`) {
		t.Fatal("host policy ACL rule must run after the system uaccess rule")
	}
	if strings.Contains(script, `TAG+="uaccess"`) {
		t.Fatal("host policy must not delegate its persistent runtime-user ACL to logind")
	}
	triggerIndex := strings.Index(script, `udevadm trigger --action=change --settle`)
	settleIndex := strings.Index(script, `sudo_cmd udevadm settle`)
	aclIndex := strings.LastIndex(script, `sudo_cmd setfacl -m "u:${runtime_uid}:rw" "${device}"`)
	if triggerIndex < 0 || settleIndex < triggerIndex || aclIndex < settleIndex {
		t.Fatalf("host policy must apply the runtime-user ACL after the udev change event settles:\n%s", script)
	}
	for _, required := range []string{`.vm.dante-kvm-group-added`, `usermod -a -G kvm "${runtime_user}"`, `DANTE_NICO_VM_KVM_GROUP_USER`, `runtime_user_id must match the SSH user`} {
		if !strings.Contains(script, required) {
			t.Errorf("host policy is missing KVM group ownership behavior %q", required)
		}
	}
	if strings.Contains(script, "50-dante-kvm-affinity.conf") || strings.Contains(script, "vm-daemon-kvm-launcher") {
		t.Fatal("install host policy must not own daemon affinity cleanup")
	}
}

func TestRemoveDANTEKVMGroupAccessOnlyRemovesOwnedMembership(t *testing.T) {
	script := removeDANTEKVMGroupAccessRemoteScript("/home/devtech1/nico/vm")
	for _, required := range []string{`kvm_group_marker='/home/devtech1/nico/.vm.dante-kvm-group-added'`, `DANTE_NICO_VM_KVM_GROUP_USER=${runtime_user}:${runtime_uid}`, `sudo_cmd gpasswd -d "${runtime_user}" kvm`, `rm -f -- "${kvm_group_marker}"`} {
		if !strings.Contains(script, required) {
			t.Errorf("KVM group cleanup is missing %q", required)
		}
	}
	markerCheck := strings.Index(script, `DANTE_NICO_VM_KVM_GROUP_USER=${runtime_user}:${runtime_uid}`)
	removeIndex := strings.Index(script, `sudo_cmd gpasswd -d "${runtime_user}" kvm`)
	if markerCheck < 0 || removeIndex < markerCheck {
		t.Fatalf("KVM group cleanup does not validate ownership before membership removal:\n%s", script)
	}
}

func TestValidateVMDaemonReadyRemoteScriptUsesDaemonAPI(t *testing.T) {
	script := validateVMDaemonReadyRemoteScript("/home/devtech1/nico/vm/bin/vm", "/home/devtech1/nico/vm/state")
	for _, required := range []string{`systemctl --user is-active --quiet vm-daemon.service`, `state_directory='/home/devtech1/nico/vm/state'`, `"${vm_binary}" --state-dir "${state_directory}" ps`, "run install-nico-vm-prereqs first"} {
		if !strings.Contains(script, required) {
			t.Errorf("daemon readiness script is missing %q", required)
		}
	}
	if strings.Contains(script, `"${vm_binary}" setup`) {
		t.Fatal("daemon readiness validation must not reinstall or restart the daemon")
	}
}

func TestUserLingeringRemoteScriptsTrackDANTEOwnership(t *testing.T) {
	enable := enableUserLingeringRemoteScript("/home/devtech1/nico/vm")
	for _, required := range []string{"loginctl show-user", `loginctl enable-linger "${runtime_user}"`, "dante-user-linger-enabled", "DANTE_NICO_VM_LINGER_USER"} {
		if !strings.Contains(enable, required) {
			t.Errorf("lingering enable script is missing %q", required)
		}
	}
	disable := disableDANTEUserLingeringRemoteScript("/home/devtech1/nico/vm")
	for _, required := range []string{"dante-user-linger-enabled", "DANTE_NICO_VM_LINGER_USER", `loginctl disable-linger "${runtime_user}"`, "User lingering: disabled"} {
		if !strings.Contains(disable, required) {
			t.Errorf("lingering disable script is missing %q", required)
		}
	}
}

func TestUninstallVMDaemonRemoteScriptRequiresBinaryForInstalledUnit(t *testing.T) {
	script := uninstallVMDaemonRemoteScript("/home/devtech1/nico/vm/bin/vm")
	for _, required := range []string{
		"XDG_CONFIG_HOME",
		"vm-daemon.service",
		`test -x "${vm_binary}"`,
		`"${vm_binary}" setup --uninstall`,
		"systemctl --user is-active --quiet vm-daemon.service",
		"50-dante-kvm-affinity.conf",
		"vm-daemon-kvm-launcher",
		"# Managed by DANTE install-nico-vm-prereqs.",
		`rm -f -- "${affinity_dropin}"`,
		`rm -f -- "${launcher_path}"`,
		`systemctl --user daemon-reload`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("daemon uninstall script is missing %q", required)
		}
	}
	if strings.Contains(script, "sudo") {
		t.Fatal("user daemon uninstall must not use sudo")
	}
	if strings.Contains(script, `rm -f -- "${daemon_unit}"`) {
		t.Fatal("DANTE must delegate managed base-unit validation and removal to vm setup --uninstall")
	}
}

func TestUninstallVMDaemonRemoteScriptRemovesManagedLegacyAffinityArtifacts(t *testing.T) {
	root := t.TempDir()
	configHome := filepath.Join(root, "config")
	unitDirectory := filepath.Join(configHome, "systemd", "user")
	dropinDirectory := filepath.Join(unitDirectory, "vm-daemon.service.d")
	binDirectory := filepath.Join(root, "bin")
	for _, directory := range []string{dropinDirectory, binDirectory} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	unit := filepath.Join(unitDirectory, "vm-daemon.service")
	dropin := filepath.Join(dropinDirectory, "50-dante-kvm-affinity.conf")
	qemuDropin := filepath.Join(dropinDirectory, "60-dante-vmaas-qemu.conf")
	nativeQEMUDropin := filepath.Join(dropinDirectory, nativeQEMUDropInName)
	calls := filepath.Join(root, "systemctl-calls")
	vmBinary := filepath.Join(binDirectory, "vm")
	launcher := filepath.Join(binDirectory, "vm-daemon-kvm-launcher")
	systemctl := filepath.Join(binDirectory, "systemctl")
	files := map[string]struct {
		contents string
		mode     os.FileMode
	}{
		unit:             {contents: "# Managed by vm setup.\n", mode: 0o644},
		dropin:           {contents: "# Managed by DANTE install-nico-vm-prereqs.\n[Service]\n", mode: 0o644},
		qemuDropin:       {contents: "# Managed by DANTE install-vmaas-host-qemu.\n[Service]\nEnvironment=VM_QEMU_SYSTEM_AARCH64=/opt/qemu/bin/qemu-system-aarch64\n", mode: 0o644},
		nativeQEMUDropin: {contents: "# Managed by DANTE install-nico-vm-prereqs for managed passt networking.\n[Service]\nEnvironment=VM_QEMU_SYSTEM_X86_64=/usr/local/lib/vm/qemu/current/bin/qemu-system-x86_64\n", mode: 0o644},
		launcher:         {contents: "#!/usr/bin/env bash\nexit 0\n", mode: 0o755},
		vmBinary:         {contents: "#!/usr/bin/env bash\nrm -f -- \"${XDG_CONFIG_HOME}/systemd/user/vm-daemon.service\"\n", mode: 0o755},
		systemctl:        {contents: "#!/usr/bin/env bash\necho \"$*\" >>" + shellQuote(calls) + "\ncase \"$*\" in *is-active*) exit 3 ;; esac\nexit 0\n", mode: 0o755},
	}
	for filename, file := range files {
		if err := os.WriteFile(filename, []byte(file.contents), file.mode); err != nil {
			t.Fatal(err)
		}
	}

	command := exec.Command("bash", "-euo", "pipefail", "-c", uninstallVMDaemonRemoteScript(vmBinary))
	command.Env = append(os.Environ(), "XDG_CONFIG_HOME="+configHome, "PATH="+binDirectory+":"+os.Getenv("PATH"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("legacy uninstall failed: %v\n%s", err, output)
	}
	for _, removed := range []string{unit, dropin, qemuDropin, nativeQEMUDropin, launcher, dropinDirectory} {
		if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("legacy uninstall left %s: %v", removed, err)
		}
	}
	recorded, err := os.ReadFile(calls)
	if err != nil || !strings.Contains(string(recorded), "--user daemon-reload\n") {
		t.Fatalf("uninstall must reload the user manager after removing drop-ins: %v\n%s", err, recorded)
	}
}

func TestInstallDryRun(t *testing.T) {
	useDryRun(t)
	result, err := NewClient(nil).Install(InstallRequest{
		WorkingDirectory: "/home/devtech1/nico/vm",
		RuntimeUserID:    1001,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Ready || !result.DaemonInstalled || result.VMBinaryPath != "/home/devtech1/nico/vm/bin/vm" || result.RuntimeUserID != 1001 ||
		result.VMBinarySource != "dante-bundled-binary" || result.VMBinarySHA256 != "dry-run" || result.VMVersion != "dry-run" {
		t.Fatalf("unexpected install result: %#v", result)
	}
}

func TestInstallRejectsInvalidBinaryDigest(t *testing.T) {
	useDryRun(t)
	_, err := NewClient(nil).Install(InstallRequest{
		WorkingDirectory: "/home/devtech1/nico/vm",
		VMBinarySHA256:   "not-a-sha256",
	})
	if err == nil || !strings.Contains(err.Error(), "64-character SHA-256") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInstallRejectsMultipleBinarySources(t *testing.T) {
	useDryRun(t)
	_, err := NewClient(nil).Install(InstallRequest{
		WorkingDirectory:   "/home/devtech1/nico/vm",
		RemoteVMBinaryPath: "/home/devtech1/vm",
		RemoteVMSourcePath: "/home/devtech1/src/vm",
	})
	if err == nil || !strings.Contains(err.Error(), "only one VM binary source") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNativeHostSetupPreservesCompatibilityOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name         string
		supported    bool
		deviceBuilds bool
		status       int
	}{
		{"legacy", false, false, 0}, {"native", true, false, 0}, {"failed-native", true, false, 42},
		{"device-builds", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			vm := filepath.Join(root, "vm")
			help := "exit 1"
			if tc.supported {
				help = "echo --native-devices"
			}
			if tc.deviceBuilds {
				help = "echo --native-devices --device-builds"
			}
			if err := os.WriteFile(vm, []byte("#!/bin/sh\n"+help+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			script := configureHostPolicyRemoteScript(vm, 1000)
			_, native, found := strings.Cut(script, "# New runtimes own native-device installation.")
			if !found {
				t.Fatal("missing native setup boundary")
			}
			prefix := fmt.Sprintf(`set -euo pipefail
vm_binary=%s
runtime_uid=1000
profile_path=/fixture/compatibility-profile
DOCKER_CONFIG=/fixture/docker-auth
sudo_cmd() {
  printf '%%s\n' "$*"
  if [ "$1" = env ]; then shift 2; fi
  if [ "$1" = "$vm_binary" ]; then return %d; fi
}
`, shellQuote(vm), tc.status)
			output, err := exec.Command("bash", "-c", prefix+"# New runtimes own native-device installation."+native).CombinedOutput()
			if (err != nil) != (tc.status != 0) {
				t.Fatalf("unexpected result: %v\n%s", err, output)
			}
			want := ""
			if tc.supported {
				options := "--apply --development --native-devices"
				if tc.deviceBuilds {
					options += " --device-builds"
				}
				want = "env DOCKER_CONFIG=/fixture/docker-auth " + vm + " --state-dir " + filepath.Join(filepath.Dir(root), "state") + " host setup " + options + " --skip-deps --user-id 1000\n"
				if tc.status == 0 {
					want += "apparmor_parser -R /fixture/compatibility-profile\nrm -- /fixture/compatibility-profile\n"
				}
			}
			if string(output) != want {
				t.Fatalf("calls = %q, want %q", output, want)
			}
		})
	}
}

func TestPinnedVMSourceSelection(t *testing.T) {
	useDryRun(t)
	req := InstallRequest{WorkingDirectory: "/home/test/nico/vm", VMSourceRevision: "main"}
	client := NewClient(nil)
	if _, err := client.Install(req); err == nil || !strings.Contains(err.Error(), "full 40-character commit SHA") {
		t.Fatalf("expected immutable revision validation, got %v", err)
	}
	req.VMSourceRevision = strings.Repeat("a", 40)
	req.RemoteVMSourcePath = "/tmp/manual-checkout"
	if _, err := client.Install(req); err == nil || !strings.Contains(err.Error(), "only one") {
		t.Fatalf("expected conflicting source validation, got %v", err)
	}
	req.RemoteVMSourcePath = ""
	result, err := client.Install(req)
	if err != nil || result.VMBinarySource != vmSourceRepository+"@"+req.VMSourceRevision || result.VMBinaryPath != "/home/test/nico/vm/bin/vm" {
		t.Fatalf("unexpected pinned install result %+v, error %v", result, err)
	}
}
