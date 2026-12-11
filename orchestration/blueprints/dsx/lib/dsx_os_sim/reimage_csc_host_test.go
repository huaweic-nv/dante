// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dsx_os_sim

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	reimageMachineID = "00000000-0000-0000-0000-00000000c5c0"
	reimageStackKey  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIStackKeyForCscHost"
)

// reimageScripts stages reimage-dsx-csc-host.sh with its guest paths under the test directory, and stubs for the
// scripts it runs after an adoption.
func reimageScripts(t *testing.T) *siteScripts {
	s := newSiteScripts(t, "flock")
	content := readAsset(t, "assets/site/reimage-dsx-csc-host.sh")
	for _, prefix := range []string{"/etc/", "/var/", "/usr/lib/systemd/"} {
		content = strings.ReplaceAll(content, prefix, s.dir+prefix)
	}
	s.write(filepath.Join(s.dir, "site/reimage-dsx-csc-host.sh"), content, 0o755)
	if err := os.MkdirAll(filepath.Join(s.dir, "site/nvke"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write(filepath.Join(s.dir, "site/grow-dsx-csc-root.sh"),
		"printf 'grow %s\\n' \"$DSX_CSC_ROOT_LAYOUT\" >>"+filepath.Join(s.dir, "prepared")+"\n", 0o755)
	s.write(filepath.Join(s.dir, "site/nvke/configure-nvke-csc-host.sh"),
		"echo configure >>"+filepath.Join(s.dir, "prepared")+"\n", 0o755)
	return s
}

func (s *siteScripts) reimage(args ...string) (string, error) {
	s.t.Helper()
	command := exec.Command("bash", append([]string{filepath.Join(s.dir, "site/reimage-dsx-csc-host.sh")}, args...)...)
	command.Env = []string{"PATH=" + s.bin + ":" + os.Getenv("PATH"), "HOME=" + s.home, "DSX_SITE_OPERATOR_HOME=" + s.home,
		"DSX_VMCTL_STATE_DIR=" + filepath.Join(s.dir, "state"), "VM_BIN=" + filepath.Join(s.home, "vm")}
	out, err := command.CombinedOutput()
	return string(out), err
}

func (s *siteScripts) read(name string) string {
	s.t.Helper()
	content, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
	return string(content)
}

// Before the reset, csc-host's config drive (a second CIDATA file system) is detached with csc-host stopped, and
// csc-host runs again before cscHostAutoImage starts. Without a drive nothing restarts.
func TestReimagePrepareDetachesVmctlsConfigDrive(t *testing.T) {
	s := reimageScripts(t)
	s.vm(`drive=` + filepath.Join(s.dir, "drive") + `
case "$*" in
  "inspect csc-host") [[ -f $drive ]] && path=/state/csc-host/config.img || path=
    echo "{\"id\": \"` + reimageMachineID + `\", \"state\": \"running\", \"config_drive_path\": \"$path\"}" ;;
  "stop csc-host"|"start csc-host"|"shell csc-host -- true") ;;
  "machine detach-config-drive csc-host") rm -f "$drive" ;;
  *) exit 1 ;;
esac
`)
	s.write(filepath.Join(s.dir, "drive"), "", 0o644)
	out, err := s.reimage("prepare")
	if err != nil {
		t.Fatalf("prepare: %v\n%s", err, out)
	}
	mustContain(t, "the output", out, "PASS csc-host runs without vmctl's config drive")
	mustContain(t, "the vm calls", s.calls(),
		"inspect csc-host\nstop csc-host\nmachine detach-config-drive csc-host\nstart csc-host\ninspect csc-host\ninspect csc-host\nshell csc-host -- true\n")
	if err := os.Remove(filepath.Join(s.dir, "calls")); err != nil {
		t.Fatal(err)
	}
	if out, err := s.reimage("prepare"); err != nil {
		t.Fatalf("prepare without a drive: %v\n%s", err, out)
	}
	mustNotContain(t, "the vm calls", s.calls(), "stop", "detach", "start")
}

// adoptFixture is a reinstalled csc-host behind stubs: vm shell answers once the guest script ran through ssh with the
// Config ISO key, and ssh records csc-host's host key as the session's first contact would.
func adoptFixture(t *testing.T, sessionKey, fileKey string) (*siteScripts, string, string) {
	s := reimageScripts(t)
	adopted := filepath.Join(s.dir, "adopted")
	s.vm(`case "$*" in
  "inspect csc-host") echo '{"id": "` + reimageMachineID + `", "stack": "csc", "state": "running"}' ;;
  "stack identity csc --public") echo '` + reimageStackKey + ` vm-managed' ;;
  "shell csc-host -- true"|"shell csc-host -- sudo -n test -e "*/var/lib/dsxos/.cidata-consumed) [[ -f ` + adopted + ` ]] ;;
  *) exit 1 ;;
esac
`)
	// The guest: its vm account, host key and the units it serves, under the test directory.
	for _, dir := range []string{"etc/ssh", "var/lib/dsxos", "usr/lib/systemd", "guest/vm"} {
		if err := os.MkdirAll(filepath.Join(s.dir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.write(filepath.Join(s.dir, "etc/ssh/ssh_host_ed25519_key.pub"), fileKey+" root@dsx-sim-csc\n", 0o644)
	s.write(filepath.Join(s.dir, "var/lib/dsxos/.cidata-consumed"), "", 0o644)
	s.write(filepath.Join(s.dir, "usr/lib/systemd/systemd-socket-proxyd"), "", 0o755)
	s.stub("getent", "#!/bin/sh\necho vm:x:1000:1000::"+filepath.Join(s.dir, "guest/vm")+":/bin/bash\n")
	s.stub("chown", "#!/bin/sh\nexit 0\n")
	s.stub("systemctl", "#!/bin/sh\necho \"$*\" >>"+filepath.Join(s.dir, "systemctl")+"\n")
	s.stub("install", "#!/bin/bash\nargs=()\nwhile (($#)); do case $1 in -o|-g) shift 2 ;; *) args+=(\"$1\"); shift ;; esac; done\n"+
		"exec /usr/bin/install \"${args[@]}\"\n")
	// ssh: the remote command, run here with the guest script on stdin, after the first contact's known_hosts entry.
	s.stub("ssh", `#!/bin/bash
printf '%s\n' "$*" >>`+filepath.Join(s.dir, "ssh")+`
for argument; do
  [[ $argument == UserKnownHostsFile=* ]] && echo "10.44.0.13 `+sessionKey+`" >>"${argument#UserKnownHostsFile=}"
done
remote=${@: -1}
bash -c "$remote" && touch `+adopted+`
`)
	key := filepath.Join(s.dir, "dsx-sim-csc-vm")
	s.write(key, "private\n", 0o600)
	known := s.write(filepath.Join(s.dir, "state/ssh/identity.known_hosts"),
		"vm-00000000-0000-0000-0000-000000000001 ssh-ed25519 KEEP\nvm-"+reimageMachineID+" ssh-ed25519 OLDKEY\n", 0o600)
	return s, key, known
}

// After the reimage, adopt authorizes vmctl's guest key with the Config ISO's key, bridges vm shell, trusts the new
// host key in place of the old one, then prepares csc-host as the deploy does. A rerun leaves the access as it is and
// only prepares csc-host again.
func TestReimageAdoptReachesTheReinstalledHost(t *testing.T) {
	hostKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIInstalledHostKey"
	s, key, known := adoptFixture(t, hostKey, hostKey)
	for _, pass := range []string{"first", "rerun"} {
		out, err := s.reimage("adopt", key)
		if err != nil {
			t.Fatalf("adopt (%s): %v\n%s", pass, err, out)
		}
		mustContain(t, "the output", out, "PASS csc-host runs its reinstalled CSC OS")
	}
	if got := strings.Count(s.read("ssh"), "\n"); got != 1 {
		t.Fatalf("ssh ran %d times, want once:\n%s", got, s.read("ssh"))
	}
	mustContain(t, "the ssh call", s.read("ssh"), "-i "+key+" ", "StrictHostKeyChecking=accept-new", "vm@10.44.0.13",
		"sudo -n sh -s -- '"+reimageStackKey+"'")
	want := "vm-00000000-0000-0000-0000-000000000001 ssh-ed25519 KEEP\nvm-" + reimageMachineID + " " + hostKey + "\n"
	if got := s.read("state/ssh/identity.known_hosts"); got != want {
		t.Fatalf("known_hosts:\n%s\nwant:\n%s", got, want)
	}
	if info, err := os.Stat(known); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("known_hosts mode: %v %v", info, err)
	}
	if got := s.read("guest/vm/.ssh/authorized_keys"); got != reimageStackKey+"\n" {
		t.Fatalf("vm's authorized_keys: %q", got)
	}
	mustContain(t, "the vsock socket", s.read("etc/systemd/system/vm-vsock-ssh.socket"), "ListenStream=vsock::22\n")
	mustContain(t, "the vsock proxy", s.read("etc/systemd/system/vm-vsock-ssh.service"),
		"ExecStart="+filepath.Join(s.dir, "usr/lib/systemd/systemd-socket-proxyd")+" 127.0.0.1:22\n")
	mustContain(t, "systemctl", s.read("systemctl"), "enable --now vm-vsock-ssh.socket")
	if got := s.read("prepared"); got != "grow lvm\nconfigure\ngrow lvm\nconfigure\n" {
		t.Fatalf("csc-host was not prepared after each adoption: %q", got)
	}
}

// A host key file that differs from the key the session was made with is not trusted.
func TestReimageAdoptRefusesAMismatchedHostKey(t *testing.T) {
	s, key, _ := adoptFixture(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAISessionKey", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOtherKey")
	out, err := s.reimage("adopt", key)
	if err == nil {
		t.Fatalf("a mismatched host key was trusted:\n%s", out)
	}
	mustContain(t, "the failure", out, "does not match the key its SSH server presented")
	mustContain(t, "known_hosts", s.read("state/ssh/identity.known_hosts"), "vm-"+reimageMachineID+" ssh-ed25519 OLDKEY\n")
	if s.read("prepared") != "" {
		t.Fatal("csc-host was prepared without trusted access")
	}
}

// A csc-host that did not consume a Config ISO was not reimaged: nothing is authorized or trusted.
func TestReimageAdoptRequiresTheReinstalledOS(t *testing.T) {
	hostKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIInstalledHostKey"
	s, key, _ := adoptFixture(t, hostKey, hostKey)
	if err := os.Remove(filepath.Join(s.dir, "var/lib/dsxos/.cidata-consumed")); err != nil {
		t.Fatal(err)
	}
	out, err := s.reimage("adopt", key)
	if err == nil {
		t.Fatalf("a host that was not reimaged was adopted:\n%s", out)
	}
	mustContain(t, "the failure", out, "not a reimaged CSC OS", "cannot reach csc-host at 10.44.0.13 as vm")
	mustContain(t, "known_hosts", s.read("state/ssh/identity.known_hosts"), "vm-"+reimageMachineID+" ssh-ed25519 OLDKEY\n")
	if s.read("guest/vm/.ssh/authorized_keys") != "" {
		t.Fatal("vmctl's key was authorized on a host that was not reimaged")
	}
	if out, err := s.reimage("adopt"); err == nil || !strings.Contains(out, "usage") {
		t.Fatalf("adopt without a key: %v\n%s", err, out)
	}
}

// The NVKE image checks pass over a csc-host that runs a reimaged CSC OS, and still check the image otherwise.
func TestNVKECSCHostCheckSkipsAReimagedHost(t *testing.T) {
	s := newSiteScripts(t)
	if err := os.MkdirAll(filepath.Join(s.dir, "site/nvke"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := s.write(filepath.Join(s.dir, "site/nvke/check-dsx-nvke-csc-host.sh"),
		readAsset(t, "assets/site/nvke/check-dsx-nvke-csc-host.sh"), 0o755)
	run := func() (string, error) {
		command := exec.Command("bash", script, "dsx-sim-csc")
		command.Env = []string{"PATH=" + s.bin + ":" + os.Getenv("PATH"), "HOME=" + s.home, "VM_BIN=" + filepath.Join(s.home, "vm")}
		out, err := command.CombinedOutput()
		return string(out), err
	}
	s.vm(`[[ $* == "shell csc-host -- test -e /var/lib/dsxos/.cidata-consumed" ]]` + "\n")
	out, err := run()
	if err != nil {
		t.Fatalf("a reimaged csc-host failed the NVKE checks: %v\n%s", err, out)
	}
	mustContain(t, "the output", out, "SKIP csc-host runs a reimaged CSC OS")
	s.vm(`case "$*" in
  "inspect csc-host") echo '{"image": "nico-local/node-arm64"}' ;;
  *) exit 1 ;;
esac
`)
	if out, err := run(); err == nil || !strings.Contains(out, "runs image 'nico-local/node-arm64', not nvke/node-arm64") {
		t.Fatalf("the image check did not run on a csc-host that was not reimaged: %v\n%s", err, out)
	}
}

// Relaying the site's DHCP leaves a reimaged csc-host, which has no vmctl environment, as it is.
func TestHandoffLeavesAReimagedCSCHost(t *testing.T) {
	content := readAsset(t, "assets/site/handoff-dsx-dhcp.sh")
	start := strings.Index(content, `"$vm" shell csc-host -- sudo sh -c '`)
	if start < 0 {
		t.Fatal("handoff-dsx-dhcp.sh does not update csc-host over vm shell")
	}
	body := content[start+len(`"$vm" shell csc-host -- sudo sh -c '`):]
	body = body[:strings.Index(body, "' 2>&1")]
	dir := t.TempDir()
	body = strings.NewReplacer("/etc/vm/", dir+"/etc/vm/", "/root/", dir+"/root/").Replace(body)
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "pkill"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		command := exec.Command("sh", "-c", body)
		command.Stdin = strings.NewReader("relay\n")
		command.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH")}
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("csc-host's relay step: %v\n%s", err, out)
		}
	}
	run()
	if _, err := os.Stat(filepath.Join(dir, "root")); !os.IsNotExist(err) {
		t.Fatalf("the relay step saved a vmctl environment that a reimaged csc-host does not have: %v", err)
	}
	environment := filepath.Join(dir, "etc/vm/environment")
	if err := os.MkdirAll(filepath.Dir(environment), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "root"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(environment, []byte("A=1\nENDPOINT_MANAGEMENT_DHCP=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run()
	if got, err := os.ReadFile(environment); err != nil || string(got) != "A=1\n" {
		t.Fatalf("csc-host's vmctl environment after the relay: %v %q", err, got)
	}
}
