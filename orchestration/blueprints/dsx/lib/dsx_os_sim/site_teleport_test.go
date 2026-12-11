// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package dsx_os_sim

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// siteTeleport runs configure-dsx-site-teleport.sh against stubbed host commands, with its state in a temporary
// directory. active is whether systemctl reports the service as running.
type siteTeleport struct {
	t                                 *testing.T
	dir, etc, data, units, home, root string
	active                            bool
}

func newSiteTeleport(t *testing.T) *siteTeleport {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is unavailable")
	}
	dir := t.TempDir()
	s := &siteTeleport{t: t, dir: dir, etc: filepath.Join(dir, "etc"), data: filepath.Join(dir, "data"),
		units: filepath.Join(dir, "units"), home: filepath.Join(dir, "home"), root: filepath.Join(dir, "root")}
	for _, d := range []string{filepath.Join(dir, "stubs"), s.units, s.home, s.root} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *siteTeleport) stub(name, content string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "stubs", name), []byte("#!/bin/bash\n"+content), 0o755); err != nil {
		s.t.Fatal(err)
	}
}

func (s *siteTeleport) write(name string) {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("x\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *siteTeleport) run(arch string, args ...string) (string, error) {
	s.t.Helper()
	content, err := assets.ReadFile("assets/site/configure-dsx-site-teleport.sh")
	if err != nil {
		s.t.Fatal(err)
	}
	script := filepath.Join(s.dir, "configure-dsx-site-teleport.sh")
	if err := os.WriteFile(script, content, 0o755); err != nil {
		s.t.Fatal(err)
	}
	isActive := "exit 3"
	if s.active {
		isActive = "exit 0"
	}
	s.stub("id", "echo 1000\n")
	s.stub("sudo", "exec \"$@\"\n")
	s.stub("curl", "echo \"$*\" >>"+filepath.Join(s.dir, "curl.log")+"\nexit 1\n")
	s.stub("systemctl", "echo \"$*\" >>"+filepath.Join(s.dir, "systemctl.log")+"\ncase \"$*\" in *is-active*) "+isActive+";; esac\nexit 0\n")
	command := exec.Command("bash", append([]string{script}, args...)...)
	command.Env = []string{
		"PATH=" + filepath.Join(s.dir, "stubs") + ":" + os.Getenv("PATH"),
		"DSX_SITE_TELEPORT_ETC=" + s.etc, "DSX_SITE_TELEPORT_DATA=" + s.data, "DSX_SITE_TELEPORT_UNIT_DIR=" + s.units,
		"DSX_SITE_OPERATOR=operator", "DSX_SITE_OPERATOR_HOME=" + s.home, "DSX_SITE_ROOT=" + s.root,
		"DSX_SITE_HOST_ARCH=" + arch,
	}
	output, err := command.CombinedOutput()
	return string(output), err
}

func exists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// remove stops the service and only then removes it, its state and the operator's credentials; a service that is
// still running keeps everything.
func TestSiteTeleportRemove(t *testing.T) {
	for name, active := range map[string]bool{"stopped": false, "still running": true} {
		t.Run(name, func(t *testing.T) {
			s := newSiteTeleport(t)
			s.active = active
			kept := []string{filepath.Join(s.units, "dsx-site-teleport.service"), filepath.Join(s.etc, "token"),
				filepath.Join(s.data, "backend"), filepath.Join(s.home, "dsx-site-teleport", "identity")}
			for _, file := range kept {
				s.write(file)
			}
			output, err := s.run("arm64", "remove")
			if active {
				if err == nil || !strings.Contains(output, "dsx-site-teleport.service is still running") {
					t.Fatalf("remove with a running service: err=%v\n%s", err, output)
				}
				for _, file := range kept {
					if !exists(file) {
						t.Errorf("%s was removed while the service runs", file)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("remove: %v\n%s", err, output)
			}
			for _, file := range kept {
				if exists(file) {
					t.Errorf("%s is left", file)
				}
			}
		})
	}
}

// Teleport is fetched only for an architecture with a pinned digest, and an unknown action does nothing.
func TestSiteTeleportRefusesWhatItCannotDo(t *testing.T) {
	s := newSiteTeleport(t)
	if output, err := s.run("riscv64", "install"); err == nil || !strings.Contains(output, "no Teleport 18.7.4 build for riscv64") {
		t.Errorf("install on riscv64: err=%v\n%s", err, output)
	}
	if output, err := s.run("arm64", "start"); err == nil || !strings.Contains(output, "unknown action: start") {
		t.Errorf("unknown action: err=%v\n%s", err, output)
	}
	if exists(filepath.Join(s.dir, "curl.log")) || exists(s.etc) {
		t.Error("a refused run must not download or write anything")
	}
}

// The deploy starts Teleport only with site_teleport, once csc-host is configured, and destroy removes it.
func TestSiteTeleportStartsOnlyWithTheSetting(t *testing.T) {
	content, err := assets.ReadFile("assets/dsx-site.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(content)
	if !strings.Contains(script, `readonly SITE_TELEPORT=${DSX_SITE_TELEPORT:-false}`) {
		t.Error("Teleport must be off unless DSX_SITE_TELEPORT is set")
	}
	finish := strings.Index(script, "stage_topology_finish() {")
	csc := strings.Index(script, `as_operator bash "$ASSETS/nvke/configure-nvke-csc-host.sh"`)
	guard := strings.Index(script, `[[ $SITE_TELEPORT != true ]] ||`)
	install := strings.Index(script, `bash "$ASSETS/configure-dsx-site-teleport.sh" install`)
	if finish < 0 || csc < finish || guard < csc || install < guard {
		t.Errorf("the Teleport step must be guarded by the setting and run after csc-host is configured (offsets %d, %d, %d, %d)",
			finish, csc, guard, install)
	}
	destroy := strings.Index(script, "stage_destroy() {")
	remove := strings.Index(script, `bash "$ASSETS/configure-dsx-site-teleport.sh" remove`)
	if destroy < 0 || remove < destroy {
		t.Error("destroy must remove the site Teleport")
	}
}
