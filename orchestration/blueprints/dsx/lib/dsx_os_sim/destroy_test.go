// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package dsx_os_sim

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// destroyHarness runs the embedded dsx-site.sh destroy stage against stubbed host commands. The QEMU processes are
// real processes whose command lines look like vmctl's, so the stage's ownership check reads a real /proc.
type destroyHarness struct {
	t                  *testing.T
	root, state, stubs string
	pids               []string
}

func newDestroyHarness(t *testing.T, systemctl string) *destroyHarness {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is unavailable")
	}
	dir := t.TempDir()
	h := &destroyHarness{t: t, root: dir, state: filepath.Join(dir, "work/dsx-site/state"), stubs: filepath.Join(dir, "stubs")}
	for _, d := range []string{h.stubs, h.state, filepath.Join(dir, "work/dsx-site/markers"), filepath.Join(dir, "work/dsx-site/bin"),
		filepath.Join(dir, "work/dsx-site/source/dante-nico-vm/nico-local/dsx-site-roles"), filepath.Join(dir, "assets/site"),
		filepath.Join(dir, "inputs"), filepath.Join(dir, "home"), filepath.Join(dir, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"dsx-site.sh", "catalog.sh"} {
		content, err := assets.ReadFile("assets/" + name)
		if err != nil {
			t.Fatal(err)
		}
		h.write(filepath.Join(dir, "assets", name), string(content))
	}
	for _, marker := range []string{"topology-abc", "bringup-complete", "rack-deployed", "ds9-deployed"} {
		h.write(filepath.Join(dir, "work/dsx-site/markers", marker), "")
	}
	h.write(filepath.Join(dir, "work/dsx-site/source/dante-nico-vm/nico-local/dsx-site-roles/stack-csc.yaml"), "")
	// Every stack stop fails: the stage must then rely on what it can verify.
	h.write(filepath.Join(dir, "work/dsx-site/bin/vm"), "#!/bin/sh\nexit 1\n")
	h.write(filepath.Join(h.stubs, "id"), "#!/bin/sh\ncase \"$1\" in -gn) echo operator;; *) [ $# -eq 1 ] && echo 0 || echo 1000;; esac\n")
	h.write(filepath.Join(h.stubs, "getent"), fmt.Sprintf("#!/bin/sh\necho 'operator:x:1000:1000::%s:/bin/bash'\n", filepath.Join(dir, "home")))
	// as_operator: run the command after the "as_operator" argument, as the test user.
	h.write(filepath.Join(h.stubs, "sudo"), "#!/bin/bash\nwhile (($#)) && [[ $1 != as_operator ]]; do shift; done\nshift\nexec \"$@\"\n")
	h.write(filepath.Join(h.stubs, "pgrep"), fmt.Sprintf("#!/bin/sh\ncat %s 2>/dev/null\n", filepath.Join(dir, "pids")))
	h.write(filepath.Join(h.stubs, "systemctl"), "#!/bin/bash\n"+systemctl)
	return h
}

func (h *destroyHarness) write(name, content string) {
	h.t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

// qemu starts a process named qemu-system-aarch64 that holds a file in dir open, as a guest holds its disk.
func (h *destroyHarness) qemu(dir string) *exec.Cmd {
	h.t.Helper()
	tail, err := exec.LookPath("tail")
	if err != nil {
		h.t.Skip("tail is unavailable")
	}
	binary := filepath.Join(h.root, "qemu-system-aarch64")
	if _, err := os.Stat(binary); err != nil {
		content, err := os.ReadFile(tail)
		if err != nil {
			h.t.Fatal(err)
		}
		h.write(binary, string(content))
	}
	disk := filepath.Join(dir, "disk.qcow2")
	h.write(disk, "")
	command := exec.Command(binary, "-f", disk)
	if err := command.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = command.Process.Kill(); _, _ = command.Process.Wait() })
	h.pids = append(h.pids, fmt.Sprint(command.Process.Pid))
	h.write(filepath.Join(h.root, "pids"), strings.Join(h.pids, "\n")+"\n")
	return command
}

func (h *destroyHarness) destroy(purge bool) (string, error) {
	command := exec.Command("bash", filepath.Join(h.root, "assets/dsx-site.sh"), "destroy")
	command.Env = []string{
		"PATH=" + h.stubs + ":" + os.Getenv("PATH"),
		"DSX_SITE_WORK_DIR=" + filepath.Join(h.root, "work"), "DSX_SITE_INPUTS_DIR=" + filepath.Join(h.root, "inputs"),
		"DSX_SITE_ASSETS_DIR=" + filepath.Join(h.root, "assets"), "DSX_SITE_ASSETS_SHA256=abc",
		"DSX_SITE_OPERATOR=operator", fmt.Sprintf("DSX_SITE_PURGE=%t", purge),
	}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	return output.String(), err
}

func (h *destroyHarness) exists(name string) bool {
	_, err := os.Stat(filepath.Join(h.root, "work/dsx-site", name))
	return err == nil
}

func running(command *exec.Cmd) bool {
	done := make(chan struct{})
	go func() { _, _ = command.Process.Wait(); close(done) }()
	select {
	case <-done:
		return false
	case <-time.After(300 * time.Millisecond):
		return command.Process.Signal(syscall.Signal(0)) == nil
	}
}

const systemctlAbsentUnits = `case "$*" in
  *"show --property LoadState"*) echo not-found;;
  *is-active*) exit 3;;
esac
exit 0
`

// A teardown whose stop operations all fail must fail, and must keep the stage markers and the state, also with purge.
func TestDestroyFailsWhenNothingStops(t *testing.T) {
	h := newDestroyHarness(t, `case "$*" in
  *"show --property LoadState"*) echo loaded; exit 0;;
  *is-active*) exit 0;;
esac
exit 1
`)
	output, err := h.destroy(true)
	if err == nil {
		t.Fatalf("destroy succeeded although no unit stopped:\n%s", output)
	}
	for _, name := range []string{"markers/bringup-complete", "markers/topology-abc", "markers/rack-deployed", "state"} {
		if !h.exists(name) {
			t.Errorf("%s was removed by a failed teardown:\n%s", name, output)
		}
	}
	if !strings.Contains(output, "is still running") || !strings.Contains(output, "teardown did not finish") {
		t.Errorf("unexpected output:\n%s", output)
	}
}

// Teardown stops this simulator's leftover guests, by their state directory, and leaves the operator's other guests
// and the shared VM daemon alone.
func TestDestroyStopsOnlyThisSimulatorsGuests(t *testing.T) {
	h := newDestroyHarness(t, `case "$*" in
  *"stop vm-daemon.service"*) echo "the VM daemon must not be stopped" >&2; exit 1;;
esac
`+systemctlAbsentUnits)
	mine, other := h.qemu(h.state), h.qemu(filepath.Join(h.root, "other"))
	output, err := h.destroy(false)
	if err != nil {
		t.Fatalf("destroy failed: %v\n%s", err, output)
	}
	if running(mine) {
		t.Errorf("this simulator's guest is still running:\n%s", output)
	}
	if !running(other) {
		t.Errorf("another workload's guest was stopped:\n%s", output)
	}
	if h.exists("markers/bringup-complete") || h.exists("markers/rack-deployed") || !h.exists("state") {
		t.Errorf("markers or state are wrong after a successful teardown:\n%s", output)
	}
}

// A purge needs the shared VM daemon stopped. With another workload's guest on that daemon, the purge is refused and
// the state is kept.
func TestDestroyRefusesPurgeWhileDaemonServesOthers(t *testing.T) {
	h := newDestroyHarness(t, `case "$*" in
  *"--user is-active"*) exit 0;;
  *"stop vm-daemon.service"*) echo "the VM daemon must not be stopped" >&2; exit 1;;
esac
`+systemctlAbsentUnits)
	other := h.qemu(filepath.Join(h.root, "other"))
	output, err := h.destroy(true)
	if err == nil {
		t.Fatalf("purge succeeded while the VM daemon serves another guest:\n%s", output)
	}
	if !running(other) || !h.exists("state") || !h.exists("markers/bringup-complete") {
		t.Errorf("a refused purge changed the host:\n%s", output)
	}
	if !strings.Contains(output, "runs other guests") {
		t.Errorf("unexpected output:\n%s", output)
	}
}

// The followers of a site with stock DPU BMC firmware and the pending boot replay keep running the operator's vm: the
// teardown stops and removes them before the stacks go down, and leaves a host without them alone.
func TestDestroyRemovesTheFollowerUnits(t *testing.T) {
	all := []string{"dsx-dpu-power-follow.service", "dsx-site-dpu-host-key.timer", "dsx-site-dpu-host-key.service",
		"dsx-site-pending-boot-replay.timer", "dsx-site-pending-boot-replay.service"}
	for _, test := range []struct {
		name      string
		installed []string
		active    string
		vm        bool
		wantErr   bool
	}{
		{"all installed", all, "", true, false},
		{"none installed", nil, "", true, false},
		{"only the replay", all[3:], "", true, false},
		{"a follower does not stop", all, "dsx-dpu-power-follow.service", true, true},
		{"no vm binary", all, "", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newDestroyHarness(t, systemctlAbsentUnits)
			calls, units := filepath.Join(h.root, "calls"), filepath.Join(h.root, "units")
			if err := os.MkdirAll(units, 0o755); err != nil {
				t.Fatal(err)
			}
			h.write(filepath.Join(h.stubs, "systemctl"), fmt.Sprintf(`#!/bin/bash
echo "systemctl $*" >>%q
case "$*" in
  *"show --property LoadState"*) echo not-found;;
  "is-active --quiet "%q) exit 0;;
  *is-active*) exit 3;;
esac
exit 0
`, calls, test.active))
			vm := filepath.Join(h.root, "work/dsx-site/bin/vm")
			if test.vm {
				h.write(vm, fmt.Sprintf("#!/bin/sh\necho \"vm $*\" >>%q\nexit 0\n", calls))
			} else if err := os.Remove(vm); err != nil {
				t.Fatal(err)
			}
			for _, unit := range test.installed {
				h.write(filepath.Join(units, unit), "")
			}
			command := exec.Command("bash", filepath.Join(h.root, "assets/dsx-site.sh"), "destroy")
			command.Env = []string{
				"PATH=" + h.stubs + ":" + os.Getenv("PATH"),
				"DSX_SITE_WORK_DIR=" + filepath.Join(h.root, "work"), "DSX_SITE_INPUTS_DIR=" + filepath.Join(h.root, "inputs"),
				"DSX_SITE_ASSETS_DIR=" + filepath.Join(h.root, "assets"), "DSX_SITE_ASSETS_SHA256=abc",
				"DSX_SITE_OPERATOR=operator", "DSX_SITE_PURGE=false", "DSX_SITE_SYSTEMD_DIR=" + units,
			}
			output, err := command.CombinedOutput()
			if (err != nil) != test.wantErr {
				t.Fatalf("destroy: err=%v, want error %t:\n%s", err, test.wantErr, output)
			}
			recorded, _ := os.ReadFile(calls)
			log := string(recorded)
			down := strings.Index(log, "vm stack down")
			if test.vm && down < 0 {
				t.Fatalf("the stacks were not stopped:\n%s", log)
			}
			for _, unit := range all {
				_, statErr := os.Stat(filepath.Join(units, unit))
				stop := strings.Index(log, "systemctl disable --now "+unit)
				installed := strings.Contains(" "+strings.Join(test.installed, " ")+" ", " "+unit+" ")
				switch {
				case !installed:
					if strings.Contains(log, unit) {
						t.Errorf("%s is not installed and must not be touched:\n%s", unit, log)
					}
				case stop < 0 || (test.vm && stop > down):
					t.Errorf("%s must be stopped and disabled before the stacks go down:\n%s", unit, log)
				case unit == test.active:
					if statErr != nil || !strings.Contains(string(output), "ERROR: "+unit+" was not removed") {
						t.Errorf("%s still runs: its unit must stay and the error must name it:\n%s", unit, output)
					}
				case statErr == nil:
					t.Errorf("%s was not removed:\n%s", unit, output)
				}
			}
			if reloaded := strings.Contains(log, "systemctl daemon-reload"); reloaded != (len(test.installed) > 0) {
				t.Errorf("systemd reloaded: %t, with %d units installed:\n%s", reloaded, len(test.installed), log)
			}
			if h.exists("markers/bringup-complete") != test.wantErr {
				t.Errorf("the markers are kept only when the teardown fails (error %t):\n%s", test.wantErr, output)
			}
		})
	}
}

// A deploy without a stock unit must reach the power follower's own removal path, so that a follower of an earlier
// deploy (observe or enforce) does not keep acting on the same machine names. The host key follower and the pending
// boot replay are configured on every deploy and remove themselves there.
func TestDeployConfiguresTheFollowersWithoutAStockUnitToo(t *testing.T) {
	content, err := assets.ReadFile("assets/dsx-site.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(content)
	for _, call := range []string{
		`  as_operator bash "$ASSETS/configure-dsx-dpu-power-follow.sh" "$STOCK_DPU_BMC_POWER_FOLLOW" $STOCK_DPU_BMC_UNITS` + "\n",
		`  as_operator bash "$ASSETS/configure-dsx-dpu-host-key-follow.sh"` + "\n",
		`  as_operator bash "$ASSETS/configure-dsx-pending-boot-replay.sh" install` + "\n",
	} {
		at := strings.Index(script, call)
		if at < 0 {
			t.Errorf("the deploy does not run, as a statement of its own: %s", call)
			continue
		}
		before := strings.TrimRight(script[:at], "\n")
		if previous := before[strings.LastIndex(before, "\n")+1:]; strings.HasSuffix(previous, "||") || strings.HasSuffix(previous, "&&") {
			t.Errorf("the call is guarded by %q: a deploy without a stock unit would skip its removal path", previous)
		}
	}
}
