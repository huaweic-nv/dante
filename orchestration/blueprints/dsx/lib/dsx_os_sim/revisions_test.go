// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package dsx_os_sim

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	pinnedVmctl       = "875e656b22c99690d3af74df815bdec0f24e05fd"
	pinnedLibrary     = "37c96f48f6b4e17ce84c27d1e6f798f3f77f9533"
	pinnedInfraSim    = "9b3e6d37c06410d3756544c3df2a18e88bc13695"
	pinnedQemuBuildID = "c076efd3c4e9d068778638c8e51966411ce8c24b9084f341c23e15f23891f390"
	otherVmctl        = "238470b4dae2e52416ffab948fcaef27b1196938"
	otherLibrary      = "87b00865735ab000a77629afb03ece0ce37744ed"
	otherInfraSim     = "eab6b5a188ac1a9f967154b43b1b9ac8aa1de05a"
	otherQemuBuildID  = "abababababababababababababababababababababababababababababababab"
)

// revisionHarness runs functions of the embedded dsx-site.sh (the script without its final `main "$@"`) against
// stubbed host commands. vm reports the native QEMU build ID in VM_BUILD_ID, as `vm host setup` prints it. vmctl's
// native QEMU and Go roots are directories of the test, so the host's installed builds do not matter.
func revisionHarness(t *testing.T) (*destroyHarness, string) {
	t.Helper()
	for _, tool := range []string{"python3", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is unavailable", tool)
		}
	}
	h := newDestroyHarness(t, "exit 0\n")
	for _, name := range []string{"site/native-devices-arm64.lock.json", "site/rack-sim/stratumsim-arm64.lock.json"} {
		content, err := assets.ReadFile("assets/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(h.root, "assets", name)), 0o755); err != nil {
			t.Fatal(err)
		}
		h.write(filepath.Join(h.root, "assets", name), string(content))
	}
	for _, dir := range []string{"work/dsx-site/catalog", "work/dsx-site/source/dante-vm/build/bin"} {
		if err := os.MkdirAll(filepath.Join(h.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// sudo runs its command as the test user: after "as_operator" for as_operator, and after -n otherwise.
	h.write(filepath.Join(h.stubs, "sudo"), "#!/bin/bash\nif [[ \" $* \" == *' as_operator '* ]]; then\n"+
		"  while [[ $1 != as_operator ]]; do shift; done\n  shift\nfi\n[[ $1 == -n ]] && shift\nexec \"$@\"\n")
	h.write(filepath.Join(h.root, "work/dsx-site/source/dante-vm/build/bin/vm"),
		"#!/bin/sh\necho \"Native QEMU: /usr/local/lib/vm/qemu (build $VM_BUILD_ID)\"\n")
	script, err := os.ReadFile(filepath.Join(h.root, "assets/dsx-site.sh"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.TrimSuffix(strings.TrimRight(string(script), "\n"), `main "$@"`)
	if body == strings.TrimRight(string(script), "\n") {
		t.Fatal(`dsx-site.sh no longer ends with main "$@"`)
	}
	for name, dir := range map[string]string{"VM_NATIVE_QEMU_ROOT=/usr/local/lib/vm/qemu": "qemu", "VM_GO_ROOT=/usr/local/lib/vm/go": "go"} {
		if !strings.Contains(body, "readonly "+name+"\n") {
			t.Fatalf("dsx-site.sh no longer sets %s", name)
		}
		body = strings.Replace(body, "readonly "+name+"\n", "readonly "+strings.SplitN(name, "=", 2)[0]+"="+filepath.Join(h.root, dir)+"\n", 1)
	}
	library := filepath.Join(h.root, "assets/dsx-site-functions.sh")
	h.write(library, body)
	return h, library
}

// runFunctions sources the dsx-site.sh functions and runs snippet with the harness environment and env.
func runFunctions(t *testing.T, h *destroyHarness, library, snippet string, env ...string) (string, error) {
	t.Helper()
	command := exec.Command("bash", "-c", "set -euo pipefail; source \"$1\"\n"+snippet, "test", library)
	command.Env = append([]string{
		"PATH=" + h.stubs + ":" + os.Getenv("PATH"),
		"DSX_SITE_WORK_DIR=" + filepath.Join(h.root, "work"), "DSX_SITE_INPUTS_DIR=" + filepath.Join(h.root, "inputs"),
		"DSX_SITE_ASSETS_DIR=" + filepath.Join(h.root, "assets"), "DSX_SITE_ASSETS_SHA256=abc",
		"DSX_SITE_OPERATOR=operator",
	}, env...)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	return output.String(), err
}

// The revision settings select what each source stage fetches: the commits the VM source is built from, and the
// catalog tags of the VM source, the native-device inputs and the InfraSim image. A pin keeps its tag, also when a
// setting names it; another commit is named in full, so commits with the same prefix never share a tag.
func TestSourceRevisionsSelectCommitsAndCatalogTags(t *testing.T) {
	// Each catalog lookup prints its name, tag and build arguments, then ends its subshell.
	const snippet = `catalog_get() { printf 'catalog %s %s %s\n' "$1" "$2" "${*:4}"; exit 0; }
( stage_source )
( stage_native_devices )
( fetch_native_input mlx5OptionRom "$STATE/rom" )
( fetch_native_input rshimLoader "$STATE/loader" )
( load_stratumsim "$ASSETS/rack-sim/stratumsim-arm64.lock.json" InfraSim )
# build_vm_source hands its commits to build-vm-source.sh.
build_vm_source "$STATE/vm-source.tar.gz"
cat "$STATE/vm-source-arguments"
`
	samePrefix := otherVmctl[:12] + strings.Repeat("0", 28)
	for _, test := range []struct {
		name                       string
		env                        []string
		vmctl, library             string // the commits given to build-vm-source.sh
		vmctlTag, libraryTag, qemu string
		infraSim, infraSimImage    string
	}{
		{"empty settings keep the pins", nil, pinnedVmctl, pinnedLibrary, "875e656b22c9", "37c96f48f6b4", pinnedQemuBuildID,
			pinnedInfraSim, "localhost/stratumsim:9b3e6d37"},
		{"settings that name the pins keep the pins' tags",
			[]string{"DSX_SITE_VMCTL_REVISION=" + pinnedVmctl, "DSX_SITE_VMCTL_LIBRARY_REVISION=" + pinnedLibrary,
				"DSX_SITE_INFRASIM_COMMIT=" + pinnedInfraSim},
			pinnedVmctl, pinnedLibrary, "875e656b22c9", "37c96f48f6b4", pinnedQemuBuildID, pinnedInfraSim, "localhost/stratumsim:9b3e6d37"},
		{"vmctl only", []string{"DSX_SITE_VMCTL_REVISION=" + otherVmctl},
			otherVmctl, pinnedLibrary, otherVmctl, "37c96f48f6b4", otherQemuBuildID, pinnedInfraSim, "localhost/stratumsim:9b3e6d37"},
		{"vmctl with the prefix of another commit", []string{"DSX_SITE_VMCTL_REVISION=" + samePrefix},
			samePrefix, pinnedLibrary, samePrefix, "37c96f48f6b4", otherQemuBuildID, pinnedInfraSim, "localhost/stratumsim:9b3e6d37"},
		{"vmctl-library only", []string{"DSX_SITE_VMCTL_LIBRARY_REVISION=" + otherLibrary},
			pinnedVmctl, otherLibrary, "875e656b22c9", otherLibrary, pinnedQemuBuildID, pinnedInfraSim, "localhost/stratumsim:9b3e6d37"},
		{"all settings",
			[]string{"DSX_SITE_VMCTL_REVISION=" + otherVmctl, "DSX_SITE_VMCTL_LIBRARY_REVISION=" + otherLibrary,
				"DSX_SITE_INFRASIM_COMMIT=" + otherInfraSim},
			otherVmctl, otherLibrary, otherVmctl, otherLibrary, otherQemuBuildID, otherInfraSim, "localhost/stratumsim:" + otherInfraSim},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, library := revisionHarness(t)
			// git clone makes the clone directory and names its origin in it; build-vm-source.sh records the origins of
			// the clones it gets and the commits.
			h.write(filepath.Join(h.stubs, "git"), "#!/bin/bash\n[[ $1 == clone ]] && mkdir -p \"$4\" && echo \"$3\" >\"$4/origin\"\nexit 0\n")
			h.write(filepath.Join(h.root, "assets/site/build-vm-source.sh"),
				"printf 'build-vm-source %s %s %s %s %s %s\\n' \"$(<\"$1/origin\")\" \"$2\" \"$(<\"$3/origin\")\" \"$4\" "+
					"\"$VM_SOURCE_VMCTL_FROM\" \"$VM_SOURCE_LIBRARY_FROM\" >\"$(dirname \"$5\")/vm-source-arguments\"\ntouch \"$5\"\n")
			h.write(filepath.Join(h.stubs, "podman"), "#!/bin/sh\nexit 1\n")
			// The vm of another vmctl commit reports another native QEMU build.
			out, err := runFunctions(t, h, library, snippet, append([]string{"VM_BUILD_ID=" + test.qemu}, test.env...)...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range []string{
				"catalog vm-source vmctl-" + test.vmctlTag + "-library-" + test.libraryTag + " build_vm_source",
				"catalog native-nativeQemu " + test.qemu + " build_native_qemu",
				"catalog native-mlx5OptionRom vmctl-library-" + test.libraryTag + " build_mlx5_rom",
				"catalog native-rshimLoader vmctl-library-" + test.libraryTag + " build_rshim_loader",
				"catalog stratumsim " + test.infraSim + " build_stratumsim " + test.infraSim + " " + test.infraSimImage,
				"build-vm-source https://github.com/NVIDIA/vmctl.git " + test.vmctl + " https://github.com/NVIDIA/vmctl-library.git " +
					test.library + " " + from(test.vmctl, pinnedVmctl, "vmctl_revision") + " " +
					from(test.library, pinnedLibrary, "vmctl_library_revision"),
			} {
				if !strings.Contains(out, want+"\n") {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

// from is the source that VM-SOURCE.md names for a commit: main for the pin, the setting otherwise.
func from(commit, pin, setting string) string {
	if commit == pin {
		return "main"
	}
	return setting
}

// build_stratumsim fetches the commit it builds and names the builder image after it: by 12 characters for the
// lock's build, as before, and in full for an infrasim_commit build.
func TestInfraSimBuildFetchesTheSelectedCommit(t *testing.T) {
	for _, test := range []struct {
		name, commit, builder string
		env                   []string
	}{
		{"lock", pinnedInfraSim, pinnedInfraSim[:12], nil},
		{"infrasim_commit", otherInfraSim, otherInfraSim, []string{"DSX_SITE_INFRASIM_COMMIT=" + otherInfraSim}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, library := revisionHarness(t)
			calls := filepath.Join(h.root, "calls")
			// git and podman record their calls. git keeps the fetched commit and reports it as HEAD after the checkout
			// of FETCH_HEAD; the builder build fails.
			state := filepath.Join(h.root, "git-")
			h.write(filepath.Join(h.stubs, "git"), "#!/bin/bash\necho \"git $*\" >>"+calls+"\ncase $* in\n"+
				"  *'fetch -q --depth 1 origin '*) echo \"${@: -1}\" >"+state+"fetched ;;\n"+
				"  *'checkout -q --detach FETCH_HEAD') cp "+state+"fetched "+state+"head; touch Dockerfile.infrasim-rust-builder ;;\n"+
				"  *'rev-parse HEAD') cat "+state+"head 2>/dev/null ;;\nesac\nexit 0\n")
			h.write(filepath.Join(h.stubs, "podman"), "#!/bin/bash\necho \"podman $*\" >>"+calls+"\nexit 1\n")
			// The test user cannot hand files to another user.
			install, err := exec.LookPath("install")
			if err != nil {
				t.Skip("install is unavailable")
			}
			h.write(filepath.Join(h.stubs, "install"), "#!/bin/bash\nargs=()\nwhile (($#)); do\n"+
				"  case $1 in -o|-g) shift 2 ;; *) args+=(\"$1\"); shift ;; esac\ndone\nexec "+install+" \"${args[@]}\"\n")
			h.write(filepath.Join(h.stubs, "chown"), "#!/bin/sh\nexit 0\n")
			out, err := runFunctions(t, h, library, `load_stratumsim "$ASSETS/rack-sim/stratumsim-arm64.lock.json" InfraSim`,
				append([]string{"DSX_SITE_STRATUM_REPOSITORY=https://git.example.com/stratum.git"}, test.env...)...)
			if err == nil || !strings.Contains(out, "the builder image did not build") {
				t.Fatalf("load_stratumsim did not reach the builder build: %v\n%s", err, out)
			}
			recorded, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"fetch -q --depth 1 origin " + test.commit + "\n",
				"-t localhost/stratumsim-rust-builder:" + test.builder + " "} {
				if !strings.Contains(string(recorded), want) {
					t.Errorf("no call with %q:\n%s", want, recorded)
				}
			}
		})
	}
}

// The InfraSim source names its builder Dockerfile, the Dockerfile's revision argument and the Bazel image targets
// after itself: stratumsim before InfraSim's rename, infrasim after it. build_stratumsim uses the names of the checkout
// and fails before any build when the checkout has neither builder Dockerfile.
func TestInfraSimBuildUsesTheSourceNames(t *testing.T) {
	for _, test := range []struct {
		name, dockerfile string
		want             []string
		fails            string
	}{
		{"stratumsim", "Dockerfile.stratumsim-rust-builder", []string{
			"/source/Dockerfile.stratumsim-rust-builder ", "--build-arg STRATUMSIM_BUILDER_REVISION=" + otherInfraSim + " ",
			"//bazel/images:stratumsim_image_oci_tarball_linux_arm64\n",
			"bazel-bin/bazel/images/stratumsim_image_load_linux_arm64/tarball.tar "}, "the Bazel build failed"},
		{"infrasim", "Dockerfile.infrasim-rust-builder", []string{
			"/source/Dockerfile.infrasim-rust-builder ", "--build-arg INFRASIM_BUILDER_REVISION=" + otherInfraSim + " ",
			"//bazel/images:infrasim_image_oci_tarball_linux_arm64\n",
			"bazel-bin/bazel/images/infrasim_image_load_linux_arm64/tarball.tar "}, "the Bazel build failed"},
		{"neither", "", nil, "has no Dockerfile.infrasim-rust-builder or Dockerfile.stratumsim-rust-builder"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := exec.LookPath("tar"); err != nil {
				t.Skip("tar is unavailable")
			}
			h, library := revisionHarness(t)
			calls := filepath.Join(h.root, "calls")
			state := filepath.Join(h.root, "git-")
			checkout := "cp " + state + "fetched " + state + "head"
			if test.dockerfile != "" {
				checkout += "; echo 'FROM scratch' >" + test.dockerfile
			}
			h.write(filepath.Join(h.stubs, "git"), "#!/bin/bash\ncase $* in\n"+
				"  *'fetch -q --depth 1 origin '*) echo \"${@: -1}\" >"+state+"fetched ;;\n"+
				"  *'checkout -q --detach FETCH_HEAD') "+checkout+" ;;\n"+
				"  *'rev-parse HEAD') cat "+state+"head 2>/dev/null ;;\nesac\nexit 0\n")
			// The builder image builds; the Bazel run, the next step, fails after its call is recorded.
			h.write(filepath.Join(h.stubs, "podman"), "#!/bin/bash\necho \"podman $*\" >>"+calls+"\n"+
				"case $1 in image) exit 1 ;; build) exit 0 ;; esac\nexit 1\n")
			install, err := exec.LookPath("install")
			if err != nil {
				t.Skip("install is unavailable")
			}
			h.write(filepath.Join(h.stubs, "install"), "#!/bin/bash\nargs=()\nwhile (($#)); do\n"+
				"  case $1 in -o|-g) shift 2 ;; *) args+=(\"$1\"); shift ;; esac\ndone\nexec "+install+" \"${args[@]}\"\n")
			h.write(filepath.Join(h.stubs, "chown"), "#!/bin/sh\nexit 0\n")
			out, err := runFunctions(t, h, library, `load_stratumsim "$ASSETS/rack-sim/stratumsim-arm64.lock.json" InfraSim`,
				"DSX_SITE_STRATUM_REPOSITORY=https://git.example.com/stratum.git", "DSX_SITE_INFRASIM_COMMIT="+otherInfraSim)
			if err == nil || !strings.Contains(out, test.fails) {
				t.Fatalf("load_stratumsim did not stop with %q: %v\n%s", test.fails, err, out)
			}
			recorded, _ := os.ReadFile(calls)
			if test.dockerfile == "" && len(recorded) > 0 {
				t.Errorf("podman ran without a builder Dockerfile:\n%s", recorded)
			}
			for _, want := range test.want {
				if !strings.Contains(string(recorded), want) {
					t.Errorf("no call with %q:\n%s", want, recorded)
				}
			}
		})
	}
}

// The digest-keyed stage markers belong to one VM source. Before a stage other than health and destroy, a run with
// other vmctl or vmctl-library commits than the previous run (the pins, without a record) removes them, for every
// digest, and the bring-up completion, also on a return to an earlier commit. InfraSim markers name their commit and
// stay.
func TestVMSourceChangeRunsTheStagesAgain(t *testing.T) {
	h, library := revisionHarness(t)
	// Every digest-keyed marker family, for this digest (abc) and another one (def) that a later run would reuse.
	staged := []string{"bringup-complete"}
	for _, family := range []string{"source", "dante-hardware", "runtime", "bmc-image", "dante-topology-images", "topology"} {
		staged = append(staged, family+"-abc", family+"-def")
	}
	infraSim := "stratumsim-" + pinnedInfraSim + "-" + strings.Repeat("1", 64)
	vmctl := "DSX_SITE_VMCTL_REVISION="
	for step, test := range []struct {
		stage string
		env   []string
		keep  bool
	}{
		{"source", nil, true}, // a host that ran the pins before the record existed
		{"source", nil, true},
		{"source", []string{vmctl + otherVmctl}, false},
		{"source", []string{vmctl + otherVmctl}, true},
		{"health", nil, true}, // health and destroy act on what is deployed
		{"destroy", nil, true},
		{"source", []string{vmctl + strings.Repeat("1", 40)}, false},
		{"source", []string{vmctl + strings.Repeat("1", 40), "DSX_SITE_VMCTL_LIBRARY_REVISION=" + otherLibrary}, false},
		{"source", nil, false}, // back to the pins
		{"source", []string{"DSX_SITE_INFRASIM_COMMIT=" + otherInfraSim}, true},
	} {
		for _, marker := range append(staged, infraSim) {
			h.write(filepath.Join(h.root, "work/dsx-site/markers", marker), "")
		}
		// main runs the stage after the VM source check; the stages themselves do nothing here.
		snippet := "stage_source() { :; }; stage_health() { :; }; stage_destroy() { :; }; main " + test.stage
		if out, err := runFunctions(t, h, library, snippet, test.env...); err != nil {
			t.Fatalf("step %d: %v\n%s", step, err, out)
		}
		for _, marker := range staged {
			if h.exists("markers/"+marker) != test.keep {
				t.Errorf("step %d %s %v: marker %s kept = %t, want %t", step, test.stage, test.env, marker, !test.keep, test.keep)
			}
		}
		if !h.exists("markers/" + infraSim) {
			t.Errorf("step %d %s %v: removed the InfraSim marker", step, test.stage, test.env)
		}
	}
	// While guests of the previous VM source run, a run with other commits stops before any stage and keeps the markers.
	h.qemu(h.state)
	out, err := runFunctions(t, h, library, "stage_source() { echo source ran; }; main source", vmctl+otherVmctl)
	if err == nil || !strings.Contains(out, "run destroy-dsx-site before this deploy") || strings.Contains(out, "source ran") {
		t.Errorf("a VM source change with running guests did not stop: %v\n%s", err, out)
	}
	if !h.exists("markers/source-abc") {
		t.Error("a refused VM source change removed the markers")
	}
}

// The BMC image embeds the vmctl BMC shim, so its catalog tag changes with each vmctl and vmctl-library commit.
func TestBMCImageTagFollowsVmctlRevisions(t *testing.T) {
	h, library := revisionHarness(t)
	for _, name := range []string{"assets/site/build-vmctl-images.sh", "assets/site/create-vmctl-image-artifact.py",
		"assets/site/vm-nico-node-bootstrap.service", "assets/site/ubuntu-bmc.packages", "assets/site/build-dante-bmc-image.sh",
		"assets/site/build-bmc-image-guest.sh",
		"assets/site/vm-nico-bmc-reset-network.conf",
		"work/dsx-site/source/dante-nico-vm/nico-local/bmc/reset-network.sh",
		"work/dsx-site/source/dante-nico-vm/nico-local/bmc/vm-bmc-reset-network.service",
		"work/dsx-site/source/dante-nico-vm/nico-local/bmc/run-bmc.sh", "work/dsx-site/source/dante-nico-vm/nico-local/bmc/first-boot.sh",
		"work/dsx-site/source/dante-nico-vm/nico-local/bmc/vm-nico-bmc.service", "work/dsx-site/source/dante-nico-vm/nico-local/bmc-mock/adapter"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(h.root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		h.write(filepath.Join(h.root, name), name)
	}
	tags := map[string]string{}
	for _, env := range [][]string{
		nil,
		{"DSX_SITE_VMCTL_REVISION=" + otherVmctl},
		{"DSX_SITE_VMCTL_LIBRARY_REVISION=" + otherLibrary},
		{"DSX_SITE_VMCTL_REVISION=" + otherVmctl, "DSX_SITE_VMCTL_LIBRARY_REVISION=" + otherLibrary},
		// Commits that share the 12-character prefix of another commit.
		{"DSX_SITE_VMCTL_REVISION=" + otherVmctl[:12] + strings.Repeat("0", 28)},
		{"DSX_SITE_VMCTL_LIBRARY_REVISION=" + otherLibrary[:12] + strings.Repeat("0", 28)},
	} {
		out, err := runFunctions(t, h, library, "vmctl_image_tag bmc", env...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", env, err, out)
		}
		tag := strings.TrimSpace(out)
		if previous, ok := tags[tag]; ok {
			t.Errorf("%v and %s give the same BMC image tag %s", env, previous, tag)
		}
		tags[tag] = strings.Join(env, " ")
	}
	// The default tag of these inputs; settings that name the pins give it too. It moved from
	// 5cf7be94eeb1d4831cdafad881b7b784 when the image gained the factory reset network service's three files as
	// inputs: every site's BMC image is a new image with them.
	const defaultTag = "ba63eefd7c3818de42e338f1b76e8722"
	for _, env := range [][]string{nil, {"DSX_SITE_VMCTL_REVISION=" + pinnedVmctl, "DSX_SITE_VMCTL_LIBRARY_REVISION=" + pinnedLibrary}} {
		if out, err := runFunctions(t, h, library, "vmctl_image_tag bmc", env...); err != nil || strings.TrimSpace(out) != defaultTag {
			t.Errorf("%v: BMC image tag %q, want %s: %v", env, strings.TrimSpace(out), defaultTag, err)
		}
	}
}

// The lock's native QEMU build belongs to the pinned vmctl: another build of the pinned vmctl is refused, and a
// vmctl_revision setting fetches the build that its vmctl reports.
func TestNativeQemuBuildFollowsVmctlRevision(t *testing.T) {
	h, library := revisionHarness(t)
	build := otherQemuBuildID
	out, err := runFunctions(t, h, library, "stage_native_devices", "VM_BUILD_ID="+build)
	if err == nil || !strings.Contains(out, "does not match this vmctl's build") {
		t.Errorf("stage_native_devices accepted another build of the pinned vmctl: %v\n%s", err, out)
	}
	out, err = runFunctions(t, h, library, `catalog_get() { printf 'catalog %s %s\n' "$1" "$2"; exit 0; }
stage_native_devices`, "VM_BUILD_ID="+build, "DSX_SITE_VMCTL_REVISION="+otherVmctl)
	if err != nil || !strings.Contains(out, "catalog native-nativeQemu "+build+"\n") {
		t.Errorf("stage_native_devices did not fetch the build of vmctl_revision: %v\n%s", err, out)
	}
	// An installed build is used as it is: the stage goes on to the mlx5 option ROM without fetching a native QEMU.
	if err := os.MkdirAll(filepath.Join(h.root, "qemu", build), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err = runFunctions(t, h, library, `catalog_get() { printf 'catalog %s %s\n' "$1" "$2"; exit 0; }
mkdir -p "$VM_GO_ROOT/$GO_VERSION"
stage_native_devices`, "VM_BUILD_ID="+build, "DSX_SITE_VMCTL_REVISION="+otherVmctl)
	if err != nil || strings.Contains(out, "catalog native-nativeQemu") || !strings.Contains(out, "catalog native-mlx5OptionRom ") {
		t.Errorf("stage_native_devices did not use the installed build %s: %v\n%s", build, err, out)
	}
}

// An InfraSim build from infrasim_commit has no reference archive or image ID; its load reports no difference from
// the lock. The lock's own build still reports one.
func TestInfraSimCommitSkipsTheReferenceComparison(t *testing.T) {
	for name, test := range map[string]struct {
		env           []string
		image, marker string
		logs          bool
	}{
		"lock": {nil, "localhost/stratumsim:9b3e6d37",
			"stratumsim-" + pinnedInfraSim + "-7d17e10786a21ddf9f17f6aebb558fe48520d1d3e15bff75eb40d7906b7d8bde", true},
		"infrasim_commit": {[]string{"DSX_SITE_INFRASIM_COMMIT=" + otherInfraSim}, "localhost/stratumsim:" + otherInfraSim,
			"stratumsim-" + otherInfraSim, false},
		// The lock's commit as a setting is the lock's build: the same image name and the same checks.
		"infrasim_commit of the lock": {[]string{"DSX_SITE_INFRASIM_COMMIT=" + pinnedInfraSim}, "localhost/stratumsim:9b3e6d37",
			"stratumsim-" + pinnedInfraSim + "-7d17e10786a21ddf9f17f6aebb558fe48520d1d3e15bff75eb40d7906b7d8bde", true},
	} {
		t.Run(name, func(t *testing.T) {
			h, library := revisionHarness(t)
			// The archive provides only the expected image; its ID is not the reference ID.
			h.write(filepath.Join(h.stubs, "podman"), "#!/bin/bash\nflag="+filepath.Join(h.root, "loaded")+"\n"+
				"case $1 in\n  load) touch \"$flag\" ;;\n"+
				"  image) if [[ $2 == exists ]]; then [[ -f $flag && $3 == "+test.image+" ]]; exit; fi; echo "+
				strings.Repeat("f", 64)+" ;;\nesac\n")
			out, err := runFunctions(t, h, library, `catalog_get() { printf 'archive\n' >"$3"; }
load_stratumsim "$ASSETS/rack-sim/stratumsim-arm64.lock.json" InfraSim`, test.env...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if lines := strings.Split(strings.TrimSpace(out), "\n"); lines[len(lines)-1] != test.image {
				t.Errorf("load_stratumsim did not return %s:\n%s", test.image, out)
			}
			for _, message := range []string{"archive differs from the dsx-site reference", "image ID differs from the dsx-site reference"} {
				if logged := strings.Contains(out, message); logged != test.logs {
					t.Errorf("%q logged = %t, want %t:\n%s", message, logged, test.logs, out)
				}
			}
			if !h.exists("markers/" + test.marker) {
				t.Errorf("no marker %s", test.marker)
			}
		})
	}
}

// The catalog tag of an InfraSim archive names the commit, not the image name. An archive of infrasim_commit that names
// its image by the short tag, as main publishes it for a lock of that commit, loads under the full-commit name.
func TestInfraSimLoadTagsTheLoadedImage(t *testing.T) {
	expected := "localhost/stratumsim:" + otherInfraSim
	for name, test := range map[string]struct {
		loaded string
		tagged bool
	}{
		"short name":    {"localhost/stratumsim:" + otherInfraSim[:8], true},
		"expected name": {expected, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, library := revisionHarness(t)
			names, calls := filepath.Join(h.root, "names"), filepath.Join(h.root, "podman-calls")
			// podman load reports the image the archive provides; podman tag adds a name.
			h.write(filepath.Join(h.stubs, "podman"), "#!/bin/bash\necho \"podman $*\" >>"+calls+"\n"+
				"case $1 in\n  load) echo 'Loaded image: "+test.loaded+"'; echo "+test.loaded+" >>"+names+" ;;\n"+
				"  tag) echo \"$3\" >>"+names+" ;;\n"+
				"  image) if [[ $2 == exists ]]; then grep -qxF -- \"$3\" "+names+" 2>/dev/null; exit; fi; echo "+
				strings.Repeat("f", 64)+" ;;\nesac\n")
			out, err := runFunctions(t, h, library, `catalog_get() { printf 'archive\n' >"$3"; }
load_stratumsim "$ASSETS/rack-sim/stratumsim-arm64.lock.json" InfraSim`, "DSX_SITE_INFRASIM_COMMIT="+otherInfraSim)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if lines := strings.Split(strings.TrimSpace(out), "\n"); lines[len(lines)-1] != expected {
				t.Errorf("load_stratumsim did not return %s:\n%s", expected, out)
			}
			recorded, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if tagged := strings.Contains(string(recorded), "podman tag "+test.loaded+" "+expected+"\n"); tagged != test.tagged {
				t.Errorf("podman tag %s %s = %t, want %t:\n%s", test.loaded, expected, tagged, test.tagged, recorded)
			}
			if !h.exists("markers/stratumsim-" + otherInfraSim) {
				t.Errorf("no marker stratumsim-%s", otherInfraSim)
			}
		})
	}
}

// The VM source is not patched: the source stage accepts a vmctl commit with the BMC shim forms of vmctl #330 and
// stops on a vmctl commit without them.
func TestSourceStageRequiresVmctl330(t *testing.T) {
	for name, test := range map[string]struct {
		client   string
		accepted bool
	}{
		"with #330":   {"\"boot-once-network\"\nif remaining[0] == \"update-device\" {}\n", true},
		"before #330": {"\"boot-once-network\"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			h, library := revisionHarness(t)
			// A VM source with every feature that the stage checks; git records the patch commands.
			tree := filepath.Join(h.root, "vm-source")
			for name, content := range map[string]string{
				"go.mod":               "module github.com/NVIDIA/vmctl\n",
				"devices/rshim/go.mod": "module github.com/NVIDIA/vmctl-library/devices/rshim\n",
				"library/bmc/shims/virsh/internal/client.go":  test.client,
				"internal/domain/machine.go":                  "NetbootProtocolHTTP\n",
				"internal/clients/qemu/tpm.go":                "func manufactureTPM() {}\n",
				"internal/cli/stack.go":                       "func (c *CLI) stackIdentity() {}\n",
				"library/bmc/shims/virsh/internal/restart.go": "VM_BMC_GRACEFUL_RESTART_FORCE_AFTER\n",
				"VM-SOURCE.md":                                "- vmctl `" + otherVmctl + "` (vmctl_revision)\n",
			} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				h.write(filepath.Join(tree, name), content)
			}
			calls := filepath.Join(h.root, "git-calls")
			h.write(filepath.Join(h.stubs, "git"), "#!/bin/bash\necho \"git $*\" >>"+calls+"\n")
			h.write(filepath.Join(h.stubs, "chown"), "#!/bin/sh\n")
			out, err := runFunctions(t, h, library, `catalog_get() { tar -czf "$3" -C "$VM_SOURCE_TREE" .; }
mkdir -p "$DANTE_HARDWARE/nico-local/bmc" && install -m 0755 /dev/null "$DANTE_HARDWARE/nico-local/bmc/run-bmc.sh"
touch "$MARKERS/dante-hardware-$PAYLOAD_SHA256"
stage_source`, "VM_SOURCE_TREE="+tree, "DSX_SITE_VMCTL_REVISION="+otherVmctl)
			if !test.accepted {
				if err == nil || !strings.Contains(out, "VM source of vmctl_revision predates vmctl #330") {
					t.Errorf("the stage accepted a vmctl commit without #330: %v\n%s", err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if recorded, _ := os.ReadFile(calls); strings.Contains(string(recorded), "apply ") {
				t.Errorf("the stage patched the VM source:\n%s\n%s", recorded, out)
			}
			if strings.Contains(out, "digest differs from the dsx-site reference") {
				t.Errorf("the VM source of vmctl_revision was compared with the pins' reference:\n%s", out)
			}
			if !strings.Contains(out, "staged the VM source of vmctl_revision (vmctl "+otherVmctl[:12]+")") {
				t.Errorf("the stage did not name vmctl_revision:\n%s", out)
			}
		})
	}
}

// The native-device reference digests are the ones of the pins' builds. A build from another vmctl or vmctl-library
// commit is not compared with them; a build of the pins still is.
func TestNativeInputsSkipTheReferenceForOtherCommits(t *testing.T) {
	library := "DSX_SITE_VMCTL_LIBRARY_REVISION="
	for name, test := range map[string]struct {
		env      []string
		compared map[string]bool
	}{
		"pins":                   {nil, map[string]bool{"nativeQemu": true, "mlx5OptionRom": true, "rshimLoader": true}},
		"pins as settings":       {[]string{"DSX_SITE_VMCTL_REVISION=" + pinnedVmctl, library + pinnedLibrary}, map[string]bool{"nativeQemu": true, "mlx5OptionRom": true, "rshimLoader": true}},
		"vmctl_revision":         {[]string{"DSX_SITE_VMCTL_REVISION=" + otherVmctl}, map[string]bool{"nativeQemu": false, "mlx5OptionRom": true, "rshimLoader": true}},
		"vmctl_library_revision": {[]string{library + otherLibrary}, map[string]bool{"nativeQemu": true, "mlx5OptionRom": false, "rshimLoader": false}},
	} {
		t.Run(name, func(t *testing.T) {
			h, functions := revisionHarness(t)
			for key, compared := range test.compared {
				out, err := runFunctions(t, h, functions, `catalog_get() { printf 'build\n' >"$3"; }
fetch_native_input `+key+` "$CATALOG/input" `+pinnedQemuBuildID, test.env...)
				if err != nil {
					t.Fatalf("%s: %v\n%s", key, err, out)
				}
				if logged := strings.Contains(out, key+" digest differs from the dsx-site reference"); logged != compared {
					t.Errorf("%s compared = %t, want %t:\n%s", key, logged, compared, out)
				}
			}
		})
	}
}

// dsx-site.sh refuses a revision setting that is not a full commit SHA before it does anything.
func TestSourceRevisionsMustBeFullCommits(t *testing.T) {
	h := newDestroyHarness(t, "exit 0\n")
	for name, env := range map[string]string{
		"branch":              "DSX_SITE_VMCTL_REVISION=main",
		"abbreviated":         "DSX_SITE_VMCTL_LIBRARY_REVISION=37c96f48",
		"upper case":          "DSX_SITE_INFRASIM_COMMIT=" + strings.ToUpper(otherInfraSim),
		"shell metacharacter": "DSX_SITE_INFRASIM_COMMIT=" + otherInfraSim[:39] + ";",
		"41 characters":       "DSX_SITE_VMCTL_REVISION=" + otherVmctl + "0",
		"trailing newline":    "DSX_SITE_VMCTL_LIBRARY_REVISION=" + otherLibrary + "\n",
	} {
		command := exec.Command("bash", filepath.Join(h.root, "assets/dsx-site.sh"), "source")
		command.Env = []string{
			"PATH=" + h.stubs + ":" + os.Getenv("PATH"),
			"DSX_SITE_WORK_DIR=" + filepath.Join(h.root, "work"), "DSX_SITE_INPUTS_DIR=" + filepath.Join(h.root, "inputs"),
			"DSX_SITE_ASSETS_DIR=" + filepath.Join(h.root, "assets"), "DSX_SITE_ASSETS_SHA256=abc",
			"DSX_SITE_OPERATOR=operator", env,
		}
		out, err := command.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "must be empty or a full 40-character commit SHA") {
			t.Errorf("%s: dsx-site.sh accepted %s: %v\n%s", name, env, err, out)
		}
		if strings.Contains(string(out), "stage source: start") || h.exists("markers/vm-source") {
			t.Errorf("%s: dsx-site.sh started before it rejected %s:\n%s", name, env, out)
		}
	}
}

// The rack and DS9 InfraSim containers start their NVOS switches with an expired factory admin password, so an SSH
// login as admin gets the password-change dialogue that RMS's factory-password recovery answers.
func TestInfraSimStartsWithAnExpiredFactoryPassword(t *testing.T) {
	for name, container := range map[string]string{
		"assets/site/rack-sim/rack-sim-up.sh": "rack-sim",
		"assets/site/ds9/ds9-up.sh":           "ds9-sim",
	} {
		content, err := assets.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// The podman run command with its continuation lines.
		command := strings.ReplaceAll(string(content), "\\\n", " ")
		start := strings.Index(command, "podman run -d --name "+container+" ")
		if start < 0 {
			t.Fatalf("%s: no podman run of %s", name, container)
		}
		line := command[start:]
		if end := strings.IndexByte(line, '\n'); end >= 0 {
			line = line[:end]
		}
		// Both names of the variable: STRATUMSIM_ before a rename of the variable, INFRASIM_ after it.
		for _, variable := range []string{"STRATUMSIM_NVOS_ADMIN_PASSWORD_EXPIRED", "INFRASIM_NVOS_ADMIN_PASSWORD_EXPIRED"} {
			if !strings.Contains(line, " -e "+variable+"=1 ") {
				t.Errorf("%s: %s starts without %s=1:\n%s", name, container, variable, line)
			}
		}
	}
}

func TestRedfishSerialRewritesMatchBothInfraSimNames(t *testing.T) {
	// NICo keeps device serials of at most 32 characters. These adapters shorten the serials that InfraSim generates.
	// The prefix is STRATUMSIM- before the rename and INFRASIM- after it: a pattern for only one name lets the long
	// serials through, and NICo then rejects the power shelves and switches of the rack.
	const pattern = `SERIAL = re.compile(rb"(?:STRATUMSIM|INFRASIM)-(?:CHS|SYS)-[A-Z0-9-]+")`
	for _, name := range []string{
		"assets/site/rack-sim/redfish-identity-proxy.py",
		"assets/site/ds9/ds9-bmc-router.py",
		"assets/site/ds9/ds9-dcim.py",
	} {
		content, err := assets.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), pattern) {
			t.Errorf("%s: no serial pattern for both InfraSim names (%s)", name, pattern)
		}
	}
}
