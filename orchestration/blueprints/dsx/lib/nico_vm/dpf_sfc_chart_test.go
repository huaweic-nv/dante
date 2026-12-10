// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package nico_vm

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const sfcChartRoot = "assets/reference/examples/nico-local-dpf/src/dpu-hardware-chart"

func readSFCChartFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(referenceAssets, sfcChartRoot+"/"+name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The DPF v30 SFC controller shards per node and exits on --leader-elect, so
// the chart must pass no extra arguments by default and must still render a
// valid argument list when that list is empty.
func TestSFCControllerChartPassesNoLeaderElection(t *testing.T) {
	var values struct {
		ControllerManager struct {
			Manager struct {
				Args []string `yaml:"args"`
			} `yaml:"manager"`
		} `yaml:"controllerManager"`
	}
	if err := yaml.Unmarshal(readSFCChartFile(t, "charts/sfc-controller/values.yaml"), &values); err != nil {
		t.Fatal(err)
	}
	if len(values.ControllerManager.Manager.Args) != 0 {
		t.Fatalf("default extra arguments must be empty, got %q", values.ControllerManager.Manager.Args)
	}
	daemonSet := string(readSFCChartFile(t, "charts/sfc-controller/templates/daemonset.yaml"))
	if strings.Contains(daemonSet, "leader-elect") {
		t.Fatal("the DaemonSet template must not pass --leader-elect")
	}
	guarded := "{{- with .Values.controllerManager.manager.args }}\n        {{- toYaml . | nindent 8 }}\n        {{- end }}"
	if !strings.Contains(daemonSet, guarded) || strings.Contains(daemonSet, "toYaml .Values.controllerManager.manager.args") {
		t.Fatal("the DaemonSet template must skip an empty extra argument list")
	}
}

// Kubernetes rejects a field selector that the served CRD version does not
// declare, and the v30 controller watches these three kinds by spec.node.
func TestSFCControllerChartServesNodeSelectableCRDs(t *testing.T) {
	for _, kind := range []string{"servicechains", "serviceinterfaces", "nodeserviceinterfaces"} {
		var crd struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Spec struct {
				Versions []struct {
					Served           bool `yaml:"served"`
					SelectableFields []struct {
						JSONPath string `yaml:"jsonPath"`
					} `yaml:"selectableFields"`
				} `yaml:"versions"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal(readSFCChartFile(t, "charts/sfc-controller/templates/crds/svc.dpu.nvidia.com_"+kind+".yaml"), &crd); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if crd.Kind != "CustomResourceDefinition" || crd.Metadata.Name != kind+".svc.dpu.nvidia.com" {
			t.Fatalf("%s: unexpected definition %s %q", kind, crd.Kind, crd.Metadata.Name)
		}
		served := 0
		for _, version := range crd.Spec.Versions {
			if !version.Served {
				continue
			}
			served++
			if !slices.ContainsFunc(version.SelectableFields, func(field struct {
				JSONPath string `yaml:"jsonPath"`
			}) bool {
				return field.JSONPath == ".spec.node"
			}) {
				t.Fatalf("%s: a served version does not declare .spec.node as selectable", kind)
			}
		}
		if served == 0 {
			t.Fatalf("%s: no served version", kind)
		}
	}
}

func TestSFCControllerChartGrantsV30ControllerAccess(t *testing.T) {
	rbac := readSFCChartFile(t, "charts/sfc-controller/templates/manager-rbac.yaml")
	// A repeated rules key silently drops the earlier rules when it is decoded.
	if count := strings.Count("\n"+string(rbac), "\nrules:"); count != 1 {
		t.Fatalf("the ClusterRole must have one rules key, got %d", count)
	}
	// Helm expressions appear only in names and labels; the rules are plain YAML.
	start := strings.Index(string(rbac), "rules:")
	end := strings.Index(string(rbac), "\n---")
	if start < 0 || end < start {
		t.Fatal("the ClusterRole rules were not found")
	}
	var role struct {
		Rules []struct {
			APIGroups []string `yaml:"apiGroups"`
			Resources []string `yaml:"resources"`
			Verbs     []string `yaml:"verbs"`
		} `yaml:"rules"`
	}
	if err := yaml.Unmarshal(rbac[start:end], &role); err != nil {
		t.Fatal(err)
	}
	granted := map[string][]string{}
	for _, rule := range role.Rules {
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				name := resource
				if group != "" {
					name = group + "/" + resource
				}
				granted[name] = append(granted[name], rule.Verbs...)
			}
		}
	}
	for resource, verbs := range map[string][]string{
		"events":                                          {"create", "patch"},
		"svc.dpu.nvidia.com/servicechains":                {"get", "list", "watch"},
		"svc.dpu.nvidia.com/serviceinterfaces":            {"get", "list", "watch"},
		"svc.dpu.nvidia.com/nodeserviceinterfaces":        {"get", "list", "watch"},
		"svc.dpu.nvidia.com/nodeserviceinterfaces/status": {"get", "patch"},
	} {
		for _, verb := range verbs {
			if !slices.Contains(granted[resource], verb) {
				t.Fatalf("the controller is not granted %s on %s", verb, resource)
			}
		}
	}
	if _, ok := granted["coordination.k8s.io/leases"]; ok {
		t.Fatal("the controller does not elect a leader and must not be granted leases")
	}
}
