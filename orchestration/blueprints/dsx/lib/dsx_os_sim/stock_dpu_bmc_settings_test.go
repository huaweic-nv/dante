// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dsx_os_sim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The stock DPU BMC settings are for one deploy. A run with other settings than the site was built with removes the
// topology markers, so the units are converted again; the same settings resume; and a site that never named a stock
// unit keeps every marker and gets no record.
func TestStockDPUBMCSettingsChangeRunsTheTopologyAgain(t *testing.T) {
	h, library := revisionHarness(t)
	reset := []string{"bringup-complete", "topology-abc", "topology-def"}
	kept := []string{"source-abc", "runtime-abc", "dante-topology-images-abc", "rack-deployed"}
	// The same VM source in every step, so that only the stock DPU BMC settings differ between runs.
	source := []string{"DSX_SITE_VMCTL_REVISION=" + pinnedVmctl, "DSX_SITE_VMCTL_LIBRARY_REVISION=" + pinnedLibrary}
	dh3 := "DSX_SITE_STOCK_DPU_BMC_UNITS=dh3"
	for step, test := range []struct {
		stage  string
		env    []string
		reset  bool
		record string
	}{
		{"source", nil, false, ""},
		{"source", []string{dh3}, true, "units=dh3 large_writes=true "},
		{"source", []string{dh3}, false, "units=dh3 large_writes=true "},
		{"health", nil, false, "units=dh3 large_writes=true "}, // health and destroy act on what is deployed
		{"source", []string{dh3, "DSX_SITE_STOCK_DPU_BMC_LARGE_WRITES=false"}, true, "units=dh3 large_writes=false "},
		{"source", []string{"DSX_SITE_STOCK_DPU_BMC_UNITS=dh dh3", "DSX_SITE_STOCK_DPU_BMC_LARGE_WRITES=false"}, true, "units=dh,dh3 large_writes=false "},
		{"source", []string{"DSX_SITE_STOCK_DPU_BMC_UNITS=dh dh3", "DSX_SITE_STOCK_DPU_BMC_LARGE_WRITES=false",
			"DSX_SITE_STOCK_DPU_BMC_UEFI_VERSION=9.9"}, true, " uefi_version=9.9 "},
		{"source", nil, true, ""},
		{"source", nil, false, ""},
	} {
		for _, marker := range append(reset, kept...) {
			h.write(filepath.Join(h.root, "work/dsx-site/markers", marker), "")
		}
		snippet := "stage_source() { :; }; stage_health() { :; }; main " + test.stage
		if out, err := runFunctions(t, h, library, snippet, append(source, test.env...)...); err != nil {
			t.Fatalf("step %d: %v\n%s", step, err, out)
		}
		for _, marker := range reset {
			if h.exists("markers/"+marker) == test.reset {
				t.Errorf("step %d %s %v: marker %s kept = %t, want %t", step, test.stage, test.env, marker, !test.reset, !test.reset)
			}
		}
		for _, marker := range kept {
			if !h.exists("markers/" + marker) {
				t.Errorf("step %d: removed %s", step, marker)
			}
		}
		record, err := os.ReadFile(filepath.Join(h.root, "work/dsx-site/markers/stock-dpu-bmc"))
		if (err == nil) != (test.record != "") || !strings.Contains(string(record), test.record) {
			t.Errorf("step %d %s %v: record %q (%v), want one with %q", step, test.stage, test.env, record, err, test.record)
		}
	}

	// While the site's guests run: a site that never named a stock unit deploys as before, the settings the site was
	// built with resume, and other settings stop before any stage.
	h.qemu(h.state)
	run := "stage_source() { echo source ran; }; main source"
	if out, err := runFunctions(t, h, library, run, source...); err != nil || !strings.Contains(out, "source ran") {
		t.Errorf("a site without a stock unit did not deploy with its guests running: %v\n%s", err, out)
	}
	if h.exists("markers/stock-dpu-bmc") {
		t.Error("a site without a stock unit got a stock DPU BMC record")
	}
	h.write(filepath.Join(h.root, "work/dsx-site/markers/stock-dpu-bmc"),
		"units=dh3 large_writes=true firmware_sha256= uefi_version=4.15.0-19-g37c6f5adb2 bsp_version=4.15.0.13977\n")
	if out, err := runFunctions(t, h, library, run, append(source, dh3)...); err != nil || !strings.Contains(out, "source ran") {
		t.Errorf("the settings the site was built with did not resume: %v\n%s", err, out)
	}
	for name, env := range map[string][]string{
		"another unit":       {"DSX_SITE_STOCK_DPU_BMC_UNITS=dh2"},
		"no unit any more":   nil,
		"other large_writes": {dh3, "DSX_SITE_STOCK_DPU_BMC_LARGE_WRITES=false"},
	} {
		out, err := runFunctions(t, h, library, run, append(source, env...)...)
		if err == nil || !strings.Contains(out, "other stock_dpu_bmc settings (units=dh3 ") ||
			!strings.Contains(out, "run destroy-dsx-site before this deploy") || strings.Contains(out, "source ran") {
			t.Errorf("%s with running guests did not stop: %v\n%s", name, err, out)
		}
	}
}
