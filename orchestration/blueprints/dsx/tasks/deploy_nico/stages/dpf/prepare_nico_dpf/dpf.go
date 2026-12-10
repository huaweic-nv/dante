// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package prepare_nico_dpf

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"strings"

	"github.com/nvidia/dante/src/dante/pkg/dsx/imagecache"
	"github.com/nvidia/dante/src/dante/pkg/dsx/nico/connection"
	"github.com/nvidia/dante/src/dante/pkg/dsx/nico_vm"
	dante_ssh "github.com/nvidia/dante/src/dante/pkg/ssh"
	stages "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages"
	types "github.com/nvidia/dante/src/dante/tasks/deploy_nico/stages/dpf/prepare_nico_dpf/types"
	"golang.org/x/mod/semver"
)

//go:embed scripts/dpf.sh
var prepareScript string

func (t stage) prepareDPF(prior *stages.Results) error {
	req, err := resolveRequest(t.conf, prior)
	if err != nil {
		return err
	}
	req, err = normalizePrepareConfig(req)
	if err != nil {
		return err
	}
	ssh, closeSSH, err := connection.Connect(t.workflowConf.SSH, t.workflowConf.Global.WorkspaceDir, stageName)
	if err != nil {
		return err
	}
	defer closeSSH()
	if err := imagecache.AuthenticateRemote(t.conf.ImageRegistry, func(script string, env map[string]string) error {
		_, err := dante_ssh.RunScriptStreamingWithEnv(ssh, script, env)
		return err
	}); err != nil {
		return err
	}
	archive, digest, err := nico_vm.DPFArchive()
	if err != nil {
		return err
	}
	assets := path.Join(req.WorkingDirectory, "dpf/snapshots", digest)
	if _, err := dante_ssh.RunCommandStreamingInput(ssh, nico_vm.StageArchiveCommand(assets), archive); err != nil {
		return fmt.Errorf("stage NICo DPF example: %w", err)
	}
	config, err := json.Marshal(req)
	if err != nil {
		return err
	}

	env, err := nico_vm.DPFImageCacheEnvironment(t.conf.ImageRegistry, "")
	if err != nil {
		return err
	}
	for key, value := range map[string]string{
		"DANTE_DPF_WORKING_DIRECTORY": req.WorkingDirectory,
		"DANTE_DPF_ASSET_DIRECTORY":   assets,
		"DANTE_DPF_CONFIG":            string(config),
		"GOFLAGS":                     "-buildvcs=false",
		"DANTE_DPF_BRIDGE_POLICY":     t.conf.DPF.BridgePolicy,
	} {
		env[key] = value
	}
	if _, err := dante_ssh.RunScriptStreamingWithEnv(ssh, prepareScript, env); err != nil {
		return fmt.Errorf("prepare NICo DPF on existing MicroK8s: %w", err)
	}
	prior.PrepareNicoDpf = &types.Result{WorkingDirectory: req.WorkingDirectory, AssetDirectory: assets, AssetSHA256: digest,
		StackPath:        path.Join(req.WorkingDirectory, "dpf/runtime/source/examples/nico-local-dpf/vm.yaml"),
		PXEArtifactImage: pxeArtifactReference(req.PXEArtifactBaseImage, req.ImageTag), DPUInterface: "nico-vm-oob", DPUClusterVIP: "192.168.50.232"}
	return nil
}

func resolveRequest(conf types.Config, prior *stages.Results) (prepareConfig, error) {
	if conf.DPF.BridgePolicy != "" && conf.DPF.BridgePolicy != "reject" && conf.DPF.BridgePolicy != "adopt-empty" {
		return prepareConfig{}, fmt.Errorf("dpf.bridge_policy must be reject or adopt-empty")
	}
	dpf := conf.DPF
	bmc, err := dpf.DPUBMC.NormalizeFRURevision()
	if err != nil {
		return prepareConfig{}, err
	}
	req := prepareConfig{BMC: conf.BMC, WorkingDirectory: conf.WorkingDirectory, SourcePath: conf.SourcePath, KubeconfigPath: conf.KubeconfigPath, KubectlPath: conf.KubectlPath,
		DPUBMC:             bmc,
		DPUMemoryMiB:       dpf.DPUMemoryMiB,
		DPUBootDiagnostics: dpf.DPUBootDiagnostics != nil && *dpf.DPUBootDiagnostics,
		ServiceImageTag:    dpf.ServiceImageTag, Registry: dpf.Registry, ImageTag: dpf.ImageTag, ChartVersion: dpf.ChartVersion, ScoutBinaryPath: dpf.ScoutBinaryPath,
		PXEArtifactBaseImage: dpf.PXEArtifactBaseImage, HostPXEArtifactImage: dpf.HostPXEArtifactImage, CNIArtifactsDirectory: dpf.CNIArtifactsDirectory, PodCIDR: dpf.PodCIDR}
	if !req.DPUBMC.Selected() {
		// An omitted mapping is loaded as an empty one; it selects the simulator.
		req.DPUBMC = nil
	}
	if install := prior.InstallNicoVmPrereqs; install != nil {
		if req.WorkingDirectory == "" {
			req.WorkingDirectory = install.WorkingDirectory
		}
	}
	if req.SourcePath == "" && prior.ConfigureNico != nil {
		req.SourcePath = prior.ConfigureNico.SourcePath
	}
	if req.SourcePath == "" && prior.PrepareNicoLabConfig != nil {
		req.SourcePath = prior.PrepareNicoLabConfig.SourcePath
	}
	if req.KubeconfigPath == "" && prior.DeployNicoMicrok8s != nil {
		req.KubeconfigPath = prior.DeployNicoMicrok8s.KubeconfigPath
	}
	if build := prior.BuildNicoImages; build != nil && build.DPFEnabled {
		if req.Registry == "" {
			req.Registry = build.Registry
		}
		if req.ImageTag == "" {
			req.ImageTag = build.Tag
		}
		if req.ScoutBinaryPath == "" {
			req.ScoutBinaryPath = path.Join(build.SourcePath, "target-arm64-local/aarch64-unknown-linux-gnu/release/forge-scout")
		}
		for _, chart := range build.DPFCharts {
			_, version, found := strings.Cut(chart, "/nico-dpu-agent:")
			if found && req.ChartVersion == "" {
				req.ChartVersion = strings.ReplaceAll(version, "_", "+")
				break
			}
		}
	}
	for _, name := range []string{"nico-dpu-agent", "nico-dhcp-server", "nico-fmds", "nico-otelcol"} {
		_, version, err := conf.ChartRegistry.Resolve(name, req.ChartVersion)
		if err != nil {
			return prepareConfig{}, err
		}
		if version == "" {
			continue
		}
		if !semver.IsValid("v"+version) || strings.ContainsAny(version, "+_") {
			return prepareConfig{}, fmt.Errorf("DPF service chart %s requires a metadata-free SemVer OCI tag", name)
		}
		if req.ServiceChartVersions == nil {
			req.ServiceChartVersions = make(map[string]string)
		}
		req.ServiceChartVersions[name] = version
	}
	return req, nil
}

type prepareConfig struct {
	DPUBMC                *nico_vm.DPUBMCConfig   `json:"dpu_bmc,omitempty"`
	DPUBootDiagnostics    bool                    `json:"dpu_boot_diagnostics"`
	DPUMemoryMiB          int                     `json:"dpu_memory_mib,omitempty"`
	ServiceChartVersions  map[string]string       `json:"service_chart_versions,omitempty"`
	ServiceImageTag       string                  `json:"service_image_tag"`
	BMC                   nico_vm.BMCSourceConfig `json:"bmc"`
	WorkingDirectory      string                  `json:"working_directory"`
	SourcePath            string                  `json:"source_path"`
	KubeconfigPath        string                  `json:"kubeconfig_path"`
	KubectlPath           string                  `json:"kubectl_path"`
	Registry              string                  `json:"registry"`
	ImageTag              string                  `json:"image_tag"`
	ChartVersion          string                  `json:"chart_version"`
	ScoutBinaryPath       string                  `json:"scout_binary_path"`
	HostPXEArtifactImage  string                  `json:"host_pxe_artifact_image"`
	PXEArtifactBaseImage  string                  `json:"pxe_artifact_base_image"`
	CNIArtifactsDirectory string                  `json:"cni_artifacts_directory"`
	PodCIDR               string                  `json:"pod_cidr"`
}

var registryPath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)+$`)
var imageTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)

func normalizePrepareConfig(req prepareConfig) (prepareConfig, error) {
	if err := nico_vm.ValidateBMCSource(req.BMC); err != nil {
		return prepareConfig{}, err
	}
	if err := nico_vm.ValidateWorkingDirectory(req.WorkingDirectory); err != nil {
		return prepareConfig{}, err
	}
	if req.KubectlPath == "" {
		req.KubectlPath = "/snap/microk8s/current/kubectl"
	}
	if req.PodCIDR == "" {
		req.PodCIDR = "10.1.0.0/16"
	}
	pods, err := netip.ParsePrefix(req.PodCIDR)
	if err != nil || !pods.Addr().Is4() || pods != pods.Masked() {
		return prepareConfig{}, fmt.Errorf("dpf.pod_cidr must be a canonical IPv4 CIDR")
	}
	for _, network := range []string{"192.168.49.0/24", "192.168.50.0/24", "10.120.0.0/24"} {
		if pods.Overlaps(netip.MustParsePrefix(network)) {
			return prepareConfig{}, fmt.Errorf("dpf.pod_cidr overlaps the modeled DPF network %s", network)
		}
	}
	for name, value := range map[string]string{"source_path": req.SourcePath, "kubeconfig_path": req.KubeconfigPath, "kubectl_path": req.KubectlPath} {
		if err := nico_vm.ValidatePath(name, value); err != nil {
			return prepareConfig{}, err
		}
	}
	for name, value := range map[string]string{"dpf.scout_binary_path": req.ScoutBinaryPath, "dpf.cni_artifacts_directory": req.CNIArtifactsDirectory} {
		if value != "" {
			if err := nico_vm.ValidatePath(name, value); err != nil {
				return prepareConfig{}, err
			}
		}
	}
	if req.ServiceImageTag != "" && !imageTag.MatchString(req.ServiceImageTag) {
		return prepareConfig{}, fmt.Errorf("dpf.service_image_tag must be a valid container tag")
	}
	if !registryPath.MatchString(req.Registry) || !imageTag.MatchString(req.ImageTag) || req.ChartVersion == "" {
		return prepareConfig{}, fmt.Errorf("prepare-nico-dpf requires a registry/repository prefix, image tag (at most 100 characters), and DPF chart version; build DPF images first or configure these explicitly")
	}
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+`).MatchString(req.ChartVersion) || !semver.IsValid("v"+req.ChartVersion) {
		return prepareConfig{}, fmt.Errorf("dpf.chart_version must be complete SemVer without a v prefix")
	}
	if req.ScoutBinaryPath == "" {
		req.ScoutBinaryPath = path.Join(req.SourcePath, "target-arm64-local/aarch64-unknown-linux-gnu/release/forge-scout")
	}
	if req.PXEArtifactBaseImage == "" {
		req.PXEArtifactBaseImage = req.Registry + "/nico:" + req.ImageTag
	}
	if req.HostPXEArtifactImage == "" {
		req.HostPXEArtifactImage = req.Registry + "/boot-artifacts-x86_64:" + req.ImageTag
	}
	return req, nil
}

func pxeArtifactReference(base, tag string) string {
	repository, _, _ := strings.Cut(base, "@")
	if colon := strings.LastIndex(repository, ":"); colon > strings.LastIndex(repository, "/") {
		repository = repository[:colon]
	}
	return repository + ":" + tag + "-dpf-pxe"
}
