// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dsx_os_sim

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// siteScripts runs the site's helper scripts against stubs: a vm that records its calls, and whatever host tools a
// test replaces. Absolute /etc and /var paths in a script are moved under the test directory.
type siteScripts struct {
	t    *testing.T
	dir  string
	bin  string
	home string
}

// stubSudo runs the command it is given, without sudo's -n, without install's owner options, and without touching
// the host's services or network.
const stubSudo = `#!/bin/bash
[[ ${1:-} == -n ]] && shift
case $1 in
  systemctl|iptables|sysctl|ip) exit 0 ;;
  install)
    shift; args=()
    while (($#)); do case $1 in -o|-g) shift 2 ;; *) args+=("$1"); shift ;; esac; done
    exec install "${args[@]}" ;;
esac
exec "$@"
`

func newSiteScripts(t *testing.T, tools ...string) *siteScripts {
	t.Helper()
	for _, tool := range append([]string{"bash", "python3"}, tools...) {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is unavailable", tool)
		}
	}
	dir := t.TempDir()
	s := &siteScripts{t: t, dir: dir, bin: filepath.Join(dir, "bin"), home: filepath.Join(dir, "home")}
	for _, d := range []string{s.bin, s.home, filepath.Join(dir, "site"), filepath.Join(dir, "etc/systemd/system"),
		filepath.Join(dir, "var"), filepath.Join(dir, "state/ssh"), filepath.Join(dir, "secrets")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.stub("sudo", stubSudo)
	s.stub("sleep", "#!/bin/sh\nexit 0\n")
	return s
}

func (s *siteScripts) write(name, content string, mode os.FileMode) string {
	s.t.Helper()
	if err := os.WriteFile(name, []byte(content), mode); err != nil {
		s.t.Fatal(err)
	}
	return name
}

func (s *siteScripts) stub(name, body string) { s.write(filepath.Join(s.bin, name), body, 0o755) }

// vm installs the operator's vm: it appends each call to the calls file, then runs body with the arguments.
func (s *siteScripts) vm(body string) string {
	return s.write(filepath.Join(s.home, "vm"),
		"#!/bin/bash\nprintf '%s\\n' \"$*\" >>"+filepath.Join(s.dir, "calls")+"\n"+body, 0o755)
}

func (s *siteScripts) calls() string {
	content, err := os.ReadFile(filepath.Join(s.dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
	return string(content)
}

// script stages one site script next to the others, as the staged assets are.
func (s *siteScripts) script(name string) string {
	s.t.Helper()
	content := readAsset(s.t, "assets/site/"+name)
	content = strings.ReplaceAll(content, "/etc/", s.dir+"/etc/")
	content = strings.ReplaceAll(content, "/var/", s.dir+"/var/")
	return s.write(filepath.Join(s.dir, "site", name), content, 0o755)
}

// address replaces the stock DPU BMC address lookup with a fixed answer.
func (s *siteScripts) address(answer string) {
	s.write(filepath.Join(s.dir, "site/dsx-stock-dpu-bmc-address.sh"), "#!/bin/sh\n"+answer+"\n", 0o755)
}

func (s *siteScripts) run(env []string, name string, args ...string) (string, error) {
	s.t.Helper()
	// The scripts source this helper from their own directory.
	if name != "stock-dpu-bmc-units.sh" {
		s.script("stock-dpu-bmc-units.sh")
	}
	command := exec.Command("bash", append([]string{s.script(name)}, args...)...)
	command.Env = []string{
		"PATH=" + s.bin + ":" + os.Getenv("PATH"), "HOME=" + s.home, "DSX_SITE_OPERATOR_HOME=" + s.home,
		"DSX_SITE_ROOT=" + s.dir, "DSX_SITE_SECRETS_DIR=" + filepath.Join(s.dir, "secrets"),
		"DSX_VMCTL_STATE_DIR=" + filepath.Join(s.dir, "state"), "VM_BIN=" + filepath.Join(s.home, "vm"),
		"VM_STATE_DIR=" + filepath.Join(s.dir, "state"),
	}
	for _, entry := range env {
		if entry != "" {
			command.Env = append(command.Env, entry)
		}
	}
	out, err := command.CombinedOutput()
	return string(out), err
}

func mustContain(t *testing.T, what, text string, wanted ...string) {
	t.Helper()
	for _, want := range wanted {
		if !strings.Contains(text, want) {
			t.Fatalf("%s has no %q:\n%s", what, want, text)
		}
	}
}

func mustNotContain(t *testing.T, what, text string, unwanted ...string) {
	t.Helper()
	for _, bad := range unwanted {
		if strings.Contains(text, bad) {
			t.Fatalf("%s has %q:\n%s", what, bad, text)
		}
	}
}

// selfSigned returns a self-signed certificate in PEM and the base64 SHA-256 of its public key, as curl pins it.
func selfSigned(t *testing.T, names ...string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "bmc"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), DNSNames: names}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(public)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), base64.StdEncoding.EncodeToString(digest[:])
}

const stockDH3 = "DSX_SITE_STOCK_DPU_BMC_UNITS=dh3"

// The bootstrap DHCP gives a stock DPU BMC's MAC the unit's bootstrap address on a short lease; every other line of
// both fragments is what it is without a stock unit.
func TestStockDPUBMCBootstrapLease(t *testing.T) {
	fragments := func(env ...string) string {
		s := newSiteScripts(t)
		s.vm(`case "$*" in *"network inspect --format json "*) echo "{\"host_interface\": \"br-${*: -1}\"}" ;; esac` + "\n")
		if out, err := s.run(env, "configure-dsx-site-dhcp.sh"); err != nil {
			t.Fatalf("configure-dsx-site-dhcp.sh: %v\n%s", err, out)
		}
		var all string
		for _, name := range []string{"dsx-site-dhcp-site.conf", "dsx-site-dhcp-dh.conf"} {
			content, err := os.ReadFile(filepath.Join(s.dir, "etc", name))
			if err != nil {
				t.Fatal(err)
			}
			all += string(content)
		}
		return all
	}
	plain := fragments()
	mustNotContain(t, "the fragments without a stock unit", plain, ",5m")
	stock := fragments("DSX_SITE_STOCK_DPU_BMC_UNITS=dhs dh3")
	mustContain(t, "the fragments", stock, "dhcp-host=02:00:00:02:00:01,10.44.1.21,5m\n",
		"dhcp-host=02:00:00:05:00:01,10.45.1.51,5m\n", "dhcp-host=02:00:00:03:00:01,10.45.1.31\n",
		"dhcp-host=02:00:00:05:00:04,10.45.1.54\n")
	if strings.ReplaceAll(stock, ",5m", "") != plain {
		t.Fatalf("stock units changed more than their BMCs' leases:\n%s", stock)
	}
}

// A stock DPU BMC is not started over vm shell: the script waits for its TLS endpoint at the address it leased.
func TestStockDPUBMCServicesWaitForTLS(t *testing.T) {
	run := func(address string, env ...string) (*siteScripts, string, error) {
		s := newSiteScripts(t)
		s.vm("exit 0\n")
		s.address(address)
		s.stub("openssl", "#!/bin/sh\nexit 0\n")
		s.stub("timeout", "#!/bin/sh\nshift\nexec \"$@\"\n")
		out, err := s.run(append([]string{"DSX_SITE_ROLES=dh3"}, env...), "start-dsx-bmc-services.sh")
		return s, out, err
	}
	s, out, err := run("echo 10.45.1.77", stockDH3)
	if err != nil {
		t.Fatalf("start-dsx-bmc-services.sh: %v\n%s", err, out)
	}
	mustContain(t, "the output", out, "PASS dh3-dpu-bmc stock firmware answers TLS at 10.45.1.77",
		"PASS dh3-host-bmc vm-nico-bmc started")
	mustContain(t, "the vm calls", s.calls(), "shell dh3-host-bmc -- sudo systemctl enable")
	mustNotContain(t, "the vm calls", s.calls(), "dh3-dpu-bmc")

	s, out, err = run("echo 10.45.1.77")
	if err != nil {
		t.Fatalf("without a stock unit: %v\n%s", err, out)
	}
	mustContain(t, "the vm calls", s.calls(), "shell dh3-dpu-bmc -- sudo systemctl enable")

	_, out, err = run("exit 1", stockDH3, "DSX_SITE_STOCK_DPU_BMC_BOOT_SECONDS=1")
	if err == nil {
		t.Fatalf("a stock DPU BMC that never answers passed:\n%s", out)
	}
	mustContain(t, "the failure", out, "stock DPU BMC did not answer TLS within 1s: dh3-dpu-bmc")
}

// A stock DPU BMC must present the certificate the site put into its flash, which is then what the site pins; nothing
// is asked over vm shell. A simulated BMC's certificate still comes from the guest and must match the endpoint's.
func TestStockDPUBMCMustPresentTheSiteCertificate(t *testing.T) {
	s := newSiteScripts(t, "openssl", "timeout")
	hostCertificate, _ := selfSigned(t, "library-bmc")
	stockCertificate, _ := selfSigned(t, "library-bmc")
	host := s.write(filepath.Join(s.dir, "host.pem"), hostCertificate, 0o644)
	stock := s.write(filepath.Join(s.dir, "stock.pem"), stockCertificate, 0o644)
	s.vm(`case "$*" in "shell dh3-host-bmc -- sudo cat "*) cat ` + host + ` ;; *) exit 1 ;; esac` + "\n")
	s.address("echo 10.45.1.77")
	// The certificate the flash build made for dh3's BMC.
	siteCertificate := filepath.Join(s.dir, "state/stock-dpu-bmc/dh3/certificate.pem")
	if err := os.MkdirAll(filepath.Dir(siteCertificate), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write(siteCertificate, stockCertificate, 0o644)
	openssl, _ := exec.LookPath("openssl")
	s.stub("openssl", `#!/bin/bash
if [[ $1 == s_client ]]; then
  case "$*" in *"-connect 10.45.1.54:443"*) cat `+host+` ;; *"-connect 10.45.1.77:443"*) cat `+stock+` ;; *) exit 1 ;; esac
  exit 0
fi
exec `+openssl+` "$@"
`)
	// A BMC that presents another certificate, here the host BMC's, is refused and nothing is pinned for it.
	s.write(siteCertificate, hostCertificate, 0o644)
	if out, err := s.run([]string{"DSX_SITE_ROLES=dh3", stockDH3}, "capture-dsx-bmc-certificates.sh"); err == nil ||
		!strings.Contains(out, "stock DPU BMC does not present the certificate the site gave it: dh3-dpu-bmc") {
		t.Fatalf("a stock DPU BMC with another certificate: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "certificates/dh3-dpu-bmc.pem")); !os.IsNotExist(err) {
		t.Fatalf("a certificate was pinned for a BMC that presented the wrong one: %v", err)
	}
	// Without a site certificate nothing is taken on trust.
	if err := os.Remove(siteCertificate); err != nil {
		t.Fatal(err)
	}
	if out, err := s.run([]string{"DSX_SITE_ROLES=dh3", stockDH3}, "capture-dsx-bmc-certificates.sh"); err == nil ||
		!strings.Contains(out, "no site certificate for the stock DPU BMC: dh3-dpu-bmc") {
		t.Fatalf("a stock DPU BMC without a site certificate: %v\n%s", err, out)
	}
	s.write(siteCertificate, stockCertificate, 0o644)
	out, err := s.run([]string{"DSX_SITE_ROLES=dh3", stockDH3}, "capture-dsx-bmc-certificates.sh")
	if err != nil {
		t.Fatalf("capture-dsx-bmc-certificates.sh: %v\n%s", err, out)
	}
	mustContain(t, "the output", out, "PASS dh3-dpu-bmc stock firmware presents the certificate the site gave it")
	for name, want := range map[string]string{"dh3-dpu-bmc.pem": stockCertificate, "dh3-host-bmc.pem": hostCertificate} {
		got, err := os.ReadFile(filepath.Join(s.dir, "certificates", name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %v\n%s", name, err, got)
		}
	}
	mustNotContain(t, "the vm calls", s.calls(), "dh3-dpu-bmc")
}

// curl reaches a stock DPU BMC at the address it holds now and verifies it as it does a simulated BMC: against its
// recorded certificate, under the name library-bmc.
func TestStockDPUBMCRedfishFollowsItsAddress(t *testing.T) {
	s := newSiteScripts(t, "openssl")
	certificate, _ := selfSigned(t, "library-bmc")
	if err := os.MkdirAll(filepath.Join(s.dir, "certificates"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write(filepath.Join(s.dir, "certificates/dh3-dpu-bmc.pem"), certificate, 0o644)
	s.write(filepath.Join(s.dir, "secrets/redfish.curl"), "user = \"root:site\"\n", 0o600)
	s.address("echo 10.45.1.77")
	log := filepath.Join(s.dir, "curl")
	s.stub("curl", "#!/bin/bash\nprintf '%s\\n' \"$*\" >>"+log+"\ncase \"$*\" in *write-out*) printf 200 ;; esac\n")
	read := func() string {
		content, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(log)
		return string(content)
	}

	out, err := s.run([]string{stockDH3}, "dsx-redfish-curl.sh", "dh3-dpu-bmc", "10.45.1.51", "/redfish/v1/Systems", "--fail")
	if err != nil {
		t.Fatalf("dsx-redfish-curl.sh: %v\n%s", err, out)
	}
	stock := read()
	mustContain(t, "curl for the stock BMC", stock,
		"--cacert "+filepath.Join(s.dir, "certificates/dh3-dpu-bmc.pem")+" --noproxy library-bmc --resolve library-bmc:443:10.45.1.77",
		"--fail https://library-bmc/redfish/v1/Systems")
	mustNotContain(t, "curl for the stock BMC", stock, "pinnedpubkey", "--insecure", "10.45.1.51")

	if out, err := s.run(nil, "dsx-redfish-curl.sh", "dh3-dpu-bmc", "10.45.1.51", "/redfish/v1/Systems", "--fail"); err != nil {
		t.Fatalf("without a stock unit: %v\n%s", err, out)
	}
	simulated := read()
	mustContain(t, "curl for the simulated BMC", simulated,
		"--cacert "+filepath.Join(s.dir, "certificates/dh3-dpu-bmc.pem")+" --noproxy library-bmc --resolve library-bmc:443:10.45.1.51",
		"--fail https://library-bmc/redfish/v1/Systems")
	mustNotContain(t, "curl for the simulated BMC", simulated, "pinnedpubkey", "--insecure")

	// DPF replaces a stock DPU BMC's certificate when it provisions the DPU. curl then cannot verify the BMC (60):
	// the request stays refused, and the script says why. A simulated BMC that fails the same way gets no such words.
	s.stub("curl", "#!/bin/bash\nexit 60\n")
	const replaced = "DPF replaces a stock DPU BMC's certificate"
	out, err = s.run([]string{stockDH3}, "dsx-redfish-curl.sh", "dh3-dpu-bmc", "10.45.1.51", "/redfish/v1/Systems", "--fail")
	if err == nil || !strings.Contains(out, replaced) || !strings.Contains(out, "refused, not checked") {
		t.Fatalf("a stock BMC with another certificate: err %v\n%s", err, out)
	}
	out, err = s.run(nil, "dsx-redfish-curl.sh", "dh3-dpu-bmc", "10.45.1.51", "/redfish/v1/Systems", "--fail")
	if err == nil || strings.Contains(out, replaced) {
		t.Fatalf("a simulated BMC with another certificate: err %v\n%s", err, out)
	}
}

// A stock DPU BMC on its factory password passes the credential check through its own account resource, at the
// address it holds now; the simulated host BMC beside it is checked as before.
func TestStockDPUBMCFactoryCredentialCheck(t *testing.T) {
	s := newSiteScripts(t, "openssl", "jq")
	stockCertificate, _ := selfSigned(t, "library-bmc")
	hostCertificate, _ := selfSigned(t, "library-bmc")
	if err := os.MkdirAll(filepath.Join(s.dir, "certificates"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write(filepath.Join(s.dir, "certificates/dh3-dpu-bmc.pem"), stockCertificate, 0o644)
	s.write(filepath.Join(s.dir, "certificates/dh3-host-bmc.pem"), hostCertificate, 0o644)
	s.write(filepath.Join(s.dir, "secrets/redfish-password"), strings.Repeat("ab", 32)+"\n", 0o600)
	s.write(filepath.Join(s.dir, "secrets/redfish.curl"), "user = \"root:site\"\n", 0o600)
	s.address("echo 10.45.1.77")
	log := filepath.Join(s.dir, "curl")
	// Neither BMC has the site credential yet. The stock firmware refuses its factory account everything but that
	// account's own resource; the simulated BMC serves it the account collection.
	// The check reads the firmware's own words for that state from the response bodies.
	s.stub("curl", `#!/bin/bash
printf '%s\n' "$*" >>`+log+`
body=/dev/null
for ((i = 1; i <= $#; i++)); do [[ ${!i} != --output ]] || { j=$((i + 1)); body=${!j}; }; done
account=/redfish/v1/AccountService/Accounts/root
case "$*" in
  *redfish.curl*) printf 401 ;;
  *library-bmc:443:10.45.1.77*"--config "*/AccountService/Accounts/root)
    printf '{"@odata.id":"%s","PasswordChangeRequired":true}' "$account" >"$body"; printf 200 ;;
  *library-bmc:443:10.45.1.77*"--config "*/AccountService/Accounts)
    printf '{"error":{"@Message.ExtendedInfo":[{"MessageId":"Base.1.18.1.PasswordChangeRequired","MessageArgs":["%s"]}]}}' \
      "$account" >"$body"; printf 403 ;;
  *"--config "*/AccountService/Accounts) printf 200 ;;
  *) printf 401 ;;
esac
`)
	out, err := s.run([]string{"DSX_SITE_ROLES=dh3", stockDH3}, "configure-dsx-bmc-auth.sh")
	if err != nil {
		t.Fatalf("configure-dsx-bmc-auth.sh: %v\n%s", err, out)
	}
	mustContain(t, "the output", out, "PASS dh3-dpu-bmc: factory credential", "PASS dh3-host-bmc: factory credential")
	content, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "the curl calls", string(content),
		"--cacert "+filepath.Join(s.dir, "certificates/dh3-dpu-bmc.pem")+" --noproxy library-bmc --resolve library-bmc:443:10.45.1.77",
		"https://library-bmc/redfish/v1/AccountService/Accounts/root",
		"--resolve library-bmc:443:10.45.1.54")
	mustNotContain(t, "the curl calls", string(content), "pinnedpubkey", "--insecure")
}

// The bootstrap addressing writes no address file into a stock DPU BMC; it waits for the firmware's DHCP lease.
func TestStockDPUBMCNetworkLeavesFirmwareAlone(t *testing.T) {
	run := func(env ...string) (*siteScripts, string) {
		s := newSiteScripts(t)
		s.stub("sudo", "#!/bin/sh\nexit 0\n")
		s.stub("ping", "#!/bin/sh\nexit 0\n")
		s.stub("ip", "#!/bin/sh\necho 'default via 192.0.2.1 dev eth0'\n")
		s.write(filepath.Join(s.dir, "etc/resolv.conf"), "nameserver 192.0.2.53\n", 0o644)
		s.vm(`case "$*" in
  "network inspect --format json "*) echo '{"host_interface": "br0"}' ;;
  "inspect "*) echo '{"image": "nico-local/bmc"}' ;;
esac
`)
		out, err := s.run(env, "configure-dsx-site-network.sh")
		if err != nil {
			t.Fatalf("configure-dsx-site-network.sh: %v\n%s", err, out)
		}
		return s, out
	}
	s, out := run(stockDH3)
	mustContain(t, "the output", out, "(bootstrap DHCP lease)", "PASS")
	mustContain(t, "the vm calls", s.calls(), "shell dh3-host-bmc -- sudo sh /tmp/configure-dsx-guest-network.sh",
		"shell dh2-dpu-bmc -- sudo sh /tmp/configure-dsx-guest-network.sh", "shell csc-host -- ping -c 1 -W 2 10.45.1.51")
	mustNotContain(t, "the vm calls", s.calls(), "dh3-dpu-bmc")

	s, out = run()
	mustNotContain(t, "the output without a stock unit", out, "bootstrap DHCP lease")
	mustContain(t, "the vm calls", s.calls(), "shell dh3-dpu-bmc -- sudo sh /tmp/configure-dsx-guest-network.sh")
}

// The DHCP hand-off switches the simulated BMCs over vm shell and leaves a stock DPU BMC to its own DHCP client.
func TestStockDPUBMCHandoffLeavesFirmwareAlone(t *testing.T) {
	run := func(env ...string) (*siteScripts, string) {
		s := newSiteScripts(t)
		s.stub("ip", "#!/bin/sh\necho 'default via 192.0.2.1 dev eth0'\n")
		s.write(filepath.Join(s.dir, "etc/resolv.conf"), "nameserver 192.0.2.53\n", 0o644)
		s.write(filepath.Join(s.dir, "etc/dsx-site-dhcp-dh.conf"), "interface=br0\ndhcp-host=02:00:00:05:00:01,10.45.1.51\n", 0o644)
		s.vm("cat >/dev/null\nexit 0\n")
		out, err := s.run(append([]string{"DSX_DHCP_AREA=dh"}, env...), "handoff-dsx-dhcp.sh", "relay", "10.46.1.10")
		if err != nil {
			t.Fatalf("handoff-dsx-dhcp.sh: %v\n%s", err, out)
		}
		return s, out
	}
	s, out := run(stockDH3)
	mustContain(t, "the output", out, "dh3-dpu-bmc: stock firmware leases its own address; nothing to switch for relay",
		"DHCP on the simulated dh networks: relay -> 10.46.1.10")
	mustContain(t, "the vm calls", s.calls(), "shell dh3-host-bmc -- sudo sh -c", "shell dh2-dpu-bmc -- sudo sh -c")
	mustNotContain(t, "the vm calls", s.calls(), "dh3-dpu-bmc")
	relay, err := os.ReadFile(filepath.Join(s.dir, "etc/dsx-site-dhcp-dh.conf"))
	if err != nil || string(relay) != "interface=br0\ndhcp-relay=10.45.0.1,10.46.1.10\ndhcp-relay=10.45.1.1,10.46.1.10\n" {
		t.Fatalf("relay fragment: %v\n%s", err, relay)
	}

	s, out = run()
	mustNotContain(t, "the output without a stock unit", out, "stock firmware")
	mustContain(t, "the vm calls", s.calls(), "shell dh3-dpu-bmc -- sudo sh -c")
}

// The guest host key rotation does not shell into a stock DPU BMC and records no key for it.
func TestStockDPUBMCHostKeysNotRotated(t *testing.T) {
	run := func(env ...string) (*siteScripts, string) {
		s := newSiteScripts(t, "timeout")
		s.vm(`case "$1 $2" in
  "inspect dh3-host") echo '{"image": "nico-local/node", "id": "00000000-0000-0000-0000-000000000001"}' ;;
  "inspect dh3-dpu") echo '{"image": "nico-local/dpu", "id": "00000000-0000-0000-0000-000000000002"}' ;;
  "inspect dh3-host-bmc") echo '{"image": "nico-local/bmc", "id": "00000000-0000-0000-0000-000000000003"}' ;;
  "inspect dh3-dpu-bmc") echo '{"image": "nico-local/bmc", "id": "00000000-0000-0000-0000-000000000004"}' ;;
  inspect\ *) exit 1 ;;
  shell\ *) case "$*" in *ssh-keygen*) echo "ssh-ed25519 AAAA$2" ;; esac ;;
esac
`)
		out, err := s.run(append([]string{"DSX_SITE_ROLES=dh3"}, env...), "rotate-dsx-guest-host-keys.sh")
		if err != nil {
			t.Fatalf("rotate-dsx-guest-host-keys.sh: %v\n%s", err, out)
		}
		known, err := os.ReadFile(filepath.Join(s.dir, "state/ssh/identity.known_hosts"))
		if err != nil {
			t.Fatal(err)
		}
		return s, string(known)
	}
	s, known := run(stockDH3)
	if want := "vm-00000000-0000-0000-0000-000000000001 ssh-ed25519 AAAAdh3-host\n" +
		"vm-00000000-0000-0000-0000-000000000002 ssh-ed25519 AAAAdh3-dpu\n" +
		"vm-00000000-0000-0000-0000-000000000003 ssh-ed25519 AAAAdh3-host-bmc\n"; known != want {
		t.Fatalf("known_hosts:\n%s\nwant:\n%s", known, want)
	}
	mustNotContain(t, "the vm calls", s.calls(), "dh3-dpu-bmc")

	_, known = run()
	mustContain(t, "known_hosts without a stock unit", known, "vm-00000000-0000-0000-0000-000000000004 ssh-ed25519 AAAAdh3-dpu-bmc\n")
}

// With the DH unit on stock firmware the PXE client exercise runs from the DH host BMC's port, not the DPU BMC's.
func TestStockDPUBMCPXEFixtureUsesHostBMC(t *testing.T) {
	for env, guest := range map[string]string{"": "dh-dpu-bmc", "DSX_SITE_STOCK_DPU_BMC_UNITS=dh3": "dh-dpu-bmc",
		"DSX_SITE_STOCK_DPU_BMC_UNITS=dh3 dh": "dh-host-bmc"} {
		s := newSiteScripts(t)
		// No busybox: the script names the guest it chose and skips.
		s.vm(`case "$*" in "inspect dh-dpu") echo '{"image": "nico-local/blank-dpu"}' ;; *) exit 1 ;; esac` + "\n")
		out, err := s.run([]string{env}, "exercise-dsx-pxe-fixture.sh")
		if err != nil {
			t.Fatalf("exercise-dsx-pxe-fixture.sh (%s): %v\n%s", env, err, out)
		}
		mustContain(t, "the output for "+env, out, "SKIP DH DHCP/PXE/TFTP client exercise: "+guest+" has no busybox")
	}
}

// The address of a stock DPU BMC is the one where its management MAC answers on its OOB network.
func TestStockDPUBMCAddressFollowsItsMAC(t *testing.T) {
	run := func(neighbours string, args ...string) (string, error) {
		s := newSiteScripts(t)
		s.stub("ping", "#!/bin/sh\nexit 0\n")
		table := s.write(filepath.Join(s.dir, "neighbours"), neighbours, 0o644)
		s.stub("ip", `#!/bin/bash
[[ "$1 $2 $3" == "-4 neigh show" ]] || exit 1
if [[ -n ${4:-} ]]; then grep "^$4 " `+table+` || true; else cat `+table+`; fi
`)
		return s.run(nil, "dsx-stock-dpu-bmc-address.sh", args...)
	}
	// A NICo lease on another address of the OOB network, beside a stale entry on the admin network.
	out, err := run("10.45.0.9 dev br1 lladdr 02:00:00:05:00:01 STALE\n"+
		"10.45.1.54 dev br0 lladdr 02:00:00:05:00:04 REACHABLE\n"+
		"10.45.1.77 dev br0 lladdr 02:00:00:05:00:01 REACHABLE\n", "dh3-dpu-bmc")
	if err != nil || out != "10.45.1.77\n" {
		t.Fatalf("address: %v\n%s", err, out)
	}
	out, err = run("10.45.1.51 dev br0 lladdr 02:00:00:05:00:04 REACHABLE\n", "dh3-dpu-bmc")
	if err == nil {
		t.Fatalf("another machine at the bootstrap address was taken for the BMC:\n%s", out)
	}
	mustContain(t, "the failure", out, "no machine with MAC 02:00:00:05:00:01 answers on 10.45.1.0/24")
	out, err = run("", "csc-dpu-bmc")
	if err == nil {
		t.Fatalf("the CSC's DPU BMC was accepted:\n%s", out)
	}
	mustContain(t, "the failure", out, "csc-dpu-bmc is not the DPU BMC of a DPF unit")
}

// The DPU's newest console host key replaces its entry in vm's known_hosts; other entries and a DPU that printed no
// key are left alone.
func TestCaptureDPUHostKeyFromConsole(t *testing.T) {
	s := newSiteScripts(t, "flock")
	oldKey := "ssh-ed25519 " + strings.Repeat("A", 68)
	newKey := "ssh-ed25519 " + strings.Repeat("B", 68)
	console := s.write(filepath.Join(s.dir, "console"), "boot\r\nDSX-HOSTKEY "+strings.Repeat("d", 32)+" "+oldKey+"\r\n"+
		"[ 12.0] noise DSX-HOSTKEY "+strings.Repeat("e", 32)+" "+newKey+"\r\nlogin:", 0o600)
	vm := s.vm(`case "$*" in
  "inspect dh3-dpu") echo '{"id": "00000000-0000-0000-0000-000000000002"}' ;;
  "inspect dh2-dpu") echo '{"id": "00000000-0000-0000-0000-000000000005"}' ;;
  "logs dh3-dpu") cat ` + console + ` ;;
  "logs dh2-dpu") echo 'booting, no key yet' ;;
  *) exit 1 ;;
esac
`)
	known := s.write(filepath.Join(s.dir, "state/ssh/identity.known_hosts"),
		"vm-00000000-0000-0000-0000-000000000001 ssh-ed25519 KEEP\n"+
			"vm-00000000-0000-0000-0000-000000000002 "+oldKey+"\n", 0o600)
	want := "vm-00000000-0000-0000-0000-000000000001 ssh-ed25519 KEEP\n" +
		"vm-00000000-0000-0000-0000-000000000002 " + newKey + "\n"
	for _, message := range []string{"dh3-dpu: trusted its installed host key", "dh3-dpu: installed host key already trusted"} {
		out, err := s.run(nil, "capture-dsx-dpu-host-key.sh", vm, known, "dh3-dpu", "dh2-dpu")
		if err != nil {
			t.Fatalf("capture-dsx-dpu-host-key.sh: %v\n%s", err, out)
		}
		mustContain(t, "the output", out, message, "dh2-dpu: no installed host key on its console yet")
		after, err := os.ReadFile(known)
		if err != nil || string(after) != want {
			t.Fatalf("known_hosts: %v\n%s\nwant:\n%s", err, after, want)
		}
		if info, err := os.Stat(known); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("known_hosts mode: %v %v", info, err)
		}
	}
	if out, err := s.run(nil, "capture-dsx-dpu-host-key.sh", vm, known, "missing-dpu"); err == nil {
		t.Fatalf("an unknown DPU passed:\n%s", out)
	}
}

// The host key follower exists only while a unit runs stock DPU BMC firmware, and names those units' DPUs.
func TestDPUHostKeyFollowerOnlyWithStockUnits(t *testing.T) {
	s := newSiteScripts(t)
	service := filepath.Join(s.dir, "etc/systemd/system/dsx-site-dpu-host-key.service")
	timer := filepath.Join(s.dir, "etc/systemd/system/dsx-site-dpu-host-key.timer")
	out, err := s.run(nil, "configure-dsx-dpu-host-key-follow.sh")
	if err != nil {
		t.Fatalf("without a stock unit: %v\n%s", err, out)
	}
	mustContain(t, "the output", out, "PASS no stock DPU BMC: no DPU host key follower")
	if _, err := os.Stat(service); !os.IsNotExist(err) {
		t.Fatalf("a follower was installed without a stock unit: %v", err)
	}
	out, err = s.run([]string{"DSX_SITE_STOCK_DPU_BMC_UNITS=dh3 dh"}, "configure-dsx-dpu-host-key-follow.sh")
	if err != nil {
		t.Fatalf("with stock units: %v\n%s", err, out)
	}
	unit, err := os.ReadFile(service)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "the service", string(unit), "capture-dsx-dpu-host-key.sh "+filepath.Join(s.home, "vm")+" "+
		filepath.Join(s.dir, "state/ssh/identity.known_hosts")+" dh3-dpu dh-dpu\n")
	if _, err := os.Stat(timer); err != nil {
		t.Fatal(err)
	}
	if out, err := s.run(nil, "configure-dsx-dpu-host-key-follow.sh"); err != nil {
		t.Fatalf("removing the follower: %v\n%s", err, out)
	}
	for _, name := range []string{service, timer} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("%s was not removed: %v", name, err)
		}
	}
	if out, err := s.run([]string{"DSX_SITE_STOCK_DPU_BMC_UNITS=csc"}, "configure-dsx-dpu-host-key-follow.sh"); err == nil {
		t.Fatalf("the CSC was accepted as a stock unit:\n%s", out)
	}
}

// The pending boot replay is a workaround for a VM daemon with request-scoped recovery: it is installed only for
// that vmctl, for the site's hosts and DPUs and nothing else, and one call removes it.
func TestPendingBootReplayOnlyForAVmctlThatNeedsIt(t *testing.T) {
	s := newSiteScripts(t)
	service := filepath.Join(s.dir, "etc/systemd/system/dsx-site-pending-boot-replay.service")
	timer := filepath.Join(s.dir, "etc/systemd/system/dsx-site-pending-boot-replay.timer")
	s.vm(`[[ $1 == ps ]] && echo '{"machines":[{"name":"dh3-dpu-bmc"},{"name":"dh3-host"},{"name":"site-router"},` +
		`{"name":"csc-host"},{"name":"dhs-dpu"},{"name":"dhs-host-bmc"},{"name":"rack-sim"}]}'` + "\n")
	out, err := s.run(nil, "configure-dsx-pending-boot-replay.sh", "install")
	if err != nil {
		t.Fatalf("with a vmctl that replays boots itself: %v\n%s", err, out)
	}
	mustContain(t, "the output", out, "no pending boot replay")
	if _, err := os.Stat(service); !os.IsNotExist(err) {
		t.Fatalf("the replay was installed for a vmctl that does not need it: %v", err)
	}
	marker := filepath.Join(s.dir, "source/dante-vm/internal/app/request_reconciliation.go")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write(marker, "package app\n", 0o644)
	if out, err = s.run(nil, "configure-dsx-pending-boot-replay.sh", "install"); err != nil {
		t.Fatalf("with request-scoped recovery: %v\n%s", err, out)
	}
	unit, err := os.ReadFile(service)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "the service", string(unit), "replay-dsx-pending-boot.py --vm "+filepath.Join(s.home, "vm")+" --state ")
	mustContain(t, "the service", string(unit), ".json csc-host dh3-host dhs-dpu\n")
	period, err := os.ReadFile(timer)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "the timer", string(period), "OnUnitInactiveSec=20s\n")
	if out, err := s.run(nil, "configure-dsx-pending-boot-replay.sh", "remove"); err != nil {
		t.Fatalf("removing the replay: %v\n%s", err, out)
	}
	for _, name := range []string{service, timer} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("%s was not removed: %v", name, err)
		}
	}
	if out, err := s.run(nil, "configure-dsx-pending-boot-replay.sh", "sometimes"); err == nil {
		t.Fatalf("an unknown action was accepted:\n%s", out)
	}
}

// A bring-up hook runs site scripts by themselves, without the deploy's settings: the stock units then come from
// what the deploy recorded beside the VM state, found through the operator's vm link. A setting that is passed,
// even an empty one, wins.
func TestStockUnitsComeFromTheDeployRecordWhenNoSettingIsPassed(t *testing.T) {
	s := newSiteScripts(t)
	root := filepath.Join(s.dir, "root")
	for _, d := range []string{filepath.Join(root, "bin"), filepath.Join(root, "state/stock-dpu-bmc")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.write(filepath.Join(root, "bin/vm"), "#!/bin/sh\n", 0o755)
	s.write(filepath.Join(root, "state/stock-dpu-bmc/units"), "dh3 dh\n", 0o644)
	link := filepath.Join(s.home, "vm")
	if err := os.Symlink(filepath.Join(root, "bin/vm"), link); err != nil {
		t.Fatal(err)
	}
	helper := s.script("stock-dpu-bmc-units.sh")
	read := func(env ...string) string {
		command := exec.Command("bash", "-c", `. "$1"; printf '[%s]' "$DSX_SITE_STOCK_DPU_BMC_UNITS"; `+
			`if stock_dpu_bmc_unit dh3; then printf ' dh3 is stock'; fi`, "test", helper)
		command.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + s.home}, env...)
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
	if got := read(); got != "[dh3 dh] dh3 is stock" {
		t.Errorf("without a setting: %q", got)
	}
	if got := read("DSX_SITE_STOCK_DPU_BMC_UNITS="); got != "[]" {
		t.Errorf("with an empty setting: %q", got)
	}
	if got := read("DSX_SITE_STOCK_DPU_BMC_UNITS=dhs"); got != "[dhs]" {
		t.Errorf("with a setting: %q", got)
	}
	if err := os.Remove(filepath.Join(root, "state/stock-dpu-bmc/units")); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "[]" {
		t.Errorf("without a record: %q", got)
	}
}
