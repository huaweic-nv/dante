// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"strconv"
	"strings"

	cachetypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagecache/types"
	vmtypes "github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm/types"
	danteexec "github.com/nvidia/dante/src/dante/pkg/exec"
)

// BuildVMImages builds native DPF disks without creating a lab. Published
// inputs remain mandatory unless support-image preparation is explicitly enabled.
func BuildVMImages(req vmtypes.ImageBuildConfig) (vmtypes.ImageBuildResult, error) {
	return NewLocalClient().BuildVMImages(req)
}

func (c Client) BuildVMImages(req vmtypes.ImageBuildConfig) (vmtypes.ImageBuildResult, error) {
	result := vmtypes.ImageBuildResult{}
	bmc, err := req.DPUBMC.NormalizeFRURevision()
	if err != nil {
		return result, err
	}
	req.DPUBMC = bmc
	if err := ValidateWorkingDirectory(req.WorkingDirectory); err != nil {
		return result, err
	}
	for name, value := range map[string]string{"source_path": req.SourcePath, "vm_binary_path": req.VMBinaryPath, "scout_binary_path": req.ScoutBinaryPath} {
		if value == "" {
			return result, fmt.Errorf("%s is required", name)
		}
		if err := ValidatePath(name, value); err != nil {
			return result, err
		}
	}
	if !req.ImageRegistry.Enabled() {
		return result, fmt.Errorf("image_registry is required; containers must be pulled")
	}
	if !strings.Contains(req.Registry, "/") || strings.Contains(req.Registry, "://") || req.ImageTag == "" {
		return result, fmt.Errorf("registry/repository prefix and image_tag are required")
	}
	if req.Accelerator == "" {
		req.Accelerator = "auto"
	}
	if req.Accelerator != "auto" && req.Accelerator != "kvm" && req.Accelerator != "tcg" {
		return result, fmt.Errorf("accelerator must be auto, kvm, or tcg")
	}
	if req.Accelerator == "tcg" && req.SetupDaemon != nil && *req.SetupDaemon {
		return result, fmt.Errorf("setup_daemon requires a KVM host; use a command-only daemon for TCG image builds")
	}
	architecture := req.Architecture
	if architecture == "" {
		var err error
		architecture, err = c.targetArchitecture()
		if err != nil {
			return result, err
		}
	}
	if architecture != "amd64" && architecture != "arm64" {
		return result, fmt.Errorf("VM build architecture must be amd64 or arm64")
	}
	if architecture != "arm64" {
		return result, fmt.Errorf("official BFB provisioning requires an ARM64 host")
	}
	bootDiagnostics := req.DPUBootDiagnostics != nil && *req.DPUBootDiagnostics
	artifactCache := req.ArtifactCache != nil && *req.ArtifactCache
	dir := filepath.Join(req.WorkingDirectory, "dpf/runtime")
	result = vmtypes.ImageBuildResult{WorkingDirectory: req.WorkingDirectory, StateDirectory: filepath.Join(req.WorkingDirectory, "state"), StackPath: filepath.Join(dir, "source/examples/nico-local-dpf/vm.yaml"), DeploymentStackPath: filepath.Join(dir, "source/examples/nico-local-dpf/deploy-vm.yaml"), HostImagePath: filepath.Join(dir, "inputs/host-image.vmi")}
	if danteexec.DefaultExecMode == "dry-run" {
		return result, danteexec.RecordActionEvent("build native DPF VM images", map[string]any{"working_directory": req.WorkingDirectory, "registry": req.Registry, "container_builds": req.BuildSupportImages != nil && *req.BuildSupportImages, "local": c.local, "setup_daemon": req.SetupDaemon != nil && *req.SetupDaemon, "rebuild": req.Rebuild == nil || *req.Rebuild, "accelerator": req.Accelerator, "artifact_cache": artifactCache, "architecture": architecture, "dpu_boot_diagnostics": bootDiagnostics})
	}
	if err := c.requireBuildHost(architecture); err != nil {
		return result, err
	}
	if err := c.authenticateBuildRegistry(req.ImageRegistry); err != nil {
		return result, err
	}
	if req.BuildSupportImages != nil && *req.BuildSupportImages {
		if _, err := c.buildDPFSupportImages(DPFBuildSupportImagesRequest{WorkingDirectory: filepath.Join(req.WorkingDirectory, "container-inputs"), Registry: req.Registry, ImageRegistry: req.ImageRegistry, RegistryInsecure: req.RegistryInsecure != nil && *req.RegistryInsecure}); err != nil {
			return result, err
		}
		if _, err := c.buildDPFPXEImages(DPFBuildPXEImagesRequest{WorkingDirectory: filepath.Join(req.WorkingDirectory, "container-inputs"), Registry: req.Registry, ImageRegistry: req.ImageRegistry, RegistryInsecure: req.RegistryInsecure != nil && *req.RegistryInsecure, Architecture: architecture, BuilderOnly: true, VMBinaryPath: req.VMBinaryPath}); err != nil {
			return result, err
		}
	}
	archive, digest, err := DPFArchive()
	if err != nil {
		return result, err
	}
	snapshot := filepath.Join(req.WorkingDirectory, "dpf/snapshots", digest)
	if err := c.stageBuildArchive(snapshot, archive); err != nil {
		return result, err
	}
	chartVersion := req.ChartVersion
	if chartVersion == "" {
		chartVersion = "1.0.0"
	}
	config := map[string]any{"working_directory": req.WorkingDirectory, "source_path": req.SourcePath, "scout_binary_path": req.ScoutBinaryPath, "registry": req.Registry, "image_tag": req.ImageTag, "chart_version": chartVersion, "pod_cidr": "10.1.0.0/16", "pxe_artifact_base_image": req.Registry + "/nico:" + req.ImageTag, "host_pxe_artifact_image": req.Registry + "/boot-artifacts-x86_64:" + req.ImageTag, "cni_artifacts_directory": "", "kubectl_path": "/snap/microk8s/current/kubectl", "kubeconfig_path": filepath.Join(req.WorkingDirectory, "unused-kubeconfig")}
	if req.DPUBMC.Selected() {
		config["dpu_bmc"] = req.DPUBMC
	}
	config["dpu_boot_diagnostics"] = bootDiagnostics
	if req.DPUMemoryMiB != 0 {
		config["dpu_memory_mib"] = req.DPUMemoryMiB
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return result, err
	}
	env, err := vmImageBuildEnvironment(req.ImageRegistry, artifactCache)
	if err != nil {
		return result, err
	}
	if req.RegistryInsecure != nil && *req.RegistryInsecure {
		allowHTTPBuildRegistry(env, req.ImageRegistry.Repository)
	}
	env["DANTE_DPF_CONFIG"] = string(encoded)
	env["DANTE_DPF_VM_IMAGES_ONLY"] = "true"
	env["DANTE_VM_IMAGE_ACCELERATOR"] = req.Accelerator
	env["DANTE_VM_IMAGE_REBUILD"] = strconv.FormatBool(req.Rebuild == nil || *req.Rebuild)
	daemonSetup := ""
	if req.SetupDaemon != nil && *req.SetupDaemon {
		daemonSetup = installVMDaemonRemoteScript(filepath.Join(req.WorkingDirectory, "bin/vm"))
	}
	script := vmImageBuildScript(req.WorkingDirectory, snapshot, req.VMBinaryPath, req.ScoutBinaryPath, daemonSetup)
	if _, err = c.runWithEnv(script, env); err != nil {
		return result, err
	}
	result.Complete = true
	return result, nil
}

// vmImageBuildScript returns the script that builds the DPF VM images. DANTE
// streams it to bash on stdin, so every nested script reads /dev/null: a child
// that read stdin would consume the rest of the script.
func vmImageBuildScript(workingDirectory, snapshot, vmBinaryPath, scoutBinaryPath, daemonSetup string) string {
	return fmt.Sprintf(`set -euo pipefail
export PATH="$HOME/.local/bin:$HOME/bin:/usr/local/bin:/snap/bin:$PATH"
working=%s
runtime="$working/dpf/runtime"
snapshot=%s
[[ ! -L "$working/dpf" && ! -L "$runtime" ]] || exit 1
mkdir -p "$working/dpf" "$working/bin"
exec 9>"$working/dpf/lifecycle.lock"
flock -n 9
[[ ! -e "$runtime" || ( -f "$runtime/.dante-owned" && ! -L "$runtime/.dante-owned" && $(cat "$runtime/.dante-owned") == "$runtime" ) ]] || { echo 'refusing unowned VM build workspace' >&2; exit 1; }
bash "$snapshot/dante/reset-runtime.sh" "$runtime" "$snapshot" </dev/null
mkdir -p "$runtime"
printf '%%s\n' "$runtime" >"$runtime/.dante-owned"
vm_source=%s
if ! cmp -s "$vm_source" "$working/bin/vm"; then
  staged_vm=$(mktemp "$working/bin/.vm.XXXXXXXX")
  trap 'rm -f -- "$staged_vm"' EXIT
  install -m 0755 "$vm_source" "$staged_vm"
  mv -f -- "$staged_vm" "$working/bin/vm"
  trap - EXIT
fi
test -x %s
%s
vm_metadata=$(go version -m "$working/bin/vm" 2>/dev/null || true)
DANTE_VM_SDK_MODULE=$(awk '$1 == "mod" {print $2; exit}' <<<"$vm_metadata")
export DANTE_VM_SDK_MODULE
python3 "$snapshot/dante/configure.py" "$runtime" "$snapshot" </dev/null
source "$runtime/environment"
export DANTE_DPF_RUNTIME="$runtime"
bash "$runtime/source/devices/mlx5/cmd/mlx5-device-uefi/build-rom.sh" </dev/null
bash "$runtime/source/dante/build.sh" </dev/null
`, shellQuote(workingDirectory), shellQuote(snapshot), shellQuote(vmBinaryPath), shellQuote(scoutBinaryPath), daemonSetup)
}

func vmImageBuildEnvironment(config cachetypes.Config, artifactCache bool) (map[string]string, error) {
	env, err := DPFImageCacheEnvironment(config, "")
	if err != nil {
		return nil, err
	}
	if artifactCache {
		return env, nil
	}
	// Explicit native disk builds bypass portable artifact reuse while still
	// selecting their published container inputs from the requested bundle.
	env["DANTE_VM_ARTIFACT_REGISTRY"] = ""
	env["DANTE_VM_ARTIFACT_PUBLISH"] = "false"
	env["DANTE_VM_ARTIFACT_TAG"] = ""
	return env, nil
}
