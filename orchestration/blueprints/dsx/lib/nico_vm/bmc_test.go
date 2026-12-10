// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"os/exec"

	"testing"
)

func TestBMCSourceConfiguration(t *testing.T) {
	const revision = "018bb3322d3c9cb58622e1cf01f0515e149f506e"
	for _, tc := range []struct {
		name   string
		source BMCSourceConfig
		valid  bool
	}{
		{"default", BMCSourceConfig{}, true},
		{"commit", BMCSourceConfig{Revision: revision}, true},
		{"local", BMCSourceConfig{SourcePath: "/opt/bmc"}, true},
		{"local commit", BMCSourceConfig{SourcePath: "/opt/bmc", Revision: revision}, true},
		{"fork", BMCSourceConfig{Repository: "https://example.com/bmc.git", Revision: revision}, true},
		{"ambiguous sources", BMCSourceConfig{SourcePath: "/opt/bmc", Repository: "https://example.com/bmc.git", Revision: revision}, false},
		{"mutable ref", BMCSourceConfig{Revision: "main"}, false},
		{"short ref", BMCSourceConfig{Revision: revision[:12]}, false},
		{"unpinned fork", BMCSourceConfig{Repository: "https://example.com/bmc.git"}, false},
		{"relative source", BMCSourceConfig{SourcePath: "../bmc"}, false},
		{"option repository", BMCSourceConfig{Repository: "--upload-pack=bad", Revision: revision}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateBMCSource(tc.source); (err == nil) != tc.valid {
				t.Fatalf("validation error = %v; want valid %v", err, tc.valid)
			}
		})
	}
}

func TestSharedBMCBuilder(t *testing.T) {
	command := exec.Command("python3", "dpf_test_assets/bmc_builder_test.py", "assets/nico-local")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("shared BMC builder tests: %v\n%s", err, output)
	}
}

// Both deployed profiles must consume identical recipes and simulator patches.
