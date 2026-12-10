// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package types

import (
	"fmt"
	"regexp"

	cachetypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagecache/types"
)

const defaultFRULibraryRevision = "26b623dda122ff8298502df5f36c9d456ddc2333"

var fruLibraryCommitSHA = regexp.MustCompile("^[0-9a-f]{40}$")

// DPUBMCConfig selects the BF-26.04-8 virtual management controller.
type DPUBMCConfig struct {
	Firmware             string `yaml:"firmware" json:"firmware" path:"true" helptext:"BF-26.04-8 vendor .fwpkg or verified boot flash image on the build host"`
	RShimImage           string `yaml:"rshim_image" json:"rshim_image" helptext:"USB-capable RShim device OCI reference pinned by digest"`
	EnableProxy          *bool  `yaml:"enable_proxy" json:"enable_proxy,omitempty" default:"false" helptext:"Route DPF pod Redfish traffic through the compatibility proxy"`
	LargeWrites          *bool  `yaml:"large_writes" json:"large_writes,omitempty" default:"false" helptext:"Prepare the optional 128 KiB vendor daemon for simulation"`
	VmctlLibraryRevision string `yaml:"vmctl_library_revision" json:"vmctl_library_revision,omitempty" helptext:"Full lowercase vmctl-library commit SHA for the BlueField FRU; empty uses the stock BMC pin"`
}

// Selected reports whether a stock DPU BMC was chosen. Configuration loading
// allocates the mapping even when the workspace omits it, so a mapping with
// neither firmware nor an RShim image means the BMC simulator.
func (c *DPUBMCConfig) Selected() bool {
	return c != nil && (c.Firmware != "" || c.RShimImage != "")
}

// NormalizeFRURevision keeps the default revision equivalent to an omitted
// value when comparing deployment settings with existing build artifacts.
func (c *DPUBMCConfig) NormalizeFRURevision() (*DPUBMCConfig, error) {
	if c == nil || c.VmctlLibraryRevision == "" {
		return c, nil
	}
	if !fruLibraryCommitSHA.MatchString(c.VmctlLibraryRevision) {
		return nil, fmt.Errorf("dpu_bmc.vmctl_library_revision must be a full 40-character lowercase commit SHA")
	}
	if c.Firmware == "" || c.RShimImage == "" {
		return nil, fmt.Errorf("dpu_bmc.vmctl_library_revision requires firmware and rshim_image")
	}
	if c.VmctlLibraryRevision == defaultFRULibraryRevision {
		normalized := *c
		normalized.VmctlLibraryRevision = ""
		return &normalized, nil
	}
	return c, nil
}

type ImageBuildConfig struct {
	DPUBMC             *DPUBMCConfig     `yaml:"dpu_bmc" helptext:"Optional stock BlueField-3 DPU BMC configuration"`
	DPUBootDiagnostics *bool             `yaml:"dpu_boot_diagnostics" default:"false" helptext:"Enable stock-BFB initramfs debug shell, block-event capture, libblkid logging, and udev syscall tracing; changes boot timing"`
	DPUMemoryMiB       int               `yaml:"dpu_memory_mib" default:"12288" helptext:"Memory per stock-BFB DPU in MiB; must be positive"`
	Architecture       string            `yaml:"architecture" helptext:"ARM64 host architecture; defaults to the build host"`
	RegistryInsecure   *bool             `yaml:"registry_insecure" default:"false" helptext:"Allow plain HTTP manifest lookup only for the selected image_registry repository host; Docker daemon trust must already be configured"`
	BuildSupportImages *bool             `yaml:"build_support_images" default:"false" helptext:"Build and publish missing BMC, CNI and PXE builder inputs on the selected build host before building VM disks"`
	Local              *bool             `yaml:"local" default:"true" helptext:"Run on the DANTE runner; false executes on the configured SSH target with target-local paths"`
	WorkingDirectory   string            `yaml:"working_directory" path:"true" helptext:"Dedicated VM image workspace on the selected build host"`
	SourcePath         string            `yaml:"source_path" path:"true" helptext:"Pinned NICo source checkout used by the embedded VM recipes"`
	VMBinaryPath       string            `yaml:"vm_binary_path" path:"true" helptext:"DANTE vm executable for the native build host"`
	ScoutBinaryPath    string            `yaml:"scout_binary_path" path:"true" helptext:"ARM64 forge-scout extracted from the published build-artifacts container"`
	Registry           string            `yaml:"registry" helptext:"Existing local HTTP registry/repository prefix for staging pulled containers"`
	ImageTag           string            `yaml:"image_tag" helptext:"Pinned NICo source/image revision"`
	ChartVersion       string            `yaml:"chart_version" default:"1.0.0" helptext:"DPF service chart version recorded with the artifacts; prepare-nico-dpf requires the same dpf.chart_version"`
	ImageRegistry      cachetypes.Config `yaml:"image_registry" helptext:"Published container source; inherits global image_registry"`
	Accelerator        string            `yaml:"accelerator" default:"auto" helptext:"Packer VM accelerator: auto selects usable KVM or software TCG; kvm and tcg require the selected mode"`
	ArtifactCache      *bool             `yaml:"artifact_cache" default:"false" helptext:"Reuse and optionally publish input-addressed VM artifacts using image_registry settings"`
	SetupDaemon        *bool             `yaml:"setup_daemon" default:"false" helptext:"Install and restart the user VM daemon using the selected DANTE binary before building"`
	Rebuild            *bool             `yaml:"rebuild" default:"true" helptext:"Rebuild VM disks even when their recipe inputs match"`
}

type ImageBuildResult struct {
	WorkingDirectory    string `yaml:"working_directory"`
	StateDirectory      string `yaml:"state_directory"`
	StackPath           string `yaml:"stack_path"`
	DeploymentStackPath string `yaml:"deployment_stack_path"`
	HostImagePath       string `yaml:"host_image_path"`
	Complete            bool   `yaml:"complete"`
}
