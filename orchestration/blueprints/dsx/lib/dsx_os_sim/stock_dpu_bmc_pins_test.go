// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dsx_os_sim

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// The temporary second pair of vmctl and vmctl-library commits, for a site with a stock DPU BMC unit.
const (
	stockPairVmctl   = "a11c65ef77ebe772c8d44b0099852aa7f6eec8da"
	stockPairLibrary = "26b623dda122ff8298502df5f36c9d456ddc2333"
)

// The site builds from the second pair only when a stock DPU BMC unit is named and no revision is set. Without a
// unit the selection is the one of the dsx-site pins, whatever else is set; a revision setting always wins, and one
// revision alone keeps the dsx-site pin for the other.
func TestStockDPUBMCUnitSelectsTheSecondPinnedPair(t *testing.T) {
	h, library := revisionHarness(t)
	units := "DSX_SITE_STOCK_DPU_BMC_UNITS=dh3"
	other := strings.Repeat("c", 40)
	defaultLock := "site/native-devices-arm64.lock.json"
	stockLock := "site/native-devices-arm64-stock-dpu-bmc.lock.json"
	for name, test := range map[string]struct {
		env                                         []string
		set, vmctl, library, vmctlTag, tag, lockEnd string
	}{
		"no stock unit": {nil, "default", pinnedVmctl, pinnedLibrary, pinnedVmctl[:12], pinnedLibrary[:12], defaultLock},
		"no stock unit, empty setting": {[]string{"DSX_SITE_STOCK_DPU_BMC_UNITS="},
			"default", pinnedVmctl, pinnedLibrary, pinnedVmctl[:12], pinnedLibrary[:12], defaultLock},
		"a stock unit": {[]string{units},
			"stock-dpu-bmc", stockPairVmctl, stockPairLibrary, stockPairVmctl[:12], stockPairLibrary[:12], stockLock},
		"a stock unit and vmctl_revision": {[]string{units, "DSX_SITE_VMCTL_REVISION=" + other},
			"default", other, pinnedLibrary, other, pinnedLibrary[:12], defaultLock},
		"a stock unit and vmctl_library_revision": {[]string{units, "DSX_SITE_VMCTL_LIBRARY_REVISION=" + other},
			"default", pinnedVmctl, other, pinnedVmctl[:12], other, defaultLock},
		"a stock unit and both revisions": {
			[]string{units, "DSX_SITE_VMCTL_REVISION=" + other, "DSX_SITE_VMCTL_LIBRARY_REVISION=" + stockPairLibrary},
			"default", other, stockPairLibrary, other, stockPairLibrary, defaultLock},
	} {
		out, err := runFunctions(t, h, library,
			`echo "$PIN_SET $VMCTL_REVISION $VMCTL_LIBRARY_REVISION $VMCTL_TAG $VMCTL_LIBRARY_TAG $NATIVE_DEVICES_LOCK"`, test.env...)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		fields := strings.Fields(out)
		want := []string{test.set, test.vmctl, test.library, test.vmctlTag, test.tag}
		if len(fields) != 6 || strings.Join(fields[:5], " ") != strings.Join(want, " ") || !strings.HasSuffix(fields[5], test.lockEnd) {
			t.Errorf("%s: selected %q, want %q and a lock ending in %s", name, out, want, test.lockEnd)
		}
	}
}

// Without a stock unit the source stage asks for the VM source of the dsx-site pins, under the tag it had before the
// second pair existed, and checks it against the dsx-site reference digest.
func TestSecondPinnedPairLeavesADefaultSiteAlone(t *testing.T) {
	h, library := revisionHarness(t)
	snippet := `catalog_get() { printf 'catalog %s %s\n' "$1" "$2"; exit 0; }
echo "reference $PINNED_VM_SOURCE_SHA256 $VM_SOURCE_SHA256"
stage_source`
	out, err := runFunctions(t, h, library, snippet)
	if err != nil {
		t.Fatalf("stage_source: %v\n%s", err, out)
	}
	site := readAsset(t, "assets/dsx-site.sh")
	reference := readonlyValue(t, site, "dsx-site.sh", "VM_SOURCE_SHA256", "[0-9a-f]{64}")
	for _, want := range []string{"reference " + reference + " " + reference + "\n",
		"catalog vm-source vmctl-" + pinnedVmctl[:12] + "-library-" + pinnedLibrary[:12] + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("a site without a stock unit lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, stockPairVmctl[:12]) || strings.Contains(out, stockPairLibrary[:12]) {
		t.Errorf("a site without a stock unit names the second pair:\n%s", out)
	}
}

// The second pair is recorded where the dsx-site pins are: dsx-site.sh, its own native-device lock and UPSTREAM.md.
// Its reference digests come from a qualification run on the pair. Until they are filled in, this test fails and a
// deploy with a stock unit and no revision settings stops at the native-device lock.
func TestSecondPinnedPairIsRecorded(t *testing.T) {
	site := readAsset(t, "assets/dsx-site.sh")
	upstream := readAsset(t, "assets/site/UPSTREAM.md")
	if got := readonlyValue(t, site, "dsx-site.sh", "STOCK_DPU_BMC_VMCTL_PIN", "[0-9a-f]{40}"); got != stockPairVmctl {
		t.Errorf("STOCK_DPU_BMC_VMCTL_PIN = %s, want %s", got, stockPairVmctl)
	}
	if got := readonlyValue(t, site, "dsx-site.sh", "STOCK_DPU_BMC_VMCTL_LIBRARY_PIN", "[0-9a-f]{40}"); got != stockPairLibrary {
		t.Errorf("STOCK_DPU_BMC_VMCTL_LIBRARY_PIN = %s, want %s", got, stockPairLibrary)
	}
	var lock struct {
		Schema     string `json:"schema"`
		NativeQemu struct {
			BuildID string `json:"buildId"`
			SHA256  string `json:"sha256"`
		} `json:"nativeQemu"`
		Mlx5OptionRom struct {
			SHA256 string `json:"sha256"`
		} `json:"mlx5OptionRom"`
		RshimLoader struct {
			SHA256 string `json:"sha256"`
		} `json:"rshimLoader"`
	}
	if err := json.Unmarshal([]byte(readAsset(t, "assets/site/native-devices-arm64-stock-dpu-bmc.lock.json")), &lock); err != nil {
		t.Fatal(err)
	}
	if lock.Schema != "dsx-site-native-devices/v2" {
		t.Errorf("the second pair's native-device lock has schema %q", lock.Schema)
	}
	source := regexp.MustCompile(`(?m)^readonly STOCK_DPU_BMC_VM_SOURCE_SHA256=(\S+)$`).FindStringSubmatch(site)
	if source == nil {
		t.Fatal("dsx-site.sh no longer sets STOCK_DPU_BMC_VM_SOURCE_SHA256")
	}
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for name, value := range map[string]string{
		"STOCK_DPU_BMC_VM_SOURCE_SHA256": source[1], "nativeQemu.buildId": lock.NativeQemu.BuildID,
		"nativeQemu.sha256": lock.NativeQemu.SHA256, "mlx5OptionRom.sha256": lock.Mlx5OptionRom.SHA256,
		"rshimLoader.sha256": lock.RshimLoader.SHA256,
	} {
		if !digest.MatchString(value) {
			t.Errorf("the second pair's %s is %q: not filled in from a qualification run yet", name, value)
		}
	}
	for _, want := range []string{stockPairVmctl, stockPairLibrary, source[1], lock.NativeQemu.BuildID} {
		if !strings.Contains(upstream, "`"+want+"`") {
			t.Errorf("UPSTREAM.md does not record %s for the second pair", want)
		}
	}
}
