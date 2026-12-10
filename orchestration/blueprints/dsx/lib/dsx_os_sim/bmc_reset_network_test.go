// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dsx_os_sim

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm"
	"gopkg.in/yaml.v3"
)

// readBMCRuntime reads a file of DANTE's nico-local/bmc tree, which the site stages beside its own assets.
func readBMCRuntime(t *testing.T, name string) string {
	t.Helper()
	nicoLocal, err := nico_vm.NICoLocalAssets()
	if err != nil {
		t.Fatal(err)
	}
	content, err := fs.ReadFile(nicoLocal, "bmc/"+name)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// The factory reset network service is vmctl-library's, copied unchanged: the copies must be the files of the
// commit UPSTREAM.md pins, so a local edit fails here and the service is changed in vmctl-library.
func TestBMCResetNetworkServiceIsTheLibrarysUnchanged(t *testing.T) {
	upstream := readAsset(t, "assets/site/UPSTREAM.md")
	row := regexp.MustCompile("(?m)^\\| BMC factory reset network service \\| `vmctl-library` \\| `([0-9a-f]{40})` .*" +
		"SHA-256 `([0-9a-f]{64})` and `([0-9a-f]{64})`").FindStringSubmatch(upstream)
	if row == nil {
		t.Fatal("UPSTREAM.md does not pin the factory reset network service's commit and digests")
	}
	for index, name := range []string{"reset-network.sh", "vm-bmc-reset-network.service"} {
		content := readBMCRuntime(t, name)
		sum := sha256.Sum256([]byte(content))
		if got := hex.EncodeToString(sum[:]); got != row[index+2] {
			t.Errorf("%s has SHA-256 %s, UPSTREAM.md pins %s at vmctl-library %s", name, got, row[index+2], row[1])
		}
		if !strings.Contains(content, "SPDX-License-Identifier: MIT\n") {
			t.Errorf("%s lost vmctl-library's MIT header", name)
		}
	}
}

// The BMC image build puts the service, its unit and the drop-in into the guest, with the defaults file the
// service reads before the guest environment, and the image's catalog tag covers all three files.
func TestBMCImageCarriesTheResetNetworkService(t *testing.T) {
	builder := readAsset(t, "assets/site/build-vmctl-images.sh")
	for _, want := range []string{`for file in reset-network.sh vm-bmc-reset-network.service; do
      copy_guest "$key" "$port" "$known_hosts" "$hardware_dir/nico-local/bmc/$file" "/tmp/$file"`,
		`"$script_dir/vm-nico-bmc-reset-network.conf" /tmp/vm-nico-bmc-reset-network.conf`} {
		if !strings.Contains(builder, want) {
			t.Errorf("build-vmctl-images.sh does not copy the reset network files into the BMC image builder: %q", want)
		}
	}
	guest := readAsset(t, "assets/site/build-bmc-image-guest.sh")
	for _, want := range []string{
		"install -m 0755 /tmp/reset-network.sh /usr/local/libexec/vm-bmc-reset-network\n",
		"install -m 0644 /tmp/vm-bmc-reset-network.service /etc/systemd/system/vm-bmc-reset-network.service\n",
		"install -D -m 0644 /tmp/vm-nico-bmc-reset-network.conf " +
			"/etc/systemd/system/vm-nico-bmc.service.d/10-reset-network.conf\n",
		// The service sources this file before /etc/vm/environment and stops without it.
		"printf 'BMC_FACTORY_RESET_NETWORK=false\\n' >/etc/vm/bmc-defaults\n",
	} {
		if !strings.Contains(guest, want) {
			t.Errorf("build-bmc-image-guest.sh lacks %q", want)
		}
	}
	service := readBMCRuntime(t, "reset-network.sh")
	for _, want := range []string{". /etc/vm/bmc-defaults\n", ". /etc/vm/environment\n",
		"state=/var/lib/vm-bmc-mock/accounts.json\n"} {
		if !strings.Contains(service, want) {
			t.Errorf("the library service no longer has %q, which this guest provides", want)
		}
	}
	// The simulator in this guest keeps its state where the service looks for the reset count.
	if !strings.Contains(readBMCRuntime(t, "run-bmc.sh"), "--state-file /var/lib/vm-bmc-mock/accounts.json") {
		t.Error("run-bmc.sh no longer saves the BMC state at /var/lib/vm-bmc-mock/accounts.json")
	}
	dropIn := readAsset(t, "assets/site/vm-nico-bmc-reset-network.conf")
	for _, want := range []string{"[Unit]\nWants=vm-bmc-reset-network.service\n",
		"ExecStartPre=-/usr/local/libexec/vm-bmc-reset-network baseline\n"} {
		if !strings.Contains(dropIn, want) {
			t.Errorf("the vm-nico-bmc.service drop-in lacks %q", want)
		}
	}
	site := readAsset(t, "assets/dsx-site.sh")
	for _, want := range []string{`"$DANTE_HARDWARE"/nico-local/bmc/{reset-network.sh,vm-bmc-reset-network.service}`,
		`"$ASSETS/vm-nico-bmc-reset-network.conf")`} {
		if !strings.Contains(site, want) {
			t.Errorf("the BMC image's catalog tag does not cover %s", want)
		}
	}
}

// Only the host BMCs whose addresses NICo leases turn the service on: those of the four DPF units. A DPU BMC and
// the CSC's BMCs, which keep static addresses, leave it off.
func TestOnlyTheLeasedHostBMCsRestartDHCPAfterAFactoryReset(t *testing.T) {
	want := map[string]bool{"dhs-host-bmc": true, "dh-host-bmc": true, "dh2-host-bmc": true, "dh3-host-bmc": true}
	found := 0
	for name, vm := range readStack(t) {
		var spec struct {
			Env map[string]struct {
				Value string `yaml:"value"`
			} `yaml:"env"`
		}
		encoded, err := yaml.Marshal(vm)
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(encoded, &spec); err != nil {
			t.Fatal(err)
		}
		setting, set := spec.Env["BMC_FACTORY_RESET_NETWORK"]
		if !want[name] {
			if set {
				t.Errorf("%s sets BMC_FACTORY_RESET_NETWORK, but NICo does not lease its address", name)
			}
			continue
		}
		found++
		if setting.Value != "true" || spec.Env["BMC_MACHINE_ROLE"].Value != "host" {
			t.Errorf("%s: BMC_FACTORY_RESET_NETWORK = %q on role %q, want true on a host BMC", name, setting.Value,
				spec.Env["BMC_MACHINE_ROLE"].Value)
		}
	}
	if found != len(want) {
		t.Errorf("found %d of the %d leased host BMCs in the stack", found, len(want))
	}
}
