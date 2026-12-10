// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_lab"
	"gotest.tools/v3/assert"
)

func applyLabConfig(t *testing.T, conf Config) nico_lab.LabConfigRequest {
	t.Helper()
	req, err := Apply(nico_lab.LabConfigRequest{}, conf)
	assert.NilError(t, err)
	return req
}

func TestInitialStressResourcesPython(t *testing.T) {
	output, err := exec.Command("python3", "stress_resources_test.py").CombinedOutput()
	assert.NilError(t, err, string(output))
}

func TestInitialStressResourcesRequireDedicatedLab(t *testing.T) {
	for _, conf := range []Config{
		{StratumSIMDatasetPerformanceProfile: "unlimited"},
		{StratumSIMDatasetPerformanceProfile: "stress"},
		{StratumSIMDatasetPerformanceProfile: "stress", StratumSIMHostLifecycle: boolPointer(true)},
	} {
		_, err := Apply(nico_lab.LabConfigRequest{}, conf)
		assert.Assert(t, err != nil)
	}
	for _, profile := range []string{"", "standard", "stress"} {
		req := applyLabConfig(t, Config{StratumSIMDatasetPerformanceProfile: profile,
			StratumSIMHostLifecycle: boolPointer(true), StratumSIMBMCProxy: boolPointer(true)})
		assert.Equal(t, strings.Contains(strings.Join(req.AdditionalPatches, "\n"), "apply_initial_stress_resources(root)"), profile == "stress")
	}
}

func TestStratumSIMProxyDoesNotChangeLegacyLab(t *testing.T) {
	req := nico_lab.LabConfigRequest{}
	legacy, err := nico_lab.BuildPrepareLabConfigScript(req, "/source", "/lab", "test-site")
	assert.NilError(t, err)
	assert.Assert(t, !strings.Contains(legacy, "allow_changing_bmc_proxy"))
	enabled := true
	req, err = Apply(req, Config{StratumSIMBMCProxy: &enabled})
	assert.NilError(t, err)
	isolated, err := nico_lab.BuildPrepareLabConfigScript(req, "/source", "/lab", "test-site")
	assert.NilError(t, err)
	assert.Assert(t, strings.Contains(isolated, "allow_changing_bmc_proxy = true"))
	assert.Equal(t, stratumSIMBMCProxyCompatibility(false), "")
}

func TestStratumSIMARM64PostgresOperatorCompatibility(t *testing.T) {
	assert.Equal(t, stratumSIMARM64PrerequisitesCompatibility(false), "")
	legacy, err := nico_lab.BuildPrepareLabConfigScript(nico_lab.LabConfigRequest{}, "/source", "/lab", "test-site")
	assert.NilError(t, err)
	assert.Assert(t, !strings.Contains(legacy, stratumSIMARM64PrerequisitesCompatibility(true)))
	for _, tc := range []struct {
		name, arch, version string
		valid               bool
	}{
		{"old-arm64", "aarch64", "1.11.0", true},
		{"fixed-arm64", "arm64", "1.15.1", true},
		{"unchanged-amd64", "x86_64", "1.11.0", true},
		{"unknown-version", "aarch64", "2.0.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "helm-prereqs", "helmfile.yaml")
			assert.NilError(t, os.MkdirAll(filepath.Dir(path), 0700))
			input := "repositories:\n  - name: postgres-operator\n    url: https://example.invalid/charts\nreleases:\n  - name: postgres-operator\n    chart: postgres-operator/postgres-operator\n    version: \"" + tc.version + "\"\n  - name: other\n    version: \"1.11.0\"\n"
			assert.NilError(t, os.WriteFile(path, []byte(input), 0600))
			script := "from pathlib import Path\nimport re, sys\nroot = Path(sys.argv[1])\narchitecture = sys.argv[2]\n" + stratumSIMARM64PrerequisitesCompatibility(true)
			output, err := exec.Command("python3", "-c", script, root, tc.arch).CombinedOutput()
			actual, readErr := os.ReadFile(path)
			assert.NilError(t, readErr)
			if !tc.valid {
				assert.Assert(t, err != nil)
				assert.Equal(t, string(actual), input)
				return
			}
			assert.NilError(t, err, string(output))
			want := input
			if tc.arch != "x86_64" {
				want = strings.Replace(input, "version: \""+tc.version+"\"", "version: \"1.15.1\"", 1)
			}
			assert.Equal(t, string(actual), want)
		})
	}
}

func TestStratumSIMHostLifecycleValidationAndControllerConcurrency(t *testing.T) {
	assert.Equal(t, stratumSIMHostLifecycleCompatibility(false), "")
	root := t.TempDir()
	path := filepath.Join(root, "helm-prereqs", "values", "nico-core.yaml")
	assert.NilError(t, os.MkdirAll(filepath.Dir(path), 0700))
	input := "      [machine_validation_config]\n      enabled = true\n\n      [bom_validation]\n      enabled = true\n"
	assert.NilError(t, os.WriteFile(path, []byte(input), 0600))
	script := "import pathlib, re, sys\nroot = pathlib.Path(sys.argv[1])\n" + stratumSIMHostLifecycleCompatibility(true)
	output, err := exec.Command("python3", "-c", script, root).CombinedOutput()
	assert.NilError(t, err, string(output))
	actual, err := os.ReadFile(path)
	assert.NilError(t, err)
	want := "      [machine_state_controller.controller]\n      max_concurrency = 50\n\n" + strings.Replace(input, "enabled = true", "enabled = false", 1)
	assert.Equal(t, string(actual), want)
	// Reapplying does not introduce duplicate tables or assignments.
	output, err = exec.Command("python3", "-c", script, root).CombinedOutput()
	assert.NilError(t, err, string(output))
	again, err := os.ReadFile(path)
	assert.NilError(t, err)
	assert.Equal(t, string(again), want)
	input = "      [machine_state_controller]\n      failure_retry_time = \"90m\"\n      [machine_state_controller.controller]\n      max_concurrency = 10 # upstream default\n      iteration_time = \"30s\"\n" + input
	assert.NilError(t, os.WriteFile(path, []byte(input), 0600))
	output, err = exec.Command("python3", "-c", script, root).CombinedOutput()
	assert.NilError(t, err, string(output))
	actual, err = os.ReadFile(path)
	assert.NilError(t, err)
	assert.Assert(t, strings.Contains(string(actual), "max_concurrency = 50"))
	assert.Assert(t, strings.Contains(string(actual), "iteration_time = \"30s\""))
	assert.Assert(t, strings.Contains(string(actual), "failure_retry_time = \"90m\""))
	verify := "import pathlib, sys, textwrap, tomllib\nc = tomllib.loads(textwrap.dedent(pathlib.Path(sys.argv[1]).read_text()))\nassert c['machine_state_controller']['controller'] == {'max_concurrency': 50, 'iteration_time': '30s'}\nassert c['machine_state_controller']['failure_retry_time'] == '90m'\nassert c['machine_validation_config']['enabled'] is False\nassert c['bom_validation']['enabled'] is True\n"
	output, err = exec.Command("python3", "-c", verify, path).CombinedOutput()
	assert.NilError(t, err, string(output))
	legacy, err := nico_lab.BuildPrepareLabConfigScript(nico_lab.LabConfigRequest{}, "/source", "/lab", "test-site")
	assert.NilError(t, err)
	assert.Assert(t, !strings.Contains(legacy, "max_concurrency = 50"))
}

func TestStratumSIMHealthCheckCompatibility(t *testing.T) {
	assert.Equal(t, nico_lab.HardwareHealthCheckCompatibility(false), "")
	legacy, err := nico_lab.BuildPrepareLabConfigScript(nico_lab.LabConfigRequest{}, "/source", "/lab", "test-site")
	assert.NilError(t, err)
	assert.Assert(t, !strings.Contains(legacy, "http://localhost:9009/livez"))
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{
		{"old", `check "http://localhost:9009/" "200"`, true},
		{"fixed", `check "http://localhost:9009/livez" "200"`, true},
		{"metrics", `check "http://localhost:9009/metrics" "200"`, true},
		{"unknown", `check "http://localhost:9009/other" "200"`, false},
		{"duplicate", `check "http://localhost:9009/" "http://localhost:9009/"`, false},
		{"duplicate metrics", `check "http://localhost:9009/metrics" "http://localhost:9009/metrics"`, false},
		{"old and metrics", `check "http://localhost:9009/" "http://localhost:9009/metrics"`, false},
		{"fixed and metrics", `check "http://localhost:9009/livez" "http://localhost:9009/metrics"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "helm-prereqs", "health-check.sh")
			assert.NilError(t, os.MkdirAll(filepath.Dir(path), 0700))
			assert.NilError(t, os.WriteFile(path, []byte(tc.input), 0700))
			script := "import pathlib, sys\nroot = pathlib.Path(sys.argv[1])\n" + nico_lab.HardwareHealthCheckCompatibility(true)
			output, err := exec.Command("python3", "-c", script, root).CombinedOutput()
			actual, readErr := os.ReadFile(path)
			assert.NilError(t, readErr)
			if tc.valid {
				assert.NilError(t, err, string(output))
				assert.Equal(t, string(actual), strings.Replace(tc.input, "9009/\"", "9009/livez\"", 1))
			} else {
				assert.Assert(t, err != nil)
				assert.Equal(t, string(actual), tc.input)
			}
		})
	}
}

func boolPointer(value bool) *bool { return &value }
