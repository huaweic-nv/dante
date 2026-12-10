// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package nico_vm owns dry-run-aware host preparation and VM-backed NICo
// managed-host lifecycle operations on an SSH-reachable Linux host.
package nico_vm

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"

	dante_exec "github.com/nvidia/dante/src/dante/pkg/exec"
	"github.com/nvidia/dante/src/dante/pkg/log"
	dante_ssh "github.com/nvidia/dante/src/dante/pkg/ssh"
)

var runtimePackages = []string{
	"qemu-system-x86", "qemu-system-arm", "qemu-efi-aarch64", "qemu-utils", "ipxe-qemu", "iproute2", "openssh-client",
	"acl", "util-linux", "wireguard-tools", "apparmor", "ovmf", "xorriso",
	"qemu-user-static", "gcc-aarch64-linux-gnu", "ca-certificates", "curl", "gpg", "jq", "kmod", "udev", "make", "patch",
	"golang-go", "git",
	"python3-yaml", "python3-tomli", "ripgrep", "openssl", "iptables", "skopeo",
	"build-essential", "meson", "ninja-build", "pkg-config", "python3-venv",
	"libglib2.0-dev", "libpixman-1-dev", "zlib1g-dev", "libfdt-dev", "libslirp-dev", "xz-utils",
	// clang and lld-link build the RShim EFI loader (devices/rshim/bootmedia/loader/build.sh).
	"clang", "lld",
	// zstd decompresses the host image export of newer vmctl for the stock BFB publisher (adapter/stock_bfb.py).
	"zstd",
}

var retainedRuntimePackages = map[string]struct{}{
	"ca-certificates": {},
	"git":             {},
	"iproute2":        {},
	"udev":            {},
	"util-linux":      {},
}

type Client struct {
	sshClient dante_ssh.Client
	local     bool
}

func NewClient(client dante_ssh.Client) Client { return Client{sshClient: client} }

func (c Client) run(script string) (string, error) {
	if c.local {
		return localScript(script, nil)
	}
	if err := dante_ssh.RequireClient(c.sshClient); err != nil {
		return "", err
	}
	output, err := dante_ssh.RunScriptStreaming(c.sshClient, remoteShellPrefix()+script)
	return string(output), err
}

func (c Client) runWithEnv(script string, env map[string]string) (string, error) {
	if c.local {
		return localScript(script, env)
	}
	if err := dante_ssh.RequireClient(c.sshClient); err != nil {
		return "", err
	}
	output, err := dante_ssh.RunScriptStreamingWithEnv(c.sshClient, remoteShellPrefix()+script, env)
	return string(output), err
}

func (c Client) Install(req InstallRequest) (InstallResult, error) {
	workingDirectory, err := validateWorkingDirectory(req.WorkingDirectory)
	if err != nil {
		return InstallResult{}, err
	}
	if req.RuntimeUserID < 0 {
		return InstallResult{}, fmt.Errorf("runtime user ID must not be negative")
	}
	req.LocalVMBinaryPath = strings.TrimSpace(req.LocalVMBinaryPath)
	req.RemoteVMBinaryPath = strings.TrimSpace(req.RemoteVMBinaryPath)
	req.RemoteVMSourcePath = strings.TrimSpace(req.RemoteVMSourcePath)
	req.VMSourceRevision = strings.ToLower(strings.TrimSpace(req.VMSourceRevision))
	if req.VMSourceRevision != "" {
		if b, err := hex.DecodeString(req.VMSourceRevision); err != nil || len(b) != 20 {
			return InstallResult{}, fmt.Errorf("vm_source_revision must be a full 40-character commit SHA")
		}
	}
	sources := 0
	for _, value := range []string{req.LocalVMBinaryPath, req.RemoteVMBinaryPath, req.RemoteVMSourcePath, req.VMSourceRevision} {
		if strings.TrimSpace(value) != "" {
			sources++
		}
	}
	if sources == 0 {
		req.LocalVMBinaryPath, err = c.bundledVMBinaryPathForTarget()
		if err != nil {
			return InstallResult{}, err
		}
		req.UseBundledVMBinary = true
		sources = 1
	}
	if sources > 1 {
		return InstallResult{}, fmt.Errorf("configure only one VM binary source")
	}
	if req.RemoteVMBinaryPath != "" {
		req.RemoteVMBinaryPath, err = validateRemotePath("remote_vm_binary_path", req.RemoteVMBinaryPath)
		if err != nil {
			return InstallResult{}, err
		}
	}
	if req.RemoteVMSourcePath != "" {
		req.RemoteVMSourcePath, err = validateRemotePath("remote_vm_source_path", req.RemoteVMSourcePath)
		if err != nil {
			return InstallResult{}, err
		}
	}
	expectedSHA256 := strings.ToLower(strings.TrimSpace(req.VMBinarySHA256))
	if expectedSHA256 != "" {
		decoded, decodeErr := hex.DecodeString(expectedSHA256)
		if decodeErr != nil || len(decoded) != 32 {
			return InstallResult{}, fmt.Errorf("vm_binary_sha256 must be a 64-character SHA-256 digest")
		}
	}
	switch {
	case req.LocalVMBinaryPath != "":
		if dante_exec.DefaultExecMode == "dry-run" {
			break
		}
		info, statErr := os.Stat(req.LocalVMBinaryPath)
		if statErr != nil {
			return InstallResult{}, fmt.Errorf("inspect controller-local VM binary %s: %w", req.LocalVMBinaryPath, statErr)
		}
		if !info.Mode().IsRegular() {
			return InstallResult{}, fmt.Errorf("controller-local VM binary must be a regular file: %s", req.LocalVMBinaryPath)
		}
	case req.RemoteVMBinaryPath != "":
		if _, err := c.run(fmt.Sprintf("test -f %s && test -r %s\n", shellQuote(req.RemoteVMBinaryPath), shellQuote(req.RemoteVMBinaryPath))); err != nil {
			return InstallResult{}, fmt.Errorf("validate remote VM binary: %w", err)
		}
	case req.RemoteVMSourcePath != "":
		if _, err := c.run(fmt.Sprintf("test -f %s && test -f %s\n",
			shellQuote(path.Join(req.RemoteVMSourcePath, "go.mod")),
			shellQuote(path.Join(req.RemoteVMSourcePath, "cmd", "vm", "main.go")))); err != nil {
			return InstallResult{}, fmt.Errorf("validate remote VM source: %w", err)
		}
	}

	uidExpression := "$(id -u)"
	if req.RuntimeUserID > 0 {
		uidExpression = strconv.Itoa(req.RuntimeUserID)
	}
	installScript := hostPackagesRemoteScript(workingDirectory, uidExpression)
	output, err := c.runWithEnv(installScript, map[string]string{"SUDO_PASSWORD": req.SudoPassword})
	if err != nil {
		return InstallResult{}, fmt.Errorf("install NICo VM host packages: %w", err)
	}
	runtimeUID := markerInt(output, "DANTE_NICO_VM_UID")
	if runtimeUID == 0 {
		if dante_exec.DefaultExecMode != "dry-run" {
			return InstallResult{}, fmt.Errorf("install NICo VM host packages did not report the runtime user ID")
		}
		runtimeUID = req.RuntimeUserID
		if runtimeUID == 0 {
			runtimeUID = 1000
		}
	}
	vmBinaryPath := path.Join(workingDirectory, "bin", "vm")
	if err := c.stageVMBinary(req, vmBinaryPath); err != nil {
		return InstallResult{}, err
	}
	binarySource := vmBinarySource(req)
	provenanceScript := fmt.Sprintf(`
vm_binary=%s
expected_sha256=%s
actual_sha256="$(sha256sum "${vm_binary}" | awk '{print $1}')"
if [ -n "${expected_sha256}" ] && [ "${actual_sha256}" != "${expected_sha256}" ]; then
  echo "workspace-local vm binary SHA-256 does not match vm_binary_sha256" >&2
  exit 1
fi
vm_version="$("${vm_binary}" version)"
printf 'DANTE_NICO_VM_SHA256=%%s\n' "${actual_sha256}"
printf 'DANTE_NICO_VM_VERSION=%%s\n' "${vm_version}"
`, shellQuote(vmBinaryPath), shellQuote(expectedSHA256))
	provenanceOutput, err := c.run(provenanceScript)
	if err != nil {
		return InstallResult{}, fmt.Errorf("record workspace-local VM binary provenance: %w", err)
	}
	binarySHA256 := markerValue(provenanceOutput, "DANTE_NICO_VM_SHA256")
	vmVersion := markerValue(provenanceOutput, "DANTE_NICO_VM_VERSION")
	if dante_exec.DefaultExecMode == "dry-run" {
		if binarySHA256 == "" {
			binarySHA256 = expectedSHA256
		}
		if binarySHA256 == "" {
			binarySHA256 = "dry-run"
		}
		vmVersion = "dry-run"
	}
	if _, err := c.run(validateVMDaemonSetupRemoteScript(vmBinaryPath)); err != nil {
		return InstallResult{
			WorkingDirectory: workingDirectory,
			VMBinaryPath:     vmBinaryPath,
			VMBinarySource:   binarySource,
			VMBinarySHA256:   binarySHA256,
			VMVersion:        vmVersion,
			RuntimeUserID:    runtimeUID,
		}, fmt.Errorf("validate vm user runtime daemon support: %w", err)
	}
	policyScript := configureHostPolicyRemoteScript(vmBinaryPath, runtimeUID)
	if err := c.authenticateImageRegistry(req.ImageRegistry); err != nil {
		return InstallResult{}, err
	}
	artifactEnvironment, err := VMArtifactCacheEnvironment(req.ImageRegistry)
	if err != nil {
		return InstallResult{}, err
	}
	assetDirectory, err := c.stageAssets(workingDirectory)
	if err != nil {
		return InstallResult{}, err
	}
	configureCache := fmt.Sprintf("python3 - %s %s <<'PY'\nimport runpy, sys\nfrom pathlib import Path\nrunpy.run_path(sys.argv[1])['configure_project'](Path(sys.argv[2]))\nPY\n", shellQuote(path.Join(assetDirectory, "dante", "configure-vm-cache.py")), shellQuote(path.Join(workingDirectory, "state")))
	if _, err := c.runWithEnv(configureCache, artifactEnvironment); err != nil {
		return InstallResult{}, fmt.Errorf("configure NICo VM artifact cache: %w", err)
	}
	if _, err := c.runWithEnv(policyScript, map[string]string{"SUDO_PASSWORD": req.SudoPassword}); err != nil {
		return InstallResult{}, fmt.Errorf("configure NICo VM host policy: %w", err)
	}
	if _, err := c.runWithEnv(enableUserLingeringRemoteScript(workingDirectory), map[string]string{"SUDO_PASSWORD": req.SudoPassword}); err != nil {
		return InstallResult{
			WorkingDirectory: workingDirectory,
			VMBinaryPath:     vmBinaryPath,
			VMBinarySource:   binarySource,
			VMBinarySHA256:   binarySHA256,
			VMVersion:        vmVersion,
			RuntimeUserID:    runtimeUID,
		}, fmt.Errorf("enable vm user lingering: %w", err)
	}
	if _, err := c.run(installVMDaemonRemoteScript(vmBinaryPath)); err != nil {
		return InstallResult{
			WorkingDirectory: workingDirectory,
			VMBinaryPath:     vmBinaryPath,
			VMBinarySource:   binarySource,
			VMBinarySHA256:   binarySHA256,
			VMVersion:        vmVersion,
			RuntimeUserID:    runtimeUID,
		}, fmt.Errorf("install vm user runtime daemon: %w", err)
	}
	doctorScript := fmt.Sprintf(`
vm_binary=%s
doctor_output="$("${vm_binary}" doctor 2>&1)" || {
  status=$?
  printf '%%s\n' "${doctor_output}"
  exit "${status}"
}
printf '%%s\n' "${doctor_output}"
printf '%%s\n' "${doctor_output}" | awk '$1 == "packer" && $2 == "ok" { found=1 } END { exit found ? 0 : 1 }' || {
  echo "packer is required because deploy-nico-vms may build missing or stale stack images" >&2
  exit 1
}
test -r /usr/share/ovmf/OVMF.fd || { echo "/usr/share/ovmf/OVMF.fd is required" >&2; exit 1; }
test -r /usr/lib/ipxe/qemu/compat-256k-efi-virtio.rom || { echo "the compatible iPXE virtio ROM is required" >&2; exit 1; }
test -r /usr/share/qemu-efi-aarch64/QEMU_EFI.fd || { echo "/usr/share/qemu-efi-aarch64/QEMU_EFI.fd is required for ARM DPU targets" >&2; exit 1; }
test -r /usr/share/AAVMF/AAVMF_CODE.fd || { echo "/usr/share/AAVMF/AAVMF_CODE.fd is required for ARM DPU image builds" >&2; exit 1; }
test -r /usr/share/AAVMF/AAVMF_VARS.fd || { echo "/usr/share/AAVMF/AAVMF_VARS.fd is required for ARM DPU image builds" >&2; exit 1; }
for command in qemu-system-aarch64 aarch64-linux-gnu-gcc aarch64-linux-gnu-strip; do
  command -v "${command}" >/dev/null || { echo "${command} is required for ARM DPU builds" >&2; exit 1; }
done
`, shellQuote(vmBinaryPath))
	doctorOutput, err := c.run(doctorScript)
	if err != nil {
		log.DebugText("vm doctor failure", doctorOutput)
		return InstallResult{WorkingDirectory: workingDirectory, VMBinaryPath: vmBinaryPath, VMBinarySource: binarySource, VMBinarySHA256: binarySHA256, VMVersion: vmVersion, RuntimeUserID: runtimeUID, DaemonInstalled: true, DoctorOutput: doctorOutput}, fmt.Errorf("validate NICo VM host with vm doctor: %w", err)
	}
	return InstallResult{WorkingDirectory: workingDirectory, VMBinaryPath: vmBinaryPath, VMBinarySource: binarySource, VMBinarySHA256: binarySHA256, VMVersion: vmVersion, RuntimeUserID: runtimeUID, DaemonInstalled: true, DoctorOutput: doctorOutput, Ready: true}, nil
}

func configureHostPolicyRemoteScript(vmBinaryPath string, runtimeUID int) string {
	workingDirectory := path.Dir(path.Dir(vmBinaryPath))
	return fmt.Sprintf(`
vm_binary=%s
runtime_uid=%d
kvm_group_marker=%s
profile_name="dante-nico-vm-${runtime_uid}"
profile_path="/etc/apparmor.d/${profile_name}"
legacy_rule_path="/etc/udev/rules.d/70-dante-nico-vm-uaccess-${runtime_uid}.rules"
rule_path="/etc/udev/rules.d/99-dante-nico-vm-uaccess-${runtime_uid}.rules"
sudo_cmd() {
  if [ -n "${SUDO_PASSWORD:-}" ]; then
    printf '%%s\n' "${SUDO_PASSWORD}" | sudo -S -p '' -- "$@"
  else
    sudo -n -- "$@"
  fi
}
escaped_binary="$(printf '%%s' "${vm_binary}" | sed -e 's/[\\&|\"]/\\&/g')"
profile_file="$(mktemp)"
rule_file="$(mktemp)"
temporary_marker=""
trap 'rm -f "${profile_file}" "${rule_file}" "${temporary_marker:-}"' EXIT
cat >"${profile_file}" <<EOF
abi <abi/4.0>,
include <tunables/global>

profile ${profile_name} "${escaped_binary}" flags=(unconfined) {
  userns,
}
EOF
cat >"${rule_file}" <<EOF
ACTION=="add|change", SUBSYSTEM=="misc", KERNEL=="kvm", RUN+="/usr/bin/setfacl -m u:${runtime_uid}:rw \$env{DEVNAME}"
ACTION=="add|change", SUBSYSTEM=="misc", KERNEL=="vhost-vsock", RUN+="/usr/bin/setfacl -m u:${runtime_uid}:rw \$env{DEVNAME}"
EOF
sudo_cmd install -m 0644 "${profile_file}" "${profile_path}"
sudo_cmd apparmor_parser -r "${profile_path}"
sudo_cmd rm -f -- "${legacy_rule_path}"
sudo_cmd install -m 0644 "${rule_file}" "${rule_path}"
sudo_cmd udevadm control --reload-rules
sudo_cmd modprobe vhost_vsock
for device in /dev/kvm /dev/vhost-vsock; do
  [ -e "${device}" ] || continue
  device_path="$(udevadm info --query=path --name="${device}" 2>/dev/null || true)"
  if [ -n "${device_path}" ] && [ -e "/sys${device_path}" ]; then
    sudo_cmd udevadm trigger --action=change --settle "/sys${device_path}"
  fi
  sudo_cmd udevadm settle
  sudo_cmd setfacl -m "u:${runtime_uid}:rw" "${device}"
done
case "$(uname -m)" in
  aarch64|arm64)
    [ "${runtime_uid}" -eq "$(id -u)" ] || {
      echo "ARM KVM runtime_user_id must match the SSH user that owns vm-daemon.service" >&2
      exit 1
    }
    runtime_user="$(id -un)"
    getent group kvm >/dev/null || { echo "the kvm group is required for stable ARM KVM device access" >&2; exit 1; }
    if [ -e "${kvm_group_marker}" ] || [ -L "${kvm_group_marker}" ]; then
      [ -f "${kvm_group_marker}" ] && [ ! -L "${kvm_group_marker}" ] || {
        echo "refusing invalid DANTE KVM group ownership marker: ${kvm_group_marker}" >&2
        exit 1
      }
      marker_content="$(<"${kvm_group_marker}")"
      [ "${marker_content}" = "DANTE_NICO_VM_KVM_GROUP_USER=${runtime_user}:${runtime_uid}" ] || {
        echo "DANTE KVM group ownership marker belongs to a different user: ${kvm_group_marker}" >&2
        exit 1
      }
    fi
    if ! id -nG "${runtime_user}" | tr ' ' '\n' | grep -Fqx kvm; then
      sudo_cmd usermod -a -G kvm "${runtime_user}"
      temporary_marker="${kvm_group_marker}.tmp.$$"
      printf 'DANTE_NICO_VM_KVM_GROUP_USER=%%s:%%s\n' "${runtime_user}" "${runtime_uid}" >"${temporary_marker}"
      chmod 0600 "${temporary_marker}"
      mv -f -- "${temporary_marker}" "${kvm_group_marker}"
      temporary_marker=""
    fi
    id -nG "${runtime_user}" | tr ' ' '\n' | grep -Fqx kvm || {
      echo "failed to add ${runtime_user} to the kvm group" >&2
      exit 1
    }
    ;;
esac
# New runtimes own native-device installation. Keep the compatibility policy for
# older binaries that do not expose this capability.
if host_setup_help="$("${vm_binary}" host setup --help 2>/dev/null)" &&
   printf '%%s\n' "${host_setup_help}" | grep -q -- '--native-devices'; then
  # Root can read the user's private Docker keychain; pass only its path across
  # sudo so registry authentication and the selected project cache survive.
  state_directory="$(dirname "$(dirname "${vm_binary}")")/state"
  setup_options=(--apply --development --native-devices)
  # VM image builds compile native devices, which need vm's managed Go
  # toolchain; --skip-deps leaves it out unless --device-builds asks for it.
  if printf '%%s\n' "${host_setup_help}" | grep -q -- '--device-builds'; then
    setup_options+=(--device-builds)
  fi
  sudo_cmd env "DOCKER_CONFIG=${DOCKER_CONFIG:-${HOME}/.docker}" "${vm_binary}" --state-dir "${state_directory}" host setup "${setup_options[@]}" --skip-deps --user-id "${runtime_uid}"
  # This profile was installed above for this executable. vm-dev now owns its
  # attachment; remove the competing compatibility profile before daemon setup.
  sudo_cmd apparmor_parser -R "${profile_path}"
  sudo_cmd rm -- "${profile_path}"
fi

`, shellQuote(vmBinaryPath), runtimeUID, shellQuote(kvmGroupOwnershipMarker(workingDirectory)))
}

func removeDANTEKVMGroupAccessRemoteScript(workingDirectory string) string {
	return fmt.Sprintf(`
kvm_group_marker=%s
if [ -e "${kvm_group_marker}" ] || [ -L "${kvm_group_marker}" ]; then
  [ -f "${kvm_group_marker}" ] && [ ! -L "${kvm_group_marker}" ] || {
    echo "refusing invalid DANTE KVM group ownership marker: ${kvm_group_marker}" >&2
    exit 1
  }
  runtime_user="$(getent passwd "${runtime_uid}" | awk -F: 'NR == 1 { print $1 }')"
  [ -n "${runtime_user}" ] || { echo "runtime user ${runtime_uid} cannot be resolved for KVM group cleanup" >&2; exit 1; }
  marker_content="$(<"${kvm_group_marker}")"
  [ "${marker_content}" = "DANTE_NICO_VM_KVM_GROUP_USER=${runtime_user}:${runtime_uid}" ] || {
    echo "refusing to remove KVM group membership from an invalid DANTE ownership marker: ${kvm_group_marker}" >&2
    exit 1
  }
  if getent group kvm >/dev/null && id -nG "${runtime_user}" | tr ' ' '\n' | grep -Fqx kvm; then
    sudo_cmd gpasswd -d "${runtime_user}" kvm
  fi
  rm -f -- "${kvm_group_marker}"
fi
`, shellQuote(kvmGroupOwnershipMarker(workingDirectory)))
}

func validateVMDaemonSetupRemoteScript(vmBinary string) string {
	return fmt.Sprintf(`
vm_binary=%s
test -x "${vm_binary}" || { echo "workspace-local vm binary is unavailable: ${vm_binary}" >&2; exit 1; }
"${vm_binary}" setup --help >/dev/null
`, shellQuote(vmBinary))
}

func validateVMDaemonReadyRemoteScript(vmBinary, stateDirectory string) string {
	return fmt.Sprintf(`
vm_binary=%s
state_directory=%s
test -x "${vm_binary}" || { echo "workspace-local vm binary is unavailable: ${vm_binary}" >&2; exit 1; }
systemctl --user is-active --quiet vm-daemon.service || {
  echo "vm user runtime daemon is not active; run install-nico-vm-prereqs first" >&2
  exit 1
}
"${vm_binary}" --state-dir "${state_directory}" ps >/dev/null || {
  echo "vm user runtime daemon is not ready; run install-nico-vm-prereqs first" >&2
  exit 1
}
`, shellQuote(vmBinary), shellQuote(stateDirectory))
}

func configureARMVMDaemonKVMRemoteScript(vmBinary, cpuRoot, sgBinary string) string {
	launcherPath := path.Join(path.Dir(vmBinary), "vm-daemon-kvm-launcher")
	launcherExecStart := strings.ReplaceAll(strconv.Quote(launcherPath), "%", "%%")
	return fmt.Sprintf(`
dante_kvm_affinity=""
case "$(uname -m)" in
  aarch64|arm64)
    vm_binary=%s
    cpu_root=%s
    sg_binary=%s
    launcher_path=%s
    launcher_exec_start=%s
    command -v qemu-system-aarch64 >/dev/null || { echo "qemu-system-aarch64 is required to probe ARM KVM CPU affinity" >&2; exit 1; }
    command -v taskset >/dev/null || { echo "taskset is required to probe ARM KVM CPU affinity" >&2; exit 1; }
    command -v timeout >/dev/null || { echo "timeout is required to probe ARM KVM CPU affinity" >&2; exit 1; }
    test -x "${sg_binary}" || { echo "${sg_binary} is required to refresh ARM KVM daemon groups" >&2; exit 1; }
    test -x /usr/bin/setsid || { echo "/usr/bin/setsid is required to supervise the ARM KVM daemon launcher" >&2; exit 1; }
    runtime_user="$(id -un)"
    runtime_primary_group="$(id -gn)"
    id -nG "${runtime_user}" | tr ' ' '\n' | grep -Fqx kvm || {
      echo "${runtime_user} is not a member of the kvm group" >&2
      exit 1
    }
    run_with_refreshed_kvm_group() {
      local command_line primary_group_command
      printf -v command_line '%%q ' "$@"
      printf -v primary_group_command 'exec %%q %%q -c %%q' \
        "${sg_binary}" "${runtime_primary_group}" "exec ${command_line}"
      "${sg_binary}" kvm -c "${primary_group_command}"
    }
    declare -A kvm_group_cpus=()
    declare -A kvm_group_counts=()
    declare -A kvm_group_capacities=()
    allowed_core_count=0
    passing_core_count=0
    mapfile -t cpu_paths < <(printf '%%s\n' "${cpu_root}"/cpu[0-9]* | sort -V)
    for cpu_path in "${cpu_paths[@]}"; do
      [ -d "${cpu_path}" ] || continue
      cpu="${cpu_path##*cpu}"
      [[ "${cpu}" =~ ^[0-9]+$ ]] || continue
      taskset -c "${cpu}" true 2>/dev/null || continue
      allowed_core_count=$((allowed_core_count + 1))
      midr_path="${cpu_path}/regs/identification/midr_el1"
      [ -r "${midr_path}" ] || {
        echo "ARM CPU ${cpu} identity is unavailable: ${midr_path}" >&2
        exit 1
      }
      midr="$(<"${midr_path}")"
      [[ "${midr}" =~ ^0x[0-9a-fA-F]+$ ]] || {
        echo "ARM CPU ${cpu} has an invalid MIDR: ${midr}" >&2
        exit 1
      }
      probe_output="$(
        printf '%%s\n%%s\n' '{"execute":"qmp_capabilities"}' '{"execute":"quit"}' |
          run_with_refreshed_kvm_group timeout --signal=TERM --kill-after=2s 10s \
            taskset -c "${cpu}" qemu-system-aarch64 \
              -machine virt,accel=kvm -cpu host -smp 1 -m 128 \
              -display none -nodefaults -S -qmp stdio 2>&1
      )" || {
        echo "ARM KVM core probe failed on CPU ${cpu} (${midr})" >&2
        printf '%%s\n' "${probe_output}" >&2
        continue
      }
      passing_core_count=$((passing_core_count + 1))
      capacity=1
      for capacity_path in "${cpu_path}/cpu_capacity" "${cpu_path}/cpufreq/cpuinfo_max_freq"; do
        if [ -r "${capacity_path}" ]; then
          candidate="$(<"${capacity_path}")"
          if [[ "${candidate}" =~ ^[0-9]+$ ]] && [ "${candidate}" -gt 0 ]; then
            capacity="${candidate}"
            break
          fi
        fi
      done
      existing_cpus="${kvm_group_cpus[${midr}]:-}"
      kvm_group_cpus["${midr}"]="${existing_cpus}${existing_cpus:+ }${cpu}"
      kvm_group_counts["${midr}"]=$(( ${kvm_group_counts[${midr}]:-0} + 1 ))
      kvm_group_capacities["${midr}"]=$(( ${kvm_group_capacities[${midr}]:-0} + capacity ))
      printf 'ARM KVM core probe: CPU %%s ok (MIDR %%s)\n' "${cpu}" "${midr}"
    done
    [ "${allowed_core_count}" -gt 0 ] || { echo "no allowed online ARM CPUs were found" >&2; exit 1; }
    [ "${passing_core_count}" -gt 0 ] || { echo "KVM host CPU probing failed on every allowed ARM CPU" >&2; exit 1; }

    selected_midr=""
    selected_count=0
    selected_capacity=0
    for midr in "${!kvm_group_cpus[@]}"; do
      count="${kvm_group_counts[${midr}]}"
      capacity="${kvm_group_capacities[${midr}]}"
      if [ "${count}" -gt "${selected_count}" ] || {
        [ "${count}" -eq "${selected_count}" ] && [ "${capacity}" -gt "${selected_capacity}" ];
      }; then
        selected_midr="${midr}"
        selected_count="${count}"
        selected_capacity="${capacity}"
      fi
    done
    selected_cpus="$(printf '%%s\n' ${kvm_group_cpus[${selected_midr}]} | sort -n | paste -sd' ' -)"
    selected_cpu_csv="${selected_cpus// /,}"
    selected_probe_output="$(
      printf '%%s\n%%s\n' '{"execute":"qmp_capabilities"}' '{"execute":"quit"}' |
        run_with_refreshed_kvm_group timeout --signal=TERM --kill-after=2s 10s \
          taskset -c "${selected_cpu_csv}" qemu-system-aarch64 \
            -machine virt,accel=kvm -cpu host -smp "${selected_count}" -m 128 \
            -display none -nodefaults -S -qmp stdio 2>&1
    )" || {
      echo "ARM KVM group probe failed for CPUs ${selected_cpu_csv} (${selected_midr})" >&2
      printf '%%s\n' "${selected_probe_output}" >&2
      exit 1
    }

    if [ -n "${XDG_CONFIG_HOME:-}" ]; then
      config_home="${XDG_CONFIG_HOME}"
    else
      test -n "${HOME:-}" || { echo "HOME is required to configure vm-daemon.service CPU affinity" >&2; exit 1; }
      config_home="${HOME}/.config"
    fi
    case "${config_home}" in
      /*) ;;
      *) echo "vm user configuration directory is not absolute: ${config_home}" >&2; exit 1 ;;
    esac
    affinity_directory="${config_home}/systemd/user/vm-daemon.service.d"
    affinity_dropin="${affinity_directory}/50-dante-kvm-affinity.conf"
    affinity_marker="# Managed by DANTE install-nico-vm-prereqs."
    launcher_marker="# Managed by DANTE install-nico-vm-prereqs for refreshed KVM group access."
    if [ -e "${affinity_dropin}" ] || [ -L "${affinity_dropin}" ]; then
      [ -f "${affinity_dropin}" ] && [ ! -L "${affinity_dropin}" ] || {
        echo "refusing invalid DANTE KVM affinity drop-in: ${affinity_dropin}" >&2
        exit 1
      }
      IFS= read -r installed_marker < "${affinity_dropin}"
      [ "${installed_marker}" = "${affinity_marker}" ] || {
        echo "refusing unmanaged KVM affinity drop-in: ${affinity_dropin}" >&2
        exit 1
      }
    fi
    if [ -e "${launcher_path}" ] || [ -L "${launcher_path}" ]; then
      [ -f "${launcher_path}" ] && [ ! -L "${launcher_path}" ] || {
        echo "refusing invalid DANTE KVM daemon launcher: ${launcher_path}" >&2
        exit 1
      }
      installed_launcher_marker="$(sed -n '2p' "${launcher_path}")"
      [ "${installed_launcher_marker}" = "${launcher_marker}" ] || {
        echo "refusing unmanaged KVM daemon launcher: ${launcher_path}" >&2
        exit 1
      }
    fi
    install -d -m 0755 "${affinity_directory}"
    install -d -m 0755 "$(dirname "${launcher_path}")"
    launcher_temporary="$(mktemp "$(dirname "${launcher_path}")/.vm-daemon-kvm-launcher.XXXXXX")"
    affinity_temporary="$(mktemp "${affinity_directory}/.50-dante-kvm-affinity.conf.XXXXXX")"
    trap 'rm -f -- "${launcher_temporary:-}" "${affinity_temporary:-}"' EXIT
    cat >"${launcher_temporary}" <<'DANTE_KVM_LAUNCHER'
#!/usr/bin/env bash
# Managed by DANTE install-nico-vm-prereqs for refreshed KVM group access.
set -euo pipefail
vm_binary=%s
sg_binary=%s
runtime_primary_group="$(id -gn)"
daemon_command="$(printf 'exec %%q daemon' "${vm_binary}")"
primary_group_command="$(printf 'exec %%q %%q -c %%q' "${sg_binary}" "${runtime_primary_group}" "${daemon_command}")"
daemon_group_pid=""
termination_requested=false
forward_termination() {
  termination_requested=true
  if [[ "${daemon_group_pid}" =~ ^[1-9][0-9]*$ ]]; then
    kill -TERM -- "-${daemon_group_pid}" 2>/dev/null || true
  fi
}
trap forward_termination TERM INT HUP
/usr/bin/setsid "${sg_binary}" kvm -c "${primary_group_command}" &
daemon_group_pid=$!
if [ "${termination_requested}" = true ]; then
  forward_termination
fi
set +e
wait "${daemon_group_pid}"
daemon_status=$?
while kill -0 "${daemon_group_pid}" 2>/dev/null; do
  wait "${daemon_group_pid}"
  daemon_status=$?
done
set -e
trap - TERM INT HUP
exit "${daemon_status}"
DANTE_KVM_LAUNCHER
    chmod 0755 "${launcher_temporary}"
    mv -f -- "${launcher_temporary}" "${launcher_path}"
    launcher_temporary=""
    printf '%%s\n[Service]\nExecStart=\nExecStart=%%s\nNotifyAccess=all\nCPUAffinity=%%s\nKillMode=process\n' \
      "${affinity_marker}" "${launcher_exec_start}" "${selected_cpus}" > "${affinity_temporary}"
    chmod 0644 "${affinity_temporary}"
    mv -f -- "${affinity_temporary}" "${affinity_dropin}"
    affinity_temporary=""
    dante_kvm_affinity="$(
      taskset -c "${selected_cpu_csv}" sed -n 's/^Cpus_allowed_list:[[:space:]]*//p' /proc/self/status
    )"
    printf 'VM daemon ARM KVM affinity: CPUs %%s (MIDR %%s; %%s of %%s allowed cores)\n' \
      "${dante_kvm_affinity}" "${selected_midr}" "${selected_count}" "${allowed_core_count}"
    ;;
esac
`, shellQuote(vmBinary), shellQuote(cpuRoot), shellQuote(sgBinary), shellQuote(launcherPath), shellQuote(launcherExecStart), shellQuote(vmBinary), shellQuote(sgBinary))
}

// Retry only vm setup's daemon activation failure: an exiting daemon can briefly
// retain its lock while systemd restarts the user service.
const setupVMDaemonRemoteScript = `
for setup_attempt in {1..3}; do
  if setup_output="$("${vm_binary}" setup 2>&1)"; then
    break
  else
    setup_status=$?
  fi
  printf '%s\n' "${setup_output}" >&2
  if [ "${setup_attempt}" -eq 3 ] ||
      ! printf '%s\n' "${setup_output}" | grep -Fqx -- 'vm: vm daemon user service could not be activated' ||
      ! printf '%s\n' "${setup_output}" | grep -Fqx -- '  stage: start the current user daemon executable'; then
    exit "${setup_status}"
  fi
  printf 'VM daemon activation failed on attempt %s/3; retrying vm setup in 2 seconds\n' "${setup_attempt}" >&2
  sleep 2
done
printf '%s\n' "${setup_output}"
expected_linger="User lingering: enabled ($(id -un))"
printf '%s\n' "${setup_output}" | grep -Fqx -- "${expected_linger}" || {
  echo "vm setup did not confirm enabled user lingering: ${expected_linger}" >&2
  exit 1
}
`

func installVMDaemonRemoteScript(vmBinary string) string {
	affinityScript := configureARMVMDaemonKVMRemoteScript(vmBinary, "/sys/devices/system/cpu", "/usr/bin/sg")
	nativeQEMUScript := configureVMDaemonNativeQEMURemoteScript(vmBinary, nativeQEMUBinDirectory)
	return fmt.Sprintf(`
vm_binary=%s
%s
%s
%s
# locate_vm_daemon_process sets daemon_pid to the vm daemon process below the
# service MainPID, or fails Install.
locate_vm_daemon_process() {
  expected_vm_binary="$(readlink -f "${vm_binary}")"
  service_active=false
  main_pid=""
  daemon_pid=""
  for attempt in {1..50}; do
    main_pid=""
    if systemctl --user is-active --quiet vm-daemon.service; then
      service_active=true
      main_pid="$(systemctl --user show vm-daemon.service -p MainPID --value)"
      if [[ "${main_pid}" =~ ^[1-9][0-9]*$ ]]; then
        process_queue=("${main_pid}")
        queue_index=0
        daemon_pid=""
        while [ "${queue_index}" -lt "${#process_queue[@]}" ]; do
          candidate_pid="${process_queue[${queue_index}]}"
          queue_index=$((queue_index + 1))
          if [ -r "/proc/${candidate_pid}/cmdline" ]; then
            candidate_executable="$(readlink -f "/proc/${candidate_pid}/exe" 2>/dev/null || true)"
            candidate_arguments=()
            mapfile -d '' -t candidate_arguments < "/proc/${candidate_pid}/cmdline" || true
            if [ "${candidate_executable}" = "${expected_vm_binary}" ] && [ "${candidate_arguments[1]:-}" = daemon ]; then
              daemon_pid="${candidate_pid}"
              break
            fi
          fi
          children_path="/proc/${candidate_pid}/task/${candidate_pid}/children"
          if [ -r "${children_path}" ]; then
            for child_pid in $(<"${children_path}"); do
              [[ "${child_pid}" =~ ^[1-9][0-9]*$ ]] && process_queue+=("${child_pid}")
            done
          fi
        done
        [ -n "${daemon_pid}" ] && break
      fi
    fi
    sleep 0.1
  done
  [ "${service_active}" = true ] || {
    echo "vm user runtime daemon did not become active" >&2
    exit 1
  }
  [[ "${main_pid}" =~ ^[1-9][0-9]*$ ]] || {
    echo "vm user runtime daemon did not report a main process" >&2
    exit 1
  }
  [ -n "${daemon_pid}" ] || { echo "vm user runtime daemon process was not found below service MainPID ${main_pid}" >&2; exit 1; }
}
if [ -n "${dante_kvm_affinity}" ]; then
  locate_vm_daemon_process
  actual_affinity="$(awk '$1 == "Cpus_allowed_list:" { print $2 }' "/proc/${daemon_pid}/status")"
  [ "${actual_affinity}" = "${dante_kvm_affinity}" ] || {
    echo "vm user runtime daemon CPU affinity mismatch: expected ${dante_kvm_affinity}, found ${actual_affinity:-none}" >&2
    exit 1
  }
  expected_primary_gid="$(id -g)"
  actual_primary_gid="$(awk '$1 == "Gid:" { print $2 }' "/proc/${daemon_pid}/status")"
  [ "${actual_primary_gid}" = "${expected_primary_gid}" ] || {
    echo "vm user runtime daemon primary group mismatch: expected ${expected_primary_gid}, found ${actual_primary_gid:-none}" >&2
    exit 1
  }
  kvm_gid="$(getent group kvm | awk -F: 'NR == 1 { print $3 }')"
  [[ "${kvm_gid}" =~ ^[0-9]+$ ]] || { echo "the kvm group ID could not be resolved" >&2; exit 1; }
  awk -v expected_gid="${kvm_gid}" '$1 == "Groups:" { for (field_index = 2; field_index <= NF; field_index++) if ($field_index == expected_gid) found = 1 } END { exit found ? 0 : 1 }' "/proc/${daemon_pid}/status" || {
    echo "vm user runtime daemon does not have effective kvm group ${kvm_gid}" >&2
    exit 1
  }
fi
%s
`, shellQuote(vmBinary), affinityScript, nativeQEMUScript, setupVMDaemonRemoteScript, verifyVMDaemonNativeQEMURemoteScript)
}

// verifyVMDaemonNativeQEMURemoteScript runs after vm setup restarts the daemon.
// For each variable that the native QEMU drop-in sets, it checks that the
// loaded unit and the running vm daemon process carry the effective value:
// the last drop-in in lexical order that sets the variable wins, so a VMaaS
// 60- override of the aarch64 QEMU is expected. A drop-in that the user
// manager does not read, or a launcher that drops the variable, fails Install
// here instead of at the first guest start.
const verifyVMDaemonNativeQEMURemoteScript = `
if [ -n "${native_qemu_environment}" ]; then
  [ -n "${daemon_pid:-}" ] || locate_vm_daemon_process
  native_qemu_loaded_environment="$(systemctl --user show vm-daemon.service -p Environment --value)"
  while IFS= read -r native_qemu_line; do
    [ -n "${native_qemu_line}" ] || continue
    native_qemu_entry="${native_qemu_line#Environment=}"
    native_qemu_variable="${native_qemu_entry%%=*}"
    native_qemu_expected=""
    for native_qemu_conf in "${native_qemu_directory}"/*.conf; do
      [ -f "${native_qemu_conf}" ] || continue
      native_qemu_value="$(sed -n "s/^Environment=${native_qemu_variable}=//p" "${native_qemu_conf}" | tail -n 1)"
      [ -z "${native_qemu_value}" ] || native_qemu_expected="${native_qemu_value}"
    done
    case " ${native_qemu_loaded_environment} " in
      *" ${native_qemu_variable}=${native_qemu_expected} "*) ;;
      *)
        echo "vm-daemon.service does not load ${native_qemu_variable}=${native_qemu_expected}: ${native_qemu_loaded_environment:-no Environment}" >&2
        exit 1
        ;;
    esac
    tr '\0' '\n' <"/proc/${daemon_pid}/environ" | grep -Fqx -- "${native_qemu_variable}=${native_qemu_expected}" || {
      echo "vm user runtime daemon (PID ${daemon_pid}) does not run with ${native_qemu_variable}=${native_qemu_expected}" >&2
      exit 1
    }
    printf 'vm-daemon runs with %s=%s\n' "${native_qemu_variable}" "${native_qemu_expected}"
  done <<<"${native_qemu_environment}"
fi
`

// nativeQEMUBinDirectory holds the QEMU that vm host setup --native-devices
// installs (src/vm internal/nativeqemu Root + "/current/bin").
const nativeQEMUBinDirectory = "/usr/local/lib/vm/qemu/current/bin"

// nativeQEMUDropInName sorts before the VMaaS host QEMU drop-in
// (vmaas.HostQEMUDropInName), so an install-vmaas-host-qemu override wins.
const nativeQEMUDropInName = "55-dante-native-qemu.conf"

// configureVMDaemonNativeQEMURemoteScript points vm-daemon.service at vm's own
// QEMU for each guest architecture whose system QEMU is older than 8.0.
//
// vm starts machines without native devices with the qemu-system-<arch> on
// PATH, and managed passt egress needs QEMU 8.0 or newer. Ubuntu 22.04 ships
// QEMU 6.2, so the lab's BMC guests failed to start there ("QEMU is too old for
// managed passt networking"). vm reads VM_QEMU_SYSTEM_AARCH64 and
// VM_QEMU_SYSTEM_X86_64 from the daemon environment; vm host setup
// --native-devices has already installed the QEMU this selects. Hosts whose
// system QEMU is 8.0 or newer keep it, and a stale managed drop-in is removed.
//
// When the system QEMU is older than 8.0 and vm's QEMU is missing or also too
// old, Install fails here, before any guest starts, if the runtime offers
// vm host setup --native-devices (and so uses managed passt). Older runtimes
// without that option keep the system QEMU, as before.
func configureVMDaemonNativeQEMURemoteScript(vmBinary, nativeBinDirectory string) string {
	return fmt.Sprintf(`
native_qemu_vm_binary=%s
dante_native_qemu_bin=%s
native_qemu_runtime_supported=false
if native_qemu_host_setup_help="$("${native_qemu_vm_binary}" host setup --help 2>/dev/null)" &&
   printf '%%s\n' "${native_qemu_host_setup_help}" | grep -q -- '--native-devices'; then
  native_qemu_runtime_supported=true
fi
native_qemu_version() {
  # Accept only the X.Y.Z form that vm's own version parser accepts; any
  # other output counts as an old or unusable QEMU.
  "$1" --version 2>/dev/null | sed -n -E 's/^QEMU emulator version ([0-9]+\.[0-9]+\.[0-9]+)([-+][0-9A-Za-z.+-]*)?([[:space:]].*)?$/\1/p' | head -n 1 || true
}
if [ -n "${XDG_CONFIG_HOME:-}" ]; then
  native_qemu_config_home="${XDG_CONFIG_HOME}"
else
  test -n "${HOME:-}" || { echo "HOME is required to configure the vm-daemon.service QEMU" >&2; exit 1; }
  native_qemu_config_home="${HOME}/.config"
fi
case "${native_qemu_config_home}" in
  /*) ;;
  *) echo "vm user configuration directory is not absolute: ${native_qemu_config_home}" >&2; exit 1 ;;
esac
native_qemu_directory="${native_qemu_config_home}/systemd/user/vm-daemon.service.d"
native_qemu_dropin="${native_qemu_directory}/%s"
native_qemu_marker="# Managed by DANTE install-nico-vm-prereqs for managed passt networking."
if [ -e "${native_qemu_dropin}" ] || [ -L "${native_qemu_dropin}" ]; then
  [ -f "${native_qemu_dropin}" ] && [ ! -L "${native_qemu_dropin}" ] || {
    echo "refusing invalid DANTE native QEMU drop-in: ${native_qemu_dropin}" >&2
    exit 1
  }
  IFS= read -r installed_native_qemu_marker < "${native_qemu_dropin}" || true
  [ "${installed_native_qemu_marker}" = "${native_qemu_marker}" ] || {
    echo "refusing unmanaged native QEMU drop-in: ${native_qemu_dropin}" >&2
    exit 1
  }
fi
# vm-daemon.service sets no PATH, so the daemon finds qemu-system-<arch> on the
# user manager's PATH. This shell's PATH also has ~/.local/bin and ~/bin, so
# probe the manager's PATH, or systemd's default when the manager is down.
native_qemu_daemon_path="$(systemctl --user show-environment 2>/dev/null | sed -n 's/^PATH=//p' | head -n 1 || true)"
if [ -z "${native_qemu_daemon_path}" ]; then
  native_qemu_daemon_path=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
fi
IFS=: read -r -a native_qemu_daemon_path_entries <<<"${native_qemu_daemon_path}"
native_qemu_environment=""
for native_qemu_architecture in aarch64 x86_64; do
  native_qemu_executable="${dante_native_qemu_bin}/qemu-system-${native_qemu_architecture}"
  system_qemu=""
  for native_qemu_path_entry in "${native_qemu_daemon_path_entries[@]}"; do
    case "${native_qemu_path_entry}" in /*) ;; *) continue ;; esac
    if [ -f "${native_qemu_path_entry}/qemu-system-${native_qemu_architecture}" ] && [ -x "${native_qemu_path_entry}/qemu-system-${native_qemu_architecture}" ]; then
      system_qemu="${native_qemu_path_entry}/qemu-system-${native_qemu_architecture}"
      break
    fi
  done
  system_qemu_version=""
  if [ -n "${system_qemu}" ]; then
    system_qemu_version="$(native_qemu_version "${system_qemu}")"
  fi
  if [ -n "${system_qemu_version}" ] && [ "${system_qemu_version%%%%.*}" -ge 8 ]; then
    continue
  fi
  native_qemu_executable_version=""
  if [ -f "${native_qemu_executable}" ] && [ -x "${native_qemu_executable}" ]; then
    native_qemu_executable_version="$(native_qemu_version "${native_qemu_executable}")"
  fi
  if [ -z "${native_qemu_executable_version}" ] || [ "${native_qemu_executable_version%%%%.*}" -lt 8 ]; then
    if [ "${native_qemu_runtime_supported}" != true ]; then
      printf 'note: %%s guests keep system QEMU %%s; this vm runtime does not offer host setup --native-devices\n' "${native_qemu_architecture}" "${system_qemu_version:-missing}"
      continue
    fi
    printf 'no QEMU 8.0 or newer for %%s guests: system QEMU is %%s and vm QEMU %%s is %%s; managed passt networking needs 8.0. Rerun install-nico-vm-prereqs with a vm runtime whose host setup --native-devices installs vm QEMU.\n' \
      "${native_qemu_architecture}" "${system_qemu_version:-missing}" "${native_qemu_executable}" "${native_qemu_executable_version:-missing}" >&2
    exit 1
  fi
  case "${native_qemu_architecture}" in
    aarch64) native_qemu_variable=VM_QEMU_SYSTEM_AARCH64 ;;
    x86_64) native_qemu_variable=VM_QEMU_SYSTEM_X86_64 ;;
  esac
  native_qemu_environment="${native_qemu_environment}Environment=${native_qemu_variable}=${native_qemu_executable}"$'\n'
  printf 'vm-daemon QEMU for %%s guests: %%s (system QEMU %%s is older than 8.0)\n' "${native_qemu_architecture}" "${native_qemu_executable}" "${system_qemu_version:-missing}"
done
if [ -n "${native_qemu_environment}" ]; then
  mkdir -p -- "${native_qemu_directory}"
  # A hidden temporary name that systemd ignores; the trap removes it if the
  # write is interrupted, so it cannot block rmdir during uninstall.
  native_qemu_temporary="$(mktemp "${native_qemu_directory}/.%s.XXXXXX")"
  trap 'rm -f -- "${native_qemu_temporary:-}"' EXIT
  printf '%%s\n[Service]\n%%s' "${native_qemu_marker}" "${native_qemu_environment}" > "${native_qemu_temporary}"
  chmod 0644 "${native_qemu_temporary}"
  mv -f -- "${native_qemu_temporary}" "${native_qemu_dropin}"
  native_qemu_temporary=""
  trap - EXIT
else
  rm -f -- "${native_qemu_dropin}"
fi
`, shellQuote(vmBinary), shellQuote(nativeBinDirectory), nativeQEMUDropInName, nativeQEMUDropInName)
}

func enableUserLingeringRemoteScript(workingDirectory string) string {
	return fmt.Sprintf(`
working_directory=%s
linger_marker="${working_directory}/state/dante-user-linger-enabled"
runtime_uid="$(id -u)"
runtime_user="$(id -un)"
[ "${runtime_uid}" -gt 0 ] || { echo "vm user lingering must not be configured for root" >&2; exit 1; }
command -v loginctl >/dev/null || { echo "loginctl is required to configure vm user lingering" >&2; exit 1; }
if [ -e "${linger_marker}" ] || [ -L "${linger_marker}" ]; then
  [ -f "${linger_marker}" ] && [ ! -L "${linger_marker}" ] || {
    echo "DANTE user-lingering ownership marker is not a regular file: ${linger_marker}" >&2
    exit 1
  }
  marker_content="$(<"${linger_marker}")"
  [ "${marker_content}" = "DANTE_NICO_VM_LINGER_USER=${runtime_user}" ] || {
    echo "DANTE user-lingering ownership marker belongs to a different user: ${linger_marker}" >&2
    exit 1
  }
fi
sudo_cmd() {
  if [ -n "${SUDO_PASSWORD:-}" ]; then
    printf '%%s\n' "${SUDO_PASSWORD}" | sudo -S -p '' -- "$@"
  else
    sudo -n -- "$@"
  fi
}
linger_status="$(loginctl show-user "${runtime_user}" -p Linger --value)"
case "${linger_status}" in
  yes) ;;
  no)
    sudo_cmd loginctl enable-linger "${runtime_user}"
    install -d -m 0755 "$(dirname "${linger_marker}")"
    temporary_marker="${linger_marker}.tmp.$$"
    trap 'rm -f "${temporary_marker}"' EXIT
    printf 'DANTE_NICO_VM_LINGER_USER=%%s\n' "${runtime_user}" >"${temporary_marker}"
    chmod 0600 "${temporary_marker}"
    mv -f "${temporary_marker}" "${linger_marker}"
    ;;
  *) echo "loginctl returned an invalid lingering status for ${runtime_user}: ${linger_status}" >&2; exit 1 ;;
esac
linger_status="$(loginctl show-user "${runtime_user}" -p Linger --value)"
[ "${linger_status}" = yes ] || { echo "user lingering did not become enabled for ${runtime_user}" >&2; exit 1; }
`, shellQuote(workingDirectory))
}

func disableDANTEUserLingeringRemoteScript(workingDirectory string) string {
	return fmt.Sprintf(`
working_directory=%s
linger_marker="${working_directory}/state/dante-user-linger-enabled"
if [ -e "${linger_marker}" ] || [ -L "${linger_marker}" ]; then
  [ -f "${linger_marker}" ] && [ ! -L "${linger_marker}" ] || {
    echo "refusing to disable user lingering from a non-regular DANTE ownership marker: ${linger_marker}" >&2
    exit 1
  }
  runtime_user="$(id -un)"
  marker_content="$(<"${linger_marker}")"
  [ "${marker_content}" = "DANTE_NICO_VM_LINGER_USER=${runtime_user}" ] || {
    echo "refusing to disable user lingering from an invalid DANTE ownership marker: ${linger_marker}" >&2
    exit 1
  }
  sudo_cmd() {
    if [ -n "${SUDO_PASSWORD:-}" ]; then
      printf '%%s\n' "${SUDO_PASSWORD}" | sudo -S -p '' -- "$@"
    else
      sudo -n -- "$@"
    fi
  }
  sudo_cmd loginctl disable-linger "${runtime_user}"
  linger_status="$(loginctl show-user "${runtime_user}" -p Linger --value)"
  [ "${linger_status}" = no ] || { echo "user lingering did not become disabled for ${runtime_user}" >&2; exit 1; }
  rm -f -- "${linger_marker}"
  printf 'User lingering: disabled (%%s)\n' "${runtime_user}"
fi
`, shellQuote(workingDirectory))
}

func uninstallVMDaemonRemoteScript(vmBinary string) string {
	return fmt.Sprintf(`
vm_binary=%s
if [ -n "${XDG_CONFIG_HOME:-}" ]; then
  config_home="${XDG_CONFIG_HOME}"
else
  test -n "${HOME:-}" || { echo "HOME is required to locate the vm user daemon unit" >&2; exit 1; }
  config_home="${HOME}/.config"
fi
case "${config_home}" in
  /*) ;;
  *) echo "vm user configuration directory is not absolute: ${config_home}" >&2; exit 1 ;;
esac
daemon_unit="${config_home}/systemd/user/vm-daemon.service"
affinity_directory="${config_home}/systemd/user/vm-daemon.service.d"
affinity_dropin="${affinity_directory}/50-dante-kvm-affinity.conf"
affinity_marker="# Managed by DANTE install-nico-vm-prereqs."
launcher_path="$(dirname "${vm_binary}")/vm-daemon-kvm-launcher"
launcher_marker="# Managed by DANTE install-nico-vm-prereqs for refreshed KVM group access."
qemu_dropin="${affinity_directory}/60-dante-vmaas-qemu.conf"
qemu_marker="# Managed by DANTE install-vmaas-host-qemu."
native_qemu_dropin="${affinity_directory}/%s"
native_qemu_marker="# Managed by DANTE install-nico-vm-prereqs for managed passt networking."
# Validate every DANTE-managed file before changing anything, so a refusal
# leaves the daemon and its drop-ins as they were.
remove_qemu_dropin=false
remove_native_qemu_dropin=false
remove_affinity_dropin=false
remove_launcher=false
if [ -e "${qemu_dropin}" ] || [ -L "${qemu_dropin}" ]; then
  [ -f "${qemu_dropin}" ] && [ ! -L "${qemu_dropin}" ] || {
    echo "refusing invalid DANTE VMaaS QEMU drop-in: ${qemu_dropin}" >&2
    exit 1
  }
  IFS= read -r installed_qemu_marker < "${qemu_dropin}" || true
  [ "${installed_qemu_marker}" = "${qemu_marker}" ] || {
    echo "refusing unmanaged VMaaS QEMU drop-in: ${qemu_dropin}" >&2
    exit 1
  }
  remove_qemu_dropin=true
fi
if [ -e "${native_qemu_dropin}" ] || [ -L "${native_qemu_dropin}" ]; then
  [ -f "${native_qemu_dropin}" ] && [ ! -L "${native_qemu_dropin}" ] || {
    echo "refusing invalid DANTE native QEMU drop-in: ${native_qemu_dropin}" >&2
    exit 1
  }
  IFS= read -r installed_native_qemu_marker < "${native_qemu_dropin}" || true
  [ "${installed_native_qemu_marker}" = "${native_qemu_marker}" ] || {
    echo "refusing unmanaged native QEMU drop-in: ${native_qemu_dropin}" >&2
    exit 1
  }
  remove_native_qemu_dropin=true
fi
if [ -e "${affinity_dropin}" ] || [ -L "${affinity_dropin}" ]; then
  [ -f "${affinity_dropin}" ] && [ ! -L "${affinity_dropin}" ] || {
    echo "refusing invalid DANTE KVM affinity drop-in: ${affinity_dropin}" >&2
    exit 1
  }
  IFS= read -r installed_marker < "${affinity_dropin}" || true
  [ "${installed_marker}" = "${affinity_marker}" ] || {
    echo "refusing unmanaged KVM affinity drop-in: ${affinity_dropin}" >&2
    exit 1
  }
  remove_affinity_dropin=true
fi
if [ -e "${launcher_path}" ] || [ -L "${launcher_path}" ]; then
  [ -f "${launcher_path}" ] && [ ! -L "${launcher_path}" ] || {
    echo "refusing invalid DANTE KVM daemon launcher: ${launcher_path}" >&2
    exit 1
  }
  installed_launcher_marker="$(sed -n '2p' "${launcher_path}")"
  if [ "${installed_launcher_marker}" != "${launcher_marker}" ] && [ "${remove_affinity_dropin}" != true ]; then
    echo "refusing unmanaged KVM daemon launcher without a managed affinity drop-in: ${launcher_path}" >&2
    exit 1
  fi
  remove_launcher=true
fi
if [ -e "${daemon_unit}" ] || [ -L "${daemon_unit}" ]; then
  test -x "${vm_binary}" || {
    echo "workspace-local vm binary is unavailable while ${daemon_unit} remains installed: ${vm_binary}" >&2
    exit 1
  }
  "${vm_binary}" setup --uninstall
fi
managed_runtime_removed=false
if [ "${remove_qemu_dropin}" = true ]; then
  rm -f -- "${qemu_dropin}"
  managed_runtime_removed=true
fi
if [ "${remove_native_qemu_dropin}" = true ]; then
  rm -f -- "${native_qemu_dropin}"
  managed_runtime_removed=true
fi
if [ "${remove_affinity_dropin}" = true ]; then
  rm -f -- "${affinity_dropin}"
  managed_runtime_removed=true
fi
if [ "${remove_launcher}" = true ]; then
  rm -f -- "${launcher_path}"
  managed_runtime_removed=true
fi
if [ "${managed_runtime_removed}" = true ]; then
  rmdir "${affinity_directory}" 2>/dev/null || true
  systemctl --user daemon-reload
fi
if [ -e "${daemon_unit}" ] || [ -L "${daemon_unit}" ]; then
  echo "vm user runtime daemon unit remains installed: ${daemon_unit}" >&2
  exit 1
fi
if systemctl --user is-active --quiet vm-daemon.service; then
  echo "vm user runtime daemon remains active after uninstall" >&2
  exit 1
fi
`, shellQuote(vmBinary), nativeQEMUDropInName)
}

const vmSourceRepository = "https://github.com/dsx-ai-factory/vmctl.git"

// Build in a private checkout on the target filesystem so failed fetches and
// builds leave the previously installed executable intact.
func pinnedVMBuildScript(revision, target, checksum string) string {
	return fmt.Sprintf(`set -euo pipefail
target=%s
revision=%s
expected=%s
build=$(mktemp -d "$(dirname "$target")/.vm-source.XXXXXXXX")
trap 'rm -rf -- "$build"' EXIT
git init -q "$build/source"
cd "$build/source"
git fetch --quiet --depth=1 --no-tags %s "$revision"
test "$(git rev-parse 'FETCH_HEAD^{commit}')" = "$revision"
git checkout --quiet --detach FETCH_HEAD
export GOWORK=off
required_go=$(awk '$1 == "go" {print $2; exit}' go.mod)
if ! module=$(go list -m -f '{{.Path}}'); then
  echo "vmctl at $revision requires Go $required_go; install that toolchain or enable automatic toolchain selection with Go 1.21+ on the build host" >&2
  exit 1
fi
go build -trimpath -ldflags "-X ${module}/internal/buildinfo.Revision=${revision}" -o "$build/vm" ./cmd/vm
if [[ -n "$expected" ]]; then
  printf '%%s  %%s\n' "$expected" "$build/vm" | sha256sum --check --status
fi
chmod 0755 "$build/vm"
mv -f -- "$build/vm" "$target"
`, shellQuote(target), shellQuote(revision), shellQuote(checksum), shellQuote(vmSourceRepository))
}

func (c Client) stageVMBinary(req InstallRequest, target string) error {
	switch {
	case req.VMSourceRevision != "":
		if _, err := c.run(pinnedVMBuildScript(req.VMSourceRevision, target, strings.ToLower(strings.TrimSpace(req.VMBinarySHA256)))); err != nil {
			return fmt.Errorf("build vmctl at %s: %w", req.VMSourceRevision, err)
		}
	case strings.TrimSpace(req.LocalVMBinaryPath) != "":
		inputScript := fmt.Sprintf("set -euo pipefail; target=%s; temporary=\"${target}.tmp.$$\"; trap 'rm -f \"${temporary}\"' EXIT; install -d -m 0755 \"$(dirname \"${target}\")\"; umask 022; dd of=\"${temporary}\" status=none; chmod 0755 \"${temporary}\"; mv -f \"${temporary}\" \"${target}\"", shellQuote(target))
		command := "bash -c " + shellQuote(inputScript)
		content := []byte("DANTE dry-run vm binary")
		if dante_exec.DefaultExecMode != "dry-run" {
			var err error
			content, err = os.ReadFile(req.LocalVMBinaryPath)
			if err != nil {
				return fmt.Errorf("read controller-local VM binary %s: %w", req.LocalVMBinaryPath, err)
			}
		}
		if _, err := dante_ssh.RunCommandStreamingInput(c.sshClient, command, content); err != nil {
			return fmt.Errorf("stage local VM binary: %w", err)
		}
	case strings.TrimSpace(req.RemoteVMBinaryPath) != "":
		script := fmt.Sprintf("install -m 0755 %s %s\n", shellQuote(path.Clean(req.RemoteVMBinaryPath)), shellQuote(target))
		if _, err := c.run(script); err != nil {
			return fmt.Errorf("stage remote VM binary: %w", err)
		}
	case strings.TrimSpace(req.RemoteVMSourcePath) != "":
		source := path.Clean(req.RemoteVMSourcePath)
		script := fmt.Sprintf("cd %s\ngo build -o %s ./cmd/vm\nchmod 0755 %s\n", shellQuote(source), shellQuote(target), shellQuote(target))
		if _, err := c.run(script); err != nil {
			return fmt.Errorf("build VM binary from remote source: %w", err)
		}
	default:
		if dante_exec.DefaultExecMode == "dry-run" {
			_, err := c.run("# VM binary would be staged from the configured release artifact\n")
			return err
		}
	}
	return nil
}

// Verify checks the attached VM lab after the caller has completed any direct
// Forge Machine discovery required by the force-injected population.

// hostPackagesRemoteScript installs the VM host's apt packages, vm's pinned
// passt release, and packer. vm host setup runs later with --skip-deps, so this
// script must supply every dependency vm doctor requires.
func hostPackagesRemoteScript(workingDirectory, uidExpression string) string {
	packageList := strings.ReplaceAll(shellJoin(runtimePackages), shellQuote("qemu-user-static"), "${qemu_user_packages}")
	trackedPackageList := strings.ReplaceAll(shellJoin(uninstallPackages()), shellQuote("qemu-user-static"), "${qemu_user_packages}")
	packageMarker := packageOwnershipMarker(workingDirectory)
	return fmt.Sprintf(`
working_directory=%s
runtime_uid=%s
package_marker=%s
sudo_cmd() {
  if [ -n "${SUDO_PASSWORD:-}" ]; then
    printf '%%s\n' "${SUDO_PASSWORD}" | sudo -S -p '' -- "$@"
  else
    sudo -n -- "$@"
  fi
}
[ "$(uname -s)" = Linux ] || { echo "NICo VM hosting requires Linux" >&2; exit 1; }
case "$(uname -m)" in
  x86_64|amd64|aarch64|arm64) ;;
  *) echo "NICo VM hosting requires Linux amd64 or arm64" >&2; exit 1 ;;
esac
[ "${runtime_uid}" -gt 0 ] || { echo "NICo VM runtime user must be non-root" >&2; exit 1; }
command -v apt-get >/dev/null || { echo "apt-get is required" >&2; exit 1; }
. /etc/os-release
case "${ID:-}" in ubuntu) ;; *) echo "NICo VM package installation requires Ubuntu" >&2; exit 1 ;; esac
install -d -m 0755 "${working_directory}/bin" "${working_directory}/state" "${working_directory}/logs"
dante_hashicorp_source=/etc/apt/sources.list.d/dante-hashicorp.list
dante_hashicorp_key=/usr/share/keyrings/dante-hashicorp-archive-keyring.gpg
external_hashicorp_source=false
for source_file in /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources; do
  [ -f "${source_file}" ] || continue
  [ "${source_file}" = "${dante_hashicorp_source}" ] && continue
  if grep -Eq 'https?://apt\.releases\.hashicorp\.com([ /]|$)' "${source_file}"; then
    external_hashicorp_source=true
    break
  fi
done
sudo_cmd rm -f -- "${dante_hashicorp_source}" "${dante_hashicorp_key}"
sudo_cmd apt-get update
%s
if [ -e "${package_marker}" ] || [ -L "${package_marker}" ]; then
  [ -f "${package_marker}" ] && [ ! -L "${package_marker}" ] || {
    echo "refusing invalid DANTE package ownership marker: ${package_marker}" >&2
    exit 1
  }
else
  temporary_marker="${package_marker}.tmp.$$"
  trap 'rm -f -- "${temporary_marker}"' EXIT
  : >"${temporary_marker}"
  for package_name in %s; do
    if ! dpkg-query -W -f='${Status}' "${package_name}" 2>/dev/null | grep -Fqx 'install ok installed'; then
      printf '%%s\n' "${package_name}" >>"${temporary_marker}"
    fi
  done
  chmod 0600 "${temporary_marker}"
  mv -f -- "${temporary_marker}" "${package_marker}"
  trap - EXIT
fi
sudo_cmd env DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 apt-get install -y %s
%s
%sif [ "${external_hashicorp_source}" != true ]; then
  key_file="$(mktemp)"
  repository_file="$(mktemp)"
  trap 'rm -f "${key_file}" "${repository_file}"' EXIT
  curl -fsSL https://apt.releases.hashicorp.com/gpg | gpg --dearmor --yes --output "${key_file}"
  sudo_cmd install -m 0644 "${key_file}" "${dante_hashicorp_key}"
  codename="${UBUNTU_CODENAME:-${VERSION_CODENAME:-}}"
  [ -n "${codename}" ] || { echo "Ubuntu codename is unavailable" >&2; exit 1; }
  architecture="$(dpkg --print-architecture)"
  repository="deb [arch=${architecture} signed-by=${dante_hashicorp_key}] https://apt.releases.hashicorp.com ${codename} main"
  printf '%%s\n' "${repository}" >"${repository_file}"
  sudo_cmd install -m 0644 "${repository_file}" "${dante_hashicorp_source}"
  sudo_cmd apt-get update
fi
sudo_cmd env DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 apt-get install -y packer
printf 'DANTE_NICO_VM_UID=%%s\n' "${runtime_uid}"
`, shellQuote(workingDirectory), uidExpression, shellQuote(packageMarker), qemuUserPackagesRemoteScript, trackedPackageList, packageList, crossArchitectureBinfmtRemoteScript(true), installPasstRemoteScript())
}

// vm doctor requires passt at the path of vm's pinned source release
// (src/vm/internal/clients/passt). vm's own installer runs only without
// --skip-deps, so build the same release here; tests keep the pins in sync.
const (
	passtVersion      = "2026_01_20.386b5f5"
	passtExecutable   = "/usr/local/lib/vm/passt/" + passtVersion + "/passt"
	passtSourceURL    = "https://archive.ubuntu.com/ubuntu/pool/universe/p/passt/passt_0.0~git20260120.386b5f5.orig.tar.xz"
	passtSourceSHA256 = "cc0a86b0ac28e1e5b2a4243bcf7fa84b14dd91c7dc883a78896060111e12d105"
)

// installPasstRemoteScript reuses an installed executable, like vm's installer.
func installPasstRemoteScript() string {
	return fmt.Sprintf(`passt_executable=%s
if [ ! -x "${passt_executable}" ]; then
  passt_build="$(mktemp -d)"
  trap 'rm -rf -- "${passt_build}"' EXIT
  curl --fail --location --retry 3 --connect-timeout 15 --max-time 120 --output "${passt_build}/source.tar.xz" %s
  printf '%%s  %%s\n' %s "${passt_build}/source.tar.xz" | sha256sum --check --quiet -
  mkdir "${passt_build}/source"
  tar -xJf "${passt_build}/source.tar.xz" --strip-components=1 -C "${passt_build}/source"
  make -C "${passt_build}/source" VERSION=%s passt
  sudo_cmd install -D -m 0755 "${passt_build}/source/passt" "${passt_executable}"
  rm -rf -- "${passt_build}"
  trap - EXIT
fi
`, shellQuote(passtExecutable), shellQuote(passtSourceURL), shellQuote(passtSourceSHA256), shellQuote(passtVersion))
}

// Select from the refreshed apt metadata before recording package ownership.
// Ubuntu 26.04 moved static emulators and their handlers into separate packages.
const qemuUserPackagesRemoteScript = `qemu_user_packages=qemu-user-static
if ! apt-cache show qemu-user-static 2>/dev/null | grep '^Package: qemu-user-static$' >/dev/null; then
  for package_name in qemu-user qemu-user-binfmt; do
    if ! apt-cache show "${package_name}" 2>/dev/null | grep "^Package: ${package_name}$" >/dev/null; then
      echo "required QEMU user emulator package is unavailable: ${package_name}" >&2
      exit 1
    fi
  done
  qemu_user_packages='qemu-user qemu-user-binfmt'
fi
`

func crossArchitectureBinfmtRemoteScript(restart bool) string {
	restartCommand := ""
	if restart {
		restartCommand = "sudo_cmd systemctl restart systemd-binfmt.service\n"
	}
	return restartCommand + `case "$(uname -m)" in
  x86_64|amd64) required_binfmt=qemu-aarch64 ;;
  aarch64|arm64) required_binfmt=qemu-x86_64 ;;
  *) echo "NICo VM deployment requires Linux amd64 or arm64" >&2; exit 1 ;;
esac
binfmt_handler="/proc/sys/fs/binfmt_misc/${required_binfmt}"
test -r "${binfmt_handler}" || {
  echo "cross-architecture QEMU binfmt handler is unavailable: ${required_binfmt}; rerun install-nico-vm-prereqs" >&2
  exit 1
}
grep -Fqx enabled "${binfmt_handler}" || {
  echo "cross-architecture QEMU binfmt handler is not enabled: ${required_binfmt}; rerun install-nico-vm-prereqs" >&2
  exit 1
}
grep -Eq '^flags:.*F' "${binfmt_handler}" || {
  echo "cross-architecture QEMU binfmt handler lacks the fix-binary flag required by Docker Buildx: ${required_binfmt}; rerun install-nico-vm-prereqs" >&2
  exit 1
}
binfmt_interpreter="$(awk '$1 == "interpreter" { print $2 }' "${binfmt_handler}")"
[ -n "${binfmt_interpreter}" ] && [ -x "${binfmt_interpreter}" ] || {
  echo "cross-architecture QEMU binfmt interpreter is unavailable: ${required_binfmt}; rerun install-nico-vm-prereqs" >&2
  exit 1
}`
}

func (c Client) Uninstall(req UninstallRequest) (UninstallResult, error) {
	workingDirectory, err := validateWorkingDirectory(req.WorkingDirectory)
	if err != nil {
		return UninstallResult{}, err
	}
	if req.RuntimeUserID < 0 {
		return UninstallResult{}, fmt.Errorf("runtime user ID must not be negative")
	}
	vmBinaryPath := path.Join(workingDirectory, "bin", "vm")
	if _, err := c.run(uninstallVMDaemonRemoteScript(vmBinaryPath)); err != nil {
		return UninstallResult{WorkingDirectory: workingDirectory}, fmt.Errorf("uninstall vm user runtime daemon: %w", err)
	}
	uidExpression := "$(id -u)"
	if req.RuntimeUserID > 0 {
		uidExpression = strconv.Itoa(req.RuntimeUserID)
	}
	packages := append(uninstallPackages(), "qemu-user", "qemu-user-binfmt")
	packageMarker := packageOwnershipMarker(workingDirectory)
	script := fmt.Sprintf(`
working_directory=%s
runtime_uid=%s
package_marker=%s
allowed_packages=%s
remove_vm_dir=%t
sudo_cmd() {
  if [ -n "${SUDO_PASSWORD:-}" ]; then
    printf '%%s\n' "${SUDO_PASSWORD}" | sudo -S -p '' -- "$@"
  else
    sudo -n -- "$@"
  fi
}
%s
%s
profile_path="/etc/apparmor.d/dante-nico-vm-${runtime_uid}"
legacy_rule_path="/etc/udev/rules.d/70-dante-nico-vm-uaccess-${runtime_uid}.rules"
rule_path="/etc/udev/rules.d/99-dante-nico-vm-uaccess-${runtime_uid}.rules"
if [ -f "${profile_path}" ]; then
  sudo_cmd apparmor_parser -R "${profile_path}" >/dev/null 2>&1 || true
  sudo_cmd rm -f -- "${profile_path}"
fi
sudo_cmd rm -f -- "${legacy_rule_path}" "${rule_path}"
sudo_cmd udevadm control --reload-rules >/dev/null 2>&1 || true
for device in /dev/kvm /dev/vhost-vsock; do
  [ -e "${device}" ] || continue
  sudo_cmd setfacl -x "u:${runtime_uid}" "${device}" >/dev/null 2>&1 || true
done
if [ -e "${package_marker}" ] || [ -L "${package_marker}" ]; then
  [ -f "${package_marker}" ] && [ ! -L "${package_marker}" ] || {
    echo "refusing invalid DANTE package ownership marker: ${package_marker}" >&2
    exit 1
  }
  packages_to_remove=()
  while IFS= read -r package_name || [ -n "${package_name}" ]; do
    [ -n "${package_name}" ] || continue
    package_allowed=false
    for allowed_package in ${allowed_packages}; do
      if [ "${package_name}" = "${allowed_package}" ]; then
        package_allowed=true
        break
      fi
    done
    [ "${package_allowed}" = true ] || {
      echo "refusing package outside the DANTE NICo VM prerequisite set: ${package_name}" >&2
      exit 1
    }
    packages_to_remove+=("${package_name}")
  done <"${package_marker}"
  if [ "${#packages_to_remove[@]}" -gt 0 ]; then
    sudo_cmd env DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 apt-get remove -y -- "${packages_to_remove[@]}"
  else
    echo "no apt packages were introduced by DANTE; leaving host packages unchanged"
  fi
  rm -f -- "${package_marker}"
else
  echo "no DANTE package ownership marker exists; leaving host packages unchanged"
fi
sudo_cmd rm -f -- /etc/apt/sources.list.d/dante-hashicorp.list /usr/share/keyrings/dante-hashicorp-archive-keyring.gpg
if [ "${remove_vm_dir}" = true ]; then
  sudo_cmd rm -rf -- "${working_directory}"
fi
`, shellQuote(workingDirectory), uidExpression, shellQuote(packageMarker), shellQuote(strings.Join(packages, " ")), req.RemoveVMDir, disableDANTEUserLingeringRemoteScript(workingDirectory), removeDANTEKVMGroupAccessRemoteScript(workingDirectory))
	if _, err := c.runWithEnv(script, map[string]string{"SUDO_PASSWORD": req.SudoPassword}); err != nil {
		return UninstallResult{WorkingDirectory: workingDirectory, DaemonRemoved: true}, fmt.Errorf("uninstall NICo VM prerequisites: %w", err)
	}
	return UninstallResult{WorkingDirectory: workingDirectory, DaemonRemoved: true, PackagesRemoved: true, WorkspaceRemoved: req.RemoveVMDir}, nil
}

func validateWorkingDirectory(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("working_directory is required")
	}
	if strings.ContainsAny(value, "\x00\r\n") {
		return "", fmt.Errorf("working_directory contains unsupported control characters")
	}
	cleaned := path.Clean(value)
	if !path.IsAbs(cleaned) {
		return "", fmt.Errorf("working_directory must be an absolute remote path")
	}
	components := strings.Split(strings.TrimPrefix(cleaned, "/"), "/")
	if len(components) < 3 {
		return "", fmt.Errorf("working_directory is too broad for lifecycle cleanup: %s", cleaned)
	}
	for _, protected := range []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/run", "/sbin", "/sys", "/usr"} {
		if cleaned == protected || strings.HasPrefix(cleaned, protected+"/") {
			return "", fmt.Errorf("working_directory is under a protected system path: %s", cleaned)
		}
	}
	return cleaned, nil
}

func validateRemotePath(name, value string) (string, error) {
	if strings.ContainsAny(value, "\x00\r\n") {
		return "", fmt.Errorf("%s contains unsupported control characters", name)
	}
	cleaned := path.Clean(value)
	if !path.IsAbs(cleaned) {
		return "", fmt.Errorf("%s must be an absolute remote path", name)
	}
	return cleaned, nil
}

func markerInt(output, name string) int {
	value, _ := strconv.Atoi(markerValue(output, name))
	return value
}

func markerValue(output, name string) string {
	prefix := name + "="
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func vmBinarySource(req InstallRequest) string {
	switch {
	case req.VMSourceRevision != "":
		return vmSourceRepository + "@" + req.VMSourceRevision
	case req.UseBundledVMBinary:
		return "dante-bundled-binary"
	case strings.TrimSpace(req.LocalVMBinaryPath) != "":
		return "local-binary"
	case strings.TrimSpace(req.RemoteVMBinaryPath) != "":
		return "remote-binary"
	case strings.TrimSpace(req.RemoteVMSourcePath) != "":
		return "remote-source-build"
	default:
		return "dry-run-unconfigured"
	}
}

func shellJoin(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, shellQuote(value))
	}
	return strings.Join(quoted, " ")
}

func uninstallPackages() []string {
	packages := []string{"packer"}
	for _, packageName := range runtimePackages {
		if _, retained := retainedRuntimePackages[packageName]; retained {
			continue
		}
		packages = append(packages, packageName)
	}
	return packages
}

func packageOwnershipMarker(workingDirectory string) string {
	return path.Join(path.Dir(workingDirectory), "."+path.Base(workingDirectory)+".dante-installed-packages")
}

func kvmGroupOwnershipMarker(workingDirectory string) string {
	return path.Join(path.Dir(workingDirectory), "."+path.Base(workingDirectory)+".dante-kvm-group-added")
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func remoteShellPrefix() string {
	return "set -euo pipefail\nexport PATH=\"${HOME}/.local/bin:${HOME}/bin:/usr/local/bin:/snap/bin:${PATH}\"\n"
}

func (c Client) stageAssets(workingDirectory string) (string, error) {
	archive, digest, err := DPFArchive()
	if err != nil {
		return "", fmt.Errorf("archive embedded NICo VM assets: %w", err)
	}
	target := path.Join(workingDirectory, "assets", digest)
	inputScript := fmt.Sprintf(`set -euo pipefail
target=%s
if [ -f "${target}/.complete" ]; then
  cat >/dev/null
  exit 0
fi
temporary="${target}.tmp.$$"
trap 'rm -rf -- "${temporary}"' EXIT
install -d -m 0755 "$(dirname "${target}")"
rm -rf -- "${temporary}"
install -d -m 0755 "${temporary}"
tar -xzf - -C "${temporary}"
touch "${temporary}/.complete"
rm -rf -- "${target}"
mv "${temporary}" "${target}"
`, shellQuote(target))
	command := "bash -c " + shellQuote(inputScript)
	var stageErr error
	if c.local {
		cmd := dante_exec.Command("bash", "-c", inputScript)
		cmd.Stdin = bytes.NewReader(archive)
		stageErr = cmd.Run()
	} else {
		_, stageErr = dante_ssh.RunCommandStreamingInput(c.sshClient, command, archive)
	}
	if stageErr != nil {
		err := stageErr
		return "", fmt.Errorf("stage embedded NICo VM assets: %w", err)
	}
	return target, nil
}
