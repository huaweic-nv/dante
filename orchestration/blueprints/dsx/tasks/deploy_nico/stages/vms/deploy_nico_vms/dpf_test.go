// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
package deploy_nico_vms

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const compatibilityUnit = "dante-nico-dpf-0123456789-compatibility.service"

// compatibilityTopologyFixture runs the deployment script's topology
// reconciliation against a temporary systemd runtime directory. sudo and
// systemctl are replaced by recorders; every other command is the real one.
type compatibilityTopologyFixture struct {
	t      *testing.T
	root   string
	tools  string
	script string
}

func newCompatibilityTopologyFixture(t *testing.T) *compatibilityTopologyFixture {
	t.Helper()
	function := regexp.MustCompile(`(?ms)^reconcile_compatibility_topology\(\) \{\n.*?^\}\n`).FindString(deployDPFScript)
	if function == "" {
		t.Fatal("the deployment script does not define reconcile_compatibility_topology")
	}
	if calls := regexp.MustCompile(`(?m)^reconcile_compatibility_topology$`).FindAllString(deployDPFScript, -1); len(calls) != 1 {
		t.Fatalf("the deployment script must reconcile the compatibility topology once, found %d calls", len(calls))
	}
	fixture := &compatibilityTopologyFixture{t: t, root: t.TempDir(), tools: t.TempDir(),
		script: "set -euo pipefail\n" + function + "reconcile_compatibility_topology\n"}
	// The script addresses /run/systemd/system; sudo maps it into the fixture.
	fixture.tool("sudo", `#!/usr/bin/env bash
set -euo pipefail
[[ $1 == -n ]] && shift
arguments=()
for argument in "$@"; do
  arguments+=("${argument/#\/run\/systemd\/system/$FIXTURE_ROOT}")
done
exec "${arguments[@]}"
`)
	fixture.tool("systemctl", `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$FIXTURE_ROOT/systemctl.log"
if [[ $1 == show ]]; then printf '%s\n' "${FIXTURE_FRAGMENT:-}"; fi
`)
	return fixture
}

func (f *compatibilityTopologyFixture) tool(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.tools, name), []byte(body), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *compatibilityTopologyFixture) dropin() string {
	return filepath.Join(f.root, compatibilityUnit+".d", "20-dante-topology.conf")
}

func (f *compatibilityTopologyFixture) writeDropin(content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.dropin()), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.dropin(), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// run returns the combined output, whether the script succeeded, and the
// systemctl invocations it made.
func (f *compatibilityTopologyFixture) run(proxy, fragment string) (string, bool, []string) {
	f.t.Helper()
	command := exec.Command("bash", "-c", f.script)
	command.Env = append(os.Environ(),
		"PATH="+f.tools+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FIXTURE_ROOT="+f.root,
		"FIXTURE_FRAGMENT="+fragment,
		"DANTE_DPF_UNIT_PREFIX="+strings.TrimSuffix(compatibilityUnit, "-compatibility.service"),
		"NICO_LOCAL_HOST_COUNT=3")
	if proxy != "" {
		command.Env = append(command.Env, "DANTE_DPF_ENABLE_PROXY="+proxy)
	}
	output, err := command.CombinedOutput()
	log, readErr := os.ReadFile(filepath.Join(f.root, "systemctl.log"))
	if readErr != nil && !os.IsNotExist(readErr) {
		f.t.Fatal(readErr)
	}
	var calls []string
	if text := strings.TrimSpace(string(log)); text != "" {
		calls = strings.Split(text, "\n")
	}
	return string(output), err == nil, calls
}

const (
	topologyDropin    = "[Service]\nEnvironment=NICO_LOCAL_HOST_COUNT=3\n"
	transientFragment = "/run/systemd/transient/" + compatibilityUnit
	foreignFragment   = "/etc/systemd/system/" + compatibilityUnit
)

func mutations(calls []string) []string {
	var changed []string
	for _, call := range calls {
		if !strings.HasPrefix(call, "show ") {
			changed = append(changed, call)
		}
	}
	return changed
}

func TestCompatibilityTopologyWithoutProxyNeedsNoService(t *testing.T) {
	// With dpu_bmc.enable_proxy false, activation starts no compatibility
	// service, so the unit does not exist and must not be required.
	fixture := newCompatibilityTopologyFixture(t)
	output, ok, calls := fixture.run("false", "")
	if !ok {
		t.Fatalf("a deployment without the proxy must not require the compatibility service: %s", output)
	}
	if changed := mutations(calls); len(changed) != 0 {
		t.Fatalf("a deployment without the proxy changed systemd state: %v", changed)
	}
	if _, err := os.Stat(filepath.Dir(fixture.dropin())); !os.IsNotExist(err) {
		t.Fatalf("a deployment without the proxy created a service setting: %v", err)
	}
}

func TestCompatibilityTopologyWithoutProxyRemovesEarlierSetting(t *testing.T) {
	// An earlier deployment of the same runtime with the proxy leaves its
	// setting under /run. It must not decide the outcome, and it must not stay.
	for name, fragment := range map[string]string{"service gone": "", "service still loaded": transientFragment} {
		t.Run(name, func(t *testing.T) {
			fixture := newCompatibilityTopologyFixture(t)
			fixture.writeDropin(topologyDropin)
			output, ok, calls := fixture.run("false", fragment)
			if !ok {
				t.Fatalf("removing an earlier proxy setting failed: %s", output)
			}
			if _, err := os.Stat(filepath.Dir(fixture.dropin())); !os.IsNotExist(err) {
				t.Fatalf("the earlier proxy setting was kept: %v", err)
			}
			if changed := mutations(calls); len(changed) != 1 || changed[0] != "daemon-reload" {
				t.Fatalf("expected one daemon reload and no restart, got %v", changed)
			}
		})
	}
}

func TestCompatibilityTopologyWithoutProxyKeepsUnownedService(t *testing.T) {
	fixture := newCompatibilityTopologyFixture(t)
	fixture.writeDropin(topologyDropin)
	output, ok, calls := fixture.run("false", foreignFragment)
	if ok || !strings.Contains(output, "refusing to update an unowned compatibility service") {
		t.Fatalf("an unowned service's setting must be refused, got ok=%v: %s", ok, output)
	}
	if content, err := os.ReadFile(fixture.dropin()); err != nil || string(content) != topologyDropin {
		t.Fatalf("an unowned service's setting was changed: %q %v", content, err)
	}
	if changed := mutations(calls); len(changed) != 0 {
		t.Fatalf("an unowned service changed systemd state: %v", changed)
	}
}

func TestCompatibilityTopologyWithProxyKeepsOwnershipProtection(t *testing.T) {
	// An unset value is a runtime prepared before the setting existed: the proxy runs.
	for _, proxy := range []string{"true", ""} {
		t.Run("owned service is updated, proxy="+proxy, func(t *testing.T) {
			fixture := newCompatibilityTopologyFixture(t)
			output, ok, calls := fixture.run(proxy, transientFragment)
			if !ok {
				t.Fatalf("updating the owned compatibility service failed: %s", output)
			}
			if content, err := os.ReadFile(fixture.dropin()); err != nil || string(content) != topologyDropin {
				t.Fatalf("the topology setting was not written: %q %v", content, err)
			}
			if changed := mutations(calls); len(changed) != 2 || changed[0] != "daemon-reload" || changed[1] != "restart "+compatibilityUnit {
				t.Fatalf("expected a daemon reload and a restart, got %v", changed)
			}
		})
		t.Run("current setting is left alone, proxy="+proxy, func(t *testing.T) {
			fixture := newCompatibilityTopologyFixture(t)
			fixture.writeDropin(topologyDropin)
			output, ok, calls := fixture.run(proxy, transientFragment)
			if !ok || len(calls) != 0 {
				t.Fatalf("a current setting must need no systemd call, got ok=%v %v: %s", ok, calls, output)
			}
		})
		for name, fragment := range map[string]string{"missing": "", "unowned": foreignFragment} {
			t.Run(name+" service is refused, proxy="+proxy, func(t *testing.T) {
				fixture := newCompatibilityTopologyFixture(t)
				output, ok, calls := fixture.run(proxy, fragment)
				if ok || !strings.Contains(output, "refusing to update an unowned compatibility service") {
					t.Fatalf("expected the ownership refusal, got ok=%v: %s", ok, output)
				}
				if _, err := os.Stat(filepath.Dir(fixture.dropin())); !os.IsNotExist(err) {
					t.Fatalf("a refused update wrote a setting: %v", err)
				}
				if changed := mutations(calls); len(changed) != 0 {
					t.Fatalf("a refused update changed systemd state: %v", changed)
				}
			})
		}
	}
}

func TestCompatibilityTopologyRejectsOtherTopologySizes(t *testing.T) {
	fixture := newCompatibilityTopologyFixture(t)
	fixture.script = strings.Replace(fixture.script, "reconcile_compatibility_topology\n", "", 1)
	fixture.script = strings.TrimSuffix(fixture.script, "\n") + "\nNICO_LOCAL_HOST_COUNT=4 reconcile_compatibility_topology\n"
	for _, proxy := range []string{"true", "false"} {
		output, ok, _ := fixture.run(proxy, transientFragment)
		if ok || !strings.Contains(output, "unexpected modeled DPF topology size") {
			t.Fatalf("proxy=%s: expected the topology size refusal, got ok=%v: %s", proxy, ok, output)
		}
	}
}
