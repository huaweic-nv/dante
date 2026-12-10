// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	cachetypes "github.com/nvidia/dante/src/dante/pkg/dsx/imagecache/types"
	vmtypes "github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm/types"
)

type InstallRequest struct {
	ImageRegistry      cachetypes.Config
	WorkingDirectory   string
	LocalVMBinaryPath  string
	RemoteVMBinaryPath string
	RemoteVMSourcePath string
	VMSourceRevision   string
	VMBinarySHA256     string
	RuntimeUserID      int
	SudoPassword       string
	UseBundledVMBinary bool
}

type InstallResult struct {
	WorkingDirectory string
	VMBinaryPath     string
	VMBinarySource   string
	VMBinarySHA256   string
	VMVersion        string
	RuntimeUserID    int
	DaemonInstalled  bool
	DoctorOutput     string
	Ready            bool
}

// VerifyRequest checks the VM lab after any required direct Machine discovery
// calls have completed.

// ManagedHostTopology is the deterministic identity presented by one NICo VM
// host, its host BMC, and its paired DPU.
type ManagedHostTopology struct {
	Number               int    `yaml:"number" json:"number"`
	HostName             string `yaml:"host_name" json:"host_name"`
	DPUName              string `yaml:"dpu_name" json:"dpu_name"`
	HostBMCName          string `yaml:"host_bmc_name" json:"host_bmc_name"`
	BMCMACAddress        string `yaml:"bmc_mac_address" json:"bmc_mac_address"`
	DPUBMCMACAddress     string `yaml:"dpu_bmc_mac_address" json:"dpu_bmc_mac_address"`
	DPUFactoryMACAddress string `yaml:"dpu_factory_mac_address" json:"dpu_factory_mac_address"`
	ChassisSerial        string `yaml:"chassis_serial" json:"chassis_serial"`
	DPUSerial            string `yaml:"dpu_serial" json:"dpu_serial"`
}

// RearmDPUsRequest recreates selected blank DPU guests for their one-shot PXE flow.

// RearmHostsRequest prepares selected hosts for PXE after their DPUs enroll.

// DPUAgentObservation is one non-blocking observation of a DPU guest.

// DPUDiscoveryRequest waits for selected DPU guests to obtain their NICo
// Machine interface identities from PXE cloud-init data.

// DPUDiscoveryObservation is the direct-discovery identity exposed by one DPU
// before its agent has received a Machine certificate.

// HostBootObservation is one non-blocking observation of a host guest.

type UninstallRequest struct {
	WorkingDirectory string
	RemoveVMDir      bool
	RuntimeUserID    int
	SudoPassword     string
}

type UninstallResult struct {
	WorkingDirectory string
	DaemonRemoved    bool
	PackagesRemoved  bool
	WorkspaceRemoved bool
}

type DPUBMCConfig = vmtypes.DPUBMCConfig
type BMCSourceConfig = vmtypes.BMCSourceConfig
