// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package prepare_nico_dpf

import (
	"strings"
	"testing"

	charttypes "github.com/nvidia/dante/src/dante/pkg/chartcache/types"
	vmtypes "github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm/types"
	stages "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages"
	types "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/dpf/prepare_nico_dpf/types"
)

func validRequest() prepareConfig {
	return prepareConfig{WorkingDirectory: "/home/test/nico/vm", SourcePath: "/home/test/infra-controller", KubeconfigPath: "/home/test/.kube/config", Registry: "192.0.2.1:5000/nico", ImageTag: "test", ChartVersion: "0.1.0"}
}

func TestPrepareRejectsInvalidInputs(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*prepareConfig)
		want   string
	}{
		{"relative", func(r *prepareConfig) { r.WorkingDirectory = "relative" }, "absolute"},
		{"broad", func(r *prepareConfig) { r.WorkingDirectory = "/home/test" }, "too broad"},
		{"system", func(r *prepareConfig) { r.WorkingDirectory = "/etc/dante/vm" }, "protected"},
		{"registry", func(r *prepareConfig) { r.Registry = "https://host/nico" }, "registry/repository"},
		{"version", func(r *prepareConfig) { r.ChartVersion = "0.1" }, "SemVer"},
		{"source", func(r *prepareConfig) { r.SourcePath = "" }, "source_path"},
		{"overlap", func(r *prepareConfig) { r.PodCIDR = "192.168.0.0/16" }, "overlaps"},
		{"canonical", func(r *prepareConfig) { r.PodCIDR = "10.1.2.0/16" }, "canonical"},
		{"ipv6", func(r *prepareConfig) { r.PodCIDR = "::/64" }, "IPv4"},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := validRequest()
			test.change(&req)
			_, err := normalizePrepareConfig(req)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %s", err, test.want)
			}
		})
	}
}

func TestPrepareConfigDefaultsAndPXERepository(t *testing.T) {
	for _, base := range []string{"", "192.0.2.1:5000/custom/pxe:base", "192.0.2.1:5000/custom/pxe@sha256:" + strings.Repeat("a", 64)} {
		req := validRequest()
		req.PXEArtifactBaseImage = base
		result, err := normalizePrepareConfig(req)
		if err != nil {
			t.Fatal(err)
		}
		expected := "192.0.2.1:5000/custom/pxe:test-dpf-pxe"
		if base == "" {
			expected = "192.0.2.1:5000/nico/nico:test-dpf-pxe"
		}
		if got := pxeArtifactReference(result.PXEArtifactBaseImage, result.ImageTag); got != expected {
			t.Fatalf("PXE artifact repository changed: %s, want %s", got, expected)
		}
		if result.KubectlPath != "/snap/microk8s/current/kubectl" || result.PodCIDR != "10.1.0.0/16" || result.ScoutBinaryPath != req.SourcePath+"/target-arm64-local/aarch64-unknown-linux-gnu/release/forge-scout" || result.HostPXEArtifactImage != req.Registry+"/boot-artifacts-x86_64:"+req.ImageTag {
			t.Fatalf("preparation defaults changed: %+v", result)
		}
	}
}

func TestResolveServiceChartVersions(t *testing.T) {
	conf := types.Config{DPF: types.DPFConfig{ChartVersion: "1.0.0"}, ChartRegistry: charttypes.Config{
		Repository: "localhost:5000/dsx-build", Charts: map[string]charttypes.Reference{
			"nico-dhcp-server": {Version: "0.1.0-bundle-2.0.0-source.abc"},
		}}}
	req, err := resolveRequest(conf, &stages.Results{})
	if err != nil {
		t.Fatal(err)
	}
	if req.ServiceChartVersions["nico-dhcp-server"] != "0.1.0-bundle-2.0.0-source.abc" || req.ServiceChartVersions["nico-fmds"] != "1.0.0" {
		t.Fatalf("lost chart selection: %+v", req.ServiceChartVersions)
	}
	conf.ChartRegistry.Charts["nico-dhcp-server"] = charttypes.Reference{Version: "0.1.0+source.abc"}
	if _, err := resolveRequest(conf, &stages.Results{}); err == nil {
		t.Fatal("accepted metadata OCI tag")
	}
	disabled := false
	conf.ChartRegistry.Enabled = &disabled
	req, err = resolveRequest(conf, &stages.Results{})
	if err != nil || len(req.ServiceChartVersions) != 0 {
		t.Fatalf("disabled override: %+v, %v", req, err)
	}
}

// Configuration loading allocates dpu_bmc even when the workspace omits it.
// Only a mapping that names firmware or an RShim image selects the stock BMC.
func TestResolveRequestTreatsAnEmptyStockDPUBMCMappingAsTheSimulator(t *testing.T) {
	disabled := false
	conf := types.Config{DPF: types.DPFConfig{ChartVersion: "1.0.0", DPUBMC: &vmtypes.DPUBMCConfig{EnableProxy: &disabled, LargeWrites: &disabled}}}
	req, err := resolveRequest(conf, &stages.Results{})
	if err != nil || req.DPUBMC != nil {
		t.Fatalf("empty mapping selected a stock DPU BMC: %+v, %v", req.DPUBMC, err)
	}
	conf.DPF.DPUBMC.Firmware = "/inputs/bf3-bmc-fw.fwpkg"
	req, err = resolveRequest(conf, &stages.Results{})
	if err != nil || req.DPUBMC == nil || req.DPUBMC.Firmware != conf.DPF.DPUBMC.Firmware {
		t.Fatalf("lost the stock DPU BMC selection: %+v, %v", req.DPUBMC, err)
	}
}
