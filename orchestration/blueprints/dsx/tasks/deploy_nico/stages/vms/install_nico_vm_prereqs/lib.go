// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package install_nico_vm_prereqs

import (
	"fmt"
	"github.com/nvidia/dante/src/dante/pkg/dsx/nico/connection"
	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm"
	"github.com/nvidia/dante/src/dante/pkg/log"
	"github.com/nvidia/dante/src/dante/tasks"
	stages "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages"
	types "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/vms/install_nico_vm_prereqs/types"
)

const (
	stageName = "install-nico-vm-prereqs"
)

type stage struct {
	conf         types.Config
	workflowConf tasks.WorkflowConfig
}

// Run executes the install-nico-vm-prereqs stage: Installs apt-based VM host
// prerequisites, streams DANTE's bundled vm executable into a workspace-local
// directory, enables owned user lingering, starts its user daemon, and
// validates readiness with vm doctor. It records its result on
// prior.InstallNicoVmPrereqs so later stages can consume it, and also returns
// it.
func Run(w tasks.WorkflowConfig, conf types.Config, prior *stages.Results) (*types.Result, error) {
	err := stage{conf: conf, workflowConf: w}.run(prior)
	return prior.InstallNicoVmPrereqs, err
}

func (t stage) run(prior *stages.Results) error {
	if t.conf.Skip != nil && *t.conf.Skip {
		log.Notice(stageName + " skipped")
		return nil
	}
	if t.conf.Mode != "" && t.conf.Mode != "install" && t.conf.Mode != "existing" {
		return fmt.Errorf("install-nico-vm-prereqs.mode must be install or existing")
	}
	sshClient, closeSSH, err := connection.Connect(t.workflowConf.SSH, t.workflowConf.Global.WorkspaceDir, stageName)
	if err != nil {
		return err
	}
	defer closeSSH()
	sudoPassword := t.conf.SudoPassword
	if sudoPassword == "" {
		sudoPassword = t.workflowConf.SSH.Password
	}
	req := nico_vm.InstallRequest{
		ImageRegistry:    t.workflowConf.ImageRegistryDefaults(),
		WorkingDirectory: t.conf.WorkingDirectory, LocalVMBinaryPath: t.conf.LocalVMBinaryPath,
		RemoteVMBinaryPath: t.conf.RemoteVMBinaryPath, RemoteVMSourcePath: t.conf.RemoteVMSourcePath,
		VMSourceRevision: t.conf.VMSourceRevision, VMBinarySHA256: t.conf.VMBinarySHA256, RuntimeUserID: t.conf.RuntimeUserID, SudoPassword: sudoPassword,
	}
	client := nico_vm.NewClient(sshClient)
	var result nico_vm.InstallResult
	if t.conf.Mode == "existing" {
		if t.conf.LocalVMBinaryPath != "" || t.conf.RemoteVMBinaryPath != "" || t.conf.RemoteVMSourcePath != "" || t.conf.VMSourceRevision != "" {
			return fmt.Errorf("existing mode uses working_directory/bin/vm and does not accept binary/source overrides")
		}
		result, err = client.ConfigureExistingRuntime(req)
	} else {
		result, err = client.Install(req)
	}
	if err != nil {
		return err
	}
	prior.InstallNicoVmPrereqs = &types.Result{
		WorkingDirectory: result.WorkingDirectory, VMBinaryPath: result.VMBinaryPath,
		VMBinarySource: result.VMBinarySource, VMBinarySHA256: result.VMBinarySHA256, VMVersion: result.VMVersion,
		RuntimeUserID: result.RuntimeUserID, DaemonInstalled: result.DaemonInstalled,
		DoctorOutput: result.DoctorOutput, Ready: result.Ready,
	}
	return nil
}
