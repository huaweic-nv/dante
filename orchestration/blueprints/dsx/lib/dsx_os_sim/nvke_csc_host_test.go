// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package dsx_os_sim

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/creasty/defaults"
	"github.com/nvidia/dante/src/dante/pkg/dsx/dsx_os_sim/types"
)

const nvkeLock = "site/nvke/nvke-node-arm64.lock.json"

// csc_host_os defaults to ubuntu; nvke is opt-in, and nvke_repository is valid only with it.
func TestSiteValidateCSCHostOS(t *testing.T) {
	for name, test := range map[string]struct {
		site  types.Site
		valid bool
	}{
		"unset":                     {types.Site{}, true},
		"ubuntu":                    {types.Site{CSCHostOS: "ubuntu"}, true},
		"nvke":                      {types.Site{CSCHostOS: "nvke"}, true},
		"nvke with a repository":    {types.Site{CSCHostOS: "nvke", NVKERepository: "https://example.com/nvke.git"}, true},
		"default with a repository": {types.Site{NVKERepository: "https://example.com/nvke.git"}, false},
		"nvke over plain HTTP":      {types.Site{CSCHostOS: "nvke", NVKERepository: "http://example.com/nvke.git"}, false},
		"default over plain HTTP":   {types.Site{NVKERepository: "http://example.com/nvke.git"}, false},
		"repository on ubuntu":      {types.Site{CSCHostOS: "ubuntu", NVKERepository: "https://example.com/nvke.git"}, false},
		"token in the URL":          {types.Site{CSCHostOS: "nvke", NVKERepository: "https://user:secret@example.com/nvke.git"}, false},
		"user in the URL":           {types.Site{CSCHostOS: "nvke", NVKERepository: "https://user@example.com/nvke.git"}, false},
		"no host":                   {types.Site{CSCHostOS: "nvke", NVKERepository: "https:///nvke.git"}, false},
		"upper case":                {types.Site{CSCHostOS: "NVKE"}, false},
		"other OS":                  {types.Site{CSCHostOS: "rhel"}, false},
	} {
		if err := test.site.Validate(); (err == nil) != test.valid {
			t.Errorf("%s: Validate() = %v, want valid=%t", name, err, test.valid)
		}
		if err := test.site.Validate(); err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error repeats a credential: %v", name, err)
		}
	}
}

// The task default for csc_host_os is ubuntu, in the struct tag and for an empty value.
func TestCSCHostOSDefaultsToUbuntu(t *testing.T) {
	var site types.Site
	if err := defaults.Set(&site); err != nil {
		t.Fatal(err)
	}
	if site.CSCHostOS != types.CSCHostOSUbuntu {
		t.Errorf("csc_host_os default = %q, want ubuntu", site.CSCHostOS)
	}
	if got := (types.Site{}).CSCHostOSOrDefault(); got != types.CSCHostOSUbuntu {
		t.Errorf("CSCHostOSOrDefault() of an empty value = %q, want ubuntu", got)
	}
}

// The scripts get DSX_SITE_CSC_HOST_OS=nvke only for nvke. A default or ubuntu site's scripts get no csc-host
// variable, so their environment is the one they had before the setting.
func TestEnvPassesCSCHostOSOnlyForNVKE(t *testing.T) {
	names := []string{"DSX_SITE_CSC_HOST_OS", "DSX_SITE_NVKE_REPOSITORY"}
	for _, site := range []types.Site{{}, {CSCHostOS: "ubuntu"}} {
		env := NewClient(nil, site).env("digest")
		for _, name := range names {
			if value, ok := env[name]; ok {
				t.Errorf("csc_host_os %q: env has %s=%q", site.CSCHostOS, name, value)
			}
		}
	}
	for _, site := range []types.Site{{CSCHostOS: "nvke"}} {
		env := NewClient(nil, site).env("digest")
		if env["DSX_SITE_CSC_HOST_OS"] != "nvke" {
			t.Errorf("csc_host_os %q: DSX_SITE_CSC_HOST_OS = %q, want nvke", site.CSCHostOS, env["DSX_SITE_CSC_HOST_OS"])
		}
		if _, ok := env["DSX_SITE_NVKE_REPOSITORY"]; ok {
			t.Errorf("csc_host_os %q: env has DSX_SITE_NVKE_REPOSITORY without nvke_repository", site.CSCHostOS)
		}
	}
	env := NewClient(nil, types.Site{CSCHostOS: "nvke", NVKERepository: "https://example.com/nvke.git"}).env("digest")
	if env["DSX_SITE_NVKE_REPOSITORY"] != "https://example.com/nvke.git" {
		t.Errorf("DSX_SITE_NVKE_REPOSITORY = %q", env["DSX_SITE_NVKE_REPOSITORY"])
	}
}

// writeAsset copies an embedded asset into a temporary assets tree.
func writeAsset(t *testing.T, root, name string) string {
	t.Helper()
	content, err := assets.ReadFile("assets/" + name)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func needPython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is unavailable")
	}
}

// The lock pins the NVKE source and the bootstrap tools by commit and digest; the build and the adapt read it.
func TestNVKELockPinsSourceAndTools(t *testing.T) {
	needPython(t)
	root := t.TempDir()
	lock := writeAsset(t, root, nvkeLock)
	tool := writeAsset(t, root, "site/nvke/nvke-lock.py")
	field := func(name string) string {
		out, err := exec.Command("python3", tool, lock, "arm64", "field", name).CombinedOutput()
		if err != nil {
			t.Fatalf("field %s: %v\n%s", name, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for name, want := range map[string]string{
		"tag":            "nvke/node-arm64",
		"node-name":      "dsx-sim-csc",
		"repository":     "https://github.com/dsx-ai-factory/nvke.git",
		"commit":         "400c24fb6465b042be883d6b62472528520d6291",
		"ref":            "os-image/v0.2.0",
		"variant":        "non-fde",
		"ubuntu-release": "24.04.5",
		"packer-version": "1.15.4",
	} {
		if got := field(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	out, err := exec.Command("python3", tool, lock, "arm64", "tools").CombinedOutput()
	if err != nil {
		t.Fatalf("tools: %v\n%s", err, out)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		names = append(names, strings.Split(line, "\t")[0])
	}
	if got := strings.Join(names, " "); got != "nerdctl-full kind kubectl helm clusterctl oras" {
		t.Errorf("tools = %s", got)
	}
	if out, err := exec.Command("python3", tool, lock, "amd64", "check").CombinedOutput(); err == nil {
		t.Errorf("the arm64 lock passed as amd64:\n%s", out)
	}
	// A lock that names a branch instead of a commit, or a tool without its digest, is refused.
	var data map[string]any
	content, _ := os.ReadFile(lock)
	if err := json.Unmarshal(content, &data); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]any){
		"branch":     func(d map[string]any) { d["source"].(map[string]any)["commit"] = "main" },
		"no digest":  func(d map[string]any) { d["tools"].([]any)[0].(map[string]any)["sha256"] = "" },
		"plain HTTP": func(d map[string]any) { d["packer"].(map[string]any)["url"] = "http://example.com/packer.zip" },
		"fde":        func(d map[string]any) { d["build"].(map[string]any)["variant"] = "fde" },
		"traversal":  func(d map[string]any) { d["tools"].([]any)[3].(map[string]any)["install"] = "tar:../helm" },
	} {
		var copied map[string]any
		_ = json.Unmarshal(content, &copied)
		change(copied)
		bad, _ := json.Marshal(copied)
		path := filepath.Join(root, name+".json")
		if err := os.WriteFile(path, bad, 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("python3", tool, path, "arm64", "check").CombinedOutput(); err == nil {
			t.Errorf("%s: the lock check passed:\n%s", name, out)
		}
	}
}

// With csc_host_os nvke only csc-host changes in the stack: its image, a static management address and its node name.
func TestNVKECSCStackChangesOnlyCSCHost(t *testing.T) {
	needPython(t)
	root := t.TempDir()
	stack := writeAsset(t, root, "site/stack-arm64.yaml")
	tool := writeAsset(t, root, "site/nvke/nvke-csc-stack.py")
	output := filepath.Join(root, "out.yaml")
	if out, err := exec.Command("python3", tool, stack, output, "nvke/node-arm64", "dsx-sim-csc").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	before, _ := os.ReadFile(stack)
	after, _ := os.ReadFile(output)
	oldLines := strings.Split(string(before), "\n")
	newLines := strings.Split(string(after), "\n")
	var removed, added []string
	oldSet, newSet := map[string]int{}, map[string]int{}
	for _, line := range oldLines {
		oldSet[line]++
	}
	for _, line := range newLines {
		newSet[line]++
	}
	for line, count := range oldSet {
		if newSet[line] < count {
			removed = append(removed, strings.TrimSpace(line))
		}
	}
	for line, count := range newSet {
		if oldSet[line] < count {
			added = append(added, strings.TrimSpace(line))
		}
	}
	sort.Strings(removed)
	if strings.Join(removed, "|") != `ENDPOINT_MANAGEMENT_DHCP: {value: "true"}|image: nico-local/node-arm64` {
		t.Errorf("removed lines = %q", removed)
	}
	want := map[string]bool{
		"image: nvke/node-arm64": true, `ENDPOINT_MANAGEMENT_ADDRESS: {value: "10.44.0.13/24"}`: true,
		`ENDPOINT_MANAGEMENT_GATEWAY: {value: "10.44.0.1"}`: true, "VM_NODE_NAME: {value: dsx-sim-csc}": true,
	}
	if len(added) != len(want) {
		t.Errorf("added lines = %q", added)
	}
	for _, line := range added {
		if !want[line] {
			t.Errorf("unexpected added line %q", line)
		}
	}
	// Every other VM keeps the site's node image.
	if got := strings.Count(string(after), "image: nico-local/node-arm64"); got != strings.Count(string(before), "image: nico-local/node-arm64")-1 {
		t.Errorf("the rewrite changed another VM's image (%d left)", got)
	}
	for _, args := range [][]string{{"nvke/node-arm64", "Bad_Name"}, {"nvke/node arm64", "dsx-sim-csc"}} {
		if out, err := exec.Command("python3", tool, output, filepath.Join(root, "again.yaml"), args[0], args[1]).CombinedOutput(); err == nil {
			t.Errorf("%q: the rewrite accepted it:\n%s", args, out)
		}
	}
}

// With csc_host_os nvke and host_ksm together, the topology stage installs the NVKE csc-host stack with mem-merge=off on
// the nested guest: the two rewrites touch different VMs.
func TestNVKECSCStackWithHostKSM(t *testing.T) {
	needPython(t)
	h, library, _, _ := ksmHarness(t)
	tool := writeAsset(t, filepath.Join(h.root, "assets"), "site/nvke/nvke-csc-stack.py")
	stack := filepath.Join(h.root, "assets/site/stack-arm64.yaml")
	nvke, target := filepath.Join(h.root, "nvke.yaml"), filepath.Join(h.root, "installed.yaml")
	if out, err := exec.Command("python3", tool, stack, nvke, "nvke/node-arm64", "dsx-sim-csc").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := runFunctions(t, h, library, "set -- "+nvke+" "+target+"\n"+`install_site_stack "$1" "$2"`,
		"DSX_SITE_HOST_KSM=true"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	rewritten, _ := os.ReadFile(nvke)
	installed, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(string(rewritten), nestedMachineType+"\n", nestedNoMerge+"\n", 1); string(installed) != want {
		t.Errorf("the installed stack is not the NVKE stack with mem-merge=off on the nested guest:\n%s", installed)
	}
	for _, line := range []string{"    image: nvke/node-arm64\n", "      VM_NODE_NAME: {value: dsx-sim-csc}\n", nestedNoMerge + "\n"} {
		if !strings.Contains(string(installed), line) {
			t.Errorf("the installed stack lacks %q", line)
		}
	}
}

// A run with another csc-host OS than the previous run removes the topology markers, so csc-host is recreated; a default
// run on a site that never used nvke leaves every marker and writes no record.
func TestCSCHostOSChangeRunsTheTopologyAgain(t *testing.T) {
	h, library := revisionHarness(t)
	for _, name := range []string{nvkeLock, "site/nvke/nvke-lock.py"} {
		writeAsset(t, filepath.Join(h.root, "assets"), name)
	}
	reset := []string{"bringup-complete", "dante-topology-images-abc", "topology-abc", "topology-def"}
	kept := []string{"source-abc", "runtime-abc", "rack-deployed"}
	nvke := "DSX_SITE_CSC_HOST_OS=nvke"
	for step, test := range []struct {
		stage  string
		env    []string
		reset  bool
		record bool
	}{
		{"source", nil, false, false},
		{"source", []string{"DSX_SITE_CSC_HOST_OS=ubuntu"}, false, false},
		{"source", []string{nvke}, true, true},
		{"source", []string{nvke}, false, true},
		{"health", nil, false, true}, // health and destroy act on what is deployed
		{"destroy", nil, false, true},
		{"source", nil, true, false},
		{"source", nil, false, false},
	} {
		for _, marker := range append(reset, kept...) {
			h.write(filepath.Join(h.root, "work/dsx-site/markers", marker), "")
		}
		snippet := "stage_source() { :; }; stage_health() { :; }; stage_destroy() { :; }; main " + test.stage
		if out, err := runFunctions(t, h, library, snippet, test.env...); err != nil {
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
		if h.exists("markers/csc-host-os") != test.record {
			t.Errorf("step %d %s %v: csc-host-os record = %t, want %t", step, test.stage, test.env, !test.record, test.record)
		}
	}
	// While the site's guests run, a change of csc-host OS stops before any stage.
	h.qemu(h.state)
	out, err := runFunctions(t, h, library, "stage_source() { echo source ran; }; main source", nvke)
	if err == nil || !strings.Contains(out, "run destroy-dsx-site before this deploy") || strings.Contains(out, "source ran") {
		t.Errorf("a csc-host OS change with running guests did not stop: %v\n%s", err, out)
	}
	out, err = runFunctions(t, h, library, "stage_source() { echo source ran; }; main source", "DSX_SITE_CSC_HOST_OS=rhel")
	if err == nil || !strings.Contains(out, "csc_host_os must be ubuntu or nvke") {
		t.Errorf("an unknown csc-host OS was accepted: %v\n%s", err, out)
	}
}

// The NVKE image's catalog tags are digests of their inputs: the vmctl image's tag follows the OS image's tag, and
// a different source repository builds another OS image.
func TestNVKEImageTagsFollowTheirInputs(t *testing.T) {
	h, library := revisionHarness(t)
	for _, name := range []string{nvkeLock, "site/nvke/nvke-lock.py", "site/nvke/build-nvke-os-image.sh",
		"site/nvke/build-nvke-vmctl-image.sh", "site/nvke/nvke-node-first-boot.sh", "site/vm-nico-node-bootstrap.service",
		"site/create-vmctl-image-artifact.py"} {
		writeAsset(t, filepath.Join(h.root, "assets"), name)
	}
	tags := func(env ...string) []string {
		out, err := runFunctions(t, h, library, `os=$(nvke_os_image_tag); echo "$os"; nvke_vmctl_image_tag "$os"`, env...)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return strings.Fields(out)
	}
	base := tags()
	if len(base) != 2 || len(base[0]) != 32 || len(base[1]) != 32 {
		t.Fatalf("tags = %q", base)
	}
	if again := tags(); strings.Join(again, " ") != strings.Join(base, " ") {
		t.Errorf("tags are not stable: %q, %q", base, again)
	}
	other := tags("DSX_SITE_NVKE_REPOSITORY=https://example.com/nvke.git")
	if other[0] == base[0] || other[1] == base[1] {
		t.Errorf("another repository kept the tags: %q, %q", base, other)
	}
	h.write(filepath.Join(h.root, "assets/site/nvke/nvke-node-first-boot.sh"), "#!/bin/sh\n")
	changed := tags()
	if changed[0] != base[0] || changed[1] == base[1] {
		t.Errorf("a new first-boot hook: tags %q, want the OS tag kept and the vmctl tag changed from %q", changed, base)
	}
}

// The default images' catalog tags do not read the NVKE assets, so the setting cannot change a default site's images.
func TestDefaultImageTagsIgnoreNVKEAssets(t *testing.T) {
	script, err := assets.ReadFile("assets/dsx-site.sh")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(script), "vmctl_image_tag() {")
	end := strings.Index(string(script), "# Build one vmctl image of the lock")
	if start < 0 || end < start {
		t.Fatal("dsx-site.sh no longer defines vmctl_image_tag before build_vmctl_image")
	}
	if body := string(script)[start:end]; strings.Contains(body, "nvke") {
		t.Errorf("vmctl_image_tag reads NVKE inputs:\n%s", body)
	}
	builder, err := assets.ReadFile("assets/site/build-vmctl-images.sh")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(builder), "nvke") {
		t.Error("build-vmctl-images.sh, an input of every default image tag, mentions NVKE")
	}
}

// A missing NVKE input stops the topology-images stage: the image resolution runs in the stage's own shell, not in a
// command substitution that would hide a failure inside it.
func TestNVKEImageResolutionFailsOnAMissingInput(t *testing.T) {
	h, library := revisionHarness(t)
	for _, name := range []string{nvkeLock, "site/nvke/nvke-lock.py", "site/nvke/build-nvke-os-image.sh",
		"site/nvke/build-nvke-vmctl-image.sh", "site/vm-nico-node-bootstrap.service", "site/create-vmctl-image-artifact.py"} {
		writeAsset(t, filepath.Join(h.root, "assets"), name)
	}
	// nvke-node-first-boot.sh is missing.
	out, err := runFunctions(t, h, library, `catalog_get() { echo catalog ran; }; resolve_nvke_vmctl_image; echo resolved`,
		"DSX_SITE_CSC_HOST_OS=nvke")
	if err == nil || strings.Contains(out, "resolved") || strings.Contains(out, "catalog ran") ||
		!strings.Contains(out, "missing input for the NVKE image: nvke/nvke-node-first-boot.sh") {
		t.Errorf("a missing NVKE input did not stop the resolution: %v\n%s", err, out)
	}
}

// The NVKE package builds run gpg in a mktemp home under TMPDIR, and gpg-agent's socket there must fit a Unix socket
// address (108 bytes). The build's TMPDIR is a short directory under /var/tmp, not the long work-disk path.
func TestNVKEBuildTmpdirFitsAGPGAgentSocket(t *testing.T) {
	script, err := assets.ReadFile("assets/site/nvke/build-nvke-os-image.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	if !strings.Contains(text, `tmp=$(mktemp -d -p /var/tmp nvke.XXXXXX)`) || !strings.Contains(text, `  TMPDIR="$tmp" \`) {
		t.Fatal("the NVKE build no longer sets TMPDIR to a short /var/tmp directory")
	}
	// mktemp -d under TMPDIR, then gpg-agent's longest socket name.
	socket := "/var/tmp/nvke.XXXXXX" + "/tmp.XXXXXXXXXX" + "/S.gpg-agent.browser"
	if len(socket) >= 108 {
		t.Errorf("gpg-agent socket path %q is %d bytes", socket, len(socket))
	}
}

// configure-nvke-csc-host.sh in the guest, against stubbed disk tools: a blank data disk is formatted and mounted; a
// disk that blkid cannot probe is never formatted; an earlier csc-host's data is removed only after every directory
// was checked, so a refusal removes nothing.
func TestNVKECSCHostDataVolume(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable")
	}
	script, err := assets.ReadFile("assets/site/nvke/configure-nvke-csc-host.sh")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(script), "<<'GUEST'\n")
	end := strings.LastIndex(string(script), "\nGUEST\n")
	if start < 0 || end < start {
		t.Fatal("configure-nvke-csc-host.sh has no GUEST script")
	}
	guest := string(script)[start+len("<<'GUEST'\n") : end+1]
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	type setup struct {
		blkidExit    int  // blkid -p's exit status for the data disk: 2 is "no signature"
		volumeLabel  bool // the disk already holds the nvke-data file system
		volumeIsUp   bool // the data volume is already mounted
		earlierOwner bool // the volume holds data of another csc-host
		kubeletBound bool // /var/lib/kubelet is already a mount
	}
	run := func(t *testing.T, s setup) (root string, out []byte, err error) {
		root = t.TempDir()
		state, stubs := filepath.Join(root, "state"), filepath.Join(root, "stubs")
		// The guest's paths, under root.
		body := strings.NewReplacer("/var/lib/", root+"/var/lib/", "/etc/", root+"/etc/").Replace(guest)
		write(filepath.Join(root, "guest.sh"), body, 0o755)
		write(filepath.Join(root, "etc/machine-id"), "0123456789abcdef0123456789abcdef\n", 0o644)
		write(filepath.Join(root, "etc/fstab"), "", 0o644)
		if err := os.MkdirAll(state, 0o755); err != nil {
			t.Fatal(err)
		}
		mounted := func(path string) string { return filepath.Join(state, strings.ReplaceAll(path, "/", "_")) }
		if s.volumeLabel {
			write(filepath.Join(state, "label"), "nvke-data", 0o644)
		}
		if s.volumeIsUp {
			write(mounted(root+"/var/lib/nvke-data"), "", 0o644)
		}
		if s.earlierOwner {
			write(filepath.Join(root, "var/lib/nvke-data/.dsx-machine-id"), "ffffffffffffffffffffffffffffffff\n", 0o644)
			for _, dir := range []string{"containerd", "kubelet", "etcd"} {
				write(filepath.Join(root, "var/lib/nvke-data", dir, "data"), "old", 0o644)
			}
		}
		if s.kubeletBound {
			write(mounted(root+"/var/lib/kubelet"), "", 0o644)
		}
		key := `"$(printf %s "$1" | tr / _)"`
		stub := func(name, body string) { write(filepath.Join(stubs, name), "#!/bin/bash\n"+body+"\n", 0o755) }
		stub("findmnt", `case "$*" in
  "-no SOURCE /") echo /dev/mapper/root ;;
  -no\ SOURCE,TARGET*) echo "/dev/nvme1n1 $3" ;;
  *) shift $(($# - 1)); [[ -f "`+state+`/"`+key+` ]] ;;
esac`)
		stub("lsblk", `case "$*" in
  "-srno NAME,TYPE /dev/mapper/root") printf 'root lvm\nnvme0n1p3 part\nnvme0n1 disk\n' ;;
  "-bdno NAME,SIZE,TYPE,LABEL") printf 'nvme0n1 300000000000 disk\nnvme1n1 214748364800 disk\nvda 1048576 disk cidata\n' ;;
  "-no NAME /dev/nvme1n1") echo nvme1n1 ;;
  *) echo "unexpected lsblk $*" >&2; exit 1 ;;
esac`)
		stub("blkid", `if [[ $1 == -p ]]; then
  [[ ${@: -2:1} == TYPE && -f `+state+`/label ]] && { echo ext4; exit 0; }
  exit `+fmt.Sprint(s.blkidExit)+`
fi
cat `+state+`/label 2>/dev/null`)
		stub("mkfs.ext4", `echo "$*" >>`+state+`/mkfs; echo nvke-data >`+state+`/label`)
		stub("mount", `shift $(($# - 1)); : >"`+state+`/"`+key)
		for _, name := range []string{"chown", "systemctl", "df"} {
			stub(name, "exit 0")
		}
		command := exec.Command(bash, filepath.Join(root, "guest.sh"))
		command.Env = []string{"PATH=" + stubs + ":" + os.Getenv("PATH")}
		out, err = command.CombinedOutput()
		return root, out, err
	}
	formatted := func(root string) bool { _, err := os.Stat(filepath.Join(root, "state/mkfs")); return err == nil }

	t.Run("blank disk", func(t *testing.T) {
		root, out, err := run(t, setup{blkidExit: 2})
		if err != nil || !formatted(root) {
			t.Fatalf("a blank data disk was not formatted and mounted: %v\n%s", err, out)
		}
		for _, dir := range []string{"containerd", "kubelet", "etcd"} {
			if _, err := os.Stat(filepath.Join(root, "var/lib/nvke-data", dir)); err != nil {
				t.Errorf("%s is not on the data volume: %v", dir, err)
			}
		}
	})
	t.Run("probe error", func(t *testing.T) {
		root, out, err := run(t, setup{blkidExit: 4})
		if err == nil || formatted(root) || !strings.Contains(string(out), "cannot probe /dev/nvme1n1 (blkid exit 4)") {
			t.Fatalf("a disk that blkid could not probe was formatted or accepted: %v\n%s", err, out)
		}
	})
	t.Run("earlier csc-host with a bound directory", func(t *testing.T) {
		root, out, err := run(t, setup{volumeLabel: true, volumeIsUp: true, earlierOwner: true, kubeletBound: true})
		if err == nil || !strings.Contains(string(out), "is mounted from a volume of another machine") {
			t.Fatalf("a bound directory with another owner's data was accepted: %v\n%s", err, out)
		}
		for _, dir := range []string{"containerd", "kubelet", "etcd"} {
			if _, err := os.Stat(filepath.Join(root, "var/lib/nvke-data", dir, "data")); err != nil {
				t.Errorf("the refusal removed %s: %v", dir, err)
			}
		}
	})
	t.Run("earlier csc-host", func(t *testing.T) {
		root, out, err := run(t, setup{volumeLabel: true, volumeIsUp: true, earlierOwner: true})
		if err != nil || formatted(root) {
			t.Fatalf("the volume of an earlier csc-host was not reused: %v\n%s", err, out)
		}
		for _, dir := range []string{"containerd", "kubelet", "etcd"} {
			if _, err := os.Stat(filepath.Join(root, "var/lib/nvke-data", dir, "data")); err == nil {
				t.Errorf("the earlier csc-host's %s data is still on the volume", dir)
			}
		}
	})
}

// import-vmctl-images.sh imports nothing when the resolved list's nvke entry is invalid: the node, BMC and DPU images
// before it are not imported on their own.
func TestImportVmctlImagesRejectsABadNVKEEntry(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable")
	}
	dir := t.TempDir()
	script, err := assets.ReadFile("assets/site/import-vmctl-images.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "import.sh"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	// One valid artifact: a tar of an image archive and an SSH host public key.
	content := filepath.Join(dir, "content")
	if err := os.MkdirAll(content, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"image.tar.gz": "image", "ssh_host_ed25519_key.pub": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBase64Key test\n"} {
		if err := os.WriteFile(filepath.Join(content, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	artifact := filepath.Join(dir, "artifact.tar")
	if out, err := exec.Command("tar", "-cf", artifact, "-C", content, "image.tar.gz", "ssh_host_ed25519_key.pub").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	imports := filepath.Join(dir, "imports")
	vm := filepath.Join(dir, "vm")
	if err := os.WriteFile(vm, []byte("#!/bin/sh\necho \"$*\" >>"+imports+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	entry := func(tag string) map[string]string { return map[string]string{"tag": tag, "artifact": artifact} }
	list, err := json.Marshal(map[string]any{
		"schema": "dsx-site-vmctl-images-resolved/v1", "architecture": "arm64",
		"images": map[string]any{"node": entry("nico-local/node-arm64"), "bmc": entry("nico-local/bmc"),
			"dpu": entry("nico-local/dpu-arm64"), "nvke": entry("nvke/node-amd64")},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolved := filepath.Join(dir, "resolved.json")
	if err := os.WriteFile(resolved, list, 0o644); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(bash, filepath.Join(dir, "import.sh"))
	command.Env = append(os.Environ(), "VM_BIN="+vm, "VM_STATE_DIR="+state, "DSX_SITE_HOST_ARCH=arm64",
		"DSX_SITE_VMCTL_IMAGE_LOCK="+resolved, "DSX_DANTE_HARDWARE_DIR="+filepath.Join(dir, "hardware"))
	out, err := command.CombinedOutput()
	if err == nil {
		t.Errorf("a resolved list with a bad nvke tag was imported\n%s", out)
	}
	if made, err := os.ReadFile(imports); err == nil {
		t.Errorf("images were imported before the bad nvke entry was rejected:\n%s", made)
	}
}

// A new NVKE OS image build removes the scratch of an interrupted build, and only that.
func TestNVKEOSImageBuildRemovesStaleScratch(t *testing.T) {
	h, library := revisionHarness(t)
	for _, name := range []string{nvkeLock, "site/nvke/nvke-lock.py"} {
		writeAsset(t, filepath.Join(h.root, "assets"), name)
	}
	state := filepath.Join(h.root, "work/dsx-site/state")
	stale := filepath.Join(state, ".nvke-os-image.abc123")
	other := filepath.Join(state, ".image-build.def456")
	for _, dir := range []string{filepath.Join(stale, "nvke"), other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The build stops at its first host command; the scratch is removed before it.
	out, err := runFunctions(t, h, library, `apt-get() { return 1; }; build_nvke_os_image "$STATE/out"`,
		"DSX_SITE_CSC_HOST_OS=nvke")
	if err == nil {
		t.Fatalf("the stubbed build did not stop\n%s", out)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Errorf("the interrupted build's scratch is still there\n%s", out)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another build's scratch was removed: %v", err)
	}
}
