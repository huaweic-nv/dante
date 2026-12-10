// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package deploy_nico

import (
	"strings"
	"testing"

	vmtypes "github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm/types"
	types "github.com/nvidia/dante/src/dante/tasks/deploy_nico/types"
	"gotest.tools/v3/assert"
)

func stockDPUBMC() *vmtypes.DPUBMCConfig {
	return &vmtypes.DPUBMCConfig{
		Firmware:    "/inputs/bf3-bmc-fw.fwpkg",
		RShimImage:  "registry.example.invalid/rshim@sha256:0000000000000000000000000000000000000000000000000000000000000000",
		EnableProxy: boolPtr(false), LargeWrites: boolPtr(false),
	}
}

func TestStockDPUBMCLibraryRevision(t *testing.T) {
	conf := types.Config{}
	conf.DPFLifecycle.Enabled, conf.VMLifecycle = boolPtr(true), boolPtr(true)
	prepare, images := stockDPUBMC(), stockDPUBMC()
	conf.PrepareNicoDpf.DPF.DPUBMC, conf.BuildNicoVmImages.DPUBMC = prepare, images

	prepare.VmctlLibraryRevision = "26b623dda122ff8298502df5f36c9d456ddc2333"
	assert.NilError(t, validateStockDPUBMC(conf))

	prepare.VmctlLibraryRevision = "26b623d"
	assert.ErrorContains(t, validateStockDPUBMC(conf), "dpu_bmc.vmctl_library_revision must be a full")

	prepare.VmctlLibraryRevision = strings.Repeat("a", 40)
	assert.ErrorContains(t, validateStockDPUBMC(conf), "differs")
	images.VmctlLibraryRevision = prepare.VmctlLibraryRevision
	assert.NilError(t, validateStockDPUBMC(conf))

	prepare.Firmware = ""
	assert.ErrorContains(t, validateStockDPUBMC(conf), "vmctl_library_revision requires firmware and rshim_image")
}

// deploy passes prepare-nico-dpf's selection to its VM image build, so a
// selection made only on the build stage would be dropped without notice.
func TestStockDPUBMCOnTheImageBuildStageMustMatchPrepareNicoDpf(t *testing.T) {
	conf := types.Config{}
	conf.DPFLifecycle.Enabled, conf.VMLifecycle = boolPtr(true), boolPtr(true)
	assert.NilError(t, validateStockDPUBMC(conf))

	conf.BuildNicoVmImages.DPUBMC = stockDPUBMC()
	err := validateStockDPUBMC(conf)
	assert.ErrorContains(t, err, "build-nico-vm-images.dpu_bmc")
	assert.ErrorContains(t, err, "Set prepare-nico-dpf.dpf.dpu_bmc")

	conf.PrepareNicoDpf.DPF.DPUBMC = stockDPUBMC()
	assert.NilError(t, validateStockDPUBMC(conf))
	conf.BuildNicoVmImages.DPUBMC.LargeWrites = boolPtr(true)
	assert.ErrorContains(t, validateStockDPUBMC(conf), "differs")

	conf.BuildNicoVmImages.DPUBMC = nil
	assert.NilError(t, validateStockDPUBMC(conf))
}

// Configuration loading allocates an omitted mapping, so an empty one is the
// simulator, and options without firmware select nothing.
func TestEmptyStockDPUBMCMappingSelectsTheSimulator(t *testing.T) {
	empty := func() *vmtypes.DPUBMCConfig {
		return &vmtypes.DPUBMCConfig{EnableProxy: boolPtr(false), LargeWrites: boolPtr(false)}
	}
	assert.Assert(t, !empty().Selected() && !(*vmtypes.DPUBMCConfig)(nil).Selected() && stockDPUBMC().Selected())
	conf := types.Config{}
	conf.PrepareNicoDpf.DPF.DPUBMC, conf.BuildNicoVmImages.DPUBMC = empty(), empty()
	assert.NilError(t, validateStockDPUBMC(conf))
	conf.PrepareNicoDpf.DPF.DPUBMC.LargeWrites = boolPtr(true)
	assert.ErrorContains(t, validateStockDPUBMC(conf), "prepare-nico-dpf.dpf.dpu_bmc sets options without firmware")
	conf.PrepareNicoDpf.DPF.DPUBMC = empty()
	conf.BuildNicoVmImages.DPUBMC.EnableProxy = boolPtr(true)
	assert.ErrorContains(t, validateStockDPUBMC(conf), "build-nico-vm-images.dpu_bmc sets options without firmware")
}

// Without the DPF stages nothing reads the selection, and the lab would start
// the simulated DPU BMC.
func TestStockDPUBMCRequiresTheDPFLifecycle(t *testing.T) {
	conf := types.Config{}
	conf.PrepareNicoDpf.DPF.DPUBMC = stockDPUBMC()
	for _, lifecycle := range []*bool{nil, boolPtr(false)} {
		conf.DPFLifecycle.Enabled = lifecycle
		err := validateStockDPUBMC(conf)
		assert.ErrorContains(t, err, "dpf_lifecycle.enabled")
		assert.ErrorContains(t, err, "vm_lifecycle")
	}
	conf.SimulatorSiteLifecycle.Enabled = boolPtr(true)
	assert.ErrorContains(t, validateStockDPUBMC(conf), "simulated DPU BMC")
	conf.DPFLifecycle.Enabled = boolPtr(true)
	assert.NilError(t, validateStockDPUBMC(conf))
}

func TestInitTaskRejectsAStockDPUBMCThatWouldNotApply(t *testing.T) {
	conf := skippedDeployConfig()
	conf.PrepareNicoDpf.DPF.DPUBMC = stockDPUBMC()
	_, err := InitTask(workflowConfig(conf, nil))
	assert.ErrorContains(t, err, "dpf_lifecycle.enabled")
}
