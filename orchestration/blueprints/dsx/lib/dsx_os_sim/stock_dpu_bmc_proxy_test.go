// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dsx_os_sim

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestStockDPUBMCSiteConfigScript runs the Python tests of dpf-bfcfg/site-config-bfcfg.py.
func TestStockDPUBMCSiteConfigScript(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is unavailable")
	}
	command := exec.Command(python, "-B", filepath.Join("testdata", "site_config_bfcfg_test.py"))
	command.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Errorf("site_config_bfcfg_test.py: %v\n%s", err, output)
	}
}

// stageSiteAssets writes the embedded assets/site tree to a directory, as the site archive lays it out.
func stageSiteAssets(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "site")
	err := fs.WalkDir(assets, "assets/site", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, strings.TrimPrefix(name, "assets/site"))
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		content, err := assets.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o755)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func runBash(t *testing.T, env []string, script string, args ...string) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable")
	}
	command := exec.Command(bash, append([]string{"-c", script, "test"}, args...)...)
	command.Env = append(os.Environ(), env...)
	output, err := command.CombinedOutput()
	return string(output), err
}

func TestStockDPUBMCUnitsHelper(t *testing.T) {
	site := stageSiteAssets(t)
	helper := filepath.Join(site, "stock-dpu-bmc-units.sh")
	script := `set -euo pipefail; . "$1"; stock_dpu_bmc_units | tr '\n' ' '
for unit in csc dhs dh dh2 dh3; do if stock_dpu_bmc_unit "$unit"; then printf '%s=stock ' "$unit"; fi; done`
	for _, test := range [][2]string{
		{"", ""},
		{"dh3", "dh3 dh3=stock "},
		{"dh3 dhs", "dh3 dhs dhs=stock dh3=stock "},
		{"dh2  dh ", "dh2 dh dh=stock dh2=stock "},
	} {
		units, want := test[0], test[1]
		out, err := runBash(t, []string{"DSX_SITE_STOCK_DPU_BMC_UNITS=" + units}, script, helper)
		if err != nil || out != want {
			t.Errorf("units %q: %q, %v; want %q", units, out, err, want)
		}
	}
	// A unit that is not a DPF unit fails the listing; the CSC's DPU is not provisioned by DPF.
	for _, units := range []string{"csc", "dh3 dh9"} {
		out, err := runBash(t, []string{"DSX_SITE_STOCK_DPU_BMC_UNITS=" + units}, script, helper)
		if err == nil || !strings.Contains(out, "is not a DPF unit") {
			t.Errorf("units %q: %q, %v; want a failure naming the unit", units, out, err)
		}
	}
	// Unset is the default site: nothing is stock.
	out, err := runBash(t, []string{"DSX_SITE_STOCK_DPU_BMC_UNITS="}, `set -euo pipefail; unset DSX_SITE_STOCK_DPU_BMC_UNITS
. "$1"; stock_dpu_bmc_units; if stock_dpu_bmc_unit dh3; then echo stock; fi; echo done`, helper)
	if err != nil || out != "done\n" {
		t.Errorf("unset: %q, %v", out, err)
	}
}

// The service root check sends no credential, needs a Redfish service root in the answer and the BMC's own MAC at
// the address.
func TestStockDPUBMCServiceRootCheck(t *testing.T) {
	site := stageSiteAssets(t)
	helper := filepath.Join(site, "stock-dpu-bmc-units.sh")
	bin := t.TempDir()
	record := filepath.Join(bin, "curl.args")
	for _, fake := range [][2]string{
		{"curl", "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"$CURL_ARGS\"\n[ \"$CURL_FAIL\" = 1 ] && exit 22\nprintf '%s' \"$CURL_BODY\"\n"},
		{"ip", "#!/bin/sh\n[ \"$1 $2\" = \"neigh show\" ] && printf '%s\\n' \"$IP_NEIGH\"\n"},
	} {
		if err := os.WriteFile(filepath.Join(bin, fake[0]), []byte(fake[1]), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	root := `{"@odata.id":"/redfish/v1","RedfishVersion":"1.17.0","Managers":{"@odata.id":"/redfish/v1/Managers"}}`
	neighbor := "10.45.1.51 dev dh-oob lladdr 02:00:00:05:00:01 REACHABLE"
	script := `set -euo pipefail; . "$1"; stock_dpu_bmc_service_root dh3-dpu-bmc 10.45.1.51 02:00:00:05:00:01`
	run := func(body, neigh, fail string) (string, error) {
		return runBash(t, []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "CURL_ARGS=" + record, "CURL_BODY=" + body,
			"IP_NEIGH=" + neigh, "CURL_FAIL=" + fail}, script, helper)
	}
	if out, err := run(root, neighbor, ""); err != nil {
		t.Fatalf("a Redfish service at the BMC's MAC failed: %v: %s", err, out)
	}
	args, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{"--user", "--config", "-u\n", "--netrc", "Authorization"} {
		if strings.Contains(string(args), credential) {
			t.Errorf("the service root request carries a credential option %q: %q", credential, args)
		}
	}
	if !strings.HasSuffix(string(args), "\nhttps://10.45.1.51/redfish/v1\n") {
		t.Errorf("unexpected request: %q", args)
	}
	for _, test := range []struct{ name, body, neigh, fail, want string }{
		{"no service", root, neighbor, "1", "no Redfish service at 10.45.1.51"},
		{"not a root", `{"error":{"code":"Base.1.13.0.GeneralError"}}`, neighbor, "", "did not answer with a Redfish service root"},
		{"not JSON", "<html>", neighbor, "", "did not answer with a Redfish service root"},
		{"another MAC", root, "10.45.1.51 dev dh-oob lladdr 02:00:00:04:00:01 REACHABLE", "", "not the BMC's 02:00:00:05:00:01"},
		{"no neighbor", root, "", "", "is at no MAC"},
		{"upper case MAC", root, "10.45.1.51 dev dh-oob lladdr 02:00:00:05:00:01 STALE", "", ""},
	} {
		out, err := run(test.body, test.neigh, test.fail)
		if test.want == "" {
			if err != nil {
				t.Errorf("%s: %v: %s", test.name, err, out)
			}
			continue
		}
		if err == nil || !strings.Contains(out, test.want) {
			t.Errorf("%s: %q, %v; want a failure with %q", test.name, out, err, test.want)
		}
	}
}

// proxyConfigureFakes stand in for the commands configure-dsx-dpu-bmc-proxy.sh runs as root or over the network:
// sudo records what it is asked to run (and answers iptables -C with "no such rule"), go build writes its output,
// and curl and sha256sum succeed.
var proxyConfigureFakes = [][2]string{
	{"sudo", `#!/bin/sh
printf '%s\n' "$*" >>"$SUDO_LOG"
case "$1" in
  tee) cat >/dev/null ;;
  iptables) case "$*" in *" -C "*) exit 1 ;; *" -S "*) printf '%s' "$IPTABLES_RULES" ;; esac ;;
esac
exit 0
`},
	{"go", `#!/bin/sh
while [ $# -gt 0 ]; do if [ "$1" = -o ]; then : >"$2"; fi; shift; done
`},
	{"curl", "#!/bin/sh\nexit 0\n"},
	// The pinned BFB's digest check reads the digest line on stdin.
	{"sha256sum", "#!/bin/sh\ncat >/dev/null\nexit 0\n"},
}

// runProxyConfigure runs configure-dsx-dpu-bmc-proxy.sh in a staged site with the given stock units and returns the
// proxy's config, sudo's log, the site root and the script's output.
func runProxyConfigure(t *testing.T, units string, certificates []string, rules string) (map[string]any, string, string, string, error) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is unavailable")
	}
	if err := exec.Command(python, "-c", "import yaml").Run(); err != nil {
		t.Skip("python3 has no yaml module (make-bfcfg-suffix.py needs it)")
	}
	site := stageSiteAssets(t)
	root, home, bin := t.TempDir(), t.TempDir(), t.TempDir()
	for _, fake := range proxyConfigureFakes {
		if err := os.WriteFile(filepath.Join(bin, fake[0]), []byte(fake[1]), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "vm"), []byte(fakeStackVM), 0o755); err != nil {
		t.Fatal(err)
	}
	stack := filepath.Join(root, "source", "dante-nico-vm", "nico-local")
	for _, dir := range []string{stack, filepath.Join(root, "certificates"), filepath.Join(root, "bin"),
		filepath.Join(root, "state", "ssh")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stack, "dsx-site.yaml"), []byte(readAsset(t, "assets/site/stack-arm64.yaml")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range certificates {
		if err := os.WriteFile(filepath.Join(root, "certificates", name+".pem"), []byte("certificate\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sudoLog := filepath.Join(root, "sudo.log")
	out, runErr := runBash(t, []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "DSX_SITE_ROOT=" + root,
		"DSX_SITE_OPERATOR_HOME=" + home, "DSX_SITE_STOCK_DPU_BMC_UNITS=" + units, "SUDO_LOG=" + sudoLog,
		"IPTABLES_RULES=" + rules}, `bash "$1"`, filepath.Join(site, "configure-dsx-dpu-bmc-proxy.sh"))
	log, _ := os.ReadFile(sudoLog)
	var config map[string]any
	if raw, err := os.ReadFile(filepath.Join(root, "state", "dpu-bmc-proxy.json")); err == nil {
		if err := json.Unmarshal(raw, &config); err != nil {
			t.Fatal(err)
		}
	}
	return config, string(log), root, out, runErr
}

func proxyBMCNames(t *testing.T, config map[string]any) []string {
	t.Helper()
	var names []string
	for _, entry := range config["bmcs"].([]any) {
		names = append(names, entry.(map[string]any)["name"].(string))
	}
	return names
}

// The default site: the proxy fronts all four DPF units' BMCs, and NICo's site config needs nothing extra.
func TestProxyConfigureFrontsEveryUnitByDefault(t *testing.T) {
	config, log, root, out, err := runProxyConfigure(t, "",
		[]string{"dh-dpu-bmc", "dh2-dpu-bmc", "dhs-dpu-bmc", "dh3-dpu-bmc"}, "")
	if err != nil {
		t.Fatalf("configure failed: %v\n%s", err, out)
	}
	if got := strings.Join(proxyBMCNames(t, config), " "); got != "dh-dpu-bmc dh2-dpu-bmc dhs-dpu-bmc dh3-dpu-bmc" {
		t.Fatalf("proxied BMCs %q", got)
	}
	if strings.Count(log, "-j DNAT --to-destination") != 8 { // one check and one add per BMC
		t.Fatalf("unexpected DNAT rules:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(root, "state", "dpf-bfcfg-extra-parameters.toml")); !os.IsNotExist(err) {
		t.Fatalf("the default site wrote extra_bfcfg_parameters: %v", err)
	}
	if strings.Contains(out, "stock BlueField-3 BMC firmware") {
		t.Fatalf("the default site reports a stock BMC:\n%s", out)
	}
}

// A unit on stock firmware has no listener, DNAT or follower entry and needs no captured certificate; a DNAT left for
// it is removed; and the suffix is written for NICo's site config, with every DPF DPU's ports and stack keys.
func TestProxyConfigureLeavesAStockUnitToItsOwnBMC(t *testing.T) {
	stale := "-A PREROUTING -d 10.45.1.51/32 -p tcp -m tcp --dport 443 -j DNAT --to-destination 10.45.1.1:18446\n"
	config, log, root, out, err := runProxyConfigure(t, "dh3", []string{"dh-dpu-bmc", "dh2-dpu-bmc", "dhs-dpu-bmc"}, stale)
	if err != nil {
		t.Fatalf("configure failed: %v\n%s", err, out)
	}
	if got := strings.Join(proxyBMCNames(t, config), " "); got != "dh-dpu-bmc dh2-dpu-bmc dhs-dpu-bmc" {
		t.Fatalf("proxied BMCs %q", got)
	}
	for _, entry := range config["bmcs"].([]any) {
		if host := entry.(map[string]any)["host"]; host == "dh3-host" {
			t.Fatal("the power follower still follows dh3-host")
		}
	}
	if strings.Contains(log, "iptables -t nat -A PREROUTING -d 10.45.1.51/32") ||
		strings.Contains(log, "iptables -t nat -C PREROUTING -d 10.45.1.51/32") {
		t.Fatalf("a DNAT was set for the stock BMC:\n%s", log)
	}
	if !strings.Contains(log, "iptables -t nat -D PREROUTING -d 10.45.1.51/32 -p tcp -m tcp --dport 443 -j DNAT --to-destination 10.45.1.1:18446") {
		t.Fatalf("the stale DNAT for the stock BMC was not removed:\n%s", log)
	}
	if !strings.Contains(out, "dh3-dpu-bmc: stock BlueField-3 BMC firmware") {
		t.Fatalf("output does not report the stock BMC:\n%s", out)
	}
	fragment, err := os.ReadFile(filepath.Join(root, "state", "dpf-bfcfg-extra-parameters.toml"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(fragment), "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], `extra_bfcfg_parameters = ["\n# dsx-site: the virtual board`) {
		t.Fatalf("unexpected extra_bfcfg_parameters fragment: %.200q", fragment)
	}
	// One suffix serves every DPF DPU, the stock unit's included: its ports are named by MAC in the platform files.
	suffix, err := os.ReadFile(filepath.Join(root, "state", "dpu-bmc-proxy-bfcfg-suffix.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(suffix), "bfb_custom_action1()") || strings.Contains(string(suffix), "{{") {
		t.Fatal("the suffix is not usable as a NICo bf.cfg parameter")
	}
	// The host key the suffix prints is the one the DPU keeps: cloud-init is told not to replace it on first boot,
	// after the key is made and before it is printed.
	made := strings.Index(string(suffix), "chroot /mnt ssh-keygen -A")
	kept := strings.Index(string(suffix), "printf 'ssh_deletekeys: false\\n' >/mnt/etc/cloud/cloud.cfg.d/99-preserve-ssh-host-keys.cfg")
	printed := strings.Index(string(suffix), "printf 'DSX-HOSTKEY %s %s %s\\n'")
	if made < 0 || kept < made || printed < kept {
		t.Fatalf("the suffix does not keep the installed host key through cloud-init's first boot (made %d, kept %d, printed %d)", made, kept, printed)
	}
	keys, err := os.ReadFile(filepath.Join(root, "state", "dpu-stack-keys.pub"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(keys), "ssh-ed25519 ") != 4 {
		t.Fatalf("the suffix does not authorize all four DPF stacks' keys:\n%s", keys)
	}
}

// Every DPF unit on stock firmware: the proxy keeps only its media listeners (the pinned BFB for DPF).
func TestProxyConfigureWithEveryUnitOnStockFirmware(t *testing.T) {
	config, log, _, out, err := runProxyConfigure(t, "dhs dh dh2 dh3", nil, "")
	if err != nil {
		t.Fatalf("configure failed: %v\n%s", err, out)
	}
	if got := len(config["bmcs"].([]any)); got != 0 {
		t.Fatalf("%d proxied BMCs, want none", got)
	}
	if config["mediaListen"] != "10.45.1.1:18600" || config["bfbName"] == "" {
		t.Fatalf("the media server lost its BFB: %v", config)
	}
	if strings.Contains(log, "-A PREROUTING") {
		t.Fatalf("a DNAT was set:\n%s", log)
	}
	if !strings.Contains(log, "systemctl restart dsx-dpu-bmc-proxy.service") {
		t.Fatalf("the proxy (media server) was not started:\n%s", log)
	}
}

// A simulated unit still needs its captured certificate; an unknown unit name fails before anything is changed.
func TestProxyConfigureFailsClosed(t *testing.T) {
	_, _, _, out, err := runProxyConfigure(t, "dh3", []string{"dh-dpu-bmc", "dhs-dpu-bmc"}, "")
	if err == nil || !strings.Contains(out, "no captured certificate for dh2-dpu-bmc") {
		t.Fatalf("a missing certificate passed: %v\n%s", err, out)
	}
	_, log, _, out, err := runProxyConfigure(t, "dh9", nil, "")
	if err == nil || !strings.Contains(out, "is not a DPF unit") || log != "" {
		t.Fatalf("an unknown unit passed: %v\n%s\n%s", err, out, log)
	}
}
