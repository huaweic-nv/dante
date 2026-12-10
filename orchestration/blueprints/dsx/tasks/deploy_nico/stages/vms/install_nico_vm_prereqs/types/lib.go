// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package install_nico_vm_prereqs

type Config struct {
	Mode               string `yaml:"mode" default:"install" helptext:"install provisions runtime dependencies; existing applies host policy to working_directory/bin/vm and validates the running daemon without installing or building"`
	Skip               *bool  `yaml:"skip" default:"false" helptext:"If true, skip NICo VM prerequisite installation"`
	WorkingDirectory   string `yaml:"working_directory" path:"true" helptext:"Absolute remote directory that owns the vm executable, embedded stack assets, build outputs, and runtime state"`
	LocalVMBinaryPath  string `yaml:"local_vm_binary_path" path:"true" helptext:"Optional controller-local vm executable overriding the DANTE-container-bundled binary; configure only one override source"`
	RemoteVMBinaryPath string `yaml:"remote_vm_binary_path" path:"true" helptext:"Optional existing remote vm executable overriding the DANTE-container-bundled binary; configure only one override source"`
	RemoteVMSourcePath string `yaml:"remote_vm_source_path" path:"true" helptext:"Optional remote vm source checkout overriding the DANTE-container-bundled binary; configure only one override source"`
	VMSourceRevision   string `yaml:"vm_source_revision" helptext:"Full commit SHA from the public dsx-ai-factory/vmctl repository to build on the remote host; mutually exclusive with binary and checkout overrides"`
	VMBinarySHA256     string `yaml:"vm_binary_sha256" helptext:"Optional expected SHA-256 digest verified after staging or building the workspace-local vm executable"`
	RuntimeUserID      int    `yaml:"runtime_user_id" default:"0" helptext:"Non-root UID granted KVM and vhost-vsock access; zero selects the SSH user UID"`
	SudoPassword       string `yaml:"sudo_password" envalias:"NICO_VM_SUDO_PASSWORD" secret:"true" helptext:"Optional sudo password for apt and host-policy changes; defaults to ssh.password"`
}

type Result struct {
	WorkingDirectory string `yaml:"working_directory"`
	VMBinaryPath     string `yaml:"vm_binary_path"`
	VMBinarySource   string `yaml:"vm_binary_source"`
	VMBinarySHA256   string `yaml:"vm_binary_sha256"`
	VMVersion        string `yaml:"vm_version"`
	RuntimeUserID    int    `yaml:"runtime_user_id"`
	DaemonInstalled  bool   `yaml:"daemon_installed"`
	DoctorOutput     string `yaml:"doctor_output"`
	Ready            bool   `yaml:"ready"`
}
