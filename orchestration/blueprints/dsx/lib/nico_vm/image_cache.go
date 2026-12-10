// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"bytes"

	"io"
	"os"

	danteexec "github.com/nvidia/dante/src/dante/pkg/exec"
)

const DefaultBMCSourceRepository = "https://github.com/dsx-ai-factory/infra-controller.git"
const DefaultBMCSourceRevision = "018bb3322d3c9cb58622e1cf01f0515e149f506e"

// BuildSupportImagesRequest builds container dependencies without starting VMs.
// PXE outputs require a previously generated DPU disk and a boot artifact base.

// SupportImageInventory includes source dependencies and exported ARM64 binaries.

// BuildSupportImages stages the same scripts used by Deploy, but runs only their
// container build operations. It neither installs runtime services nor boots VMs.

// NewLocalClient runs build-only container operations directly on the builder.
func NewLocalClient() Client { return Client{local: true} }

func localScript(script string, env map[string]string) (string, error) {
	command := danteexec.Command("bash", "-c", remoteShellPrefix()+script)
	if len(env) > 0 && danteexec.DefaultExecMode != "dry-run" {
		command.Env = os.Environ()
		for key, value := range env {
			command.Env = append(command.Env, key+"="+value)
		}
	}
	var output bytes.Buffer
	combined := io.MultiWriter(&output, os.Stdout)
	command.Stdout = combined
	command.Stderr = combined
	err := command.Run()
	return output.String(), err
}
